package engine

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/ClickHouse/clickhouse-go/v2"

	"github.com/gchernikov/modhouse/internal/ddl"
	"github.com/gchernikov/modhouse/internal/envsub"
	"github.com/gchernikov/modhouse/internal/errcode"
	"github.com/gchernikov/modhouse/internal/sqlfile"
)

// The dump keeps the name of the dumped database where it may be data or belong to another
// server (ddl.KeptDatabaseName), and the author writes the database variable there. A query
// has no places to keep it by (keeper), so the next dump asks the server: where the
// previous file, with the values of this run, is the live object, the dump is made of that
// file, its variables kept. What is written is compared with the live object again.

// marker stands for variable n of a file while the server formats it: a name that is in no
// file, the same in a literal and outside.
func marker(n int) string { return fmt.Sprintf("modhouse_variable_%d_end", n) }

// withDatabase returns live, the object o, with the database variable (and the others)
// where the author wrote it in the previous file and a dump of the server cannot. When the
// server does not confirm that the file is the object, and the object has the name of the
// dumped database, it records a conflict: the dump does not guess which names are the
// variable.
func (p *PortableDump) withDatabase(ctx context.Context, facts *dumpFacts, o dumpedObject, live liveObject,
) (liveObject, error) {
	// Nothing to lose where the object does not have the name. An argument the server
	// hides cannot be compared: the dump is refused for it (refused).
	if o.sf == nil || p.dbVar == "" || !ddl.HasName(live.dumped, p.db) || p.keeper.k.HidesViewArgs(o.src) {
		return live, nil
	}
	text := p.clusters.literal(o.t.Name, authored(string(o.sf.Content), live.dumped), live.dumped)
	if !p.byHand(text) {
		return live, nil
	}
	out, err := p.fromFile(ctx, facts, o, text, live.canonical)
	var refused *clickhouse.Exception
	switch {
	case err == nil:
		return out, nil
	case ctx.Err() != nil, !errors.As(err, &refused) && !errors.Is(err, errNotTheFile):
		return liveObject{}, err
	}
	p.keeper.conflict(o.t.Name, "the file has the database variable where a dump writes "+p.db+", and it is not kept: "+
		p.keeper.e.redact.Wrap(err).Error()+"; write the SQL the server shows into the file, with the variable where "+
		"it names this database, or delete the file to dump the object anew", "${"+p.dbVar+"}")

	return live, nil
}

// errNotTheFile: the server does not confirm that a file is the live object.
var errNotTheFile = errcode.New("dump_refused",
	"the file is not the object the server shows, or written in another way")

// authored returns content with the values of dumped at its places: those are kept by their
// address (keeper).
func authored(content, dumped string) string {
	bound, now := placeTexts(content), placeTexts(dumped)
	for a := range bound {
		if text, ok := now[a]; ok {
			bound[a] = text
		} else {
			delete(bound, a)
		}
	}
	if text, err := ddl.Bind(content, bound, false); err == nil {
		return text
	}

	return content
}

// byHand reports whether text has the database variable at a place where a dump of the
// same SQL has the name of the database.
func (p *PortableDump) byHand(text string) bool {
	file := func(db string) string {
		raw, restore, err := p.marked(text, db)
		if err != nil {
			return ""
		}

		return restore(ddl.Transform(raw, ddl.TransformOptions{
			DB: db, Objects: p.keeper.k.Objects, DatabaseVar: p.dbVar,
		}))
	}

	return file(p.db) != file(marker(0))
}

// marked returns text with db for the database variable and a marker for each other one,
// and the function that puts the variables back. A name that text has in backquotes gets
// them again: the server drops those a marker does not need.
func (p *PortableDump) marked(text, db string) (string, func(string) string, error) {
	names := map[string]string{p.dbVar: db}
	order := []string{p.dbVar}
	for _, ph := range envsub.Scan(text) {
		if _, ok := names[ph.Name]; !ok {
			names[ph.Name] = marker(len(names))
			order = append(order, ph.Name)
		}
	}
	pairs := make([]string, 0, 2*len(order))
	quoted := map[string]bool{}
	for n, name := range order {
		pairs = append(pairs, marker(n), "${"+name+"}")
		quoted[marker(n)] = strings.Contains(text, "`${"+name+"}`")
	}
	variables := strings.NewReplacer(pairs...)
	restore := func(file string) string {
		var b strings.Builder
		at := 0
		for _, t := range sqlfile.Lex(file) {
			if t.Kind == sqlfile.Word && quoted[t.Text] {
				b.WriteString(file[at:t.Off] + "`" + t.Text + "`")
				at = t.End
			}
		}

		return variables.Replace(b.String() + file[at:])
	}
	raw, err := sqlfile.Expand(text, func(name string) (string, bool) { return names[name], true })

	return raw, restore, err //nolint:wrapcheck // the caller names the object
}

// fromFile is the file and the lock entry the dump makes of text, the previous file of o,
// with its variables. Both are the live object with the values of this run, else the error
// is errNotTheFile, or that of the server.
func (p *PortableDump) fromFile(ctx context.Context, facts *dumpFacts, o dumpedObject, text, canonical string,
) (liveObject, error) {
	if err := p.describes(ctx, text, o); err != nil {
		return liveObject{}, err
	}
	raw, variables, err := p.marked(text, marker(0))
	if err != nil {
		return liveObject{}, err
	}
	raw, ok := ddl.BareCreate(raw, o.t.Name)
	if !ok {
		return liveObject{}, errNotTheFile
	}
	k := *facts.k
	k.DB = marker(0)
	in := *facts
	in.k = &k
	file, err := p.keeper.e.serverFile(ctx, &in, o.t.Name, raw, o.cluster, nil)
	if err != nil {
		return liveObject{}, err
	}
	entry, err := k.Canonical(ctx, raw)
	if err != nil {
		return liveObject{}, err //nolint:wrapcheck // the caller names the object
	}
	out := liveObject{
		dumped: variables(file), entry: variables(ddl.LockDDL(entry)), canonical: canonical,
	}
	if err := p.describes(ctx, out.dumped, o); err != nil {
		return liveObject{}, err
	}
	locked, err := p.keeper.e.lockDDL(ctx, p.keeper.k, out.entry)
	if err != nil {
		return liveObject{}, err
	}
	if same, err := p.keeper.k.Same(ctx, locked, canonical); err != nil || !same {
		return liveObject{}, errors.Join(err, errNotTheFile)
	}

	return out, nil
}

// describes returns nil when text with the values of this run is the live object o: the
// same canonical DDL, the arguments of parameterised views compared too.
func (p *PortableDump) describes(ctx context.Context, text string, o dumpedObject) error {
	lookup := p.keeper.e.lookup()
	for _, ph := range envsub.Scan(text) {
		if _, ok := lookup(ph.Name); !ok {
			return fmt.Errorf("%w: ${%s} has no value in this run", errNotTheFile, ph.Name)
		}
	}
	p.keeper.e.redact.Add(text, lookup)
	raw, err := sqlfile.Expand(text, lookup)
	if err != nil {
		return err //nolint:wrapcheck // the caller names the object
	}
	raw, ok := ddl.BareCreate(raw, o.t.Name)
	if !ok {
		return errNotTheFile
	}
	k := *p.keeper.k
	k.Parameterized = nil
	want, err := k.Canonical(ctx, raw)
	if err != nil {
		return err //nolint:wrapcheck // the caller names the object
	}
	got, err := k.Canonical(ctx, o.src)
	if err != nil {
		return err //nolint:wrapcheck // the caller names the object
	}
	if same, _, err := k.SameIn(ctx, want, &k, got); err != nil || !same {
		return errors.Join(err, errNotTheFile)
	}

	return nil
}
