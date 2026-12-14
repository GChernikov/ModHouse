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

// A dump of an object that already has a schema file keeps the placeholders of
// that file (docs/spec/CLI.md, "Portable dump", "Previous files"), by the address of
// their place (sqlfile.DefinitionPlaces). Nothing is inferred from values: a literal is
// never taken for the author's intent, and what the kept placeholders claim is checked
// against the live objects (keeper).

// BindingConflictError is returned by Dump when the placeholders of the
// previous schema files do not give the live objects, or name a place the server no
// longer shows. Nothing is written.
type BindingConflictError struct {
	Conflicts []BindingConflict
}

// BindingConflict is one object and its addresses that need a decision of the author.
type BindingConflict struct {
	Object    string
	Addresses []string
	Reason    string
}

func (e *BindingConflictError) Error() string {
	var b strings.Builder
	b.WriteString("the placeholders of the previous schema files do not give the live objects; change the file " +
		"or the value of its variable:")
	for _, c := range e.Conflicts {
		b.WriteString("\n  " + c.Object + " [" + strings.Join(c.Addresses, ", ") + "]: " + c.Reason)
	}

	return b.String()
}

// Code is the code of the error (errcode).
func (*BindingConflictError) Code() string { return codeDumpRefused }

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
	conflicts []BindingConflict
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

// keep returns content and entry, the file and the lock entry the catalog gives for an
// object, with the placeholders of its previous file put back, and those by address; ok
// is false when it recorded a conflict. live is the object before the dump made variables.
// A setting or TTL whose place is gone loses its
// placeholder (RESET SETTING, REMOVE TTL); another place gone is a conflict.
func (kp *keeper) keep(ctx context.Context, name string, sf *File, live liveObject, content, entry string,
) (string, string, map[string]string, bool) {
	refuse := func(reason string, addresses ...string) (string, string, map[string]string, bool) {
		kp.conflicts = append(kp.conflicts, BindingConflict{Object: name, Addresses: addresses, Reason: reason})

		return "", "", nil, false
	}
	shown := placeTexts(content)
	bound := make(map[string]string)
	var gone []string
	for a, text := range placeTexts(string(sf.Content)) {
		now, ok := shown[a]
		switch {
		case len(envsub.Scan(text)) == 0 || ok && now == text:
		case ok:
			bound[a] = text
		case !strings.HasPrefix(a, "setting.") && a != "ttl":
			gone = append(gone, a)
		}
	}
	if len(gone) > 0 {
		slices.Sort(gone)

		return refuse("the server shows no such place", gone...)
	}
	if len(bound) == 0 {
		return content, entry, nil, true
	}
	if dbVar := kp.e.opts.dump.DatabaseVar; live.foreignDB && slices.ContainsFunc(envsub.Scan(bound[foreignPlace]),
		func(ph envsub.Placeholder) bool { return ph.Name == dbVar }) {
		return refuse("${"+dbVar+"} is the database of this server, and the source reads another one: write its "+
			"database, or a variable of its own", foreignPlace)
	}
	file, berr := ddl.Bind(content, bound, false)
	if berr != nil {
		return refuse(berr.Error(), berr.Address)
	}
	lock, berr := ddl.Bind(entry, bound, true)
	if berr != nil {
		return refuse(berr.Error(), berr.Address)
	}
	expressions := kp.observe(name, placeTexts(live.dumped), bound)
	if why, failing := kp.reproduced(ctx, live, expressions); why != "" {
		return refuse(why, failing...)
	}

	return file, lock, bound, true
}

// observe records the live values of the variables of bound, by the places of the DDL
// of the server, and returns the places bound to more than one variable alone: only an
// expression needs the values of vars to be checked.
func (kp *keeper) observe(object string, live, bound map[string]string) map[string]string {
	expressions := make(map[string]string)
	for _, a := range slices.Sorted(maps.Keys(bound)) {
		text := bound[a]
		o := observation{object: object, address: a}
		name, ok := wholeVariable(text)
		if !ok {
			expressions[a] = text
			for _, ph := range envsub.Scan(text) {
				kp.used[ph.Name] = append(kp.used[ph.Name], o)
			}

			continue
		}
		// '$${' is the server's own ${; the database variable is the dumped database.
		value, err := sqlfile.Expand(live[a], kp.e.lookup())
		if err != nil || strings.Contains(value, "[HIDDEN]") {
			continue // nothing to compare
		}
		if strings.HasPrefix(value, "'") {
			value = sqlfile.Unquote(value)
		}
		o.value = value
		kp.seen[name] = append(kp.seen[name], o)
	}

	return expressions
}

// observeOthers records the live values of the variables of the dumped objects where the
// files of the project that this dump does not write name them alone: objects of other
// modules, those a partial dump leaves. Their expressions are not checked.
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
			maps.DeleteFunc(bound, func(a, text string) bool {
				name, whole := wholeVariable(text)
				_, shown := live[a]

				return !whole || !shown || !shared[name]
			})
			kp.observe(object, live, bound)
		}
	}
}

// reproduced checks that the live object has the values the expressions give with the
// values of this run; otherwise it returns why not and the addresses that fail.
func (kp *keeper) reproduced(ctx context.Context, live liveObject, expressions map[string]string) (string, []string) {
	if len(expressions) == 0 {
		return "", nil
	}
	check := func(bound map[string]string) string {
		// The entry with the live value at every other place: the variables the dump made
		// for those need no value.
		entry, berr := ddl.Bind(live.entry, bound, true)
		if berr != nil {
			return berr.Error()
		}
		want, err := kp.e.lockDDL(ctx, kp.k, entry)
		if err != nil {
			return "cannot be compared: " + err.Error()
		}
		same, err := kp.k.Same(ctx, want, live.canonical)
		switch {
		case err != nil:
			return "cannot be compared: " + kp.e.redact.Wrap(err).Error()
		case !same:
			return "with the values of this run the placeholders give another object than the live one"
		}

		return ""
	}
	why := check(expressions)
	if why == "" {
		return "", nil
	}
	all := slices.Sorted(maps.Keys(expressions))
	failing := slices.DeleteFunc(slices.Clone(all), func(a string) bool {
		return check(map[string]string{a: expressions[a]}) == ""
	})
	if len(failing) == 0 {
		failing = all
	}

	return why, failing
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
				kp.conflicts = append(kp.conflicts, BindingConflict{
					Object: o.object, Addresses: []string{o.address},
					Reason: "${" + name + "} has another value " + where + ": one variable cannot stand for both",
				})
			}
		}
	}
	if len(kp.conflicts) == 0 {
		return nil
	}
	slices.SortStableFunc(kp.conflicts, func(a, b BindingConflict) int { return strings.Compare(a.Object, b.Object) })

	return &BindingConflictError{Conflicts: kp.conflicts}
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

// reserveNames marks as used, before any name is allocated, every variable the schema
// files of the project name: a generated name never takes one an author chose for another
// place. A variable that only vars define is not reserved: it is the value given for an
// earlier dump, and the name must come out the same.
func reserveNames(p *Project, used map[string]bool) {
	for _, m := range p.Modules {
		for _, f := range m.Schema {
			for _, ph := range envsub.Scan(string(f.Content)) {
				used[ph.Name] = true
			}
		}
	}
}
