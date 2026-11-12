package modhouse

import (
	"context"
	"strings"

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

// scripts returns the SQL the plan executes.
func (p *Plan) scripts() []script {
	var out []script
	for _, mp := range p.Modules {
		out = append(out, fileScripts(mp.Schema)...)
		for _, m := range mp.Migrations {
			if m.Step == StepExecute {
				out = append(out, script{m.SQL, sqlfile.Up})
			}
		}
		out = append(out, repeatableScripts(mp.Repeatables)...)
	}
	if p.Tail != nil {
		out = append(out, fileScripts(p.Tail.Objects)...)
		out = append(out, repeatableScripts(p.Tail.Repeatables)...)
	}

	return out
}

func fileScripts(fps []*FilePlan) []script {
	var out []script
	for _, f := range fps {
		if !f.Skipped {
			out = append(out, script{f.SQL, sqlfile.Up})
		}
	}

	return out
}

func repeatableScripts(rps []*RepeatablePlan) []script {
	var out []script
	for _, rp := range rps {
		if rp.Step == StepExecute {
			out = append(out, script{rp.SQL, sqlfile.Up})
		}
	}

	return out
}

// preflight checks the server before anything of the scripts is applied
// (server.Preflight): the macros and grants they and the state tables need.
func (r *run) preflight(ctx context.Context, scripts []script, externals map[string]string) error {
	req := r.requirements(scripts)
	req.Objects = externals

	return server.Preflight(ctx, r.e.db, r.srv, req)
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

// requirements are the macros and grants of the scripts and of the state tables, and
// whether a replicated engine takes the server's defaults (usesReplicaDefaults). Of
// the statements, CREATE, DROP and INSERT give grants; ALTER is not checked (its
// privileges are per action).
func (r *run) requirements(scripts []script) server.Requirements {
	db := r.srv.Database
	t := r.e.opts.topology
	tables := r.st.Tables()
	var req server.Requirements
	if t.IsCluster() {
		req.Macros = append(req.Macros, server.MacroNames(t.Engine())...)
	}
	for _, name := range []string{tables.Versions, tables.Repeatables} {
		for _, p := range []string{"CREATE TABLE", "SELECT", "INSERT"} {
			req.Grants = append(req.Grants, server.Grant{Privilege: p, Database: db, Table: name})
		}
	}
	if r.lockEnabled() {
		for _, p := range []string{"CREATE TABLE", "SELECT", "INSERT", "ALTER UPDATE", "ALTER DELETE"} {
			req.Grants = append(req.Grants, server.Grant{Privilege: p, Database: db, Table: tables.Lock})
		}
	}
	on := func(stmtDB string) string {
		if stmtDB == "" {
			return db
		}

		return stmtDB
	}
	req.ReplicaDefaults = usesReplicaDefaults(scripts)
	for _, sc := range scripts {
		for _, s := range sqlfile.Statements(sc.sql) {
			if s.Section != sc.section {
				continue
			}
			for _, lit := range sqlfile.MacroStrings(s) {
				req.Macros = append(req.Macros, server.MacroNames(lit)...)
			}
			if c, ok := sqlfile.ParseCreate(s); ok {
				req.Grants = append(req.Grants, server.Grant{
					Privilege: createPrivilege[c.Kind], Database: on(c.Database), Table: c.Name,
				})
			}
			if d, ok := sqlfile.ParseDrop(s); ok {
				req.Grants = append(req.Grants, server.Grant{
					Privilege: "DROP " + d.Kind, Database: on(d.Database), Table: d.Name,
				})
			}
			if ins, ok := sqlfile.ParseInsert(s); ok {
				req.Grants = append(req.Grants, server.Grant{
					Privilege: "INSERT", Database: on(ins.Database), Table: ins.Name,
				})
			}
		}
	}

	return req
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
