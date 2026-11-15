package project

import (
	"path"
	"slices"
	"strings"
)

// Layers are the layers of a DWH (modhouse.yaml layers, docs/research/DWH_LAYERS.md):
// the stages data flows through, in order, and how an object gets one. Rule layer_order
// checks that an object reads only the layers it may.
type Layers struct {
	// Order are the layers, data flowing from the first to the last.
	Order []string
	// Prefixes are the name prefixes of a layer, read after the module prefix and the
	// literal prefix of the naming pattern of the kind (v_stg_orders: stg_).
	Prefixes map[string][]string
	// Reads are, per layer, the layers its objects may read; a layer without an entry
	// may read itself and every earlier one.
	Reads map[string][]string
	// Require: an object without a layer is a violation.
	Require bool
	// Public are the layers read from outside the DWH (contracts, comments, tests).
	Public []string
	// External maps patterns of objects of other databases (path.Match on db.name) to
	// their layer; one without a pattern is a source.
	External map[string]string
}

// Empty reports whether no layer is set.
func (l Layers) Empty() bool { return len(l.Order) == 0 }

// Has reports whether name is a layer.
func (l Layers) Has(name string) bool { return slices.Contains(l.Order, name) }

// MayRead reports whether an object of layer from may read an object of layer to.
func (l Layers) MayRead(from, to string) bool {
	if r, ok := l.Reads[from]; ok {
		return slices.Contains(r, to)
	}
	i, j := slices.Index(l.Order, from), slices.Index(l.Order, to)

	return i >= 0 && j >= 0 && j <= i
}

// Allowed returns the layers an object of layer from may read, in order.
func (l Layers) Allowed(from string) []string {
	var out []string
	for _, to := range l.Order {
		if l.MayRead(from, to) {
			out = append(out, to)
		}
	}

	return out
}

// PrefixLayer returns the layer whose prefix starts name (the longest prefix wins), "".
func (l Layers) PrefixLayer(name string) string {
	layer, best := "", ""
	for _, ly := range l.Order {
		for _, p := range l.Prefixes[ly] {
			if strings.HasPrefix(name, p) && len(p) > len(best) {
				layer, best = ly, p
			}
		}
	}

	return layer
}

// ExternalLayer returns the layer of an object of another database (db.name) by the
// patterns of External, the longest matching first; "" without one.
func (l Layers) ExternalLayer(name string) string {
	layer, best := "", ""
	for p, ly := range l.External {
		if ok, _ := path.Match(p, name); ok && len(p) > len(best) {
			layer, best = ly, p
		}
	}

	return layer
}

// IsPublic reports whether a layer is read from outside the DWH.
func (l Layers) IsPublic(layer string) bool { return slices.Contains(l.Public, layer) }

// LayerSource is the layer every source has in the built-in standards.
const LayerSource = "source"

// LayerStandards are the built-in sets of layers (layers.standard in modhouse.yaml):
// recommended follows the practice of staging, core and marts (dbt, Kimball);
// modular is the model of a DWH with layers by module:
// raw by prefix, core, mart and export by the layer of the module.
var LayerStandards = map[string]Layers{
	"recommended": {
		Order: []string{LayerSource, "raw", "staging", "core", "mart"},
		Prefixes: map[string][]string{
			"raw": {"raw_"}, "staging": {"stg_"}, "core": {"fct_", "dim_"}, "mart": {"mart_"},
		},
		Public: []string{"mart"},
	},
	"modular": {
		Order:    []string{LayerSource, "raw", "core", "mart", "export"},
		Prefixes: map[string][]string{"raw": {"raw_"}},
		Public:   []string{"mart", "export"},
	},
}
