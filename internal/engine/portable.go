package engine

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/gchernikov/modhouse/internal/ddl"
	"github.com/gchernikov/modhouse/internal/envsub"
	"github.com/gchernikov/modhouse/internal/sqlfile"
)

// DumpRefusedError stops a dump before it writes anything: the files would hold or name
// what they must not, or the placeholders of the previous files do not give the live
// objects (docs/spec/CLI.md, "schema dump").
type DumpRefusedError struct {
	Reason string
}

func (e *DumpRefusedError) Error() string { return e.Reason }

// Code is the code of the error (errcode).
func (*DumpRefusedError) Code() string { return "dump_refused" }

// refuseDump returns a DumpRefusedError.
func refuseDump(format string, args ...any) error {
	return &DumpRefusedError{Reason: fmt.Sprintf(format, args...)}
}

// PortableDump is what a dump of a live database wrote and found (docs/spec/CLI.md,
// "schema dump"): the variables at the places that name the environment, the
// dependencies of the environment the objects name, the objects whose engine or source
// it does not know, and the variables of the previous files that lost a place.
type PortableDump struct {
	Variables    []Variable       `json:"variables"`
	Dependencies []ddl.Dependency `json:"dependencies"`
	Unclassified []Unclassified   `json:"unclassified"`
	Dropped      []Dropped        `json:"dropped,omitempty"`

	module   string
	db       string              // the dumped database
	keeper   *keeper             // of the previous files
	reserved map[string][]string // the places each variable of the schema files stands at
	dbVar    string              // the database variable, which the dump writes itself
	hidden   []string            // objects whose file would still hold '[HIDDEN]'
	dbNamed  []string            // objects that name the database without a database variable
	objects  map[string]bool     // of the database, and those the files declare
}

// Variable is a placeholder at a place of an object: Value is what the dumped database
// has there; Required, the server hides it and an operator gives it.
type Variable struct {
	Name     string `json:"name"`
	Object   string `json:"object"`
	Place    string `json:"place"`
	Value    string `json:"value,omitempty"`
	Required bool   `json:"required,omitempty"`
}

// Unclassified is an object whose engine or dictionary source a dump does not know: it
// may name the environment in places the dump left as they are. Reason, when set, is
// what the file says (ddl.CheckByHand).
type Unclassified struct {
	Object string `json:"object"`
	Engine string `json:"engine"`
	Reason string `json:"reason,omitempty"`
}

// Dropped is a variable of a previous file that lost a place in an object: the server no
// longer shows the place, or the dump writes no placeholder there.
type Dropped struct {
	Name   string `json:"name"`
	Object string `json:"object"`
}

// liveObject is an object as the server shows it: the file and the lock entry the dump
// makes of it without variables of its own, and its canonical DDL. compared is the
// canonical DDL of dumped (PortableDump.canonical).
type liveObject struct {
	dumped, entry, canonical, compared string
}

// newPortable starts the portable part of a dump of module, with the previous files of
// the schema files of p.
func (e *Engine) newPortable(ctx context.Context, p *Project, module string, f *dumpFacts,
) (*PortableDump, error) {
	kp, err := e.newKeeper(ctx, f.k)
	if err != nil {
		return nil, err
	}
	dbVar := e.opts.dump.DatabaseVar
	objects := maps.Clone(f.k.Objects)
	for _, m := range p.Modules {
		for object := range schemaObjects(m) {
			objects[object] = true
		}
	}

	return &PortableDump{
		module: module, db: f.k.DB, keeper: kp, reserved: reservedNames(p, dbVar), dbVar: dbVar,
		objects: objects,
	}, nil
}

// name returns the variable of a place of an object: the module, the object and the
// components of the address (envsub.Name), the same in every dump whatever the value or
// the other places. It is not free when the schema files have it at another place: the
// author chose it for that one, and the dump does not take it over (a conflict).
func (p *PortableDump) name(object, address string) (string, bool) {
	name := envsub.Name(append([]string{p.module, object}, strings.Split(address, ".")...)...)
	for _, at := range p.reserved[name] {
		if at != object+" "+address {
			p.keeper.conflict(object, "${"+name+"}, the variable of this place, stands at "+at+" in the schema "+
				"files: give that one another name", address)

			return name, false
		}
	}

	return name, true
}

// reservedNames returns where each variable of the schema files of p stands (standsAt).
// The database variable is not the variable of a place.
func reservedNames(p *Project, dbVar string) map[string][]string {
	out := make(map[string][]string)
	for _, m := range p.Modules {
		files := schemaObjects(m)
		for _, object := range slices.Sorted(maps.Keys(files)) {
			for name, all := range standsAt(object, string(files[object].Content)) {
				for _, at := range all {
					if name != dbVar && !slices.Contains(out[name], at) {
						out[name] = append(out[name], at)
					}
				}
			}
		}
	}

	return out
}

// standsAt returns where the variables of content, the schema file of object, stand:
// "object address" at a place, "object" elsewhere.
func standsAt(object, content string) map[string][]string {
	var places map[string]sqlfile.Place
	if sts := sqlfile.Statements(content); len(sts) > 0 {
		places = sqlfile.DefinitionPlaces(sts[0])
	}
	out := make(map[string][]string)
	for _, l := range envsub.ScanAt(content) {
		if !l.Valid {
			continue
		}
		out[l.Name] = append(out[l.Name], placeAt(object, places, l.Off))
	}

	return out
}

// placeAt is "object address" of the place of places at offset off, "object" outside
// every place.
func placeAt(object string, places map[string]sqlfile.Place, off int) string {
	for a, pl := range places {
		if off >= pl.Off && off < pl.End {
			return object + " " + a
		}
	}

	return object
}

// refused returns why the files of the dump of database db must not be written: the
// placeholders of the previous files do not give the live objects, or the files would
// hold what only the author knows or name the source database.
func (p *PortableDump) refused(db string) error {
	if err := p.keeper.finish(); err != nil {
		return err
	}
	switch {
	case len(p.hidden) > 0:
		return refuseDump("the server hides a value of these objects at no place the dump makes a variable, and the "+
			"file would hold '[HIDDEN]': %s; write their SQL by hand (the argument of a parameterised view: its value)",
			strings.Join(p.hidden, ", "))
	case len(p.dbNamed) > 0:
		return refuseDump("these objects name the database %s where the dump writes the database variable (string "+
			"literals, calls of parameterised views): %s; set dump.database_var in modhouse.yaml (e.g. CH_DB, with "+
			"vars: CH_DB: \"${CLICKHOUSE_DB}\")", db, strings.Join(p.dbNamed, ", "))
	}

	return nil
}
