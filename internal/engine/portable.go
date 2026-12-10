package engine

import (
	"strconv"
	"strings"

	"github.com/gchernikov/modhouse/internal/ddl"
	"github.com/gchernikov/modhouse/internal/envsub"
	"github.com/gchernikov/modhouse/internal/project"
)

// PortableDump is what a portable dump (Portable) wrote and found (docs/spec/CLI.md,
// "schema dump"): the variables it wrote at the places that name the environment, the
// dependencies of the environment the objects name, and the objects whose engine or
// source it does not know.
type PortableDump struct {
	Variables    []Variable       `json:"variables"`
	Dependencies []ddl.Dependency `json:"dependencies"`
	Unclassified []Unclassified   `json:"unclassified"`
	used         map[string]bool
	occupied     VarSource
	dbVar        string   // the database variable, which the dump writes itself
	hidden       []string // objects whose file would still hold '[HIDDEN]'
}

// HiddenValueError is returned by a portable dump (Portable) when the file of an object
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
func (*HiddenValueError) Code() string { return "dump_refused" }

// Variable is a placeholder a portable dump wrote at a place of an object: Value is what
// the dumped database has there; Required, the server hides it and an operator gives it.
type Variable struct {
	Name     string `json:"name"`
	Object   string `json:"object"`
	Place    string `json:"place"`
	Value    string `json:"value,omitempty"`
	Required bool   `json:"required,omitempty"`
}

// Unclassified is an object whose engine or dictionary source a portable dump does not
// know: it may name the environment in places the dump left as they are.
type Unclassified struct {
	Object string `json:"object"`
	Engine string `json:"engine"`
}

// take writes the places of the object t that name the environment (ddl.PortableOf) as
// variables into its file content and its lock entry, and records them.
func (p *PortableDump) take(a *groupedAllocator, t ddl.Table, file *DumpFile, entry *project.LockObject) error {
	found := ddl.PortableOf(t.Name, t.Engine, string(file.Content), p.dbVar)
	bound := a.bindPlaces(t.Engine, t.Name, found.Places, func(v Variable) {
		p.Variables = append(p.Variables, v)
	})
	p.Dependencies = append(p.Dependencies, found.Dependencies...)
	if found.Unclassified {
		p.Unclassified = append(p.Unclassified, Unclassified{Object: t.Name, Engine: t.Engine})
	}
	if err, _ := bindObject(file, entry, bound); err != nil {
		return err
	}
	if hiddenLiteral(string(file.Content)) {
		p.hidden = append(p.hidden, t.Name)
	}

	return nil
}

// bindObject materializes one binding map in the candidate SQL and canonical
// lock. Both are staged until all addresses are found. The second result
// identifies a lock-side failure for callers that provide specific diagnostics.
func bindObject(file *DumpFile, entry *project.LockObject, bound map[string]string) (*ddl.BindError, bool) {
	return materializeBindings(file, entry, bound, bound)
}

// materializeBindings accepts distinct file and lock maps because some
// explicitly authored CREATE-only facts are not retained by ClickHouse.
// Report missing addresses in the file before missing addresses in its lock.
func materializeBindings(file *DumpFile, entry *project.LockObject,
	fileBindings, lockBindings map[string]string,
) (*ddl.BindError, bool) {
	content, err := ddl.Bind(string(file.Content), fileBindings, false)
	if err != nil {
		return err, false
	}
	lock, err := ddl.Bind(entry.DDL, lockBindings, true)
	if err != nil {
		return err, true
	}
	file.Content, entry.DDL = []byte(content), lock
	return nil, false
}

// bindPlaces allocates a binding for each selected semantic place. Reporting
// and credential policy belong to the caller, not the planner.
func (a *groupedAllocator) bindPlaces(engine, object string, places []ddl.PortablePlace,
	record func(Variable),
) map[string]string {
	bound := make(map[string]string, len(places))
	for _, place := range places {
		v, expression := a.binding(place.ResourceScope(engine), object, place)
		bound[place.Address] = expression
		record(v)
	}
	return bound
}

// parameterKey identifies equal visible values of the same resource role.
// The scope is explicit: equal values across unrelated resources are not evidence
// that their environment configuration should be coupled.
type parameterKey struct {
	scope, role, value string
}

// groupedAllocator is a first-generation planning primitive. It does not
// infer relationships from hidden values or rewrite existing bindings.
type groupedAllocator struct {
	names    *PortableDump
	groups   map[parameterKey]string
	prefixes map[parameterKey]string
	prior    map[parameterKey]map[string]bool
}

// remember indexes only simple authored bindings whose current expansion
// matches the source. A name alone or an unused variable is not evidence.
func (a *groupedAllocator) remember(scope string, place ddl.PortablePlace, expression string, values Vars) {
	if place.Required {
		return
	}
	ph := envsub.Scan(expression)
	if len(ph) != 1 || !ph[0].Valid {
		return
	}
	name := ph[0].Name
	value, ok := values[name]
	if !ok || value == "" {
		return
	}
	key := parameterKey{scope: scope, role: place.Role, value: value}
	start := "'" + ph[0].Text()
	switch {
	case expression == start+"'" && place.Value == value:
		// whole-value binding
	case place.Prefix && strings.HasPrefix(expression, start) && strings.HasSuffix(expression, "'"):
		suffix := strings.TrimSuffix(strings.TrimPrefix(expression, start), "'")
		if !identifier(value) || !identifier(suffix) ||
			!strings.ContainsAny(value[len(value)-1:], "._-") || value+suffix != place.Value {
			return
		}
		key.role += "_PREFIX"
	default:
		return
	}
	if a.prior == nil {
		a.prior = make(map[parameterKey]map[string]bool)
	}
	if a.prior[key] == nil {
		a.prior[key] = make(map[string]bool)
	}
	a.prior[key][name] = true
}

func identifier(value string) bool {
	return value != "" && strings.Trim(value, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789._-") == ""
}

// reuse prefers an exact whole-value match. Ambiguous authored names or
// overlapping prefix candidates are not resolved by guessing.
func (a *groupedAllocator) reuse(scope, object string, place ddl.PortablePlace) (Variable, string, bool) {
	if place.Required {
		return Variable{}, "", false
	}
	key := parameterKey{scope: scope, role: place.Role, value: place.Value}
	names := a.prior[key]
	if len(names) > 1 {
		return Variable{}, "", false
	}
	for name := range names {
		v := Variable{Name: name, Object: object, Place: place.Address, Value: place.Value}
		return v, v.expression(), true
	}
	if !place.Prefix || !identifier(place.Value) {
		return Variable{}, "", false
	}
	var v Variable
	var expression string
	for k, names := range a.prior {
		if k.scope != scope || k.role != place.Role+"_PREFIX" ||
			!strings.HasPrefix(place.Value, k.value) || place.Value == k.value {
			continue
		}
		for name := range names {
			if v.Name != "" {
				return Variable{}, "", false
			}
			v = Variable{Name: name, Object: object, Place: place.Address, Value: k.value}
			expression = "'${" + name + "}" + strings.TrimPrefix(place.Value, k.value) + "'"
		}
	}
	return v, expression, v.Name != ""
}

// commonIdentifierPrefix returns a delimiter-aligned prefix shared by at least
// two distinct identifiers, without consuming an entire identifier.
func commonIdentifierPrefix(values map[string]bool) string {
	if len(values) < 2 {
		return ""
	}
	prefix := ""
	first := true
	for value := range values {
		if !identifier(value) {
			return ""
		}
		if first {
			prefix, first = value, false
			continue
		}
		n := 0
		for n < len(prefix) && n < len(value) && prefix[n] == value[n] {
			n++
		}
		prefix = prefix[:n]
	}
	pos := strings.LastIndexAny(prefix, "._-")
	if pos <= 0 || values[prefix[:pos+1]] {
		return ""
	}

	return prefix[:pos+1]
}

// planPrefixes examines only new, visible identifiers. A prefix is eligible
// only when every distinct value in its semantic group shares a nonempty
// delimiter-aligned prefix and has a nonempty suffix. Lists, URLs, and other
// non-identifier values are intentionally excluded.
func (a *groupedAllocator) planPrefixes(scope string, places []ddl.PortablePlace) {
	roles := make(map[string]map[string]bool)
	for _, p := range places {
		if p.Required || !p.Prefix {
			continue
		}
		if roles[p.Role] == nil {
			roles[p.Role] = make(map[string]bool)
		}
		roles[p.Role][p.Value] = true
	}
	for role, values := range roles {
		prefix := commonIdentifierPrefix(values)
		if prefix == "" {
			continue
		}
		if a.prefixes == nil {
			a.prefixes = make(map[parameterKey]string)
		}
		for value := range values {
			a.prefixes[parameterKey{scope: scope, role: role, value: value}] = prefix
		}
	}
}

// binding returns the variable and its SQL expression. Prefixes use the same
// whole-value allocator; the fixed suffix belongs to the expression, not Vars.
func (a *groupedAllocator) binding(scope, object string, place ddl.PortablePlace) (Variable, string) {
	if v, expression, ok := a.reuse(scope, object, place); ok {
		return v, expression
	}
	suffix := ""
	prefix := a.prefixes[parameterKey{scope: scope, role: place.Role, value: place.Value}]
	if prefix != "" && !place.Required {
		suffix = strings.TrimPrefix(place.Value, prefix)
		place.Role += "_PREFIX"
		place.Value = prefix
	}
	v := a.allocate(scope, object, place)
	return v, "'${" + v.Name + "}" + suffix + "'"
}

func (a *groupedAllocator) allocate(scope, object string, place ddl.PortablePlace) Variable {
	if place.Required {
		return a.names.allocate(object, place)
	}
	if a.groups == nil {
		a.groups = make(map[parameterKey]string)
	}
	key := parameterKey{scope: scope, role: place.Role, value: place.Value}
	name, ok := a.groups[key]
	if !ok {
		name = a.names.name(scope, place.Role)
		a.groups[key] = name
	}

	return Variable{Name: name, Object: object, Place: place.Address, Value: place.Value}
}

// allocate assigns a variable to a catalog-discovered place. Callers decide
// which places to parameterize and whether to publish the variable metadata.
func (p *PortableDump) allocate(object string, place ddl.PortablePlace) Variable {
	return Variable{
		Name: p.name(object, place.Role), Object: object, Place: place.Address,
		Value: place.Value, Required: place.Required,
	}
}

func (v Variable) expression() string { return "'${" + v.Name + "}'" }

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
	for n := 2; p.nameTaken(name); n++ {
		name = base + "_" + strconv.Itoa(n)
	}
	p.used[name] = true

	return name
}

func (p *PortableDump) nameTaken(name string) bool {
	if p.used[name] {
		return true
	}
	if p.occupied != nil {
		_, ok := p.occupied.LookupVar(name)
		return ok
	}
	return false
}

// planCatalog collects semantic places from the selected catalog once, before
// emission. Existing definitions are optional; live dump has none.
func (a *groupedAllocator) planCatalog(facts *dumpFacts, keep map[string]bool,
	prior map[string]independentDefinition, values Vars, dbVar string,
) {
	identifiers := make(map[string][]ddl.PortablePlace)
	for _, table := range facts.tables {
		old, exists := prior[table.Name]
		if !exists && keep != nil && !keep[table.Name] {
			continue
		}
		places := ddl.PortableOf(table.Name, table.Engine, facts.graph.Objects[table.Name].Create, dbVar).Places
		for _, place := range places {
			scope := place.ResourceScope(table.Engine)
			if exists {
				a.remember(scope, place, old.bindings[place.Address], values)
			} else {
				identifiers[scope] = append(identifiers[scope], place)
			}
		}
	}
	for scope, places := range identifiers {
		a.planPrefixes(scope, places)
	}
}
