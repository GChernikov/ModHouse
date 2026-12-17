package engine

import (
	"context"
	"maps"
	"slices"
	"strings"

	"github.com/gchernikov/modhouse/internal/ddl"
	"github.com/gchernikov/modhouse/internal/envsub"
	"github.com/gchernikov/modhouse/internal/project"
	"github.com/gchernikov/modhouse/internal/sqlfile"
)

// The file a dump writes anew for an object keeps the placeholders of its previous file
// (docs/spec/CLI.md, "schema dump", "Run again"), by the address of their place
// (sqlfile.DefinitionPlaces). Nothing is inferred from values: what the kept placeholders
// claim is checked against the live objects (keeper).

// bindingConflict is one object and its addresses that need a decision of the author: the
// placeholders of its previous file do not give the live object, or name a place the
// server no longer shows.
type bindingConflict struct {
	object    string
	addresses []string
	reason    string
}

// keeper keeps the placeholders of the previous files through one dump.
type keeper struct {
	// e has the database variable set to the dumped database.
	e *Engine
	k *ddl.Canonicalizer
	// seen are the live values of every variable that stands alone at a place;
	// used are the variables of expressions, checked with the values of vars.
	seen map[string][]observation
	used map[string][]observation
	// conflicts found so far; with any, the dump writes nothing.
	conflicts []bindingConflict
}

// observation is a place where a variable stands, with the live value there.
type observation struct {
	object, address, value string
}

func (e *Engine) newKeeper(ctx context.Context, k *ddl.Canonicalizer) (*keeper, error) {
	own, err := e.ForScratch(ctx)
	if err != nil {
		return nil, err
	}

	return &keeper{e: own, k: k, seen: map[string][]observation{}, used: map[string][]observation{}}, nil
}

// placeTexts returns the text of each effective place of the first statement of content,
// by address; on_cluster is topology, no part of the object.
func placeTexts(content string) map[string]string {
	out := make(map[string]string)
	if sts := sqlfile.Statements(content); len(sts) > 0 {
		for a, p := range sqlfile.DefinitionPlaces(sts[0]) {
			if a != "on_cluster" {
				out[a] = content[p.Off:p.End]
			}
		}
	}

	return out
}

// wholeVariable returns the variable when the text of a place is one placeholder and
// nothing else ('${X}' or ${X}): the live value there is the value of X.
func wholeVariable(text string) (string, bool) {
	t := strings.Trim(text, "'")
	phs := envsub.Scan(t)
	if len(phs) != 1 || t != "${"+phs[0].Name+"}" {
		return "", false
	}

	return phs[0].Name, true
}

// binding is a text with placeholders at a place.
type binding struct {
	// alone: the text is one variable, and value what the live object has there ("" when
	// the server hides it); else it is an expression.
	alone bool
	value string
}

// previous returns the placeholders of the previous file content of an object to put back,
// by address. A setting or TTL whose place is gone loses its placeholder (RESET SETTING,
// REMOVE TTL); another place gone is a conflict.
func (kp *keeper) previous(name, content string, live liveObject) map[string]string {
	shown := placeTexts(live.dumped)
	out := withVariables(placeTexts(content))
	var gone []string
	for a := range out {
		if _, ok := shown[a]; ok {
			continue
		}
		delete(out, a)
		if !strings.HasPrefix(a, "setting.") && a != "ttl" {
			gone = append(gone, a)
		}
	}
	if len(gone) > 0 {
		slices.Sort(gone)
		kp.conflict(name, "the server shows no such place", gone...)
	}

	return out
}

// conflict records that the placeholders of an object at addresses need a decision.
func (kp *keeper) conflict(object, reason string, addresses ...string) {
	kp.conflicts = append(kp.conflicts, bindingConflict{object, addresses, reason})
}

// uses records a variable that gives its value in this run at o.
func (kp *keeper) uses(name string, o observation) { kp.used[name] = append(kp.used[name], o) }

// observe records the variables of text, what a file has at a place of object, with live,
// the text of the server there.
func (kp *keeper) observe(object, address, text, live string) binding {
	o := observation{object: object, address: address}
	name, alone := wholeVariable(text)
	if !alone {
		for _, ph := range envsub.Scan(text) {
			kp.uses(ph.Name, o)
		}

		return binding{}
	}
	// '$${' is the server's own ${; the database variable is the dumped database.
	value, err := sqlfile.Expand(live, kp.e.lookup())
	if err != nil || strings.Contains(value, "[HIDDEN]") {
		return binding{alone: true} // nothing to compare
	}
	if strings.HasPrefix(value, "'") {
		value = sqlfile.Unquote(value)
	}
	o.value = value
	kp.seen[name] = append(kp.seen[name], o)

	return binding{alone: true, value: value}
}

// observeOthers records the live values of the variables of the dumped objects where the
// files of the project that this dump does not write name them alone: objects of other
// modules. Their expressions are not checked.
func (kp *keeper) observeOthers(p *Project, g *ddl.Graph, dumped map[string]project.LockObject) {
	shared := make(map[string]bool)
	for _, names := range []map[string][]observation{kp.seen, kp.used} {
		for name := range names {
			shared[name] = name != kp.e.opts.dump.DatabaseVar
		}
	}
	for _, m := range p.Modules {
		files := schemaObjects(m)
		for _, object := range slices.Sorted(maps.Keys(files)) {
			o := g.Objects[object]
			if _, ok := dumped[object]; ok || o == nil {
				continue
			}
			live := placeTexts(ddl.LockDDL(o.Create))
			bound := placeTexts(string(files[object].Content))
			for _, a := range slices.Sorted(maps.Keys(bound)) {
				now, shown := live[a]
				if name, alone := wholeVariable(bound[a]); shown && alone && shared[name] {
					kp.observe(object, a, bound[a], now)
				}
			}
			kp.othersClusters(object, string(files[object].Content), ddl.LockDDL(o.Create), shared)
		}
	}
}

// othersClusters checks the shared variables of content, the file of an object this dump
// does not write, for the databases it reads through a cluster: with their values, live
// reads each table there.
func (kp *keeper) othersClusters(object, content, live string, shared map[string]bool) {
	run := kp.e.lookup()
	lookup := func(name string) (string, bool) {
		if v, ok := run(name); ok || len(kp.seen[name]) == 0 {
			return v, ok
		}

		return kp.seen[name][0].value, true
	}
	now := sqlfile.ClusterRefs(live)
	for _, was := range sqlfile.ClusterRefs(content) {
		names := envsub.Scan(was.Database)
		sameTable := func(r sqlfile.ClusterRef) bool { return sameName(was.Table, r.Table, lookup) }
		if !slices.ContainsFunc(names, func(ph envsub.Placeholder) bool { return shared[ph.Name] }) ||
			!slices.ContainsFunc(now, sameTable) ||
			slices.ContainsFunc(now, func(r sqlfile.ClusterRef) bool {
				return sameTable(r) && sameName(was.Database, r.Database, lookup)
			}) {
			continue
		}
		kp.conflict(object, was.Database+" has another value here: one variable cannot stand for both",
			"cluster."+was.Cluster+"."+was.Table)
	}
}

// finish returns the conflicts of the dump, with those between objects: a variable has
// one value, so the live values at all its places must agree, also with the value of
// vars its expressions were checked with and with the dumped database.
func (kp *keeper) finish() error {
	lookup := kp.e.lookup()
	for _, name := range slices.Sorted(maps.Keys(kp.seen)) {
		all := kp.seen[name]
		want, where := all[0].value, "at "+all[0].object+" "+all[0].address
		if v, ok := lookup(name); ok && (len(kp.used[name]) > 0 || !kp.e.isVar(envsub.Placeholder{Name: name})) {
			want, where = v, "in this run"
		}
		for _, o := range all {
			if o.value != want {
				kp.conflict(o.object, "${"+name+"} has another value "+where+": one variable cannot stand for both",
					o.address)
			}
		}
	}
	if len(kp.conflicts) == 0 {
		return nil
	}
	slices.SortStableFunc(kp.conflicts, func(a, b bindingConflict) int { return strings.Compare(a.object, b.object) })
	var b strings.Builder
	for _, c := range kp.conflicts {
		b.WriteString("\n  " + c.object + " [" + strings.Join(c.addresses, ", ") + "]: " + c.reason)
	}

	return refuseDump("the placeholders of the previous schema files do not give the live objects; change the file "+
		"or the value of its variable:%s", b.String())
}

// droppedVars returns the variables that stand at fewer places in content than in the
// previous file: their place is gone, or the dump writes no placeholder there (the query
// of a view, a comment).
func droppedVars(previous, content string) []string {
	count := func(src string) map[string]int {
		out := make(map[string]int)
		for _, ph := range envsub.Scan(src) {
			out[ph.Name]++
		}
		if sts := sqlfile.Statements(src); len(sts) > 0 {
			if p, ok := sqlfile.DefinitionPlaces(sts[0])["on_cluster"]; ok {
				for _, ph := range envsub.Scan(src[p.Off:p.End]) {
					out[ph.Name]--
				}
			}
		}

		return out
	}
	now := count(content)
	var out []string
	for name, n := range count(previous) {
		if n > now[name] {
			out = append(out, name)
		}
	}
	slices.Sort(out)

	return out
}
