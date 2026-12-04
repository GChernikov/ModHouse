package engine

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"

	"github.com/gchernikov/modhouse/internal/ddl"
	"github.com/gchernikov/modhouse/internal/envsub"
	"github.com/gchernikov/modhouse/internal/sqlfile"
)

// CheckViewArgs compares the arguments of the calls of parameterised views of the objects
// Diff matched with those arguments hidden (DiffReport.HiddenViewArgs: 26.11+ shows every value
// '[HIDDEN]') by the statements that defined each object in the histories of the installs
// of source (src) and of the target (tgt), recorded by RecordHistory (docs/spec/
// SCHEMA_REFRESH.md, "The arguments of parameterised views"): each definition, its
// placeholders expanded with the values of e and the database variable set to the current
// database of source, is formatted by the server of source (formatQuery shows the values)
// and its arguments are compared (ddl.ViewArgValues), so a difference of formatting or of
// comments is none. An object whose arguments differ goes into Different, and so does one
// whose definition on either side is no full CREATE left unaltered (ALTER … MODIFY QUERY,
// ATTACH, CREATE … AS): no statement tells its arguments. HiddenViewArgs is emptied.
func (e *Engine) CheckViewArgs(ctx context.Context, rep *DiffReport, source *sql.DB, src, tgt []sqlfile.Script,
) error {
	if len(rep.HiddenViewArgs) == 0 {
		return nil
	}
	db, err := ddl.CurrentDatabase(ctx, source)
	if err != nil {
		return err
	}
	opts := e.opts
	if v := opts.dump.DatabaseVar; v != "" {
		opts.vars = overrideVar{VarSource: opts.vars, name: v, value: db}
	}
	c := &argsChecker{conn: source, db: db, params: rep.params, lookup: (&Engine{opts: opts}).lookup()}
	hs, ht := sqlfile.History(src), sqlfile.History(tgt)
	for _, name := range rep.HiddenViewArgs {
		a, why, err := c.args(ctx, hs, src, name)
		if err != nil {
			return err
		}
		b, whyT, err := c.args(ctx, ht, tgt, name)
		if err != nil {
			return err
		}
		switch {
		case why != "" || whyT != "":
			rep.Matching--
			rep.Different = append(rep.Different, DDLDiff{Object: name, Diff: strings.TrimSpace(why + "\n" + whyT)})
		case !slices.Equal(a.values, b.values):
			rep.Matching--
			diff := ddl.LineDiff(strings.Join(a.values, "\n"), strings.Join(b.values, "\n"))
			rep.Different = append(rep.Different, DDLDiff{
				Object: name, Source: a.ddl, Target: b.ddl,
				Diff: "the arguments of the parameterised views it calls, which the server hides, as the statements " +
					"that defined it pass them:\n" + diff,
			})
		}
	}
	rep.HiddenViewArgs = []string{}

	return nil
}

// argsChecker reads the arguments of parameterised views from the definitions of a
// history (CheckViewArgs).
type argsChecker struct {
	conn   *sql.DB
	db     string
	params map[string]bool
	lookup envsub.Lookup
}

// definedArgs is a definition formatted by the server and its arguments.
type definedArgs struct {
	ddl    string
	values []string
}

// args returns the arguments of the parameterised views the definition of the object in
// the history passes, or why it cannot tell them.
func (c *argsChecker) args(ctx context.Context, h *sqlfile.Trace, scripts []sqlfile.Script, name string,
) (definedArgs, string, error) {
	o := h.Origins[name]
	if o == nil {
		return definedArgs{}, name + ": the server hides an argument of a parameterised view it calls and no " +
			"statement of the history defines it: the argument cannot be compared", nil
	}
	if !o.Verbatim() {
		l := o.Definition
		if n := len(o.Altered); n > 0 {
			l = o.Altered[n-1]
		}

		return definedArgs{}, fmt.Sprintf("%s:%d: the server hides an argument of a parameterised view %s calls "+
			"and %s, not a full CREATE, defines it: the argument cannot be compared; define the object with a full "+
			"CREATE in a migration", scripts[l.Script].Path, l.Line, name, l.Keyword(0)), nil
	}
	src, err := envsub.Expand(o.Definition.Source(scripts), c.lookup)
	if err != nil {
		return definedArgs{}, "", fmt.Errorf("%s: %w", scripts[o.Definition.Script].Path, err)
	}
	formatted, err := ddl.Format(ctx, c.conn, src)
	if err != nil {
		return definedArgs{}, "", fmt.Errorf("%s: %w", scripts[o.Definition.Script].Path, err)
	}

	return definedArgs{ddl: formatted, values: ddl.ViewArgValues(formatted, c.db, c.params)}, "", nil
}
