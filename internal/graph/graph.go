// Package graph orders modules by their dependencies.
package graph

import (
	"container/heap"
	"fmt"
	"slices"
	"strings"

	"github.com/gchernikov/modhouse/internal/project"
)

// Graph maps a node to the nodes it depends on.
type Graph map[string][]string

// UnknownDependencyError reports a dependency on a node that is not in the graph.
type UnknownDependencyError struct {
	Node, Dependency string
}

func (e *UnknownDependencyError) Error() string {
	return fmt.Sprintf("%s depends on unknown module %s", e.Node, e.Dependency)
}

// Code is the code of the error (errcode).
func (*UnknownDependencyError) Code() string { return "project_invalid" }

// CycleError reports a dependency cycle; Path starts and ends with the same node.
type CycleError struct {
	Path []string
}

func (e *CycleError) Error() string {
	return "dependency cycle: " + strings.Join(e.Path, " -> ")
}

// Code is the code of the error (errcode).
func (*CycleError) Code() string { return "project_invalid" }

// Problems returns all unknown dependencies (sorted by node, then dependency) and one
// error per dependency cycle found.
func (g Graph) Problems() []error {
	var out []error
	for _, n := range g.nodes() {
		deps := slices.Clone(g[n])
		slices.Sort(deps)
		for _, d := range slices.Compact(deps) {
			if _, ok := g[d]; !ok {
				out = append(out, &UnknownDependencyError{Node: n, Dependency: d})
			}
		}
	}
	for _, c := range g.cycles() {
		out = append(out, &CycleError{Path: c})
	}

	return out
}

// Sort returns all nodes, dependencies first; among nodes whose dependencies are all
// placed, the smallest name comes first. Unknown dependencies are ignored; on a cycle
// the first cycle is returned as *CycleError.
func (g Graph) Sort() ([]string, error) {
	indegree := make(map[string]int, len(g))
	dependants := make(map[string][]string, len(g))
	for _, n := range g.nodes() {
		indegree[n] += 0
		for _, d := range unique(g[n]) {
			if _, ok := g[d]; !ok {
				continue
			}
			indegree[n]++
			dependants[d] = append(dependants[d], n)
		}
	}

	ready := &nameHeap{}
	for n, deg := range indegree {
		if deg == 0 {
			heap.Push(ready, n)
		}
	}
	out := make([]string, 0, len(g))
	for ready.Len() > 0 {
		n, _ := heap.Pop(ready).(string)
		out = append(out, n)
		for _, m := range dependants[n] {
			indegree[m]--
			if indegree[m] == 0 {
				heap.Push(ready, m)
			}
		}
	}
	if len(out) < len(g) {
		if c := g.cycles(); len(c) > 0 {
			return nil, &CycleError{Path: c[0]}
		}
	}

	return out, nil
}

// Closure returns the given nodes and all their transitive dependencies (unknown nodes
// and dependencies are ignored), as a set.
func (g Graph) Closure(nodes ...string) map[string]bool {
	seen := make(map[string]bool)
	var visit func(string)
	visit = func(n string) {
		if seen[n] {
			return
		}
		if _, ok := g[n]; !ok {
			return
		}
		seen[n] = true
		for _, d := range g[n] {
			visit(d)
		}
	}
	for _, n := range nodes {
		visit(n)
	}

	return seen
}

// Dependents returns the given nodes and all the nodes that depend on them,
// transitively (unknown nodes are ignored), as a set.
func (g Graph) Dependents(nodes ...string) map[string]bool {
	reverse := make(Graph, len(g))
	for n, deps := range g {
		if _, ok := reverse[n]; !ok {
			reverse[n] = nil
		}
		for _, d := range deps {
			if _, ok := g[d]; ok {
				reverse[d] = append(reverse[d], n)
			}
		}
	}

	return reverse.Closure(nodes...)
}

// cycles finds dependency cycles by DFS in name order; each cycle is reported once,
// rotated to start at its smallest node.
func (g Graph) cycles() [][]string {
	const (
		unvisited = iota
		active
		done
	)
	state := make(map[string]int, len(g))
	var (
		stack []string
		found [][]string
		keys  = make(map[string]bool)
	)
	var visit func(string)
	visit = func(n string) {
		state[n] = active
		stack = append(stack, n)
		deps := unique(g[n])
		slices.Sort(deps)
		for _, d := range deps {
			if _, ok := g[d]; !ok {
				continue
			}
			switch state[d] {
			case unvisited:
				visit(d)
			case active:
				i := slices.Index(stack, d)
				c := rotate(stack[i:])
				if key := strings.Join(c, "\x00"); !keys[key] {
					keys[key] = true
					found = append(found, append(c, c[0]))
				}
			}
		}
		stack = stack[:len(stack)-1]
		state[n] = done
	}
	for _, n := range g.nodes() {
		if state[n] == unvisited {
			visit(n)
		}
	}

	return found
}

func rotate(c []string) []string {
	minIdx := 0
	for i, n := range c {
		if n < c[minIdx] {
			minIdx = i
		}
	}

	return append(slices.Clone(c[minIdx:]), c[:minIdx]...)
}

func (g Graph) nodes() []string {
	out := make([]string, 0, len(g))
	for n := range g {
		out = append(out, n)
	}
	slices.Sort(out)

	return out
}

func unique(s []string) []string {
	out := slices.Clone(s)
	slices.Sort(out)

	return slices.Compact(out)
}

type nameHeap []string

func (h *nameHeap) Len() int           { return len(*h) }
func (h *nameHeap) Less(i, j int) bool { return (*h)[i] < (*h)[j] }
func (h *nameHeap) Swap(i, j int)      { (*h)[i], (*h)[j] = (*h)[j], (*h)[i] }
func (h *nameHeap) Push(x any)         { s, _ := x.(string); *h = append(*h, s) }
func (h *nameHeap) Pop() any {
	old := *h
	n := old[len(old)-1]
	*h = old[:len(old)-1]

	return n
}

// Modules returns the dependency graph of the modules of p; for duplicate names the first
// module wins.
func Modules(p *project.Project) Graph {
	g := make(Graph, len(p.Modules))
	for _, m := range p.Modules {
		if _, ok := g[m.Name]; !ok {
			g[m.Name] = m.DependsOn
		}
	}

	return g
}
