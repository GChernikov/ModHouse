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

// A dump asks one question of the file an object has: does it, with the values of this run,
// describe the live object (described)? A file that does, and has a variable for each
// database of a cluster, is kept byte for byte. Another is written anew, with the variables
// of the old one that have an address (generate); one the author put where a dump writes
// none refuses it, and so does a credential in clear (docs/spec/CLI.md, "schema dump", "Run
// again").

// write returns the file and the lock entry of the object o. With a conflict (keeper) the
// result is not used: the dump is refused once every object is read.
func (p *PortableDump) write(ctx context.Context, o dumpedObject, live liveObject) (objectFile, error) {
	var err error
	if live.compared, err = p.compared(ctx, o); err != nil {
		return objectFile{}, err
	}
	found := ddl.PortableOf(o.t.Name, o.t.Engine, live.dumped, p.dbVar)
	if o.sf != nil {
		if a := clearSecrets(o.t.Engine, string(o.sf.Content)); len(a) > 0 {
			p.refuseSecret(o.t.Name, a...)

			return objectFile{}, nil
		}
	}
	out, err := p.keep(ctx, o, live)
	if err == nil && !out.kept && !out.refused {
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

// compared is the canonical DDL the files of o are compared with: the arguments of
// parameterised views as they are, unless this server hides them.
func (p *PortableDump) compared(ctx context.Context, o dumpedObject) (string, error) {
	if len(p.keeper.k.Parameterized) == 0 || p.keeper.k.HidesViewArgs(o.src) {
		return o.canonical, nil
	}
	k := *p.keeper.k
	k.Parameterized = nil

	return k.Canonical(ctx, o.src) //nolint:wrapcheck // the caller names the object
}

// clearSecrets returns the addresses of the places where text, the file of an object with
// the engine, has a credential written as it is, or a URL that may hold one.
func clearSecrets(engine, text string) []string {
	var out []string
	for a, at := range placeTexts(text) {
		if len(envsub.Scan(at)) > 0 || strings.Contains(at, "[HIDDEN]") || at == "''" {
			continue
		}
		role := sqlfile.PlaceRole(engine, a).Kind
		if role == sqlfile.RoleSecret || role == sqlfile.RoleURL && strings.ContainsAny(at, "@?") {
			out = append(out, a)
		}
	}
	slices.Sort(out)

	return out
}

// refuseSecret records a credential in the file of object.
func (p *PortableDump) refuseSecret(object string, at ...string) {
	p.keeper.conflict(object, "the file has a credential in clear (a password, a URL that may hold one): write a "+
		"variable there", at...)
}

// noValueError is a variable of a file without a value in this run.
type noValueError struct{ name string }

func (e *noValueError) Error() string { return "${" + e.name + "} has no value in this run" }

// Code is the code of the error (errcode).
func (*noValueError) Code() string { return "dump_refused" }

// keep returns the file of o as it is and its lock entry, the zero objectFile when the file
// is to be written anew.
func (p *PortableDump) keep(ctx context.Context, o dumpedObject, live liveObject) (objectFile, error) {
	if o.sf == nil {
		return objectFile{}, nil
	}
	text := string(o.sf.Content)
	if hiddenLiteral(text) || slices.ContainsFunc(sqlfile.ClusterRefs(text), func(r sqlfile.ClusterRef) bool {
		return len(envsub.Scan(r.Database)) == 0
	}) {
		return objectFile{}, nil
	}
	entry, err := p.described(ctx, text, o, live)
	if err != nil || entry == "" {
		return objectFile{}, err
	}
	// A literal the server shows hidden is a credential, wherever it stands.
	if ddl.ShowsSecret(entry, live.compared) {
		p.refuseSecret(o.t.Name, "a literal the server hides")

		return objectFile{refused: true}, nil
	}

	return objectFile{content: text, entry: p.lockEntry(entry, text), kept: true}, nil
}

// described returns the canonical DDL of text, a file of o, with its variables, when with
// the values of this run it is that of the live object; else "". A variable alone at a place
// stands for what the server shows there; any other needs a value (noValueError). The server
// formats the file with a name in no file for each variable: it gets no value.
func (p *PortableDump) described(ctx context.Context, text string, o dumpedObject, live liveObject,
) (string, error) {
	if len(sqlfile.Statements(text)) != 1 {
		return "", nil
	}
	shown, alone := placeTexts(live.dumped), make(map[string]string)
	for a, at := range withVariables(placeTexts(text)) {
		now, ok := shown[a]
		if !ok {
			return "", nil
		}
		if v, whole := wholeVariable(at); whole && v != p.dbVar {
			alone[a] = now
		}
	}
	text, berr := ddl.Bind(text, alone, false)
	if berr != nil {
		return "", berr
	}
	raw, restore, err := p.marked(sqlfile.WithoutComments(text))
	if err != nil {
		return "", err
	}
	raw, ok := ddl.BareCreate(raw, o.t.Name)
	if !ok {
		return "", nil
	}
	if ddl.WithKeeperArgs(live.dumped) != live.dumped { // left out by both
		raw = ddl.WithKeeperArgs(raw)
	}
	k := *p.keeper.k
	k.DB = marker(0)
	if live.compared != o.canonical {
		k.Parameterized = nil
	}
	entry, err := k.Canonical(ctx, raw)
	var refused *clickhouse.Exception
	switch {
	case errors.As(err, &refused) && refused.Code == syntaxError:
		return "", nil // a variable where the grammar takes no name, or no SQL of this server
	case err != nil:
		return "", err //nolint:wrapcheck // the caller names the object
	}
	entry = restore(ddl.LockDDL(entry))
	got, err := p.expand(entry)
	if err != nil {
		return "", err
	}
	// A variable in backquotes: the server quotes only the names that need it.
	got = ddl.QuotedAs(got, live.compared)
	same, guessed, err := p.keeper.k.SameIn(ctx, live.compared, p.keeper.k, got)
	if err != nil || !same || guessed {
		return "", p.keeper.e.redact.Wrap(err)
	}

	return entry, nil
}

// syntaxError is the code of a text the server cannot parse.
const syntaxError = 62

// expand returns entry with the values of this run.
func (p *PortableDump) expand(entry string) (string, error) {
	lookup := p.values(entry)
	for _, ph := range envsub.Scan(entry) {
		if _, ok := lookup(ph.Name); ph.Valid && !ok {
			return "", &noValueError{ph.Name}
		}
	}
	p.keeper.e.redact.Add(entry, lookup)
	raw, err := sqlfile.Expand(entry, lookup)

	return raw, err //nolint:wrapcheck // names the variable and line
}

// lockEntry is entry (described) as schema.lock has it: the variables alone at the places
// of text, but where canonical DDL masks the value, and no argument of a parameterised view.
func (p *PortableDump) lockEntry(entry, text string) string {
	entry = ddl.HideViewArgs(entry, "", p.keeper.k.Parameterized)
	if bound, err := ddl.Bind(entry, withVariables(placeTexts(text)), true); err == nil {
		return bound
	}

	return entry
}

// withVariables returns the texts that have a placeholder.
func withVariables(texts map[string]string) map[string]string {
	out := maps.Clone(texts)
	maps.DeleteFunc(out, func(_, text string) bool { return len(envsub.Scan(text)) == 0 })

	return out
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
	entry, err := p.described(ctx, content, o, live)
	switch {
	case err != nil:
		return objectFile{}, err
	case entry == "":
		p.keeper.conflict(object, "with the values of this run the placeholders give another object than the live one",
			templates...)

		return objectFile{}, nil
	}

	return objectFile{content: content, entry: p.lockEntry(entry, content)}, nil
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
