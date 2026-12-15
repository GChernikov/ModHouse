// Package server reads the facts modhouse needs about the ClickHouse server once per run
// (docs/DESIGN.md, "The server is the oracle"): version, database and its engine,
// ClickHouse Cloud, which settings exist, macros and the cluster; and checks them
// before anything is applied (docs/spec/CLI.md, "Preflight").
package server

import (
	"context"
	"database/sql"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/ClickHouse/clickhouse-go/v2"

	"github.com/gchernikov/modhouse/internal/chsql"
	"github.com/gchernikov/modhouse/internal/errcode"
	"github.com/gchernikov/modhouse/internal/sqlfile"
)

// Conn is the subset of *sql.DB used by the package.
type Conn interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// Info are the facts read on connect.
type Info struct {
	Version        string
	Database       string
	DatabaseEngine string
	// Cloud is true on ClickHouse Cloud (setting cloud_mode = 1).
	Cloud bool
	// Settings are the names of the session settings the server knows.
	Settings map[string]bool
	// Macros of the connected replica (system.macros); read in cluster topology only.
	Macros map[string]string
	// Cluster is the cluster name with macros expanded; "" in single topology.
	Cluster string
	// Replicated is set by the caller in the replicated topology: a read of every
	// replica of Cluster skips an unreachable one (AllReplicas).
	Replicated bool
	// EveryReplica is set by the caller when no replica may be skipped, whatever the
	// topology (schema install).
	EveryReplica bool
}

// AllReplicas returns ctx for a read of every replica of the cluster
// (clusterAllReplicas): in the replicated topology with skip_unavailable_shards, as an
// inactive replica of a Replicated database applies its log when it is back and a run
// does not wait for it; elsewhere, and with EveryReplica, without it, whatever the
// settings of the connection say: an unreachable replica is an error.
func (i *Info) AllReplicas(ctx context.Context) context.Context {
	if i.Cluster == "" {
		return ctx
	}
	skip := 0
	if i.Replicated && !i.EveryReplica {
		skip = 1
	}

	return clickhouse.Context(ctx, clickhouse.WithSettings(clickhouse.Settings{"skip_unavailable_shards": skip}))
}

// ErrReplicaGone is returned when a replica that must answer did not.
var ErrReplicaGone = errcode.New("server_setup", "not every replica of the cluster answered")

// FromReplicas returns the FROM of a query that reads table (db.name, quoted) on every
// replica, with the context of AllReplicas, and the expression of the number of the
// replica a row is of. A single server is one replica.
func (i *Info) FromReplicas(table string) (string, string) {
	if i.Cluster == "" {
		return table, "toUInt32(1)"
	}

	return "clusterAllReplicas(" + sqlfile.QuoteString(i.Cluster) + ", " + table + ")", "_shard_num"
}

// CheckReplicas returns the number of replicas of the cluster once every one the
// configuration names answered; a single server is one. A replica is told by its number in
// clusterAllReplicas (_shard_num), which takes each host and port once: host names need
// not differ.
func (i *Info) CheckReplicas(ctx context.Context, c Conn) (int, error) {
	if i.Cluster == "" {
		return 1, nil
	}
	var configured, answered uint64
	err := c.QueryRowContext(i.AllReplicas(ctx), `SELECT
    (SELECT uniqExact(host_name, port) FROM system.clusters WHERE cluster = ?),
    (SELECT uniqExact(_shard_num) FROM clusterAllReplicas(?, system.one))`, i.Cluster, i.Cluster).
		Scan(&configured, &answered)
	if err != nil {
		return 0, fmt.Errorf("every replica of %s must answer: %w", i.Cluster, accessHint(err))
	}
	if answered != configured {
		return 0, fmt.Errorf("%w: %d of %d of %s", ErrReplicaGone, answered, configured, i.Cluster)
	}

	return int(configured), nil
}

// HasSetting reports whether the server knows the session setting.
func (i *Info) HasSetting(name string) bool { return i.Settings[name] }

// Read reads the facts of the connection. cluster is the configured cluster name
// ("" in single topology); its macros are expanded with the macros of the connected
// replica and the result must be a cluster of system.clusters.
func Read(ctx context.Context, c Conn, cluster string) (*Info, error) {
	i := &Info{}
	err := c.QueryRowContext(ctx, `SELECT version(), currentDatabase(),
    (SELECT engine FROM system.databases WHERE name = currentDatabase())`).
		Scan(&i.Version, &i.Database, &i.DatabaseEngine)
	if err != nil {
		return nil, fmt.Errorf("read server version: %w", err)
	}
	if i.Settings, err = settings(ctx, c); err != nil {
		return nil, err
	}
	i.Cloud = i.Settings["cloud_mode"] && setting(ctx, c, "cloud_mode") == "1"
	delete(i.Settings, "cloud_mode") // only the value matters
	if cluster == "" {
		return i, nil
	}
	if i.Macros, err = macros(ctx, c); err != nil {
		return nil, err
	}
	if i.Cluster, err = ExpandMacros(cluster, i.Macros); err != nil {
		return nil, fmt.Errorf("cluster %s: %w", cluster, err)
	}
	var n uint64
	if err := c.QueryRowContext(ctx, "SELECT count() FROM system.clusters WHERE cluster = ?", i.Cluster).
		Scan(&n); err != nil {
		return nil, fmt.Errorf("read system.clusters: %w", accessHint(err))
	}
	if n == 0 {
		return nil, &UnknownClusterError{Name: i.Cluster}
	}

	return i, nil
}

func settings(ctx context.Context, c Conn) (map[string]bool, error) {
	out, err := chsql.Set(ctx, c, "SELECT name FROM system.settings")
	if err != nil {
		return nil, fmt.Errorf("read system.settings: %w", err)
	}

	return out, nil
}

// setting returns the value of a session setting ("" when it cannot be read).
func setting(ctx context.Context, c Conn, name string) string {
	var v string
	_ = c.QueryRowContext(ctx, "SELECT value FROM system.settings WHERE name = ?", name).Scan(&v)

	return v
}

func macros(ctx context.Context, c Conn) (map[string]string, error) {
	rows, err := c.QueryContext(ctx, "SELECT macro, substitution FROM system.macros")
	if err != nil {
		return nil, fmt.Errorf("read system.macros: %w", accessHint(err))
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

	return out, rows.Err()
}

// errAccess wraps an ACCESS_DENIED error of a read of the server facts.
var errAccess = errcode.New("server_setup", "in cluster topology modhouse reads system.macros, system.clusters and, "+
	"with clusterAllReplicas, the macros and tables of every replica; grant SELECT on them and REMOTE")

// accessHint adds errAccess to an ACCESS_DENIED error.
func accessHint(err error) error {
	if chsql.Is(err, chsql.AccessDenied) {
		return fmt.Errorf("%w (%w)", err, errAccess)
	}

	return err
}

// UnknownClusterError is returned when the cluster is not in system.clusters.
type UnknownClusterError struct{ Name string }

func (e *UnknownClusterError) Error() string {
	return fmt.Sprintf("cluster %q is not in system.clusters", e.Name)
}

// Code is the code of the error (errcode).
func (*UnknownClusterError) Code() string { return "server_setup" }

// macroRe matches a macro reference {name}. ClickHouse macro names are identifiers.
var macroRe = regexp.MustCompile(`\{([A-Za-z_][A-Za-z0-9_]*)\}`)

// implicitMacros are the macros the server fills in itself in engine arguments of a
// Replicated table; they need no entry in system.macros.
var implicitMacros = []string{"database", "table", "uuid"}

// MacroNames returns the macro names referenced in s ({name}), excluding implicitMacros.
func MacroNames(s string) []string {
	var out []string
	for _, m := range macroRe.FindAllStringSubmatch(s, -1) {
		if !slices.Contains(implicitMacros, m[1]) && !slices.Contains(out, m[1]) {
			out = append(out, m[1])
		}
	}

	return out
}

// errUndefinedMacro is returned by ExpandMacros for a macro not in system.macros.
var errUndefinedMacro = errcode.New("server_setup", "macro not defined in system.macros")

// ExpandMacros replaces every {name} in s with its value; an undefined macro is an
// error.
func ExpandMacros(s string, macros map[string]string) (string, error) {
	var missing []string
	out := macroRe.ReplaceAllStringFunc(s, func(m string) string {
		name := m[1 : len(m)-1]
		v, ok := macros[name]
		if !ok {
			missing = append(missing, name)
		}

		return v
	})
	if len(missing) > 0 {
		return "", fmt.Errorf("%w: %s", errUndefinedMacro, strings.Join(missing, ", "))
	}

	return out, nil
}

// replicaMacros returns, per replica of the cluster (hostName()), the names of its
// macros. Every replica is listed, also one without macros; an unreachable replica is
// an error.
func replicaMacros(ctx context.Context, c Conn, cluster string) (map[string][]string, error) {
	rows, err := c.QueryContext(ctx, `SELECT h, arraySort(groupArrayIf(macro, macro != ''))
FROM (
    SELECT hostName() AS h, macro FROM clusterAllReplicas(?, system.macros)
    UNION ALL
    SELECT hostName(), '' FROM clusterAllReplicas(?, system.one)
)
GROUP BY h
ORDER BY h`, cluster, cluster)
	if err != nil {
		return nil, fmt.Errorf("read macros of every replica of %s: %w", cluster, err)
	}
	defer rows.Close()
	out := make(map[string][]string)
	for rows.Next() {
		var (
			host string
			ms   []string
		)
		if err := rows.Scan(&host, &ms); err != nil {
			return nil, fmt.Errorf("read macros of every replica of %s: %w", cluster, err)
		}
		out[host] = ms
	}

	return out, rows.Err()
}

// ReplicaDefault are the Keeper arguments a Replicated*MergeTree written without them
// gets: the server settings default_replica_path and default_replica_name.
type ReplicaDefault struct {
	Path string
	Name string
}

// ReplicaDefaults returns the ReplicaDefault per replica of the cluster (hostName()),
// of the connected server only when cluster is "".
func ReplicaDefaults(ctx context.Context, c Conn, cluster string) (map[string]ReplicaDefault, error) {
	from, args := "system.server_settings", []any{}
	if cluster != "" {
		from, args = "clusterAllReplicas(?, system.server_settings)", []any{cluster}
	}
	rows, err := c.QueryContext(ctx, `SELECT hostName(), name, value FROM `+from+`
WHERE name IN ('default_replica_path', 'default_replica_name')`, args...)
	if err != nil {
		return nil, fmt.Errorf("read default_replica_path and default_replica_name: %w", accessHint(err))
	}
	defer rows.Close()
	out := make(map[string]ReplicaDefault)
	for rows.Next() {
		var host, name, value string
		if err := rows.Scan(&host, &name, &value); err != nil {
			return nil, fmt.Errorf("read default_replica_path and default_replica_name: %w", err)
		}
		d := out[host]
		if name == "default_replica_path" {
			d.Path = value
		} else {
			d.Name = value
		}
		out[host] = d
	}

	return out, rows.Err()
}

// checkGrant reports whether the current user has the privilege on the target
// (CHECK GRANT, roles included; every supported version has it), e.g.
// checkGrant(ctx, c, "CREATE TABLE", "db", "t"). An empty table means every table of
// the database.
func checkGrant(ctx context.Context, c Conn, privilege, database, table string) (bool, error) {
	target := sqlfile.QuoteName(database) + ".*"
	if table != "" {
		target = sqlfile.QuoteName(database) + "." + sqlfile.QuoteName(table)
	}
	var ok uint8
	if err := c.QueryRowContext(ctx, "CHECK GRANT "+privilege+" ON "+target).Scan(&ok); err != nil {
		return false, fmt.Errorf("check grant %s on %s: %w", privilege, target, err)
	}

	return ok == 1, nil
}

// Grant is a privilege on an object, as checked by CHECK GRANT.
type Grant struct {
	Privilege string // e.g. "CREATE TABLE"
	Database  string
	Table     string // "" for every table of the database
}

func (g Grant) String() string {
	t := g.Table
	if t == "" {
		t = "*"
	}

	return g.Privilege + " ON " + g.Database + "." + t
}

// Problem is one failed check of the preflight.
type Problem string

// PreflightError lists everything that would make a run fail midway; nothing was
// applied.
type PreflightError struct {
	Problems []Problem
}

func (e *PreflightError) Error() string {
	var b strings.Builder
	b.WriteString("preflight: nothing was applied:")
	for _, p := range e.Problems {
		b.WriteString("\n  " + string(p))
	}

	return b.String()
}

// Code is the code of the error (errcode).
func (*PreflightError) Code() string { return "server_setup" }

// Requirements is what a run needs from the server.
type Requirements struct {
	// Macros referenced by the SQL of the run and by the state engine.
	Macros []string
	// Grants of the statements of the run and of the state tables.
	Grants []Grant
	// Objects of other databases the objects of the run reference ("db.name"), with the
	// referring object; they must exist (docs/DESIGN.md, "Naming and files").
	Objects map[string]string
	// ReplicaDefaults is set when the SQL of the run has a Replicated*MergeTree without
	// its Keeper arguments: default_replica_path and default_replica_name must be equal
	// on every replica, and their macros defined.
	ReplicaDefaults bool
	// Replicated is the replicated topology: the database must have engine Replicated
	// (and only then), and the fields below are checked.
	Replicated bool
	// RMVs are the refreshable views the SQL creates, ReplaceRMVs those without APPEND,
	// ExplicitArgs the tables with Keeper arguments (replicated topology).
	RMVs, ReplaceRMVs, ExplicitArgs []string
}

// Preflight checks the environment and the requirements before anything is applied:
// not ClickHouse Cloud, a Replicated database in the replicated topology only (and
// there what it refuses, replicatedProblems), the same default_replica_path and
// default_replica_name on every replica when the SQL relies on them, every macro on
// every replica (on the connected server in single topology), every grant. All problems are returned
// together in a *PreflightError; other errors are returned as they are.
func Preflight(ctx context.Context, c Conn, i *Info, req Requirements) error {
	var problems []Problem
	if i.Cloud {
		problems = append(problems, "ClickHouse Cloud (cloud_mode = 1) is not supported")
	}
	switch replicated := i.DatabaseEngine == engineReplicated; {
	case replicated && !req.Replicated:
		problems = append(problems, Problem(fmt.Sprintf(
			"database %s has engine Replicated: set topology.mode: replicated (its log applies DDL on every "+
				"replica; ON CLUSTER is refused there)", i.Database)))
	case !replicated && req.Replicated:
		problems = append(problems, Problem(fmt.Sprintf(
			"topology.mode is replicated, but database %s has engine %s, not Replicated", i.Database,
			i.DatabaseEngine)))
	}
	if len(problems) > 0 {
		return &PreflightError{Problems: problems}
	}
	if req.Replicated {
		ps, err := replicatedProblems(ctx, c, req)
		if err != nil {
			return err
		}
		problems = append(problems, ps...)
	}

	if req.ReplicaDefaults {
		ps, names, err := checkReplicaDefaults(ctx, c, i)
		if err != nil {
			return err
		}
		problems = append(problems, ps...)
		req.Macros = append(slices.Clone(req.Macros), names...)
	}
	ps, err := checkMacros(ctx, c, i, req.Macros)
	if err != nil {
		return err
	}
	problems = append(problems, ps...)
	ps, err = checkGrants(ctx, c, req.Grants)
	if err != nil {
		return err
	}
	problems = append(problems, ps...)
	ps, err = checkObjects(ctx, c, req.Objects)
	if err != nil {
		return err
	}
	problems = append(problems, ps...)
	if len(problems) > 0 {
		return &PreflightError{Problems: problems}
	}

	return nil
}

// engineReplicated is the engine of a database whose log applies DDL on every replica.
const engineReplicated = "Replicated"

// replicatedProblems reports what a Replicated database refuses or breaks
// (docs/research/SERVER_FACTS.md, "A Replicated database on two shards"):
//
//   - a refreshable view without APPEND in a database of more than one shard: each
//     shard exchanges the target through the log of the whole database in the same
//     slot, and the rows are lost;
//   - a refreshable view when Keeper lacks the feature flag create_if_not_exists (its
//     creation fails with "Connection loss");
//   - Keeper arguments of a replicated table while
//     database_replicated_allow_replicated_engine_arguments is 0.
func replicatedProblems(ctx context.Context, c Conn, req Requirements) ([]Problem, error) {
	var out []Problem
	if len(req.ReplaceRMVs) > 0 {
		var shards uint64
		if err := c.QueryRowContext(ctx, "SELECT uniqExact(shard_num) FROM system.clusters "+
			"WHERE cluster = currentDatabase()").Scan(&shards); err != nil {
			return nil, fmt.Errorf("read the shards of the database: %w", err)
		}
		if shards > 1 {
			out = append(out, Problem(fmt.Sprintf("refreshable view(s) without APPEND in a Replicated database "+
				"of %d shards: %s; every shard exchanges the target through the log of the database, and the "+
				"rows are lost; refresh with APPEND", shards, strings.Join(req.ReplaceRMVs, ", "))))
		}
	}
	if len(req.RMVs) > 0 {
		var flags []string
		err := c.QueryRowContext(ctx, "SELECT enabled_feature_flags FROM system.zookeeper_connection LIMIT 1").
			Scan(&flags)
		if err == nil && !slices.Contains(flags, "CREATE_IF_NOT_EXISTS") {
			out = append(out, Problem(fmt.Sprintf("refreshable view(s) %s in a Replicated database need the Keeper "+
				"feature flag create_if_not_exists (keeper_server.feature_flags; enabled here: %s)",
				strings.Join(req.RMVs, ", "), strings.Join(flags, ", "))))
		}
	}
	if len(req.ExplicitArgs) > 0 && setting(ctx, c, "database_replicated_allow_replicated_engine_arguments") == "0" {
		out = append(out, Problem(fmt.Sprintf("table(s) with Keeper arguments in a Replicated database: %s; it "+
			"refuses them (database_replicated_allow_replicated_engine_arguments = 0): leave the arguments out, "+
			"the database chooses the path", strings.Join(req.ExplicitArgs, ", "))))
	}

	return out, nil
}

// UnreplicatedEngines returns those of engines whose tables keep data on one replica
// only: the engines with a sorting key (the MergeTree family) that system.table_engines
// marks as not supporting replication. In a Replicated database such a table is
// created on every replica, each with its own data.
func UnreplicatedEngines(ctx context.Context, c Conn, engines []string) ([]string, error) {
	if len(engines) == 0 {
		return nil, nil
	}
	found, err := chsql.Set(ctx, c, "SELECT name FROM system.table_engines "+
		"WHERE has(?, name) AND supports_sort_order AND NOT supports_replication", engines)
	if err != nil {
		return nil, fmt.Errorf("read system.table_engines: %w", err)
	}

	return slices.Sorted(maps.Keys(found)), nil
}

// checkObjects reports objects of other databases that do not exist.
func checkObjects(ctx context.Context, c Conn, objects map[string]string) ([]Problem, error) {
	if len(objects) == 0 {
		return nil, nil
	}
	names := slices.Sorted(maps.Keys(objects))
	found, err := chsql.Set(ctx, c, `SELECT concat(database, '.', name) FROM system.tables
WHERE has(?, concat(database, '.', name))`, names)
	if err != nil {
		return nil, fmt.Errorf("check referenced objects: %w", err)
	}
	var out []Problem
	for _, n := range names {
		if !found[n] {
			out = append(out, Problem(fmt.Sprintf("%s, referenced by %s, does not exist", n, objects[n])))
		}
	}

	return out, nil
}

// checkReplicaDefaults reports default_replica_path or default_replica_name that differ
// between the replicas: with ON CLUSTER every replica fills in its own, and the
// replicas of one table would not replicate. It returns the macros of the defaults.
func checkReplicaDefaults(ctx context.Context, c Conn, i *Info) ([]Problem, []string, error) {
	hosts, err := ReplicaDefaults(i.AllReplicas(ctx), c, i.Cluster)
	if ex, ok := chsql.Exception(err, chsql.AccessDenied); ok {
		return []Problem{Problem("cannot read default_replica_path and default_replica_name: " + ex.Message)}, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	var (
		out   []Problem
		names []string
	)
	for _, setting := range []struct {
		name  string
		value func(ReplicaDefault) string
	}{
		{"default_replica_path", func(d ReplicaDefault) string { return d.Path }},
		{"default_replica_name", func(d ReplicaDefault) string { return d.Name }},
	} {
		values := make(map[string][]string)
		for _, h := range slices.Sorted(maps.Keys(hosts)) {
			v := setting.value(hosts[h])
			values[v] = append(values[v], h)
		}
		if len(values) > 1 {
			var parts []string
			for _, v := range slices.Sorted(maps.Keys(values)) {
				parts = append(parts, fmt.Sprintf("'%s' on %s", v, strings.Join(values[v], ", ")))
			}
			out = append(out, Problem(fmt.Sprintf("%s differs between the replicas (%s): a Replicated*MergeTree "+
				"without Keeper arguments would get a different path on each and not replicate",
				setting.name, strings.Join(parts, "; "))))
		}
		for v := range values {
			names = append(names, MacroNames(v)...)
		}
	}

	return out, names, nil
}

func checkMacros(ctx context.Context, c Conn, i *Info, names []string) ([]Problem, error) {
	if len(names) == 0 {
		return nil, nil
	}
	var (
		hosts map[string][]string
		err   error
	)
	if i.Cluster == "" {
		var local map[string]string
		local, err = macros(ctx, c)
		hosts = map[string][]string{"the server": slices.Collect(maps.Keys(local))}
	} else {
		hosts, err = replicaMacros(i.AllReplicas(ctx), c, i.Cluster)
	}
	if ex, ok := chsql.Exception(err, chsql.AccessDenied); ok {
		return []Problem{Problem("cannot read the macros the SQL uses: " + ex.Message)}, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Problem
	for _, name := range slices.Compact(slices.Sorted(slices.Values(names))) {
		var missing []string
		for _, h := range slices.Sorted(maps.Keys(hosts)) {
			if !slices.Contains(hosts[h], name) {
				missing = append(missing, h)
			}
		}
		if len(missing) > 0 {
			msg := fmt.Sprintf("macro {%s} is not defined on %s", name, strings.Join(missing, ", "))
			out = append(out, Problem(msg))
		}
	}

	return out, nil
}

func checkGrants(ctx context.Context, c Conn, grants []Grant) ([]Problem, error) {
	var out []Problem
	seen := make(map[Grant]bool)
	for _, g := range grants {
		if seen[g] {
			continue
		}
		seen[g] = true
		ok, err := checkGrant(ctx, c, g.Privilege, g.Database, g.Table)
		switch {
		case err != nil:
			return nil, err
		case !ok:
			out = append(out, Problem("missing grant "+g.String()))
		}
	}

	return out, nil
}
