package rules

import (
	"fmt"
	"strings"
)

// layerOrder: an object reads only the layers its own may read (modhouse.yaml layers,
// docs/research/DWH_LAYERS.md): by default its own and every earlier one in order, or
// those listed in reads. The layer of an object comes from its role, its name and its
// module (Context.layerOf); the reads are the references of schema.lock the server
// confirmed (ref, fires_on, dict, join_get, source, depends_on; a table function and an
// object of another database are read too), without the reads of its own TO target.
// References the server did not confirm are not checked (a note). Without layers it
// checks nothing.
type layerOrder struct{}

func (layerOrder) Name() string { return "layer_order" }

func (layerOrder) Check(c *Context) []Violation {
	ls := c.Layers
	if ls.Empty() {
		return nil
	}
	var out []Violation
	for _, m := range c.Project.Modules {
		if m.Layer != "" && !ls.Has(m.Layer) {
			out = append(out, Violation{
				Module: m.Name, Path: m.Manifest,
				Message: fmt.Sprintf("layer %q is not a layer of layers.order (%s)", m.Layer,
					strings.Join(ls.Order, ", ")),
			})
		}
	}
	mod := c.Model()
	var skipped []string
	for _, n := range mod.sorted() {
		if n.layer == "" {
			if ls.Require {
				out = append(out, n.violation(fmt.Sprintf("%s %s has no layer: give its name a layer prefix "+
					"or its module a layer (module.yaml)", n.kind, n.name)))
			}

			continue
		}
		reads, unconfirmed := mod.reads(c, n)
		for _, u := range unconfirmed {
			skipped = append(skipped, n.name+" → "+u)
		}
		for _, r := range reads {
			if r.layer == "" || ls.MayRead(n.layer, r.layer) {
				continue
			}
			out = append(out, n.violation(fmt.Sprintf("%s %s (layer %s) reads %s (layer %s, %s); layer %s may read %s",
				n.kind, n.name, n.layer, r.to, r.layer, r.kind, n.layer, orNothing(ls.Allowed(n.layer)))))
		}
	}
	noteSkipped(c, "layer_order", skipped)

	return out
}

// noteSkipped notes the references a rule did not check because the server did not
// confirm them.
func noteSkipped(c *Context, rule string, skipped []string) {
	if len(skipped) == 0 {
		return
	}
	const shown = 3
	examples := skipped[:min(shown, len(skipped))]
	more := ""
	if len(skipped) > shown {
		more = fmt.Sprintf(", and %d more", len(skipped)-shown)
	}
	c.Note(rule, fmt.Sprintf("%d reference(s) the server did not confirm when schema.lock was written are not "+
		"checked (%s%s): dictGet, joinGet, DEPENDS ON and the destination of Buffer are recorded nowhere by the "+
		"server, a view's target only from ClickHouse 26.8 (system.tables.target_table) or when the probe of "+
		"schema refresh fires it", len(skipped), strings.Join(examples, ", "), more))
}

func orNothing(l []string) string {
	if len(l) == 0 {
		return "nothing"
	}

	return strings.Join(l, ", ")
}
