package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"

	"github.com/gchernikov/modhouse/internal/errcode"
	"github.com/gchernikov/modhouse/internal/project"
	"github.com/gchernikov/modhouse/internal/sqlfile"
)

// Initial data (docs/spec/MODULE_FORMAT.md, "Initial data"): the rows of a small table,
// the journal of another migrator, as a part of the module. schema dump writes them,
// schema install restores them and compares; no other command creates the table of such
// a module.

// errInitialData is returned by the commands that would create or record the schema of a
// module and leave its rows out.
var errInitialData = errcode.New("artifact_refused", "only schema install restores initial data (objects: "+
	"initial_data in module.yaml)")

// refuseInitialData refuses the modules with initial data.
func refuseInitialData(p *Project, modules []string) error {
	var out []string
	for _, name := range modules {
		if p.Module(name).HasInitialData() {
			out = append(out, name)
		}
	}
	if len(out) > 0 {
		return fmt.Errorf("%w: nothing was changed for module(s) %s", errInitialData, strings.Join(out, ", "))
	}

	return nil
}

// InitialDataError is returned by Dump when the rows of a table cannot be a part of the
// module. Nothing is written.
type InitialDataError struct {
	Object string
	Reason string
}

func (e *InitialDataError) Error() string {
	return "initial data of " + e.Object + ": " + e.Reason
}

// Code is the code of the error (errcode).
func (*InitialDataError) Code() string { return codeDumpRefused }

// DataTable is a table whose rows are a part of a module.
type DataTable struct {
	Object string `json:"object"`
	Rows   int    `json:"rows"`
}

// dataEngines are the engines initial data is restored into: local tables that keep the
// rows as they are inserted (dataSettings). A name with the prefix Replicated is the one
// for a cluster.
var dataEngines = []string{
	"MergeTree", "ReplacingMergeTree", "ReplicatedMergeTree", "ReplicatedReplacingMergeTree", "TinyLog",
}

// dataTypes are the types whose values JSONEachRow writes and reads exactly with
// readSettings and insertSettings (TestInitialDataTypes). Floats are not: the text of
// one is read approximately.
var dataTypes = []string{
	"Int8", "Int16", "Int32", "Int64", "Int128", "Int256",
	"UInt8", "UInt16", "UInt32", "UInt64", "UInt128", "UInt256", "Decimal", "Bool", "String", "FixedString", "UUID",
	"Date", "Date32", "DateTime", "DateTime64", "Enum8", "Enum16", "Nullable", "LowCardinality", "Array",
}

// The settings that make the text of a row exact and the same on every server, and the
// insert of it complete: no merge of the rows of the block, no default for a NULL. Nothing
// is deduplicated: the one insert is the first of its table.
const (
	readSettings = " SETTINGS date_time_output_format = 'iso', output_format_json_quote_64bit_integers = 1, " +
		"output_format_json_quote_decimals = 1, output_format_json_escape_forward_slashes = 0, " +
		"output_format_json_validate_utf8 = 0, bool_true_representation = 'true', final = 0"
	insertSettings = " SETTINGS date_time_input_format = 'best_effort', input_format_skip_unknown_fields = 0, " +
		"input_format_null_as_default = 0, async_insert = 0, optimize_on_insert = 0, " +
		"input_format_allow_errors_num = 0, input_format_allow_errors_ratio = 0"
)

// dataWait bounds the wait for the rows to reach every replica: those an install inserts,
// and those the migrator wrote just before a dump.
const dataWait = time.Minute

// unfitDataTable is why the rows of the table of a CREATE statement cannot be initial
// data of m in this topology; "" when they can. after are the references of every object
// that is installed with it.
func (r *run) unfitDataTable(m *Module, name, create string, after map[string]map[string]string) string {
	engine := sqlfile.ScanRefs(create).Engine
	if !slices.Contains(dataEngines, engine) {
		return fmt.Sprintf("engine %q is not supported, only %s", engine, strings.Join(dataEngines, ", "))
	}
	if r.srv.Cluster != "" && !strings.HasPrefix(engine, "Replicated") {
		return "engine " + engine + " does not replicate, and every replica of the cluster would need the rows"
	}
	for _, t := range sqlfile.LexCode(create) {
		if strings.EqualFold(t.Text, "TTL") {
			return "a table with a TTL loses rows by itself"
		}
	}
	for _, o := range m.Objects {
		if o.Matches(name) && o.Replicas != "" && o.Replicas != project.ReplicasAll {
			return "replicas: " + string(o.Replicas) + " is not supported"
		}
	}
	for _, from := range slices.Sorted(maps.Keys(after)) {
		if _, ok := after[from][name]; ok {
			return from + " references the table: it could read it before its rows are there, or write into it"
		}
	}

	return ""
}

// checkShards refuses a cluster of several shards: which rows belong to which is not
// known.
func (r *run) checkShards(ctx context.Context) (string, error) {
	if r.srv.Cluster == "" {
		return "", nil
	}
	var shards uint64
	err := r.e.db.QueryRowContext(ctx, "SELECT uniqExact(shard_num) FROM system.clusters WHERE cluster = ?",
		r.srv.Cluster).Scan(&shards)
	if err != nil {
		return "", fmt.Errorf("read the shards of %s: %w", r.srv.Cluster, err)
	}
	if shards > 1 {
		return fmt.Sprintf("cluster %s has %d shards, initial data is for one", r.srv.Cluster, shards), nil
	}

	return "", nil
}

// dataColumns returns the columns of a table, quoted and in its order, and why its rows
// cannot be initial data ("" when they can).
func (r *run) dataColumns(ctx context.Context, name string) ([]string, string, error) {
	rows, err := r.e.db.QueryContext(ctx, "SELECT name, type, default_kind FROM system.columns "+
		"WHERE database = ? AND table = ? ORDER BY position", r.srv.Database, name)
	if err != nil {
		return nil, "", fmt.Errorf("read the columns of %s: %w", name, err)
	}
	defer rows.Close()
	var out []string
	unfit := ""
	for rows.Next() {
		var column, typ, kind string
		if err := rows.Scan(&column, &typ, &kind); err != nil {
			return nil, "", err
		}
		out = append(out, sqlfile.QuoteName(column))
		switch bad := unfitType(typ); {
		case unfit != "":
		case kind != "" && kind != "DEFAULT":
			unfit = "column " + column + " is " + kind + ": its value cannot be restored"
		case bad != "":
			unfit = "column " + column + " has the type " + bad + ", which is not supported"
		}
	}

	return out, unfit, rows.Err()
}

// unfitType returns the first type of a type expression that is not one of dataTypes.
func unfitType(typ string) string {
	for _, t := range sqlfile.LexCode(typ) {
		if t.Kind == sqlfile.Word && !slices.Contains(dataTypes, t.Text) {
			return t.Text
		}
	}

	return ""
}

// readData returns the rows of a table as the content of its file, one per replica that
// has the table: a line each, sorted as bytes, duplicates too.
func (r *run) readData(ctx context.Context, name string, columns []string) ([][]byte, error) {
	from, shard := sqlfile.QuoteName(r.srv.Database)+"."+sqlfile.QuoteName(name), "toUInt32(1)"
	if r.srv.Cluster != "" {
		from = "clusterAllReplicas(" + sqlfile.QuoteString(r.srv.Cluster) + ", " + from + ")"
		shard = "_shard_num"
		ctx = r.srv.AllReplicas(ctx)
	}
	rows, err := r.e.db.QueryContext(ctx, fmt.Sprintf("SELECT %s AS `_replica`, "+
		"formatRowNoNewline('JSONEachRow', %s) AS `_line` FROM %s ORDER BY `_replica`, `_line`%s",
		shard, strings.Join(columns, ", "), from, readSettings))
	if err != nil {
		return nil, fmt.Errorf("read the rows of %s: %w", name, err)
	}
	defer rows.Close()
	var (
		out  [][]byte
		last uint32
	)
	for rows.Next() {
		var (
			replica uint32
			line    string
		)
		if err := rows.Scan(&replica, &line); err != nil {
			return nil, fmt.Errorf("read the rows of %s: %w", name, err)
		}
		if len(out) == 0 || replica != last {
			out, last = append(out, nil), replica
		}
		i := len(out) - 1
		if out[i] = append(append(out[i], line...), '\n'); len(out[i]) > project.MaxDataBytes {
			return nil, fmt.Errorf("%w: %s has more than %d bytes of them", errDataLimit, name, project.MaxDataBytes)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the rows of %s: %w", name, err)
	}

	return out, nil
}

// errDataLimit is returned for more rows or bytes than initial data may have.
var errDataLimit = errcode.New(codeDumpRefused, "too much for initial data")

// dumpData reads the rows of the tables of the module with initial data into d and ties
// them to their entries of the lock.
func (e *Engine) dumpData(ctx context.Context, p *Project, f *dumpFacts, keep map[string]bool, d *Dump) error {
	m := p.Module(d.Module)
	if !m.HasInitialData() {
		return nil
	}
	if d.Partial {
		return fmt.Errorf("%w: module %s has initial data, which belongs to its whole schema: dump the whole module",
			errPartialDump, m.Name)
	}
	r, err := e.begin(ctx, []RunOption{Modules(m.Name)}, unvalidated)
	if err != nil {
		return err
	}
	after := make(map[string]map[string]string)
	for name, o := range f.graph.Objects {
		after[name] = lockAfter(o)
	}
	shards, err := r.checkShards(ctx)
	if err != nil {
		return err
	}
	for _, name := range m.InitialData() {
		reason := undumped(p, m, f, keep, name)
		if reason == "" {
			reason = shards
		}
		if reason == "" {
			reason = r.unfitDataTable(m, name, f.graph.Objects[name].Create, after)
		}
		if reason != "" {
			return &InitialDataError{Object: name, Reason: reason}
		}
		content, n, err := r.exportData(ctx, name)
		if err != nil {
			return err
		}
		o := d.Lock.Objects[name]
		o.InitialData = &project.InitialData{Rows: n, SHA256: project.DataDigest(o.DDL, content)}
		d.Lock.Objects[name] = o
		d.InitialData = append(d.InitialData, DataFile{DataTable: DataTable{Object: name, Rows: n}, Content: content})
	}

	return nil
}

// undumped is why the dump has no table name for the module; "" when it has.
func undumped(p *Project, m *Module, f *dumpFacts, keep map[string]bool, name string) string {
	for _, other := range p.Modules {
		if other != m && slices.Contains(other.InitialData(), name) {
			return "module " + other.Name + " declares it too"
		}
	}
	dumped, own := keep[name]
	switch {
	case dumped:
		return ""
	case own:
		return "dump.exclude leaves the table out"
	case f.graph.Objects[name] == nil:
		return "the database has no such table"
	}

	return "the table is not one of module " + m.Name
}

// exportData returns the rows of a table as the content of its file, and their number.
// Every replica must have the same.
func (r *run) exportData(ctx context.Context, name string) ([]byte, int, error) {
	columns, unfit, err := r.dataColumns(ctx, name)
	if err != nil {
		return nil, 0, err
	}
	if unfit != "" {
		return nil, 0, &InitialDataError{Object: name, Reason: unfit}
	}
	var n uint64
	if err := r.e.db.QueryRowContext(ctx, "SELECT count() FROM "+sqlfile.QuoteName(name)+" SETTINGS final = 0").
		Scan(&n); err != nil {
		return nil, 0, fmt.Errorf("count the rows of %s: %w", name, err)
	}
	if n > project.MaxDataRows {
		return nil, 0, fmt.Errorf("%w: %s has %d rows, the limit is %d", errDataLimit, name, n, project.MaxDataRows)
	}
	content, same, err := r.awaitData(ctx, name, columns, nil)
	if err != nil {
		return nil, 0, err
	}
	if !same {
		return nil, 0, &InitialDataError{Object: name, Reason: "its rows differ between the replicas"}
	}

	return content, bytes.Count(content, []byte("\n")), nil
}

// replicas is the number of replicas that answer, all of those configured: 1 on a single
// server.
func (r *run) replicas(ctx context.Context) (int, error) {
	if r.srv.Cluster == "" {
		return 1, nil
	}
	n, err := r.srv.CheckReplicas(ctx, r.e.db)

	return int(n), err //nolint:gosec // a number of servers
}

// onEvery reports whether the rows found (readData) are want on every replica. One
// without rows is not in found.
func onEvery(found [][]byte, replicas int, want []byte) bool {
	if len(want) == 0 {
		return len(found) == 0
	}

	return len(found) == replicas && !slices.ContainsFunc(found, func(c []byte) bool { return !bytes.Equal(c, want) })
}

// lockedData is a table of schema.lock with initial data.
type lockedData struct {
	m    *Module
	name string
}

// dataTables are the tables with initial data of the selected modules, by schema.lock.
func (r *run) dataTables() []lockedData {
	var out []lockedData
	for _, module := range r.order {
		m := r.p.Module(module)
		if m.Lock == nil {
			continue
		}
		for _, name := range slices.Sorted(maps.Keys(m.Lock.Objects)) {
			if m.Lock.Objects[name].InitialData != nil {
				out = append(out, lockedData{m, name})
			}
		}
	}

	return out
}

// dataProblems are the reasons why the initial data of the selected modules is not
// whole or cannot be restored here.
func (r *run) dataProblems(ctx context.Context) ([]string, error) {
	tables := r.dataTables()
	var out []string
	after := make(map[string]map[string]string)
	for _, module := range r.order {
		m := r.p.Module(module)
		if m.Lock == nil {
			continue
		}
		for name, o := range m.Lock.Objects {
			after[name] = o.After
		}
		out = append(out, undeclaredData(m)...)
	}
	if len(tables) == 0 {
		return out, nil
	}
	shards, err := r.checkShards(ctx)
	if err != nil {
		return nil, err
	}
	if shards != "" {
		out = append(out, shards)
	}
	for _, t := range tables {
		lo := t.m.Lock.Objects[t.name]
		if why := brokenData(t.m, t.name, lo); why != "" {
			out = append(out, t.m.Name+"/"+project.DataPath(t.name)+" "+why)
		}
		if why := r.unfitDataTable(t.m, t.name, lo.DDL, after); why != "" {
			out = append(out, "initial data of "+t.name+": "+why)
		}
	}

	return out, nil
}

// undeclaredData are the differences between the tables module.yaml declares initial_data
// for, those of schema.lock and the files.
func undeclaredData(m *Module) []string {
	var out []string
	declared := m.InitialData()
	for _, name := range declared {
		if m.Lock.Objects[name].InitialData == nil {
			out = append(out, "module "+m.Name+" declares initial_data of "+name+", schema.lock has none: run "+
				"schema dump")
		}
	}
	for _, name := range slices.Sorted(maps.Keys(m.Lock.Objects)) {
		if m.Lock.Objects[name].InitialData != nil && !slices.Contains(declared, name) {
			out = append(out, "schema.lock has initial data of "+name+", module "+m.Name+" does not declare it: run "+
				"schema dump")
		}
	}
	for _, name := range slices.Sorted(maps.Keys(m.Data)) {
		if m.Lock.Objects[name].InitialData == nil {
			out = append(out, m.Name+"/"+project.DataPath(name)+" belongs to no table with initial data")
		}
	}

	return out
}

// brokenData is why the file of a table is not the one schema.lock was written with.
func brokenData(m *Module, name string, lo project.LockObject) string {
	f := m.Data[name]
	switch {
	case f == nil:
		return "is missing"
	case f.Size > project.MaxDataBytes || bytes.Count(f.Content, []byte("\n")) > project.MaxDataRows:
		return fmt.Sprintf("is over the limit of %d rows and %d bytes", project.MaxDataRows, project.MaxDataBytes)
	case bytes.Count(f.Content, []byte("\n")) != lo.InitialData.Rows,
		project.DataDigest(lo.DDL, f.Content) != lo.InitialData.SHA256:
		return "does not match schema.lock: run schema dump"
	}

	return ""
}

// restoreData inserts the rows of every table with initial data, once, and compares what
// each replica then has with the file.
func (r *run) restoreData(ctx context.Context) ([]DataTable, error) {
	var out []DataTable
	for _, t := range r.dataTables() {
		want := t.m.Data[t.name].Content
		columns, unfit, err := r.dataColumns(ctx, t.name)
		if err != nil {
			return nil, err
		}
		if unfit != "" {
			return nil, &ArtifactError{Problems: []string{"initial data of " + t.name + ": " + unfit}}
		}
		if len(want) > 0 {
			q := "INSERT INTO " + sqlfile.QuoteName(r.srv.Database) + "." + sqlfile.QuoteName(t.name) + " (" +
				strings.Join(columns, ", ") + ")" + insertSettings + " FORMAT JSONEachRow\n" + string(want)
			if _, err := r.e.db.ExecContext(ctx, q); err != nil {
				return nil, hideRows(t.name, err)
			}
		}
		if _, same, err := r.awaitData(ctx, t.name, columns, &want); err != nil {
			return nil, err
		} else if !same {
			return nil, fmt.Errorf("%w: %s", errDataDiffers, t.name)
		}
		out = append(out, DataTable{Object: t.name, Rows: t.m.Lock.Objects[t.name].InitialData.Rows})
	}

	return out, nil
}

// awaitData returns the rows of a table once every replica has the same, and those of want
// when given; false when they do not within dataWait. A single server has its rows at once.
func (r *run) awaitData(ctx context.Context, name string, columns []string, want *[]byte) ([]byte, bool, error) {
	replicas, err := r.replicas(ctx)
	if err != nil {
		return nil, false, err
	}
	for deadline := time.Now().Add(dataWait); ; {
		found, err := r.readData(ctx, name, columns)
		if err != nil {
			return nil, false, err
		}
		var content []byte
		switch {
		case want != nil:
			content = *want
		case len(found) > 0:
			content = found[0]
		}
		if onEvery(found, replicas, content) {
			return content, true, nil
		}
		if r.srv.Cluster == "" || time.Now().After(deadline) {
			return nil, false, nil
		}
		select {
		case <-ctx.Done():
			return nil, false, ctx.Err()
		case <-time.After(time.Second / 2):
		}
	}
}

// errDataDiffers is returned when a table does not have exactly the rows of its file
// after the insert.
var errDataDiffers = errcode.New("verify_failed", "the rows of the table are not those of its file on every replica")

// hideRows is the error of the INSERT of initial data without the message of the server,
// which quotes the rows.
func hideRows(name string, err error) error {
	if ex, ok := errors.AsType[*clickhouse.Exception](err); ok {
		return fmt.Errorf("%w: table %s, code %d %s", errInsertRefused, name, ex.Code, ex.Name)
	}

	return fmt.Errorf("insert the initial data of %s: %w", name, err)
}

var errInsertRefused = errcode.New("sql_failed", "the server refused the INSERT of initial data")
