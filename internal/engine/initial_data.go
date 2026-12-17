package engine

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"

	"github.com/gchernikov/modhouse/internal/ddl"
	"github.com/gchernikov/modhouse/internal/errcode"
	"github.com/gchernikov/modhouse/internal/project"
	"github.com/gchernikov/modhouse/internal/server"
	"github.com/gchernikov/modhouse/internal/sqlfile"
)

const (
	initialDataReplicatedDB = "Replicated"
	initialDataExt          = ".sql"
	initialDataRows         = 10_000
	initialDataBytes        = 1 << 20
	initialDataEmpty        = "-- No rows.\n"
	// Never accept a partial result caused by a server/user profile's overflow policy.
	initialDataReadSettings = "read_overflow_mode = 'throw', timeout_overflow_mode = 'throw', " +
		"result_overflow_mode = 'throw'"
	initialDataValues = " SETTINGS async_insert = 0, input_format_values_interpret_expressions = 0 VALUES\n"
)

var errInitialData = errcode.New("project_invalid", "initial_data")

func initialDataInvalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", errInitialData, fmt.Sprintf(format, args...))
}

func (e *Engine) checkDataDump(ctx context.Context, ro runOptions) (dataCluster, error) {
	if len(e.opts.dump.InitialData) == 0 {
		return dataCluster{}, nil
	}
	if len(ro.objects) > 0 {
		return dataCluster{}, refuseDump("dump.initial_data needs a full module dump (without --objects)")
	}
	if e.db == nil {
		return dataCluster{}, ErrNoDatabase
	}
	if !e.opts.topology.IsCluster() {
		var dbEngine string
		if err := e.db.QueryRowContext(ctx, "SELECT engine FROM system.databases "+
			"WHERE name = currentDatabase() SETTINGS "+initialDataReadSettings).Scan(&dbEngine); err != nil {
			return dataCluster{}, fmt.Errorf("initial_data: read source database engine: %w", err)
		}
		if dbEngine == initialDataReplicatedDB {
			return dataCluster{}, refuseDump("dump.initial_data: set replicated topology for Replicated databases")
		}
		return dataCluster{}, nil
	}
	srv, err := server.Read(ctx, e.db, e.opts.topology.Cluster)
	if err != nil {
		return dataCluster{}, err
	}
	if (srv.DatabaseEngine == initialDataReplicatedDB) != e.opts.topology.Replicated {
		return dataCluster{}, refuseDump("dump.initial_data: set replicated topology for Replicated databases only")
	}
	return resolveDataCluster(ctx, e.db, srv)
}

func (e *Engine) captureInitialData(ctx context.Context, p *Project, m *Module,
	f *dumpFacts, d *Dump, cluster dataCluster,
) error {
	names := e.opts.dump.InitialData
	if len(names) == 0 {
		return nil
	}
	if len(m.Migrations) > 0 {
		return refuseDump("dump.initial_data is for projects using an external migrator")
	}
	for _, name := range slices.Sorted(slices.Values(names)) {
		o := f.graph.Objects[name]
		if o == nil || DefaultStateTables().Has(name) || excluded(name, e.opts.dump.Exclude) {
			return refuseDump("dump.initial_data: table %q is missing, excluded or reserved", name)
		}
		if _, selected := d.Lock.Objects[name]; !selected {
			// An established owner or another module's prefix determines where it is
			// captured. Never invent another module for the journal.
			if dataOutsideModule(p, m, f.owners[name], name) {
				continue
			}
			return refuseDump("dump.initial_data: table %q is not in the dump", name)
		}
		if err := checkDataObject(f, o, cluster); err != nil {
			return err
		}
		data, err := e.readInitialData(ctx, name)
		if err != nil {
			return err
		}
		if cluster.name != "" {
			if err := cluster.prove(ctx, e.db, name, data); err != nil {
				return err
			}
		}
		d.InitialData = append(d.InitialData, DumpFile{
			Path: name + initialDataExt, Object: name, Kind: "data", Content: []byte(data),
		})
	}
	return nil
}

// Use the normal dump's ownership and prefix boundaries, not a new naming rule.
// A configured table outside every module is an error rather than a missing baseline.
func dataOutsideModule(p *Project, m *Module, owner, name string) bool {
	if owner != "" {
		return owner != m.Name
	}
	if m.Prefix == "" || strings.HasPrefix(name, m.Prefix) {
		return false
	}
	return slices.ContainsFunc(p.Modules, func(other *Module) bool {
		return other.Name != m.Name && (other.Prefix == "" || strings.HasPrefix(name, other.Prefix))
	})
}

// Scope: a small independent journal, not a backup. Inserting into a source of an MV
// would change other tables, and a dependent dictionary could read before insertion.
func checkDataObject(f *dumpFacts, o *ddl.Object, cluster dataCluster) error {
	if o.Engine != cluster.engine() || f.classes[o.Name].Class != ddl.Passive || hasTTL(o.Create) ||
		len(o.Refs)+len(o.External)+len(o.Missing) != 0 {
		return refuseDump("dump.initial_data: %q must be an independent %s table without TTL", o.Name, cluster.engine())
	}
	for _, other := range f.graph.Objects {
		if slices.Contains(other.RefNames(), o.Name) {
			return refuseDump("dump.initial_data: %q is referenced by %q", o.Name, other.Name)
		}
	}
	return nil
}

func hasTTL(text string) bool {
	return slices.ContainsFunc(sqlfile.LexCode(text), func(t sqlfile.Token) bool { return t.Is("TTL") })
}

// dataColumns uses server column order. Generated/alias columns are outside the MVP;
// replaying a value recomputed at insertion would not be a snapshot of the table.
func (e *Engine) dataColumns(ctx context.Context, name string) ([]string, error) {
	rows, err := e.db.QueryContext(ctx, "SELECT name, default_kind FROM system.columns "+
		"WHERE database = currentDatabase() AND table = ? ORDER BY position SETTINGS "+initialDataReadSettings, name)
	if err != nil {
		return nil, fmt.Errorf("initial_data %s: read columns: %w", name, err)
	}
	defer rows.Close()
	var cols []string
	for rows.Next() {
		var col, kind string
		if err := rows.Scan(&col, &kind); err != nil {
			return nil, fmt.Errorf("initial_data %s: read column: %w", name, err)
		}
		if kind != "" && kind != "DEFAULT" {
			return nil, initialDataInvalid("%s: column %s has unsupported kind %s", name, col, kind)
		}
		cols = append(cols, sqlfile.QuoteName(col))
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("initial_data %s: read columns: %w", name, err)
	}
	if len(cols) == 0 {
		return nil, initialDataInvalid("%s: no columns", name)
	}
	return cols, nil
}

// readInitialData serializes row tuples with ClickHouse itself, including escaping,
// NULL and decimal precision. Unix timestamps avoid reinterpreting wall-clock times
// in another environment. Limit before sorting; reject rather than truncate.
func (e *Engine) readInitialData(ctx context.Context, name string) (string, error) {
	cols, err := e.dataColumns(ctx, name)
	if err != nil {
		return "", err
	}
	query := fmt.Sprintf("SELECT formatRow('Values', %s) FROM %s LIMIT %d "+
		"SETTINGS date_time_output_format = 'unix_timestamp', max_result_bytes = %d, "+initialDataReadSettings,
		strings.Join(cols, ", "), sqlfile.QuoteName(name), initialDataRows+1, initialDataBytes*2)
	rows, err := e.db.QueryContext(ctx, query)
	if err != nil {
		return "", fmt.Errorf("initial_data %s: read rows: %w", name, err)
	}
	defer rows.Close()
	var tuples []string
	size := 0
	for rows.Next() {
		var tuple string
		if err := rows.Scan(&tuple); err != nil {
			return "", fmt.Errorf("initial_data %s: read row: %w", name, err)
		}
		tuple = strings.TrimSuffix(tuple, "\n")
		size += len(tuple) + 2
		if len(tuples) == initialDataRows || size > initialDataBytes {
			return "", initialDataInvalid("%s: exceeds %d rows or %d bytes", name, initialDataRows, initialDataBytes)
		}
		tuples = append(tuples, tuple)
	}
	if err := rows.Err(); err != nil {
		return "", fmt.Errorf("initial_data %s: read rows: %w", name, err)
	}
	if len(tuples) == 0 {
		return initialDataEmpty, nil
	}
	slices.Sort(tuples)
	sql := "INSERT INTO " + sqlfile.QuoteName(name) + " (" + strings.Join(cols, ", ") + ")" +
		initialDataValues + strings.Join(tuples, ",\n") + ";\n"
	if err := validateDataSQL(name, sql); err != nil {
		return "", err
	}
	return sql, nil
}

func (r *run) planInitialData(ctx context.Context, plan *Plan) error {
	names := r.e.opts.dump.InitialData
	var cluster dataCluster
	if len(names) > 0 {
		var err error
		cluster, err = resolveDataCluster(ctx, r.e.db, r.srv)
		if err != nil {
			return err
		}
	}
	if err := r.checkDataArtifacts(names); err != nil {
		return err
	}
	for _, name := range slices.Sorted(slices.Values(names)) {
		o := r.objects().byName[name]
		if o == nil || excluded(name, r.e.opts.dump.Exclude) || DefaultStateTables().Has(name) {
			return initialDataInvalid("table %q is not in the managed schema", name)
		}
		if !slices.Contains(r.order, o.module) {
			continue
		}
		if err := r.planDataFile(plan, o, cluster); err != nil {
			return err
		}
	}
	return nil
}

// Refuse stale artifacts (forgotten allowlist changes or an incomplete checkout).
// A missing configured file is refused by planDataFile; no presence check at Load,
// because the very first dump must work without files.
func (r *run) checkDataArtifacts(names []string) error {
	for _, module := range r.order {
		dir := path.Join(r.p.Module(module).Dir, project.InitialDataDir)
		entries, err := fs.ReadDir(r.e.fsys, dir)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("read %s: %w", dir, err)
		}
		for _, entry := range entries {
			if path.Ext(entry.Name()) != initialDataExt {
				continue
			}
			name := strings.TrimSuffix(entry.Name(), initialDataExt)
			o := r.objects().byName[name]
			if !entry.Type().IsRegular() || !slices.Contains(names, name) || o == nil || o.module != module {
				return initialDataInvalid("unexpected artifact %s/%s; run a full schema dump", dir, entry.Name())
			}
		}
	}
	return nil
}

func (r *run) planDataFile(plan *Plan, o *object, cluster dataCluster) error {
	name := o.name
	c, text, _ := r.e.firstCreate(o.file)
	_, storage := sqlfile.Source(c, text)
	if storage != cluster.engine() || o.class.Class != ddl.Passive || o.skipped != "" ||
		len(o.after) != 0 || hasTTL(text) || len(r.p.Module(o.module).Migrations) != 0 {
		return initialDataInvalid("%s must be an independent %s table without TTL or ModHouse migrations",
			name, cluster.engine())
	}
	for _, other := range r.objects().byName {
		if slices.Contains(other.after, name) {
			return initialDataInvalid("%s is referenced by %s", name, other.name)
		}
	}
	p := path.Join(r.p.Module(o.module).Dir, project.InitialDataDir, name+initialDataExt)
	data, err := fs.ReadFile(r.e.fsys, p)
	if err != nil {
		return initialDataInvalid("read %s: %v; run a full schema dump", p, err)
	}
	if err := validateDataSQL(name, string(data)); err != nil {
		return err
	}
	sql := string(data)
	if cluster.name != "" {
		sql = cluster.installSQL(name, sql)
	}
	// No variable substitution. Do not show row values in the normal runner debug log.
	plan.initialData = append(plan.initialData, &FilePlan{
		Module: o.module, Object: name,
		Path: p, SQL: sql, Class: "initial_data",
	})
	return nil
}

// The generated artifact contains one literal VALUES insert into the unqualified
// configured table, or an explicit empty snapshot. It is not a migration file.
func validateDataSQL(name, text string) error {
	if text == initialDataEmpty {
		return nil
	}
	if len(text) > initialDataBytes {
		return initialDataInvalid("%s: exceeds %d bytes", name, initialDataBytes)
	}
	header, values, found := strings.Cut(text, initialDataValues)
	if !found || !strings.HasPrefix(values, "(") ||
		!strings.HasSuffix(values, ");\n") || !validDataHeader(name, header) {
		return initialDataInvalid("%s: expected generated VALUES insert (or empty snapshot)", name)
	}
	stmts := sqlfile.Statements(text)
	if len(stmts) != 1 || stmts[0].Section != sqlfile.Up {
		return initialDataInvalid("%s: expected exactly one INSERT statement", name)
	}
	if i, ok := sqlfile.ParseInsert(stmts[0]); !ok || i.Name != name || i.Database != "" {
		return initialDataInvalid("%s: INSERT must target the configured table", name)
	}
	return validateDataRows(name, values)
}

// Count outer tuples, not lines or inner tuples. The server still validates the
// actual literal values; reject an oversized or malformed artifact during planning.
func validateDataRows(name, values string) error {
	depth, rows := 0, 0
	for _, tok := range sqlfile.LexCode(values) {
		switch {
		case tok.Is("("):
			if depth == 0 {
				rows++
				if rows > initialDataRows {
					return initialDataInvalid("%s: exceeds %d rows", name, initialDataRows)
				}
			}
			depth++
		case tok.Is(")"):
			depth--
			if depth < 0 {
				return initialDataInvalid("%s: unbalanced VALUES tuples", name)
			}
		}
	}
	if depth != 0 {
		return initialDataInvalid("%s: unbalanced VALUES tuples", name)
	}
	return nil
}

// Only the generated INSERT header is allowed. Expressions in Values are disabled
// by the server settings; column names are the quoted identifiers of dataColumns.
func validDataHeader(name, header string) bool {
	t := sqlfile.LexCode(header)
	if len(t) < 6 || !t[0].Is("INSERT") || !t[1].Is("INTO") || t[2].Kind != sqlfile.Ident ||
		t[2].Value != name || !t[3].Is("(") || !t[len(t)-1].Is(")") {
		return false
	}
	cols := t[4 : len(t)-1]
	if len(cols)%2 == 0 {
		return false
	}
	for i, tok := range cols {
		if i%2 == 0 && tok.Kind != sqlfile.Ident || i%2 != 0 && !tok.Is(",") {
			return false
		}
	}
	return true
}

func schemaInstallFiles(plan *Plan) []*FilePlan {
	var files []*FilePlan
	for _, m := range plan.Modules {
		files = append(files, m.Schema...)
	}
	files = append(files, plan.initialData...)
	return append(files, plan.Tail.Objects...)
}

// Native migration history has a different baseline; it must not silently ignore data.
func (e *Engine) noNativeInitialData() error {
	if len(e.opts.dump.InitialData) != 0 {
		return initialDataInvalid("remove dump.initial_data and its artifacts before using the ModHouse migrator")
	}
	return nil
}

// verifyInitialData checks the complete restored rows, including empty snapshots,
// before any streaming initiator starts. It does not compare application data.
func (r *run) verifyInitialData(ctx context.Context, files []*FilePlan) error {
	// Clustered files already contain their all-replica proofs, in both install and render.
	if r.e.opts.topology.IsCluster() {
		return nil
	}
	for _, f := range files {
		got, err := r.e.readInitialData(ctx, f.Object)
		if err != nil {
			return err
		}
		if got != f.SQL {
			return initialDataInvalid("%s: restored rows differ from the snapshot", f.Object)
		}
	}
	return nil
}
