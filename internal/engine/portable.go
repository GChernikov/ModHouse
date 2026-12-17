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
	clusters *clusterNames       // of the databases read through a cluster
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
// what it names (ddl.KeptDatabaseName).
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
// makes of it without variables of its own, and its canonical DDL.
type liveObject struct {
	dumped, entry, canonical string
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

	return &PortableDump{
		module: module, db: f.k.DB, keeper: kp, reserved: reservedNames(p, dbVar), dbVar: dbVar,
		clusters: newClusterNames(p.Module(module), f.graph, kp.e.lookup()),
	}, nil
}

// write returns the file and the lock entry of the object t with the placeholders of its
// previous file sf, the other places that name the environment (ddl.PortableOf) as
// variables of their own, and records all of them. With a conflict (keeper) the result
// is not used: the dump is refused once every object is read.
func (p *PortableDump) write(ctx context.Context, t ddl.Table, sf *File, live liveObject) (string, string, error) {
	found := ddl.PortableOf(t.Name, t.Engine, live.dumped, p.dbVar)
	previous, ok := p.keeper.previous(ctx, t.Name, sf, live)
	if !ok {
		return "", "", nil
	}
	bound, required := make(map[string]string), make(map[string]bool)
	for a, b := range previous {
		bound[a] = b.text
	}
	for _, pl := range found.Places {
		if _, kept := previous[pl.Address]; kept {
			required[pl.Address] = pl.Required

			continue
		}
		name, free := p.name(t.Name, pl.Address)
		if !free {
			continue
		}
		bound[pl.Address] = "${" + name + "}"
		if pl.Quoted {
			bound[pl.Address] = "'" + bound[pl.Address] + "'"
		}
		p.Variables = append(p.Variables, Variable{
			Name: name, Object: t.Name, Place: pl.Address, Value: pl.Value, Required: pl.Required,
		})
	}
	p.keptVariables(t.Name, previous, required)
	p.Dependencies = append(p.Dependencies, found.Dependencies...)
	refs := p.clusterRefs(t.Name, live.dumped)
	named, _ := sqlfile.BindClusterRefs(live.dumped, refs) // what they name is known
	switch reason := ddl.KeptDatabaseName(named, p.db); {
	case found.Unclassified:
		p.Unclassified = append(p.Unclassified, Unclassified{Object: t.Name, Engine: t.Engine})
	case reason != "":
		p.Unclassified = append(p.Unclassified, Unclassified{Object: t.Name, Engine: t.Engine, Reason: reason})
	}
	content, berr := ddl.Bind(live.dumped, bound, false)
	if berr != nil {
		return "", "", p.unbound(t.Name, previous, berr)
	}
	entry, berr := ddl.Bind(live.entry, bound, true)
	if berr != nil {
		return "", "", p.unbound(t.Name, previous, berr)
	}
	content, _ = sqlfile.BindClusterRefs(content, refs)
	if entry, ok = sqlfile.BindClusterRefs(entry, refs); !ok {
		p.keeper.conflict(t.Name, "the server hides a cluster() in the argument of a parameterised view: the dump "+
			"cannot write its database; read it in a view of its own", "cluster")
	}
	if hiddenLiteral(content) {
		p.hidden = append(p.hidden, t.Name)
	}
	if p.dbVar == "" && ddl.NamesDatabase(content, p.keeper.k.DB, p.keeper.k.Objects, t.Name) {
		p.dbNamed = append(p.dbNamed, t.Name)
	}
	if sf != nil {
		for _, name := range droppedVars(string(sf.Content), content) {
			p.Dropped = append(p.Dropped, Dropped{Name: name, Object: t.Name})
		}
	}

	return content, entry, nil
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
// "object address" at a place, inCluster in a sqlfile.ClusterRef, "object" elsewhere.
func standsAt(object, content string) map[string][]string {
	inRefs := make(map[string]bool)
	for _, r := range sqlfile.ClusterRefs(content) {
		for _, ph := range envsub.Scan(r.Cluster + " " + r.Database) {
			inRefs[ph.Name] = true
		}
	}
	var places map[string]sqlfile.Place
	if sts := sqlfile.Statements(content); len(sts) > 0 {
		places = sqlfile.DefinitionPlaces(sts[0])
	}
	out := make(map[string][]string)
	for _, l := range envsub.ScanAt(content) {
		if !l.Valid {
			continue
		}
		at := placeAt(object, places, l.Off)
		if at == object && inRefs[l.Name] {
			at = inCluster
		}
		out[l.Name] = append(out[l.Name], at)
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

// unbound records a placeholder of the previous file that cannot stand at its place as a
// conflict; a variable of the dump itself is an error.
func (p *PortableDump) unbound(object string, previous map[string]binding, err *ddl.BindError) error {
	if _, ok := previous[err.Address]; !ok {
		return err
	}
	p.keeper.conflict(object, err.Error(), err.Address)

	return nil
}

// keptVariables reports the variables of the previous file of an object; required are the
// places whose value the server hides.
func (p *PortableDump) keptVariables(object string, previous map[string]binding, required map[string]bool) {
	for _, a := range slices.Sorted(maps.Keys(previous)) {
		b := previous[a]
		for _, ph := range envsub.Scan(b.text) {
			if ph.Name == p.dbVar {
				continue
			}
			v := Variable{Name: ph.Name, Object: object, Place: a, Required: b.alone && required[a]}
			if !v.Required {
				v.Value = b.value
			}
			p.Variables = append(p.Variables, v)
		}
	}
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
