package engine

import (
	"maps"
	"slices"

	"github.com/gchernikov/modhouse/internal/graph"
	"github.com/gchernikov/modhouse/internal/loader"
	"github.com/gchernikov/modhouse/internal/project"
)

// Inventory is the part of the project model that database-level checks need
// (modhousetest: smoke, scenarios, layer dependencies): the selected modules with
// their schema objects and the owner of every declared object. It needs no database.
type Inventory struct {
	// Modules are the selected modules with their dependencies, in install order.
	Modules []InventoryModule `json:"modules"`
	// Owners maps every object declared in schema/ of any module (skipped or not) to its
	// module.
	Owners map[string]string `json:"owners"`
	// Public are the objects other modules may read, of the modules that list them
	// (module.yaml public; an empty list closes the module).
	Exposes map[string][]string `json:"exposes,omitempty"`
}

// InventoryModule is a selected module.
type InventoryModule struct {
	Name string `json:"name"`
	// Dir is the directory of the module in the modules fs.FS ("." for an implicit
	// single module).
	Dir string `json:"dir"`
	// Objects are the objects of schema/ not skipped by tag, in file order.
	Objects []string `json:"objects"`
	// Allowed are the module and its transitive depends_on, sorted.
	Allowed []string `json:"allowed"`
	// Consumers are the folders of the consumers in tests/contracts/.
	Consumers []project.Consumer `json:"-"`
}

// Inventory returns the inventory of the selected modules (Modules, SkipTags).
// Schema ownership and consumer metadata do not depend on native migrations.
func (e *Engine) Inventory(opts ...RunOption) (*Inventory, error) {
	p, err := loader.Load(e.fsys, loader.Options{RootName: e.opts.rootName, SkipMigrations: true})
	if err != nil {
		return nil, err
	}
	ro := newRunOptions(opts)
	_, order, err := selectModules(p, ro.modules)
	if err != nil {
		return nil, err
	}
	r := &run{e: e, ro: ro, p: p, order: order}
	inv := &Inventory{Owners: make(map[string]string), Exposes: make(map[string][]string)}
	for _, m := range p.Modules {
		if m.HasExposes {
			inv.Exposes[m.Name] = append([]string{}, m.Exposes...)
		}
		for _, n := range r.declaredNames(m) {
			if _, ok := inv.Owners[n]; !ok {
				inv.Owners[n] = m.Name
			}
		}
	}
	g := graph.Modules(p)
	for _, name := range order {
		m := p.Module(name)
		inv.Modules = append(inv.Modules, InventoryModule{
			Name:      name,
			Dir:       m.Dir,
			Objects:   r.objectNames(m),
			Allowed:   slices.Sorted(maps.Keys(g.Closure(name))),
			Consumers: m.Consumers,
		})
	}

	return inv, nil
}
