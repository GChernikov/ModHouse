package ddl

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"

	"github.com/gchernikov/modhouse/internal/sqlfile"
)

// Probes are the checks of the graph that need the server to run something: a probe
// is a query or an insert carrying a log_comment marker, whose effect is read back
// from the system logs of the server of DB (one connection, so one server).
type Probes struct {
	DB    *sql.Conn
	Graph *Graph
	// Opaque objects are not probed by Reads: their references are not all known.
	Opaque map[string]bool
	// Insertable tells the engines of local storage (Flow inserts there; Refreshes
	// refreshes an EMPTY view only when everything its refresh writes is local).
	Insertable func(engine string) bool
	Logger     *slog.Logger
	marker     string
}

func (p *Probes) log() *slog.Logger {
	if p.Logger == nil {
		return slog.New(slog.DiscardHandler)
	}

	return p.Logger
}

// exec runs a probe statement, logged at debug level with its duration.
func (p *Probes) exec(ctx context.Context, q string) error {
	start := time.Now()
	_, err := p.DB.ExecContext(ctx, q)
	p.log().DebugContext(ctx, "graph probe", "query", q, "duration", time.Since(start).Round(time.Millisecond),
		"error", err)

	return err //nolint:wrapcheck // reported with the object
}

// ErrNoQueryLog is returned when the system logs hold no row of a probe.
var ErrNoQueryLog = errors.New("system.query_log has no row of the probe (is query logging enabled on the server?)")

func (p *Probes) newMarker() error {
	var b [6]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Errorf("probe marker: %w", err)
	}
	p.marker = "modhouse:probe:" + hex.EncodeToString(b[:]) + ":"

	return nil
}

func (p *Probes) settings(ctx context.Context, object string, extra clickhouse.Settings) context.Context {
	s := clickhouse.Settings{"log_comment": p.marker + object, "log_queries": 1}
	maps.Copy(s, extra)

	return clickhouse.Context(ctx, clickhouse.WithSettings(s))
}

// flushLogs flushes the logs the probes read (query_log, query_views_log) on the
// server of the connection, where every probe runs and, on one shard, every view it
// fires (Distributed writes to the local replica, prefer_localhost_replica = 1). Only
// those two: a busy server can take minutes to flush trace_log and the others (H9,
// ci-local under load: code 159 after 180 s). Not ON CLUSTER: that is a distributed
// DDL task, queued behind (and blocking) every other DDL of the cluster.
func (p *Probes) flushLogs(ctx context.Context) error {
	if err := p.exec(ctx, "SYSTEM FLUSH LOGS query_log, query_views_log"); err != nil {
		return fmt.Errorf("flush logs: %w", err)
	}

	return nil
}

// queryParam is a parameter of a parameterised view: {name:Type}.
var queryParam = regexp.MustCompile(`\{\w+:[^{}]+\}`)

// Reads runs DESCRIBE (SELECT …) of every view and materialized view and compares the
// tables the server logs for it (the transitive set, system.query_log.tables) with the
// references of the graph: a table the server reads and the scan does not reach is a
// problem. Parameterised views are not probed (their SELECT needs values).
func (p *Probes) Reads(ctx context.Context) ([]Problem, error) {
	if err := p.newMarker(); err != nil {
		return nil, err
	}
	var out []Problem
	probed := 0
	for _, name := range p.Graph.Names() {
		o := p.Graph.Objects[name]
		var q string
		switch {
		case p.Opaque[name] || len(o.Refusals) > 0:
			continue // the scan cannot see all its references; refused or declared
		case o.Engine == engineView && !queryParam.MatchString(o.Select):
			// every column of the view
			q = "DESCRIBE (SELECT * FROM " + sqlfile.QuoteName(name) + ")" //nolint:unqueryvet // see above
		case o.Engine == engineMV && o.Select != "":
			q = "DESCRIBE (" + o.Select + ")"
		default:
			continue
		}
		if err := p.describe(p.settings(ctx, name, nil), q); err != nil {
			out = append(out, Problem{Object: name, Text: "DESCRIBE of its SELECT fails: " + firstLine(err)})

			continue
		}
		probed++
	}
	if probed == 0 {
		return out, nil
	}
	logged, err := p.logged(ctx, "tables")
	if err != nil {
		return nil, err
	}
	prefix := p.Graph.Database + "."
	for _, name := range p.Graph.Names() {
		tables, ok := logged[name]
		if !ok {
			continue
		}
		reach := p.Graph.Closure(name)
		for _, t := range tables {
			local, ok := strings.CutPrefix(t, prefix)
			if !ok || local == name || reach[local] || p.Graph.Objects[local] == nil {
				continue
			}
			out = append(out, unseen(name, local, "system.query_log.tables of DESCRIBE (SELECT …)"))
		}
	}

	return out, nil
}

func (p *Probes) describe(ctx context.Context, q string) error {
	start := time.Now()
	defer func() {
		p.log().DebugContext(ctx, "graph probe", "query", q, "duration", time.Since(start).Round(time.Millisecond))
	}()
	rows, err := p.DB.QueryContext(ctx, q)
	if err != nil {
		return err //nolint:wrapcheck // reported with the object
	}
	defer rows.Close()
	for rows.Next() {
		// the rows are not needed, only the query log
	}

	return rows.Err() //nolint:wrapcheck // reported with the object
}

// logged returns, per object, the values of an Array(String) column of the
// QueryFinish rows of query_log carrying the marker.
func (p *Probes) logged(ctx context.Context, column string) (map[string][]string, error) {
	if err := p.flushLogs(ctx); err != nil {
		return nil, err
	}
	rows, err := p.DB.QueryContext(ctx, `SELECT substring(log_comment, ?), groupUniqArrayArray(`+column+`)
FROM system.query_log
WHERE type = 'QueryFinish' AND event_date >= yesterday() AND startsWith(log_comment, ?)
GROUP BY log_comment`, len(p.marker)+1, p.marker)
	if err != nil {
		return nil, fmt.Errorf("read query_log: %w", err)
	}
	defer rows.Close()
	out := make(map[string][]string)
	for rows.Next() {
		var (
			name   string
			values []string
		)
		if err := rows.Scan(&name, &values); err != nil {
			return nil, fmt.Errorf("read query_log: %w", err)
		}
		out[name] = values
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read query_log: %w", err)
	}
	if len(out) == 0 {
		return nil, ErrNoQueryLog
	}

	return out, nil
}

// Flow inserts one row into every table whose engine Insertable accepts, unless the
// flow may reach outside this ClickHouse (Unsafe), and compares
// the materialized views that fired (system.query_views_log, attributed to the insert
// through initial_query_id, so also through Buffer and Distributed) with the graph:
// the MVs firing on the table (system.tables.dependencies_*), on their targets, and on
// the destinations of Buffer / Distributed, transitively. A Buffer is not probed: its
// flush writes in the server's context, logged only when the default profile of the
// server has log_query_views (its destination is probed itself). Errors of MVs are
// ignored (materialized_views_ignore_errors): the probe asks which views fire, not
// whether they accept a row of defaults.
func (p *Probes) Flow(ctx context.Context) ([]Problem, error) {
	if err := p.newMarker(); err != nil {
		return nil, err
	}
	var (
		out    []Problem
		probed []string
	)
	for _, name := range p.Graph.Names() {
		o := p.Graph.Objects[name]
		if !p.Insertable(o.Engine) || o.IsDictionary() || o.Engine == engineBuffer {
			continue
		}
		if why := p.Graph.Unsafe(name, p.Insertable); why != "" {
			p.log().InfoContext(ctx, "graph probe: not inserting", "table", name, "reason", why)

			continue
		}
		if err := p.insert(ctx, o); err != nil {
			// A row of defaults the table refuses says nothing about the graph.
			p.log().WarnContext(ctx, "graph probe: insert fails, table not probed", "table", name,
				"error", firstLine(err))

			continue
		}
		probed = append(probed, name)
	}
	if len(probed) == 0 {
		return out, nil
	}
	fired, err := p.fired(ctx)
	if err != nil {
		return nil, err
	}
	for _, name := range probed {
		want := p.Graph.Fires(name)
		got := fired[name]
		for _, mv := range sortedKeys(got) {
			if !want[mv] {
				out = append(out, Problem{
					Object: mv, Text: fmt.Sprintf(
						"fired on an insert into %s, which the graph does not have", name),
					Advice: "report it to modhouse with the DDL of both objects",
				})
			}
		}
		for _, mv := range sortedKeys(want) {
			if !got[mv] {
				out = append(out, Problem{
					Object: mv, Text: fmt.Sprintf(
						"did not fire on an insert into %s, which the graph expects", name),
					Advice: "report it to modhouse with the DDL of both objects",
				})
			}
		}
	}

	return out, nil
}

// insert writes one row: every column without a default expression gets the default
// of its type, never NULL (a DEFAULT computed from a NULL may fail, e.g.
// cityHash64(…) into UInt64); the others take their defaults.
func (p *Probes) insert(ctx context.Context, o *Object) error {
	cols, values, err := p.probeRow(ctx, o.Name)
	if err != nil {
		return err
	}
	ictx := p.settings(ctx, o.Name, clickhouse.Settings{
		"log_query_views": 1, "materialized_views_ignore_errors": 1, "distributed_foreground_insert": 1,
		"insert_deduplicate": 0, "async_insert": 0, "prefer_localhost_replica": 1,
	})
	q := "INSERT INTO " + sqlfile.QuoteName(o.Name) + " (" + strings.Join(cols, ", ") + ") SELECT " +
		strings.Join(values, ", ")

	return p.exec(ictx, q)
}

// probeRow returns the columns and values of the probe row of a table. The rows are
// closed before the insert runs on the same connection.
func (p *Probes) probeRow(ctx context.Context, table string) ([]string, []string, error) {
	rows, err := p.DB.QueryContext(ctx, `SELECT name, type, default_kind FROM system.columns
WHERE database = currentDatabase() AND table = ? AND default_kind NOT IN ('MATERIALIZED', 'ALIAS', 'EPHEMERAL')
ORDER BY default_kind != '', position`, table)
	if err != nil {
		return nil, nil, fmt.Errorf("columns of %s: %w", table, err)
	}
	defer rows.Close()
	var cols, values []string
	for rows.Next() {
		var name, typ, kind string
		if err := rows.Scan(&name, &typ, &kind); err != nil {
			return nil, nil, fmt.Errorf("columns of %s: %w", table, err)
		}
		if kind != "" && len(cols) > 0 {
			break // plain columns come first; a DEFAULT column only when there is none
		}
		cols = append(cols, sqlfile.QuoteName(name))
		values = append(values, "assumeNotNull(defaultValueOfTypeName("+sqlfile.QuoteString(typ)+"))")
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("columns of %s: %w", table, err)
	}

	return cols, values, nil
}

// fired returns, per probed table, the materialized views of the database that fired.
func (p *Probes) fired(ctx context.Context) (map[string]map[string]bool, error) {
	if err := p.flushLogs(ctx); err != nil {
		return nil, err
	}
	rows, err := p.DB.QueryContext(ctx, `SELECT DISTINCT substring(q.log_comment, ?), v.view_name
FROM (SELECT DISTINCT query_id, log_comment FROM system.query_log
      WHERE event_date >= yesterday() AND startsWith(log_comment, ?) AND is_initial_query) AS q
INNER JOIN (SELECT initial_query_id, view_name FROM system.query_views_log
      WHERE event_date >= yesterday()) AS v ON v.initial_query_id = q.query_id`, len(p.marker)+1, p.marker)
	if err != nil {
		return nil, fmt.Errorf("read query_views_log: %w", err)
	}
	defer rows.Close()
	out := make(map[string]map[string]bool)
	prefix := p.Graph.Database + "."
	for rows.Next() {
		var table, view string
		if err := rows.Scan(&table, &view); err != nil {
			return nil, fmt.Errorf("read query_views_log: %w", err)
		}
		if local, ok := strings.CutPrefix(view, prefix); ok {
			if out[table] == nil {
				out[table] = make(map[string]bool)
			}
			out[table][local] = true
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read query_views_log: %w", err)
	}

	return out, nil
}

// Unsafe returns why an insert into name may reach outside this ClickHouse ("" when it
// may not): a materialized view it fires (transitively) writes into a table of an
// engine insertable does not accept (Kafka, URL, S3, …) or of another database, or
// reads such a table or a dictionary with a source outside this server. The probes
// never insert there: in a scratch environment connected to real brokers the row would
// be produced.
func (g *Graph) Unsafe(name string, insertable func(engine string) bool) string {
	mvs, writes := g.flow(name)
	for _, w := range sortedKeys(writes) {
		o := g.Objects[w]
		switch {
		case o == nil:
			return "the flow writes into " + w + " of another database"
		case !o.IsMV() && o.Engine != engineView && !insertable(o.Engine):
			return fmt.Sprintf("the flow writes into %s (engine %s)", w, o.Engine)
		}
	}
	for _, mv := range sortedKeys(mvs) {
		if len(g.Objects[mv].External) > 0 {
			return fmt.Sprintf("%s reads %s of another database", mv, g.Objects[mv].External[0].To)
		}
		for _, r := range sortedKeys(g.Closure(mv)) {
			o := g.Objects[r]
			switch {
			case o.IsDictionary() && !localSource(o.Create):
				return fmt.Sprintf("%s reads dictionary %s with a source outside this server", mv, r)
			case o.IsDictionary(), o.Engine == engineView, o.Engine == engineMV, insertable(o.Engine),
				readOnlyLocal[o.Engine]:
			default:
				return fmt.Sprintf("%s reads %s (engine %s)", mv, r, o.Engine)
			}
		}
	}

	return ""
}

// unsafeRefresh returns why a refresh of an RMV may reach outside this ClickHouse: its
// target, or what an insert into the target fires, is not local storage.
func (g *Graph) unsafeRefresh(o *Object, insertable func(engine string) bool) string {
	if len(o.External) > 0 {
		return "it reads or writes " + o.External[0].To + " of another database"
	}
	for _, t := range o.WritesInto() {
		if d := g.Objects[t]; d != nil && !insertable(d.Engine) {
			return fmt.Sprintf("it writes into %s (engine %s)", t, d.Engine)
		}
		if why := g.Unsafe(t, insertable); why != "" {
			return why
		}
	}

	return ""
}

// readOnlyLocal engines read tables of this server only.
var readOnlyLocal = map[string]bool{"Merge": true, "Dictionary": true, "GenerateRandom": true}

// flow returns the materialized views an insert into name fires and the tables they
// (and Buffer / Distributed on the way) write into, transitively. The views behind a
// Buffer fire at its flush, in the server's context, not as part of the insert: they
// are not in the first map.
func (g *Graph) flow(name string) (map[string]bool, map[string]bool) {
	mvs := make(map[string]bool)
	writes := make(map[string]bool)
	type visit struct {
		table   string
		delayed bool
	}
	seen := make(map[visit]bool)
	var walk func(t string, delayed bool)
	walk = func(t string, delayed bool) {
		if seen[visit{t, delayed}] || seen[visit{t, false}] {
			return
		}
		seen[visit{t, delayed}] = true
		if o := g.Objects[t]; o != nil && o.forwards() {
			for _, d := range o.WritesInto() {
				writes[d] = true
				walk(d, delayed || o.Engine == engineBuffer)
			}
		}
		for _, n := range g.Names() {
			mv := g.Objects[n]
			if !mv.IsMV() || !slices.Contains(mv.FiresOn, t) {
				continue
			}
			if !delayed {
				mvs[n] = true
			}
			for _, d := range mv.WritesInto() {
				writes[d] = true
				walk(d, delayed)
			}
			for _, e := range mv.External {
				if e.Kind == sqlfile.RefTo {
					writes[e.To] = true
				}
			}
		}
	}
	walk(name, false)

	return mvs, writes
}

// Fires returns the materialized views that an insert into name fires, by the graph:
// the MVs firing on it, on their targets, and on the destination of a Distributed
// table, transitively (not behind a Buffer: those fire at its flush).
func (g *Graph) Fires(name string) map[string]bool {
	mvs, _ := g.flow(name)

	return mvs
}

// Dictionaries loads every dictionary whose source is a table or query of this server
// (SYSTEM RELOAD DICTIONARY; CREATE does not check the source): a dictionary that
// does not load is a problem with the server's error. Dictionaries with another
// source are not loaded (the scratch environment has no access to it).
func (p *Probes) Dictionaries(ctx context.Context) []Problem {
	var out []Problem
	for _, name := range p.Graph.Names() {
		o := p.Graph.Objects[name]
		if !strings.HasPrefix(o.Create, "CREATE DICTIONARY") || !localSource(o.Create) {
			continue
		}
		q := "SYSTEM RELOAD DICTIONARY " + sqlfile.QuoteName(p.Graph.Database) + "." + sqlfile.QuoteName(name)
		if err := p.exec(ctx, q); err != nil {
			out = append(out, Problem{Object: name, Text: "the dictionary does not load: " + firstLine(err)})
		}
	}

	return out
}

// localSource reports whether a dictionary reads a CLICKHOUSE source of this server
// (no HOST).
func localSource(create string) bool {
	toks := sqlfile.Lex(create)
	src := false
	for i, t := range toks {
		if t.Is("CLICKHOUSE") && i > 0 && toks[i-1].Is("(") {
			src = true
		}
		if src && t.Is("HOST") {
			return false
		}
	}

	return src
}

// Refreshes waits for the first refresh of every refreshable materialized view
// (SYSTEM WAIT VIEW; one created with EMPTY is refreshed first): a refresh that fails
// is a problem with the server's error.
func (p *Probes) Refreshes(ctx context.Context) []Problem {
	var out []Problem
	for _, name := range p.Graph.Names() {
		o := p.Graph.Objects[name]
		if !o.IsRMV() {
			continue
		}
		view := sqlfile.QuoteName(p.Graph.Database) + "." + sqlfile.QuoteName(name)
		if o.Empty {
			if why := p.Graph.unsafeRefresh(o, p.Insertable); why != "" {
				p.log().InfoContext(ctx, "graph probe: not refreshing", "view", name, "reason", why)

				continue
			}
			if err := p.exec(ctx, "SYSTEM REFRESH VIEW "+view); err != nil {
				out = append(out, Problem{Object: name, Text: "the refresh cannot start: " + firstLine(err)})

				continue
			}
		}
		if err := p.firstRefresh(ctx, name, view); err != nil {
			out = append(out, Problem{Object: name, Text: "the first refresh fails: " + firstLine(err)})
		}
	}

	return out
}

// firstRefreshTimeout bounds the wait for the first refresh of a view.
const firstRefreshTimeout = time.Minute

// firstRefresh waits until the first refresh of view has run and returns its error.
// SYSTEM WAIT VIEW waits for a refresh that runs, and returns at once when the first one
// has not started yet (a view just created is refreshed by a background task): so it is
// repeated while system.view_refreshes shows no attempt (last_refresh_time) and the
// refresh is due (next_refresh_time; a view created EMPTY and not refreshed by the probe
// is due at its schedule, and is not waited for). The exception of the attempt is the
// result; a refresh that does not start within firstRefreshTimeout is logged.
func (p *Probes) firstRefresh(ctx context.Context, name, view string) error {
	deadline := time.Now().Add(firstRefreshTimeout)
	for {
		if err := p.exec(ctx, "SYSTEM WAIT VIEW "+view); err != nil {
			return err
		}
		var (
			ran, due  bool
			exception string
		)
		err := p.DB.QueryRowContext(ctx, "SELECT last_refresh_time IS NOT NULL, "+
			"ifNull(next_refresh_time <= now() + INTERVAL 5 SECOND, false), exception "+
			"FROM system.view_refreshes WHERE database = ? AND view = ?", p.Graph.Database, name).
			Scan(&ran, &due, &exception)
		switch {
		case err != nil:
			return fmt.Errorf("read system.view_refreshes: %w", err)
		case ran && exception != "":
			return errors.New(exception) //nolint:err113 // the server's error of the refresh
		case ran || !due:
			return nil
		case time.Now().After(deadline):
			p.log().WarnContext(ctx, "graph probe: the first refresh did not start", "view", name,
				"waited", firstRefreshTimeout)

			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err() //nolint:wrapcheck // the caller's context
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func firstLine(err error) string {
	s := err.Error()
	if i := strings.Index(s, "Stack trace"); i > 0 {
		s = s[:i]
	}
	s = strings.TrimSpace(s)
	s = strings.TrimSuffix(s, ",")

	return s
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)

	return out
}
