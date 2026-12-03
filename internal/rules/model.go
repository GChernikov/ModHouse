package rules

import (
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/gchernikov/modhouse/internal/kind"
	"github.com/gchernikov/modhouse/internal/project"
	"github.com/gchernikov/modhouse/internal/sqlfile"
)

// model is what the schema.lock files of the project say about its objects, for the
// rules of layers and the model checks (docs/research/DWH_LAYERS.md): their kind and
// engine, their role, their layer and the references the server confirmed. Modules
// without a lock are not in it: nothing of them is checked.
type model struct {
	nodes map[string]*node
	// writers maps a table to the views that write into it (a confirmed to); maybe to
	// those whose to the server did not confirm.
	writers, maybe map[string][]string
}

// node is an object of the model.
type node struct {
	name   string
	module *project.Module
	path   string // its schema file
	rel    string // its schema file, relative to schema/
	line   int
	kind   string
	engine string
	lock   project.LockObject
	role   string
	layer  string
}

// Roles of objects in the model besides stream and raw of naming.
const (
	roleSource = "source" // data enters the DWH here
	roleSink   = "sink"   // data leaves the DWH here
	rolePass   = "pass"   // a Null or Buffer table: stores nothing of its own
	// roleUnknown: a table of an external engine that a view writes into by a to the
	// server did not confirm: a sink or a source, the checks of either skip it.
	roleUnknown = "unknown"
)

// integrationEngines are the table engines that read or write a system outside this
// ClickHouse (path.Match patterns); the streaming engines are Context.Streaming.
var integrationEngines = []string{
	"MySQL", "PostgreSQL", "MaterializedPostgreSQL", "MongoDB", "Redis", "SQLite", "JDBC", "ODBC",
	"S3", "URL", "File", "HDFS", "AzureBlobStorage", "GCS", "OSS", "COSN", "Hive", "Hudi",
	"Iceberg*", "DeltaLake*", "ExternalDistributed", "YTsaurus", "ArrowFlight",
}

func (c *Context) external(engine string) bool {
	if c.Streaming != nil && c.Streaming(engine) {
		return true
	}
	for _, p := range integrationEngines {
		if ok, _ := path.Match(p, engine); ok {
			return true
		}
	}

	return false
}

// Model returns the model of the project (cached).
func (c *Context) Model() *model {
	if c.model != nil {
		return c.model
	}
	m := &model{nodes: make(map[string]*node), writers: make(map[string][]string), maybe: make(map[string][]string)}
	for _, sf := range c.SchemaFiles() {
		l := sf.Module.Lock
		if l == nil {
			continue
		}
		for _, obj := range objectNames(c, sf.File) {
			lo, ok := l.Objects[obj.name]
			if !ok {
				continue
			}
			n := &node{
				name: obj.name, module: sf.Module, path: sf.File.Path, rel: sf.Module.SchemaPath(sf.File),
				line: obj.line, kind: lo.Kind, lock: lo,
			}
			switch lo.Kind {
			case kind.Table, kind.Other:
				n.engine = sqlfile.ScanRefs(lo.DDL).Engine
			case kind.Dict:
				n.engine = "Dictionary"
			case kind.View:
				n.engine = "View"
			default:
				n.engine = "MaterializedView"
			}
			m.nodes[obj.name] = n
		}
	}
	for _, n := range m.nodes {
		for to, ref := range n.lock.After {
			switch {
			case ref != string(sqlfile.RefTo):
			case n.lock.Confirmed(to):
				m.writers[to] = append(m.writers[to], n.name)
			default:
				m.maybe[to] = append(m.maybe[to], n.name)
			}
		}
	}
	for to := range m.writers {
		slices.Sort(m.writers[to])
	}
	for _, n := range m.nodes {
		n.role = c.role(m, n)
	}
	for _, n := range m.nodes {
		n.layer = c.layerOf(m, n)
	}
	c.model = m

	return m
}

// overStream reports whether view is a materialized view over a stream: it fires on a
// table of a streaming engine (Context.Streaming), as schema.lock says.
func (m *model) overStream(c *Context, view string) bool {
	v := m.nodes[view]
	if v == nil || c.Streaming == nil {
		return false
	}
	for to, ref := range v.lock.After {
		if t := m.nodes[to]; ref == refFiresOn && t != nil && t.kind == kind.Table && c.Streaming(t.engine) {
			return true
		}
	}

	return false
}

// role is the role of an object by its engine and the confirmed writes into it.
func (c *Context) role(m *model, n *node) string {
	switch {
	case n.kind == kind.Table && (n.engine == "Null" || n.engine == "Buffer"):
		return rolePass
	case n.kind == kind.Table && c.external(n.engine) && len(m.writers[n.name]) > 0:
		return roleSink
	case n.kind == kind.Table && c.external(n.engine) && len(m.maybe[n.name]) > 0:
		return roleUnknown
	case n.kind == kind.Table && c.external(n.engine):
		return roleSource
	case n.kind == kind.Dict && !slices.Contains(slices.Collect(maps.Values(n.lock.After)),
		string(sqlfile.RefSource)):
		return roleSource // its source is outside the database
	default:
		return ""
	}
}

// layerOf is the layer of an object (docs/research/DWH_LAYERS.md, "Layers"): a source
// that of its hint (hintLayer) or the first layer; a sink and a pass-through that of
// their hint or of their writer; a materialized view that of its confirmed TO target
// (its own when the target is a sink or a pass-through, or not confirmed); any other
// object that of its hint. Rule layer_order refuses a hint that disagrees with it.
func (c *Context) layerOf(m *model, n *node) string {
	ls := c.Layers
	if ls.Empty() {
		return ""
	}
	switch {
	case n.role == roleSource:
		if l := c.hintLayer(n); l != "" {
			return l
		}

		return ls.Order[0]
	case n.role == roleSink || n.role == rolePass || n.role == roleUnknown:
		if l := c.hintLayer(n); l != "" {
			return l
		}
		for _, w := range append(slices.Clone(m.writers[n.name]), m.maybe[n.name]...) {
			if l := c.hintLayer(m.nodes[w]); l != "" {
				return l
			}
		}

		return ""
	case n.kind == kind.MV || n.kind == kind.RMV:
		if t := m.target(n); t != nil && t.role == "" {
			if l := c.hintLayer(t); l != "" {
				return l
			}
		}
	}

	return c.hintLayer(n)
}

// target returns the confirmed TO target of a view in the model, nil.
func (m *model) target(n *node) *node {
	for to, ref := range n.lock.After {
		if ref == string(sqlfile.RefTo) && n.lock.Confirmed(to) {
			return m.nodes[to]
		}
	}

	return nil
}

// hintLayer is the layer the object declares: that of its name prefix (prefixLayer),
// else that of the folder of its file (folderLayers); "".
func (c *Context) hintLayer(n *node) string {
	if n == nil {
		return ""
	}
	if l := c.prefixLayer(n); l != "" {
		return l
	}
	if f := c.folderLayers(n); len(f) > 0 {
		return f[0]
	}

	return ""
}

// folderLayers are the folders of the file of an object (relative to schema/) named
// like a layer, outermost first.
func (c *Context) folderLayers(n *node) []string {
	var out []string
	if dir := path.Dir(n.rel); dir != "." {
		for f := range strings.SplitSeq(dir, "/") {
			if c.Layers.Has(f) {
				out = append(out, f)
			}
		}
	}

	return out
}

// prefixLayer is the layer of the layer prefix of a name, read after the module prefix
// and the literal prefix of the naming pattern of its kind (v_stg_orders: stg_); "".
func (c *Context) prefixLayer(n *node) string {
	name := strings.TrimPrefix(n.name, n.module.Prefix)
	if p := c.Naming.Kinds[n.kind]; p != "" {
		literal := p
		if i := strings.IndexAny(p, "*?[\\"); i >= 0 {
			literal = p[:i]
		}
		name = strings.TrimPrefix(name, literal)
	}

	return c.Layers.PrefixLayer(name)
}

// otherLayer is the layer of an object of another database (db.name).
func (c *Context) otherLayer(name string) string {
	if l := c.Layers.OtherDatabaseLayer(name); l != "" {
		return l
	}

	return c.Layers.Order[0]
}

// read is a reference of an object that reads another: an object of the model, an
// object of another database or a table function, with the layer it is in.
type read struct {
	to, kind, layer string
}

// readKinds are the kinds of references that read (not to, the write of a view, nor
// engine, the destination of Buffer / Distributed).
var readKinds = []string{
	string(sqlfile.RefSelect), refFiresOn, string(sqlfile.RefDict), string(sqlfile.RefJoinGet),
	string(sqlfile.RefSource), string(sqlfile.RefDependsOn),
}

// reads returns the confirmed reads of an object, without the reads of its own TO
// target (an incremental view reads what it wrote), sorted; unconfirmed lists the
// references of a reading kind the server did not confirm.
func (m *model) reads(c *Context, n *node) ([]read, []string) {
	var (
		out         []read
		unconfirmed []string
		target      string
	)
	for to, ref := range n.lock.After {
		if ref == string(sqlfile.RefTo) {
			target = to
		}
	}
	for _, to := range slices.Sorted(maps.Keys(n.lock.After)) {
		ref := n.lock.After[to]
		switch {
		case !slices.Contains(readKinds, ref) || to == target:
			continue
		case !n.lock.Confirmed(to):
			unconfirmed = append(unconfirmed, to+" ("+ref+")")

			continue
		}
		r := read{to: to, kind: ref}
		if t := m.nodes[to]; t != nil {
			r.layer = t.layer
		} else if strings.Contains(to, ".") {
			r.layer = c.otherLayer(to)
		} else {
			continue // an object of no module with a lock
		}
		out = append(out, r)
	}
	for _, f := range n.lock.TableFunctions {
		out = append(out, read{to: f + "()", kind: "table function", layer: c.Layers.Order[0]})
	}

	return out, unconfirmed
}

// sorted returns the nodes of the model by module, path and name.
func (m *model) sorted() []*node {
	out := slices.Collect(maps.Values(m.nodes))
	slices.SortFunc(out, func(a, b *node) int {
		return strings.Compare(a.path+"\x00"+a.name, b.path+"\x00"+b.name)
	})

	return out
}

// violation is a violation of the rule at the object.
func (n *node) violation(msg string) Violation {
	return Violation{Module: n.module.Name, Path: n.path, Line: n.line, Message: msg}
}
