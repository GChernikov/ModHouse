package engine

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/ClickHouse/clickhouse-go/v2"

	"github.com/gchernikov/modhouse/internal/ddl"
	"github.com/gchernikov/modhouse/internal/envsub"
	"github.com/gchernikov/modhouse/internal/sqlfile"
)

// A dump asks the server one question about the file an object has: does it, with the
// values of this run, describe the live object (describes)? A file that does is kept byte
// for byte. Another is written anew, with the variables of the old one that have an address
// (generate); one the author put where a dump writes none refuses it
// (docs/spec/CLI.md, "schema dump", "Run again").

// write returns the file and the lock entry of the object o. With a conflict (keeper) the
// result is not used: the dump is refused once every object is read.
func (p *PortableDump) write(ctx context.Context, o dumpedObject, live liveObject) (objectFile, error) {
	var err error
	if live.compared, err = p.canonical(ctx, live.dumped, o.t.Name); err != nil {
		return objectFile{}, err
	}
	kept := false
	if o.sf != nil {
		kept, err = p.describes(ctx, string(o.sf.Content), o.t.Name, live)
	}
	found := ddl.PortableOf(o.t.Name, o.t.Engine, live.dumped, p.dbVar)
	var out objectFile
	switch {
	case err != nil:
	case kept:
		out, err = p.keep(ctx, o, live, found)
	default:
		out, err = p.generate(ctx, o, live, found)
	}
	var missing *noValueError
	if errors.As(err, &missing) {
		p.keeper.conflict(o.t.Name, missing.Error()+": set it in vars, the dump cannot tell whether the file is the "+
			"live object", "${"+missing.name+"}")

		return objectFile{}, nil
	}
	if err != nil || out.content == "" {
		return objectFile{}, err
	}
	p.report(o, live, found, out)

	return out, nil
}

// noValueError is a variable of a file without a value in this run.
type noValueError struct{ name string }

func (e *noValueError) Error() string { return "${" + e.name + "} has no value in this run" }

// Code is the code of the error (errcode).
func (*noValueError) Code() string { return "dump_refused" }

// describes reports whether text, a file of the object name, is the live object: the same
// canonical DDL as what the dump would write. A variable alone at a place stands for what
// the server shows there; any other needs a value (noValueError).
func (p *PortableDump) describes(ctx context.Context, text, name string, live liveObject) (bool, error) {
	if len(sqlfile.Statements(text)) != 1 {
		return false, nil
	}
	shown, alone := placeTexts(live.dumped), make(map[string]string)
	for a, at := range placeTexts(text) {
		if len(envsub.Scan(at)) == 0 {
			continue
		}
		now, ok := shown[a]
		if !ok {
			return false, nil
		}
		if v, whole := wholeVariable(at); whole && v != p.dbVar {
			alone[a] = now
		}
	}
	text, berr := ddl.Bind(text, alone, false)
	if berr != nil {
		return false, berr
	}
	want, err := p.canonical(ctx, text, name)
	var refused *clickhouse.Exception
	switch {
	case errors.As(err, &refused) && ctx.Err() == nil, err == nil && want == "":
		return false, nil // the server does not read it as this object
	case err != nil:
		return false, err
	}
	same, guessed, err := p.keeper.k.SameIn(ctx, live.compared, p.keeper.k, want)

	return same && !guessed, p.keeper.e.redact.Wrap(err)
}

// canonical returns the canonical DDL of text, a schema file of the object name, with the
// values of this run, the arguments of parameterised views as they are; "" when text does
// not create it.
func (p *PortableDump) canonical(ctx context.Context, text, name string) (string, error) {
	raw, err := p.expand(text)
	if err != nil {
		return "", err
	}
	raw, ok := ddl.BareCreate(raw, name)
	if !ok {
		return "", nil
	}
	k := *p.keeper.k
	k.Parameterized = nil
	c, err := k.Canonical(ctx, raw)

	return c, p.keeper.e.redact.Wrap(err)
}

// expand returns text without comments, with the values of this run.
func (p *PortableDump) expand(text string) (string, error) {
	text = sqlfile.WithoutComments(text)
	lookup := p.values(text)
	for _, ph := range envsub.Scan(text) {
		if _, ok := lookup(ph.Name); ph.Valid && !ok {
			return "", &noValueError{ph.Name}
		}
	}
	p.keeper.e.redact.Add(text, lookup)
	raw, err := sqlfile.Expand(text, lookup)

	return raw, err //nolint:wrapcheck // names the variable and line
}

// keep returns the file of o as it is, and its lock entry.
func (p *PortableDump) keep(ctx context.Context, o dumpedObject, live liveObject, found ddl.Portable,
) (objectFile, error) {
	text := string(o.sf.Content)
	bound := withVariables(placeTexts(text))
	if len(p.byAuthor(o.t.Name, text)) > 0 {
		var err error
		if live.entry, err = p.entryOf(ctx, o, text, live); err != nil || live.entry == "" {
			return objectFile{}, err
		}
	}
	written := placeTexts(text)
	for _, pl := range found.Places {
		if at, ok := written[pl.Address]; ok && pl.Required && len(envsub.Scan(at)) == 0 {
			bound[pl.Address] = ddl.PasswordPlaceholder // a credential written as it is: not in the lock
		}
	}
	entry, ok := p.bindEntry(o.t.Name, live.entry, bound, sqlfile.ClusterRefs(text))
	if !ok {
		return objectFile{}, nil
	}

	return objectFile{content: text, entry: entry, kept: true}, nil
}

// withVariables returns the texts that have a placeholder.
func withVariables(texts map[string]string) map[string]string {
	out := maps.Clone(texts)
	maps.DeleteFunc(out, func(_, text string) bool { return len(envsub.Scan(text)) == 0 })

	return out
}

// bindEntry returns entry with the placeholders of the file; false: a conflict.
func (p *PortableDump) bindEntry(object, entry string, bound map[string]string, refs []sqlfile.ClusterRef,
) (string, bool) {
	entry, berr := ddl.Bind(entry, bound, true)
	if berr != nil {
		p.keeper.conflict(object, berr.Error(), berr.Address)

		return "", false
	}
	entry, ok := sqlfile.BindClusterRefs(entry, refs)
	if !ok {
		p.keeper.conflict(object, "the server hides a cluster() in the argument of a parameterised view: the dump "+
			"cannot write its database; read it in a view of its own", "cluster")
	}

	return entry, ok
}

// entryOf returns the lock entry of text, the file of o, which has variables where a dump
// writes none: its canonical DDL with them, the live text at its places. The server formats
// it with a name in no file for each.
func (p *PortableDump) entryOf(ctx context.Context, o dumpedObject, text string, live liveObject) (string, error) {
	shown, bound := placeTexts(live.dumped), withVariables(placeTexts(text))
	for a := range bound {
		bound[a] = shown[a] // described: the server shows each
	}
	text, berr := ddl.Bind(text, bound, false)
	if berr != nil {
		return "", berr
	}
	raw, restore, err := p.marked(sqlfile.WithoutComments(text))
	if err != nil {
		return "", err
	}
	raw, _ = ddl.BareCreate(raw, o.t.Name)
	k := *p.keeper.k
	k.DB = marker(0)
	entry, err := k.Canonical(ctx, ddl.WithKeeperArgs(raw))
	same := false
	if err == nil {
		entry = restore(ddl.LockDDL(entry))
		same, err = p.locks(ctx, entry, live)
	}
	var refused *clickhouse.Exception // a variable where the grammar takes no name
	if err != nil && (ctx.Err() != nil || !errors.As(err, &refused)) {
		return "", p.keeper.e.redact.Wrap(err)
	}
	if !same {
		p.keeper.conflict(o.t.Name, "the dump cannot write the variables of the file into schema.lock: write the SQL "+
			"as the server shows it", p.byAuthor(o.t.Name, string(o.sf.Content))...)

		return "", nil
	}

	return entry, nil
}

// locks reports whether entry, with the values of this run, is the live object, as adopt
// compares them.
func (p *PortableDump) locks(ctx context.Context, entry string, live liveObject) (bool, error) {
	raw, err := p.expand(entry)
	if err != nil {
		return false, err
	}
	got, err := p.keeper.k.Canonical(ctx, raw)
	if err != nil {
		return false, err //nolint:wrapcheck // the caller names the object
	}

	return p.keeper.k.Same(ctx, got, live.canonical) //nolint:wrapcheck // the caller names the object
}

// marker stands for variable n of a file while the server formats it: a name that is in no
// file, the same in a literal and outside.
func marker(n int) string { return fmt.Sprintf("modhouse_variable_%d_end", n) }

// marked returns text with a marker for each variable, 0 for the database variable, and the
// function that puts the variables back. A name that text has in backquotes gets them
// again: the server drops those a marker does not need.
func (p *PortableDump) marked(text string) (string, func(string) string, error) {
	order := []string{p.dbVar}
	for _, ph := range envsub.Scan(text) {
		if !slices.Contains(order, ph.Name) {
			order = append(order, ph.Name)
		}
	}
	pairs := make([]string, 0, 2*len(order))
	quoted := map[string]bool{}
	for n, name := range order {
		pairs = append(pairs, marker(n), "${"+name+"}")
		quoted[marker(n)] = strings.Contains(text, "`${"+name+"}`")
	}
	restore := func(entry string) string {
		var b strings.Builder
		at := 0
		for _, t := range sqlfile.Lex(entry) {
			if t.Kind == sqlfile.Word && quoted[t.Text] {
				b.WriteString(entry[at:t.Off] + "`" + t.Text + "`")
				at = t.End
			}
		}

		return strings.NewReplacer(pairs...).Replace(b.String() + entry[at:])
	}
	raw, err := sqlfile.Expand(text, func(name string) (string, bool) {
		return marker(slices.Index(order, name)), true
	})

	return raw, restore, err //nolint:wrapcheck // the caller names the object
}

// byAuthor returns the variables of text, a file of object, that stand where a dump writes
// none: not at a place, not in a cluster reference, not in a comment. The database variable
// is one when the dump of the same SQL leaves the name of the database there.
func (p *PortableDump) byAuthor(object, text string) []string {
	bound := make(map[string]string)
	for a, pl := range sqlfile.DefinitionPlaces(sqlfile.Statements(text)[0]) {
		if len(envsub.Scan(text[pl.Off:pl.End])) > 0 {
			bound[a] = "'x'"
		}
	}
	if b, err := ddl.Bind(text, bound, false); err == nil {
		text = b
	}
	refs := sqlfile.ClusterRefs(text)
	for i := range refs {
		refs[i].Cluster, refs[i].Database = "x", "x"
	}
	text, _ = sqlfile.BindClusterRefs(text, refs) // as many as it has
	text = sqlfile.WithoutComments(text)
	var out []string
	for _, ph := range envsub.Scan(text) {
		if ph.Name != p.dbVar && !slices.Contains(out, "${"+ph.Name+"}") {
			out = append(out, "${"+ph.Name+"}")
		}
	}
	raw, err := sqlfile.Expand(text, func(name string) (string, bool) {
		if name == p.dbVar {
			return marker(0), true
		}

		return "x", true
	})
	if err != nil || strings.Contains(ddl.Transform(raw, ddl.TransformOptions{
		DB: marker(0), Objects: p.objects, DatabaseVar: p.dbVar, Name: object,
		ReplicatedArgs: p.keeper.e.opts.dump.ReplicatedArgs,
	}), marker(0)) {
		out = append(out, "${"+p.dbVar+"}")
	}

	return out
}

// generate returns the file and the lock entry of o anew: the DDL of the server with the
// variables of the previous file that have an address, the other places that name the
// environment as variables of their own. A file that is not the live object with the values
// of this run is a conflict.
func (p *PortableDump) generate(ctx context.Context, o dumpedObject, live liveObject, found ddl.Portable,
) (objectFile, error) {
	object, previous := o.t.Name, ""
	if o.sf != nil {
		previous = string(o.sf.Content)
	}
	conflicts := len(p.keeper.conflicts)
	bound := p.carried(object, previous, live)
	templates := slices.DeleteFunc(slices.Sorted(maps.Keys(bound)), func(a string) bool {
		name, whole := wholeVariable(bound[a])

		return whole && name != p.dbVar // it stands for the live value
	})
	p.ownVariables(object, found, bound)
	refs := p.clusterRefs(object, previous, live.dumped)
	if len(p.keeper.conflicts) > conflicts {
		return objectFile{}, nil
	}
	content, berr := ddl.Bind(live.dumped, bound, false)
	if berr != nil {
		return objectFile{}, berr
	}
	content, _ = sqlfile.BindClusterRefs(content, refs) // as many as it has
	entry, ok := p.bindEntry(object, live.entry, bound, refs)
	if !ok {
		return objectFile{}, nil
	}
	same, err := p.describes(ctx, content, object, live)
	switch {
	case err != nil:
		return objectFile{}, err
	case !same:
		p.keeper.conflict(object, "with the values of this run the placeholders give another object than the live one",
			templates...)

		return objectFile{}, nil
	}

	return objectFile{content: content, entry: entry}, nil
}

// carried returns the texts of the previous file of object to put back, by address. A
// variable without one is a conflict.
func (p *PortableDump) carried(object, previous string, live liveObject) map[string]string {
	if len(sqlfile.Statements(previous)) == 0 {
		return map[string]string{}
	}
	if lost := p.byAuthor(object, previous); len(lost) > 0 {
		p.keeper.conflict(object, "the object is not the one of the file any more, and the dump does not know where "+
			"these variables stand now: write the SQL the server shows into the file, with them, or delete the file "+
			"to dump the object anew", lost...)
	}

	return p.keeper.previous(object, previous, live)
}

// ownVariables adds the variables of the dump for the places of found that bound lacks.
func (p *PortableDump) ownVariables(object string, found ddl.Portable, bound map[string]string) {
	for _, pl := range found.Places {
		if _, kept := bound[pl.Address]; kept || p.sourceDatabase(pl) {
			continue
		}
		name, free := p.name(object, pl.Address)
		switch {
		case !free:
		case pl.Quoted:
			bound[pl.Address] = "'${" + name + "}'"
		default:
			bound[pl.Address] = "${" + name + "}"
		}
	}
}

// sourceDatabase reports whether pl is the dumped database as the DB of a dictionary, and
// there is no database variable: the dump is refused (local) or the name kept (another
// server).
func (p *PortableDump) sourceDatabase(pl ddl.PortablePlace) bool {
	return p.dbVar == "" && pl.Address == "source.db" && pl.Value == p.db
}

// report records what the file of o names: its variables, with the values the live object
// has for them, what the environment must have and what the dump does not know.
func (p *PortableDump) report(o dumpedObject, live liveObject, found ddl.Portable, out objectFile) {
	object := o.t.Name
	shown, texts := placeTexts(live.dumped), placeTexts(out.content)
	required := make(map[string]bool)
	for _, pl := range found.Places {
		required[pl.Address] = pl.Required
	}
	for _, a := range slices.Sorted(maps.Keys(texts)) {
		if len(envsub.Scan(texts[a])) > 0 && texts[a] != shown[a] {
			p.variables(object, a, texts[a], shown[a], required[a])
		}
	}
	p.Dependencies = append(p.Dependencies, found.Dependencies...)
	p.reportClusters(object, live.dumped, out.content)
	for _, db := range ddl.OtherDatabases(out.content, p.db) {
		p.dependsOn("database", db, object)
	}
	for _, name := range p.byAuthor(object, out.content) {
		p.keeper.uses(strings.Trim(name, "${}"), observation{object: object})
	}
	if reason := ddl.CheckByHand(out.content, p.db); found.Unclassified || reason != "" {
		p.Unclassified = append(p.Unclassified, Unclassified{Object: object, Engine: o.t.Engine, Reason: reason})
	}
	if hiddenLiteral(out.content) {
		p.hidden = append(p.hidden, object)
	}
	if p.dbVar == "" && ddl.NamesDatabase(out.content, p.db, p.keeper.k.Objects, object) {
		p.dbNamed = append(p.dbNamed, object)
	}
	if o.sf != nil && !out.kept {
		p.reportDropped(object, string(o.sf.Content), out.content)
	}
}

// reportDropped records the variables of the previous file that content lacks. The database
// variable is no loss: it is written again where the SQL names the database.
func (p *PortableDump) reportDropped(object, previous, content string) {
	for _, name := range droppedVars(previous, content) {
		if name != p.dbVar {
			p.Dropped = append(p.Dropped, Dropped{Name: name, Object: object})
		}
	}
}

// variables records the variables of text, what the file has at place for the live text.
func (p *PortableDump) variables(object, place, text, live string, required bool) {
	b := p.keeper.observe(object, place, text, live)
	for _, ph := range envsub.Scan(text) {
		v := Variable{Name: ph.Name, Object: object, Place: place, Required: b.alone && required}
		if !v.Required {
			v.Value = b.value
		}
		if ph.Name != p.dbVar && !slices.Contains(p.Variables, v) {
			p.Variables = append(p.Variables, v)
		}
	}
}

// dependsOn records what an object names as it is.
func (p *PortableDump) dependsOn(kind, name, object string) {
	d := ddl.Dependency{Kind: kind, Name: name, Object: object}
	if !slices.Contains(p.Dependencies, d) {
		p.Dependencies = append(p.Dependencies, d)
	}
}
