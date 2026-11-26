package ddl

// Fires returns the materialized views that an insert into name fires, by the graph:
// the MVs firing on it, on their targets, and on the destination of a Distributed
// table, transitively (not behind a Buffer: those fire at its flush).
func (g *Graph) Fires(name string) map[string]bool {
	mvs, _ := g.flow(name)

	return mvs
}

// Place writes the placeholders of m into entry; canonical is the canonical DDL of m.SQL
// (escaped as in LockDDL). TemplateAll of one statement.
func (m Marked) Place(entry, canonical string) (string, error) {
	return place(entry, []Marked{m}, []string{canonical})
}
