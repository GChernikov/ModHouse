package modhouse

import (
	"maps"
	"slices"

	"github.com/gchernikov/modhouse/internal/project"
	"github.com/gchernikov/modhouse/internal/rules"
)

// Inventory is the part of the project model that database-level checks need
// (modhousetest: smoke, scenarios, layer dependencies): the selected modules with
// their schema objects and the owner of every declared object. It needs no database.
type Inventory struct {
	// Modules are the selected modules with their dependencies, in install order.
	Modules []InventoryModule `json:"modules"`
	// Owners maps every object declared in schema/ of any module (all phases) to its
	// module.
	Owners map[string]string `json:"owners"`
	// Private are the modules with visibility: private.
	Private map[string]bool `json:"private,omitempty"`
}

// InventoryModule is a selected module.
type InventoryModule struct {
	Name string `json:"name"`
	// Dir is the directory of the module in the modules fs.FS ("." for an implicit
	// single module).
	Dir string `json:"dir"`
	// Objects are the objects of schema/ in phases not skipped by tag, in file order.
	Objects []string `json:"objects"`
	// Allowed are the module and its transitive depends_on, sorted.
	Allowed []string `json:"allowed"`
}

// Inventory returns the inventory of the selected modules (Modules, SkipTags).
func (e *Engine) Inventory(opts ...RunOption) (*Inventory, error) {
	p, err := e.Load()
	if err != nil {
		return nil, err
	}
	ro := newRunOptions(opts)
	_, order, err := selectModules(p, ro.modules)
	if err != nil {
		return nil, err
	}
	r := &run{e: e, ro: ro, p: p, order: order}
	inv := &Inventory{Owners: make(map[string]string), Private: make(map[string]bool)}
	all := &run{e: e, p: p}
	for _, m := range p.Modules {
		if m.Visibility == project.Private {
			inv.Private[m.Name] = true
		}
		for _, o := range all.schemaObjects(m) {
			if _, ok := inv.Owners[o.name]; !ok {
				inv.Owners[o.name] = m.Name
			}
		}
	}
	g := rules.Graph(p)
	for _, name := range order {
		m := p.Module(name)
		inv.Modules = append(inv.Modules, InventoryModule{
			Name:    name,
			Dir:     m.Dir,
			Objects: r.objectNames(m),
			Allowed: slices.Sorted(maps.Keys(g.Closure(name))),
		})
	}

	return inv, nil
}
