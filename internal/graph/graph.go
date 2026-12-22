// Package graph defines Ent's node model and ordered node construction.
package graph

import (
	"fmt"
	"sort"
	"strings"
)

// Command is a remote command together with the semantics of how it was
// written. A string command is executed through shell semantics; a list
// command is executed as an argument vector without a shell.
type Command struct {
	// Shell reports whether the command should be interpreted by a shell.
	Shell bool
	// Argv is the argument vector. For shell commands it holds the single
	// command string at index 0.
	Argv []string
}

// StringCommand builds a shell-semantics command.
func StringCommand(s string) Command {
	return Command{Shell: true, Argv: []string{s}}
}

// ListCommand builds an argument-vector command. The slice is copied so later
// mutation of the caller's slice cannot alter the node.
func ListCommand(argv []string) Command {
	return Command{Argv: append([]string(nil), argv...)}
}

// Node is one execution unit. IDs are assigned in creation order starting at 1.
type Node struct {
	ID      int
	Name    string
	Command Command
}

// Graph is an ordered list of nodes. The first node has no predecessor; each
// later node implicitly depends on its predecessor by position.
type Graph struct {
	nodes []*Node
}

// New returns an empty graph.
func New() *Graph { return &Graph{} }

// Add appends a node and returns it. The first node gets ID 1.
func (g *Graph) Add(cmd Command) *Node {
	node := &Node{ID: len(g.nodes) + 1, Command: cmd}
	g.nodes = append(g.nodes, node)
	return node
}

// Nodes returns the nodes in creation order.
func (g *Graph) Nodes() []*Node { return g.nodes }

// Len returns the number of nodes.
func (g *Graph) Len() int { return len(g.nodes) }

// AssignNames assigns final namespace-var names to nodes.
//
// bindings maps a .ent namespace's unqualified var name to the node its final
// root value refers to. A node bound to more than one name is a deterministic
// graph-construction error. Because only final roots are inspected, a name
// rebound from one node to another during evaluation simply appears once,
// bound to its final node.
func (g *Graph) AssignNames(bindings map[string]*Node) error {
	names := make(map[*Node][]string, len(bindings))
	for name, node := range bindings {
		names[node] = append(names[node], name)
	}
	// Inspect nodes in ID order so the reported error is deterministic.
	for _, node := range g.nodes {
		nodeNames := names[node]
		if len(nodeNames) > 1 {
			sort.Strings(nodeNames)
			return fmt.Errorf("node %d is bound to multiple names: %s",
				node.ID, strings.Join(nodeNames, ", "))
		}
		if len(nodeNames) == 1 {
			node.Name = nodeNames[0]
		}
	}
	return nil
}
