package engine

import (
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/gchernikov/modhouse/internal/ddl"
	"github.com/gchernikov/modhouse/internal/envsub"
	"github.com/gchernikov/modhouse/internal/sqlfile"
)

// codeDumpRefused is the code of the errors that stop a dump before it writes anything.
const codeDumpRefused = "dump_refused"

// PortableDump is what a dump of a live database wrote and found (docs/spec/CLI.md,
// "schema dump"): the variables it wrote at the places that name the environment, the
// dependencies of the environment the objects name, and the objects whose engine or
// source it does not know.
type PortableDump struct {
	Variables    []Variable       `json:"variables"`
	Dependencies []ddl.Dependency `json:"dependencies"`
	Unclassified []Unclassified   `json:"unclassified"`
	// Kept are places that may name the environment and that the dump keeps as written:
	// the source's values, for review.
	Kept []KeptValue `json:"kept,omitempty"`
	// Dropped are the variables of the previous files that lost a place: the server no
	// longer shows it, or the dump writes no placeholder there.
	Dropped []DroppedVariable `json:"dropped,omitempty"`

	keeper  *keeper // of the previous files
	used    map[string]bool
	dbVar   string   // the database variable, which the dump writes itself
	hidden  []string // objects whose file would still hold '[HIDDEN]'
	dbNamed []string // objects that name the database without a database variable
	foreign []string // objects whose text names the database of another server (ForeignDatabaseError)
}

// liveObject is an object as the server shows it: the file and the lock entry the dump
// makes of it without variables of its own, and its canonical DDL.
type liveObject struct {
	dumped, entry, canonical string
	// foreignDB and foreignText tell where the object names a database of another server
	// that has the name of the dumped one: as the DB of its source, in a text with no place
	// for a variable.
	foreignDB, foreignText bool
}

// keepForeign writes the DB of a source on another server back into the file and the
// entry, where the transforms and the canonical form took it for the dumped database. A
// HOST that is this server by another name has the loading dependency the server tells.
func (l *liveObject) keepForeign(o *ddl.Object, db string) error {
	for _, call := range sqlfile.RemoteCalls(o.Create) {
		l.foreignText = l.foreignText || sqlfile.NamesDatabase(call, db)
	}
	src := sqlfile.RemoteSourceOf(o.Create)
	if src == nil || slices.Contains(o.Loading, src.Table) || src.Query != "" && len(o.Loading) > 0 {
		return nil
	}
	l.foreignText = l.foreignText || sqlfile.NamesDatabase(src.Query, db)
	l.foreignDB = src.DB == db
	if !l.foreignDB {
		return nil
	}
	for _, text := range []*string{&l.dumped, &l.entry} {
		bound, err := ddl.Bind(*text, map[string]string{foreignPlace: sqlfile.QuoteString(db)}, false)
		if err != nil {
			return err
		}
		*text = bound
	}

	return nil
}

// foreignPlace is the address of the database of a dictionary source.
const foreignPlace = "source.db"

// KeptValue is a value of the source that a dump left in an object.
type KeptValue struct {
	Object string `json:"object"`
	Place  string `json:"place"`
	Value  string `json:"value"`
}

// DroppedVariable is a variable of a previous file that lost a place in an object.
type DroppedVariable struct {
	Name   string `json:"name"`
	Object string `json:"object"`
}

// ExcludedRefError is returned by Dump when objects reference one that dump.exclude
// leaves out. Nothing is written.
type ExcludedRefError struct {
	Refs []string // "object → excluded object"
}

func (e *ExcludedRefError) Error() string {
	return "these objects reference an object dump.exclude leaves out, and could not be installed without it: " +
		strings.Join(e.Refs, ", ") + "; exclude them too, or keep it"
}

// Code is the code of the error (errcode).
func (*ExcludedRefError) Code() string { return codeDumpRefused }

// DatabaseNamedError is returned by Dump without dump.database_var when the
// files of objects would name the dumped database in string literals or calls (a
// dictionary DB or QUERY, dictGet('db.d'), db.pv(...)): installed elsewhere they would
// read the source database. Nothing is written.
type DatabaseNamedError struct {
	DB      string
	Objects []string
}

func (e *DatabaseNamedError) Error() string {
	return "these objects name the database " + e.DB + " where the dump writes the database variable " +
		"(string literals, calls of parameterised views): " + strings.Join(e.Objects, ", ") + "; set " +
		"dump.database_var in modhouse.yaml (e.g. CH_DB, with vars: CH_DB: \"${CLICKHOUSE_DB}\")"
}

// Code is the code of the error (errcode).
func (*DatabaseNamedError) Code() string { return codeDumpRefused }

// ForeignDatabaseError is returned by Dump when the query of a dictionary on
// another server, or a call of remote(), names a database with the name of the dumped one:
// no variable may stand there, and the database variable would read another database of
// that server. Nothing is written.
type ForeignDatabaseError struct {
	DB      string
	Objects []string
}

func (e *ForeignDatabaseError) Error() string {
	return "these objects name a database " + e.DB + " of another server in a query or a call of remote(), where " +
		"the dump cannot tell it from the dumped one: " + strings.Join(e.Objects, ", ") + "; read it through a " +
		"dictionary with DB and TABLE in its source, or, when the address is this server, without the address"
}

// Code is the code of the error (errcode).
func (*ForeignDatabaseError) Code() string { return codeDumpRefused }

// HiddenValueError is returned by Dump when the file of an object
// would hold a value the server hides at no place the dump makes a variable (an argument
// of a parameterised view, 26.11+): installed, it would store '[HIDDEN]'. Nothing is
// written.
type HiddenValueError struct {
	Objects []string
}

func (e *HiddenValueError) Error() string {
	return "the server hides a value of these objects at no place the dump makes a variable, and the file would " +
		"hold '[HIDDEN]': " + strings.Join(e.Objects, ", ") + "; write their SQL by hand (the argument of a " +
		"parameterised view: its value)"
}

// Code is the code of the error (errcode).
func (*HiddenValueError) Code() string { return codeDumpRefused }

// Variable is a placeholder a dump wrote at a place of an object: Value is what
// the dumped database has there; Required, the server hides it and an operator gives it.
type Variable struct {
	Name     string `json:"name"`
	Object   string `json:"object"`
	Place    string `json:"place"`
	Value    string `json:"value,omitempty"`
	Required bool   `json:"required,omitempty"`
}

// Unclassified is an object whose engine or dictionary source a dump does not
// know: it may name the environment in places the dump left as they are.
type Unclassified struct {
	Object string `json:"object"`
	Engine string `json:"engine"`
}

// take writes the places of the object t that name the environment (ddl.PortableOf) as
// variables into its file content and its lock entry, and records them; so does the
// database of a source on another server.
func (p *PortableDump) take(t ddl.Table, live liveObject) (string, string, error) {
	found := ddl.PortableOf(t.Name, t.Engine, live.dumped, p.dbVar)
	if live.foreignDB {
		found.Places = append(found.Places, ddl.PortablePlace{
			Address: foreignPlace, Role: sqlfile.PlaceRole(t.Engine, foreignPlace).Name, Value: p.keeper.k.DB,
		})
	}
	bound := make(map[string]string, len(found.Places))
	for _, pl := range found.Places {
		name := p.name(t.Name, pl.Role)
		bound[pl.Address] = "'${" + name + "}'"
		p.Variables = append(p.Variables, Variable{
			Name: name, Object: t.Name, Place: pl.Address, Value: pl.Value, Required: pl.Required,
		})
	}
	p.Dependencies = append(p.Dependencies, found.Dependencies...)
	for _, k := range found.Kept {
		p.Kept = append(p.Kept, KeptValue{Object: t.Name, Place: k.Address, Value: k.Value})
	}
	if found.Unclassified {
		p.Unclassified = append(p.Unclassified, Unclassified{Object: t.Name, Engine: t.Engine})
	}
	content, err := ddl.Bind(live.dumped, bound, false)
	if err != nil {
		return "", "", err
	}
	if hiddenLiteral(content) {
		p.hidden = append(p.hidden, t.Name)
	}
	entry, err := ddl.Bind(live.entry, bound, true)
	if err != nil {
		return "", "", err
	}

	return content, entry, nil
}

// sourceNames records for review where the final file of object still names the dumped
// database in a text the dump does not interpret.
func (p *PortableDump) sourceNames(object, content, db string) {
	for _, text := range ddl.DatabaseTexts(content, db) {
		if !slices.ContainsFunc(p.Kept, func(k KeptValue) bool { return k.Object == object && k.Value == text }) {
			p.Kept = append(p.Kept, KeptValue{Object: object, Place: "text", Value: text})
		}
	}
}

// refused returns why the files of the dump of database db must not be written: values
// that only the author knows, or that name the source.
func (p *PortableDump) refused(db string) error {
	if err := p.keeper.finish(); err != nil {
		return err
	}
	if len(p.hidden) > 0 {
		return &HiddenValueError{Objects: p.hidden}
	}
	if len(p.foreign) > 0 {
		return &ForeignDatabaseError{DB: db, Objects: p.foreign}
	}
	if len(p.dbNamed) > 0 {
		return &DatabaseNamedError{DB: db, Objects: p.dbNamed}
	}

	return nil
}

// adopt makes the report say what the file of object says: a place of the previous file
// (bound) has the variables written there, not the one generated for it, whose name is
// free again, and is no kept value. seen are the live values of those that stand alone.
func (p *PortableDump) adopt(object string, bound map[string]string, seen map[string][]observation) {
	required := make(map[string]bool)
	p.Variables = slices.DeleteFunc(p.Variables, func(v Variable) bool {
		_, ok := bound[v.Place]
		if v.Object != object || !ok {
			return false
		}
		delete(p.used, v.Name)
		required[v.Place] = v.Required

		return true
	})
	p.Kept = slices.DeleteFunc(p.Kept, func(k KeptValue) bool {
		_, ok := bound[k.Place]

		return k.Object == object && ok
	})
	for _, a := range slices.Sorted(maps.Keys(bound)) {
		_, whole := wholeVariable(bound[a])
		for _, ph := range envsub.Scan(bound[a]) {
			if ph.Name == p.dbVar {
				continue
			}
			v := Variable{Name: ph.Name, Object: object, Place: a, Required: whole && required[a]}
			if i := slices.IndexFunc(seen[ph.Name], func(o observation) bool {
				return o.object == object && o.address == a
			}); i >= 0 && !v.Required {
				v.Value = seen[ph.Name][i].value
			}
			p.Variables = append(p.Variables, v)
		}
	}
}

// name returns the variable of a place of an object: the object and the role of the
// place, upper-cased, every other character an underscore (a variable name is
// [A-Z][A-Z0-9_]*), a suffix _2, _3, … when another place of the dump has the name.
func (p *PortableDump) name(object, role string) string {
	base := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z':
			return r - 'a' + 'A'
		case r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			return r
		default:
			return '_'
		}
	}, object) + "_" + role
	if base[0] < 'A' || base[0] > 'Z' {
		base = "V_" + base
	}
	name := base
	for n := 2; p.used[name]; n++ {
		name = base + "_" + strconv.Itoa(n)
	}
	p.used[name] = true

	return name
}
