package ddl

import (
	"cmp"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"

	"github.com/gchernikov/modhouse/internal/chsql"
	"github.com/gchernikov/modhouse/internal/errcode"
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
	// RefreshTimeout bounds the wait for the first refresh of a view; zero means one
	// minute.
	RefreshTimeout time.Duration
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
var ErrNoQueryLog = errcode.New("server_setup",
	"system.query_log has no row of the probe (is query logging enabled on the server?)")

// marker is the log_comment prefix of the queries of one probe run, by which their
// rows are read back from the system logs.
type marker string

func newMarker() (marker, error) {
	var b [6]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("probe marker: %w", err)
	}

	return marker("modhouse:probe:" + hex.EncodeToString(b[:]) + ":"), nil
}

// settings marks the queries run with the returned context as probes of object.
func (m marker) settings(ctx context.Context, object string, extra clickhouse.Settings) context.Context {
	s := clickhouse.Settings{"log_comment": string(m) + object, "log_queries": 1}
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
	if err := p.exec(ctx, flushLogsQuery); err != nil {
		return fmt.Errorf("flush logs: %w", err)
	}

	return nil
}

const flushLogsQuery = "SYSTEM FLUSH LOGS query_log, query_views_log"

// Reads runs DESCRIBE (SELECT …) of every view and materialized view and compares the
// tables the server logs for it (the transitive set, system.query_log.tables) with the
// references of the graph: a table the server reads and the scan does not reach is a
// problem. Parameterised views are not probed (their SELECT needs values). A hidden
// argument of a parameterised view (26.11+) is given the default value of its type
// (Graph.WithViewArgValues); a view whose SELECT fails with it is not probed.
func (p *Probes) Reads(ctx context.Context) ([]Problem, error) {
	m, err := newMarker()
	if err != nil {
		return nil, err
	}
	var out []Problem
	probed := 0
	for _, name := range p.Graph.Names() {
		q, valued, ok := p.readsQuery(ctx, name)
		if !ok {
			continue
		}
		// The analyzer logs the tables of the views a query reads (the old one only the
		// view): pinned, unless the query fails with it (it runs as the profile has it).
		err := p.describe(m.settings(ctx, name, clickhouse.Settings{"enable_analyzer": 1}), q)
		if err != nil {
			err = p.describe(m.settings(ctx, name, nil), q)
		}
		switch {
		case err != nil && !chsql.Refused(ctx, err):
			return nil, fmt.Errorf("graph probe of %s: %w", name, err)
		case err != nil && valued:
			errcode.Warning(ctx, p.log(), "probe_reads_skipped",
				"graph probe: the SELECT of the view fails with the default values given to the arguments the "+
					"server hides; its reads are not confirmed", "view", name, "error", serverMessage(err))

			continue
		case err != nil:
			out = append(out, Problem{Object: name, Text: "DESCRIBE of its SELECT fails: " + serverMessage(err)})

			continue
		}
		probed++
	}
	if probed == 0 {
		return out, nil
	}
	logged, err := p.logged(ctx, m, "tables")
	if err != nil {
		return nil, err
	}
	functions, err := p.logged(ctx, m, "used_table_functions")
	if err != nil {
		return nil, err
	}
	return append(out, p.confirmReads(logged, functions)...), nil
}

// readsQuery returns the DESCRIBE of Reads for an object and whether it gives default
// values to hidden arguments of parameterised views; false when the object is not
// probed.
func (p *Probes) readsQuery(ctx context.Context, name string) (string, bool, bool) {
	o := p.Graph.Objects[name]
	switch {
	case p.Opaque[name] || len(o.Refusals) > 0:
		return "", false, false // the scan cannot see all its references; refused or declared
	case o.Engine == engineView && len(o.Params) == 0:
		// every column of the view
		return "DESCRIBE (SELECT * FROM " + sqlfile.QuoteName(name) + ")", false, true //nolint:unqueryvet // see above
	case o.Engine == engineMV && o.Select != "":
		sel, known := p.Graph.WithViewArgValues(o.Select)
		if !known {
			errcode.Warning(ctx, p.log(), "probe_reads_skipped",
				"graph probe: the view calls a parameterised view whose hidden argument has no known type "+
					"(a view of another database); its reads are not confirmed", "view", name)

			return "", false, false
		}

		return "DESCRIBE (" + sel + ")", sel != o.Select, true
	default:
		return "", false, false
	}
}

// confirmReads confirms the references of every described view to the tables the server
// logged for it and records its table functions; a logged table the scan does not reach
// is a problem.
func (p *Probes) confirmReads(logged, functions map[string][]string) []Problem {
	var out []Problem
	prefix := p.Graph.Database + "."
	for _, name := range p.Graph.Names() {
		tables, ok := logged[name]
		if !ok {
			continue
		}
		o := p.Graph.Objects[name]
		o.Described, o.TableFunctions = true, slices.Sorted(slices.Values(functions[name]))
		reach := p.Graph.Closure(name)
		for _, t := range tables {
			local, ok := strings.CutPrefix(t, prefix)
			if !ok {
				o.confirm(t) // a table of another database, as External names it
			}
			if !ok || local == name || p.Graph.Objects[local] == nil {
				continue
			}
			o.confirm(local)
			if !reach[local] {
				out = append(out, unseen(name, local, "system.query_log.tables of DESCRIBE (SELECT …)"))
			}
		}
	}

	return out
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
func (p *Probes) logged(ctx context.Context, m marker, column string) (map[string][]string, error) {
	if err := p.flushLogs(ctx); err != nil {
		return nil, err
	}

	return readLogged(ctx, p.DB, m, column)
}

func readLogged(ctx context.Context, conn *sql.Conn, m marker, column string) (map[string][]string, error) {
	rows, err := conn.QueryContext(ctx, `SELECT substring(log_comment, ?), groupUniqArrayArray(`+column+`)
FROM system.query_log
WHERE type = 'QueryFinish' AND event_date >= yesterday() AND startsWith(log_comment, ?)
GROUP BY log_comment`, len(m)+1, string(m))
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

// QueryReads tells what queries read, as the server logs it (system.query_log.tables:
// the tables and views of the current and other databases, the ones under a view
// included with the analyzer): the queries run with Context on Conn, then Tables.
type QueryReads struct {
	conn *sql.Conn
	m    marker
}

// NewQueryReads returns a QueryReads of the queries run on conn.
func NewQueryReads(conn *sql.Conn) (*QueryReads, error) {
	m, err := newMarker()
	if err != nil {
		return nil, err
	}

	return &QueryReads{conn: conn, m: m}, nil
}

// Context marks the queries run with it as the queries of name, with the analyzer
// pinned when analyzer is set (the old one logs only the view a query reads, or no table
// of a DESCRIBE); ctx keeps its other query options (parameters).
func (q *QueryReads) Context(ctx context.Context, name string, analyzer bool) context.Context {
	var extra clickhouse.Settings
	if analyzer {
		extra = clickhouse.Settings{"enable_analyzer": 1}
	}

	return q.m.settings(ctx, name, extra)
}

// Tables returns, per name, what its queries that finished read ("db.name"). An error
// ErrNoQueryLog when none is logged.
func (q *QueryReads) Tables(ctx context.Context) (map[string][]string, error) {
	if _, err := q.conn.ExecContext(ctx, flushLogsQuery); err != nil {
		return nil, fmt.Errorf("flush logs: %w", err)
	}

	return readLogged(ctx, q.conn, q.m, "tables")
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
	m, err := newMarker()
	if err != nil {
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
		if err := p.insert(ctx, m, o); err != nil {
			// A row of defaults the table refuses says nothing about the graph.
			errcode.Warning(ctx, p.log(), "probe_insert_failed",
				"graph probe: insert fails, table not probed", "table", name,
				"error", serverMessage(err))

			continue
		}
		probed = append(probed, name)
	}
	if len(probed) == 0 {
		return out, nil
	}
	sharded, err := p.sharded(ctx)
	if err != nil {
		return nil, err
	}
	fired, err := p.fired(ctx, m)
	if errors.Is(err, errNoViewsLog) {
		// A server without the log (not in its configuration) cannot say which views
		// fire: the flow is not checked, and the targets stay confirmed by the other
		// sources only (system.tables.target_table, 26.8+).
		errcode.Warning(ctx, p.log(), "probe_no_views_log",
			"graph probe: the server keeps no system.query_views_log (query_views_log in "+
				"its configuration); which materialized views fire is not checked")

		return out, nil
	}
	if err != nil {
		return nil, err
	}
	for _, name := range probed {
		// Behind a Distributed table of several shards a view may fire on another
		// server: neither its firing nor its silence is a finding. It is proven by the
		// probe's own insert into the local table.
		want, remote := p.Graph.FiresOn(name, sharded)
		got := fired[name]
		for _, mv := range slices.Sorted(maps.Keys(got)) {
			if !want[mv] && !remote[mv] {
				out = append(out, Problem{
					Object: mv, Text: fmt.Sprintf(
						"fired on an insert into %s, which the graph does not have", name),
					Advice: "report it to modhouse with the DDL of both objects",
				})
			}
		}
		for _, mv := range slices.Sorted(maps.Keys(want)) {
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

// sharded returns the Distributed tables of the graph whose cluster has several shards
// on the server of the probes (an unknown cluster counts as several): an insert into
// them may go to another server.
func (p *Probes) sharded(ctx context.Context) (map[string]bool, error) {
	out := make(map[string]bool)
	var macros map[string]string
	for _, name := range p.Graph.Names() {
		o := p.Graph.Objects[name]
		if o.Engine != engineDistributed {
			continue
		}
		if macros == nil {
			var err error
			if macros, err = p.macros(ctx); err != nil {
				return nil, err
			}
		}
		cluster := expandMacros(distributedCluster(o.Create), macros)
		var shards uint64
		if err := p.DB.QueryRowContext(ctx, "SELECT uniqExact(shard_num) FROM system.clusters WHERE cluster = ?",
			cluster).Scan(&shards); err != nil {
			return nil, fmt.Errorf("shards of cluster %s: %w", cluster, err)
		}
		out[name] = shards != 1
	}

	return out, nil
}

// macros returns the macros of the server of the probes.
func (p *Probes) macros(ctx context.Context) (map[string]string, error) {
	rows, err := p.DB.QueryContext(ctx, "SELECT macro, substitution FROM system.macros")
	if err != nil {
		return nil, fmt.Errorf("read system.macros: %w", err)
	}
	defer rows.Close()
	out := make(map[string]string)
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return nil, fmt.Errorf("read system.macros: %w", err)
		}
		out[k] = v
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read system.macros: %w", err)
	}

	return out, nil
}

// distributedCluster returns the cluster argument of the Distributed engine of a DDL,
// unquoted ("" when it is not a literal or a name).
func distributedCluster(create string) string {
	toks := sqlfile.Lex(create)
	for i, t := range toks {
		if t.Kind != sqlfile.Word || t.Text != engineDistributed || i+2 >= len(toks) || !toks[i+1].Is("(") {
			continue
		}
		a := toks[i+2]
		switch {
		case a.IsQuoted():
			return sqlfile.Unquote(a.Text)
		case a.Kind == sqlfile.Word:
			return a.Text
		}
	}

	return ""
}

// expandMacros replaces {name} with the macros of the server.
func expandMacros(s string, macros map[string]string) string {
	for k, v := range macros {
		s = strings.ReplaceAll(s, "{"+k+"}", v)
	}

	return s
}

// insert writes one row: every column without a default expression gets the default
// of its type, never NULL (a DEFAULT computed from a NULL may fail, e.g.
// cityHash64(…) into UInt64); the others take their defaults.
func (p *Probes) insert(ctx context.Context, m marker, o *Object) error {
	cols, values, err := p.probeRow(ctx, o.Name)
	if err != nil {
		return err
	}
	ictx := m.settings(ctx, o.Name, clickhouse.Settings{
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

// errNoViewsLog is returned by fired when the server has no system.query_views_log.
var errNoViewsLog = errcode.New("server_setup", "no system.query_views_log")

// fired returns, per probed table, the materialized views of the database that fired,
// and confirms the target each of them wrote into.
func (p *Probes) fired(ctx context.Context, m marker) (map[string]map[string]bool, error) {
	if err := p.flushLogs(ctx); err != nil {
		return nil, err
	}
	var logged bool
	if err := p.DB.QueryRowContext(ctx, "SELECT count() > 0 FROM system.tables "+
		"WHERE database = 'system' AND name = 'query_views_log'").Scan(&logged); err != nil {
		return nil, fmt.Errorf("read query_views_log: %w", err)
	}
	if !logged {
		return nil, errNoViewsLog
	}
	rows, err := p.DB.QueryContext(ctx, `SELECT DISTINCT substring(q.log_comment, ?), v.view_name, v.view_target
FROM (SELECT DISTINCT query_id, log_comment FROM system.query_log
      WHERE event_date >= yesterday() AND startsWith(log_comment, ?) AND is_initial_query) AS q
INNER JOIN (SELECT initial_query_id, view_name, view_target FROM system.query_views_log
      WHERE event_date >= yesterday()) AS v ON v.initial_query_id = q.query_id`, len(m)+1, string(m))
	if err != nil {
		return nil, fmt.Errorf("read query_views_log: %w", err)
	}
	defer rows.Close()
	out := make(map[string]map[string]bool)
	prefix := p.Graph.Database + "."
	for rows.Next() {
		var table, view, target string
		if err := rows.Scan(&table, &view, &target); err != nil {
			return nil, fmt.Errorf("read query_views_log: %w", err)
		}
		local, ok := strings.CutPrefix(view, prefix)
		if !ok {
			continue
		}
		if out[table] == nil {
			out[table] = make(map[string]bool)
		}
		out[table][local] = true
		// The server names the table the view wrote into: its TO target.
		if o := p.Graph.Objects[local]; o != nil && target != "" {
			o.confirm(strings.TrimPrefix(target, prefix))
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read query_views_log: %w", err)
	}

	return out, nil
}

// Dictionaries loads every dictionary whose source is a table or query of this server
// (SYSTEM RELOAD DICTIONARY; CREATE does not check the source): a dictionary that
// does not load is a problem with the server's error. Dictionaries with another
// source are not loaded (the scratch environment has no access to it).
func (p *Probes) Dictionaries(ctx context.Context) []Problem {
	var out []Problem
	for _, name := range p.Graph.Names() {
		o := p.Graph.Objects[name]
		if !o.IsDictionary() || !localSource(o.Create) {
			continue
		}
		q := "SYSTEM RELOAD DICTIONARY " + sqlfile.QuoteName(p.Graph.Database) + "." + sqlfile.QuoteName(name)
		if err := p.exec(ctx, q); err != nil {
			out = append(out, Problem{Object: name, Text: "the dictionary does not load: " + serverMessage(err)})
		}
	}

	return out
}

// Refreshes waits for the first refresh of every refreshable materialized view, at most
// RefreshTimeout each (one created with EMPTY is refreshed first): a refresh that fails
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
				out = append(out, Problem{Object: name, Text: "the refresh cannot start: " + serverMessage(err)})

				continue
			}
		}
		if err := p.firstRefresh(ctx, name); err != nil {
			out = append(out, Problem{Object: name, Text: "the first refresh fails: " + serverMessage(err)})
		}
	}

	return out
}

// firstRefreshTimeout is the default of Probes.RefreshTimeout.
const firstRefreshTimeout = time.Minute

// firstRefresh waits until the first refresh of the view has run and returns its error,
// by system.view_refreshes (SYSTEM WAIT VIEW blocks as long as the refresh runs, and a
// refresh whose source does not answer from here runs for minutes): it waits while the
// attempt runs, or while there was no attempt (last_refresh_time) and the refresh is
// due (next_refresh_time; a view created EMPTY and not refreshed by the probe is due at
// its schedule, and is not waited for). The exception of a failed attempt is the
// result, also while the server retries. A refresh still running after RefreshTimeout
// is a warning naming the view, and the probe goes on (dropping the scratch database
// stops it).
func (p *Probes) firstRefresh(ctx context.Context, name string) error {
	timeout := cmp.Or(p.RefreshTimeout, firstRefreshTimeout)
	deadline := time.Now().Add(timeout)
	for {
		var (
			ran, running, due bool
			exception         string
		)
		err := p.DB.QueryRowContext(ctx, "SELECT last_refresh_time IS NOT NULL, "+
			"status IN ('Running', 'RunningOnAnotherReplica'), "+
			"ifNull(next_refresh_time <= now() + INTERVAL 5 SECOND, false), exception "+
			"FROM system.view_refreshes WHERE database = ? AND view = ?", p.Graph.Database, name).
			Scan(&ran, &running, &due, &exception)
		switch {
		case err != nil:
			return fmt.Errorf("read system.view_refreshes: %w", err)
		case exception != "":
			return errors.New(exception) //nolint:err113 // the server's error of the refresh
		case !running && (ran || !due):
			return nil
		case time.Now().After(deadline):
			errcode.Warning(ctx, p.log(), "probe_refresh_unfinished",
				"graph probe: the first refresh did not finish, the view is not proven "+
					"(does its source answer from here?)", "view", name, "waited", timeout)

			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err() //nolint:wrapcheck // the caller's context
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// serverMessage is the message of a server error without its stack trace.
func serverMessage(err error) string {
	s := err.Error()
	if i := strings.Index(s, "Stack trace"); i > 0 {
		s = s[:i]
	}
	s = strings.TrimSpace(s)
	s = strings.TrimSuffix(s, ",")

	return s
}
