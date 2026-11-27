package rules

import (
	"fmt"
	"strings"

	"github.com/gchernikov/modhouse/internal/kind"
)

// layerOrder: an object reads only the layers its own may read (modhouse.yaml layers,
// docs/research/DWH_LAYERS.md): by default its own and every earlier one in order, or
// those listed in reads. The layer of an object comes from its role, the target of a
// view, its name prefix or the folder of its file (Context.layerOf); a name prefix or a
// folder that says another layer, and a layer folder inside another, are violations
// too. The reads are the references of schema.lock the server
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
	mod := c.Model()
	var skipped []string
	for _, n := range mod.sorted() {
		out = append(out, c.layerHints(mod, n)...)
		if n.layer == "" {
			if ls.Require {
				out = append(out, n.violation(fmt.Sprintf("%s %s has no layer: give its name a layer prefix "+
					"or move its file into the folder of a layer (schema/<layer>/)", n.kind, n.name)))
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

// layerHints are the violations of the hints of an object that disagree with its layer:
// a layer folder inside another, a name prefix or a folder that says another layer
// than its role or its target gives, or each other.
func (c *Context) layerHints(m *model, n *node) []Violation {
	folders := c.folderLayers(n)
	if len(folders) > 1 {
		return []Violation{n.violation(fmt.Sprintf("%s %s is in the folders of layers %s: a layer folder inside "+
			"another", n.kind, n.name, strings.Join(folders, " and ")))}
	}
	if n.layer == "" {
		return nil
	}
	prefix := c.prefixLayer(n)
	why := ""
	if t := m.target(n); t != nil && (n.kind == kind.MV || n.kind == kind.RMV) && t.role == "" && t.layer == n.layer {
		why = ", the layer of its target " + t.name
	} else if prefix == n.layer {
		why = ", by its name prefix"
	}
	var out []Violation
	if l := prefix; l != "" && l != n.layer {
		out = append(out, n.violation(fmt.Sprintf("%s %s: its name prefix says layer %s, the object is of layer %s%s",
			n.kind, n.name, l, n.layer, why)))
	}
	if len(folders) == 1 && folders[0] != n.layer {
		out = append(out, n.violation(fmt.Sprintf("%s %s: its folder says layer %s, the object is of layer %s%s",
			n.kind, n.name, folders[0], n.layer, why)))
	}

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
