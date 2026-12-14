package engine

import (
	"context"
	"maps"
	"slices"
	"strings"

	"github.com/gchernikov/modhouse/internal/errcode"
	"github.com/gchernikov/modhouse/internal/server"
	"github.com/gchernikov/modhouse/internal/sqlfile"
)

// PreflightError is returned when the server lacks something a run needs (a macro on
// some replica, a grant) or the environment is not supported (ClickHouse Cloud, a
// Replicated database); nothing was applied (docs/spec/CLI.md, "Preflight").
type PreflightError = server.PreflightError

// UnknownClusterError is returned when the cluster of the topology, macros expanded,
// is not in system.clusters.
type UnknownClusterError = server.UnknownClusterError

// script is SQL a run executes: one section of a prepared file.
type script struct {
	sql     string
	section sqlfile.Section
}

// visitScripts enumerates the executable SQL in a plan, with its original
// source and location. For a successful serial install this is execution order;
// recorded migrations and skipped files are not executed.
func (p *Plan) visitScripts(visit func(sqlfile.Script, string)) {
	files := func(fps []*FilePlan) {
		for _, f := range fps {
			if !f.Skipped {
				visit(sqlfile.Script{Module: f.Module, Path: f.Path, Raw: f.Source, Schema: true}, f.SQL)
			}
		}
	}
	migrations := func(mp *ModulePlan) {
		for _, m := range mp.Migrations {
			if m.Step == StepExecute {
				visit(sqlfile.Script{Module: mp.Name, Path: m.Path, Raw: m.Source}, m.SQL)
			}
		}
	}
	for _, mp := range p.Modules {
		files(mp.Schema)
		if !mp.MigrationsAfterTail() {
			migrations(mp)
		}
	}
	if p.Tail != nil {
		files(p.Tail.Objects)
	}
	for _, mp := range p.Modules {
		if mp.MigrationsAfterTail() {
			migrations(mp)
		}
	}
}

// scripts returns the prepared SQL the plan executes.
func (p *Plan) scripts() []script {
	var out []script
	p.visitScripts(func(_ sqlfile.Script, sql string) {
		out = append(out, script{sql, sqlfile.Up})
	})
	return out
}

// appendHistory records the original SQL of a successful serial install.
func (p *Plan) appendHistory(history *[]sqlfile.Script) {
	if history != nil {
		p.visitScripts(func(s sqlfile.Script, _ string) {
			*history = append(*history, s)
		})
	}
}

// preflight checks the server before anything of the scripts is applied
// (server.Preflight): the macros and grants they and the state tables need.
func (r *run) preflight(ctx context.Context, scripts []script, externals map[string]string) error {
	req := r.requirements(scripts)
	req.Objects = externals
	if err := server.Preflight(ctx, r.e.db, r.srv, req); err != nil {
		return err
	}
	if !req.Replicated {
		return nil
	}
	tables := replicatedTables(scripts)
	unreplicated, err := server.UnreplicatedEngines(ctx, r.e.db, slices.Collect(maps.Keys(tables)))
	if err != nil {
		return err
	}
	for _, engine := range unreplicated {
		errcode.Warning(ctx, r.e.opts.logger, "engine_not_replicated", "tables of an engine that does not "+
			"replicate: in a Replicated database each replica keeps its own data", "engine", engine,
			"tables", strings.Join(tables[engine], ", "))
	}

	return nil
}

// replicatedTables returns, per engine, the tables the scripts create (replicated
// topology: the warning of preflight about engines that do not replicate).
func replicatedTables(scripts []script) map[string][]string {
	out := make(map[string][]string)
	for _, sc := range scripts {
		for _, s := range sqlfile.Statements(sc.sql) {
			if c, ok := sqlfile.ParseCreate(s); ok && s.Section == sc.section && c.Kind == sqlfile.Table {
				if engine := sqlfile.ScanRefs(s.Text()).Engine; engine != "" {
					out[engine] = append(out[engine], c.Name)
				}
			}
		}
	}

	return out
}

// externals are the objects of other databases referenced by the objects of the
// modules the plan bootstraps (schema.lock, after: db.name), with the referring
// module/object.
func (r *run) externals(p *Plan) map[string]string {
	own := make(map[string]bool)
	for _, m := range r.p.Modules {
		if m.Lock != nil {
			for n := range m.Lock.Objects {
				own[n] = true
			}
		}
	}
	out := make(map[string]string)
	for _, mp := range p.Modules {
		m := r.p.Module(mp.Name)
		if mp.Action != ActionBootstrap || m.Lock == nil {
			continue
		}
		for name, o := range m.Lock.Objects {
			for to := range o.After {
				if strings.Contains(to, ".") && !own[to] {
					out[to] = mp.Name + "/" + name
				}
			}
		}
	}

	return out
}

// createPrivilege is the privilege of CREATE per object kind.
var createPrivilege = map[sqlfile.ObjectKind]string{
	sqlfile.Table: "CREATE TABLE", sqlfile.View: "CREATE VIEW", sqlfile.MaterializedView: "CREATE VIEW",
	sqlfile.Dictionary: "CREATE DICTIONARY",
}

// lockGrants are the privileges the lock needs (none when it is off): on the KeeperMap
// table of a cluster, on the database for the generations of a single server, which have
// names of their own.
func (r *run) lockGrants(db, table string) []server.Grant {
	var privileges []string
	switch {
	case !r.lockEnabled():
		return nil
	case r.e.opts.topology.IsCluster():
		privileges = []string{"CREATE TABLE", "SELECT", "INSERT", "ALTER UPDATE", "ALTER DELETE"}
	default:
		privileges, table = []string{"CREATE TABLE", "DROP TABLE", "SELECT", "INSERT"}, ""
	}
	out := make([]server.Grant, len(privileges))
	for i, p := range privileges {
		out[i] = server.Grant{Privilege: p, Database: db, Table: table}
	}

	return out
}

// dataGrants are the privileges to insert the initial data into the database and to read
// it back.
func (r *run) dataGrants(db string) []server.Grant {
	tables := r.dataTables()
	out := make([]server.Grant, 0, 2*len(tables))
	for _, t := range tables {
		out = append(out, server.Grant{Privilege: "INSERT", Database: db, Table: t.name},
			server.Grant{Privilege: "SELECT", Database: db, Table: t.name})
	}

	return out
}

// requirements are the macros and grants of the scripts and of the state tables, and
// whether a replicated engine takes the server's defaults (usesReplicaDefaults). Of
// the statements, CREATE, DROP and INSERT give grants; ALTER is not checked (its
// privileges are per action).
func (r *run) requirements(scripts []script) server.Requirements {
	db := r.srv.Database
	t := r.e.opts.topology
	tables := r.st.Tables()
	var req server.Requirements
	if r.stateless {
		// What tells that the database is empty: without it the server leaves objects out.
		req.Grants = append(req.Grants, server.Grant{Privilege: "SHOW TABLES", Database: db})
		req.Grants = append(req.Grants, r.dataGrants(db)...)
	} else {
		if t.IsCluster() {
			req.Macros = append(req.Macros, server.MacroNames(t.Engine())...)
		}
		for _, p := range []string{"CREATE TABLE", "SELECT", "INSERT"} {
			req.Grants = append(req.Grants, server.Grant{Privilege: p, Database: db, Table: tables.Versions})
		}
		req.Grants = append(req.Grants, r.lockGrants(db, tables.Lock)...)
	}
	on := func(stmtDB string) string {
		if stmtDB == "" {
			return db
		}

		return stmtDB
	}
	req.ReplicaDefaults = usesReplicaDefaults(scripts)
	req.Replicated = t.Replicated
	for _, sc := range scripts {
		for _, s := range sqlfile.Statements(sc.sql) {
			if s.Section != sc.section {
				continue
			}
			if t.Replicated {
				r.replicatedRequirements(&req, s)
			}
			for _, lit := range sqlfile.MacroStrings(s) {
				req.Macros = append(req.Macros, server.MacroNames(lit)...)
			}
			req.Grants = append(req.Grants, statementGrants(s, on)...)
		}
	}

	return req
}

// statementGrants are the grants a statement needs: of a CREATE, a DROP, an INSERT; on
// maps the database of a name ("" unqualified) to the database of the grant.
func statementGrants(s sqlfile.Statement, on func(string) string) []server.Grant {
	var out []server.Grant
	if c, ok := sqlfile.ParseCreate(s); ok {
		out = append(out, server.Grant{Privilege: createPrivilege[c.Kind], Database: on(c.Database), Table: c.Name})
	}
	if d, ok := sqlfile.ParseDrop(s); ok {
		for _, n := range d.Names {
			out = append(out, server.Grant{Privilege: "DROP " + d.Kind, Database: on(n.Database), Table: n.Name})
		}
	}
	if ins, ok := sqlfile.ParseInsert(s); ok {
		out = append(out, server.Grant{Privilege: "INSERT", Database: on(ins.Database), Table: ins.Name})
	}

	return out
}

// replicatedRequirements adds what a Replicated database checks of a statement
// (server.Requirements): a refreshable view (with APPEND or not), Keeper arguments of a
// table unless connection.settings allow them.
func (r *run) replicatedRequirements(req *server.Requirements, s sqlfile.Statement) {
	c, ok := sqlfile.ParseCreate(s)
	if !ok {
		return
	}
	if scan := sqlfile.ScanRefs(s.Text()); scan.Refresh {
		req.RMVs = append(req.RMVs, c.Name)
		if !scan.Append {
			req.ReplaceRMVs = append(req.ReplaceRMVs, c.Name)
		}
	}
	_, allowed := r.e.opts.topology.Settings["database_replicated_allow_replicated_engine_arguments"]
	if args, ok := sqlfile.ReplicatedArgs(s); ok && args != "" && !allowed {
		req.ExplicitArgs = append(req.ExplicitArgs, c.Name)
	}
}

// usesReplicaDefaults reports whether a CREATE of the scripts has a Replicated*MergeTree
// without its Keeper arguments, which the server fills in from default_replica_path
// and default_replica_name.
func usesReplicaDefaults(scripts []script) bool {
	for _, sc := range scripts {
		for _, s := range sqlfile.Statements(sc.sql) {
			if args, ok := sqlfile.ReplicatedArgs(s); ok && args == "" && s.Section == sc.section {
				return true
			}
		}
	}

	return false
}
