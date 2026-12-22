// Package graph defines Ent's generic node model and ordered node
// construction.
package graph

import (
	"fmt"
	"reflect"
	"sort"
	"strings"

	"github.com/nooga/let-go/pkg/vm"
)

// Node is one execution unit. IDs are assigned in creation order starting at 1.
//
// A node is generic: Op is the namespace-qualified let-go var that implements
// the operator and Args holds its arguments as native let-go values. The graph
// package has no knowledge of any specific operator; exec is just one Op
// implemented in embedded let-go code.
type Node struct {
	ID   int
	Name string
	Op   *vm.Var
	Args []vm.Value
	// Data is immutable key-value data attached to a node, typically by a
	// defnode `prepare` clause. It is never nil for a registered node; a
	// zero-Data node is treated as an empty map.
	Data *vm.PersistentMap
}

// Graph is an ordered list of nodes. The first node has no predecessor; each
// later node implicitly depends on its predecessor by position.
type Graph struct {
	nodes []*Node
}

// New returns an empty graph.
func New() *Graph { return &Graph{} }

// NewNode constructs an unregistered draft node. Its ID is 0 until it is
// appended to a graph. NewNode is the constructor defnode's make-node* uses; it
// never mutates a graph.
func NewNode(op *vm.Var, args ...vm.Value) *Node {
	return &Node{
		Op:   op,
		Args: append([]vm.Value(nil), args...),
		Data: vm.EmptyPersistentMap,
	}
}

// Append registers a draft node (ID 0) in the graph, assigning it the next ID.
// It rejects nil nodes, nodes without an operator, and already-registered
// nodes, so a broken `prepare` can never double-register a node. The node's args
// slice is copied and its Data map is preserved by reference (it is immutable).
func (g *Graph) Append(n *Node) (*Node, error) {
	if n == nil {
		return nil, fmt.Errorf("graph: node is nil")
	}
	if n.Op == nil {
		return nil, fmt.Errorf("graph: node has no operator")
	}
	if n.ID != 0 {
		return nil, fmt.Errorf("graph: node %d is already registered", n.ID)
	}
	data := n.Data
	if data == nil {
		data = vm.EmptyPersistentMap
	}
	registered := &Node{
		ID:   len(g.nodes) + 1,
		Name: n.Name,
		Op:   n.Op,
		Args: append([]vm.Value(nil), n.Args...),
		Data: data,
	}
	g.nodes = append(g.nodes, registered)
	return registered, nil
}

// Add appends a node with the given operator var and arguments, returning it.
// The first node gets ID 1. The args slice is copied so later mutation of the
// caller's slice cannot alter the stored node.
func (g *Graph) Add(op *vm.Var, args ...vm.Value) *Node {
	node := &Node{
		ID:   len(g.nodes) + 1,
		Op:   op,
		Args: append([]vm.Value(nil), args...),
		Data: vm.EmptyPersistentMap,
	}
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

// WrapNode returns the opaque ent.node let-go value wrapping n. A nil node
// wraps as vm.NIL so a Go nil never crosses the VM boundary.
func WrapNode(n *Node) vm.Value {
	if n == nil {
		return vm.NIL
	}
	return &nodeValue{node: n}
}

// UnwrapNode extracts the *Node from a wrapped ent.node value. It reports
// false for nil, vm.NIL, non-node values, and a wrapper whose node is nil.
func UnwrapNode(v vm.Value) (*Node, bool) {
	nv, ok := v.(*nodeValue)
	if !ok || nv == nil || nv.node == nil {
		return nil, false
	}
	return nv.node, true
}

// WrapGraph returns the opaque ent.graph let-go value wrapping g. A nil graph
// wraps as vm.NIL so a Go nil never crosses the VM boundary.
func WrapGraph(g *Graph) vm.Value {
	if g == nil {
		return vm.NIL
	}
	return &graphValue{graph: g}
}

// UnwrapGraph extracts the *Graph from a wrapped ent.graph value. It reports
// false for nil, vm.NIL, non-graph values, and a wrapper whose graph is nil.
func UnwrapGraph(v vm.Value) (*Graph, bool) {
	gv, ok := v.(*graphValue)
	if !ok || gv == nil || gv.graph == nil {
		return nil, false
	}
	return gv.graph, true
}

// graphValue is the opaque let-go value wrapping a sub-graph so a graph can
// never be confused with a sequential collection of nodes.
type graphValue struct {
	graph *Graph
}

func (v *graphValue) String() string     { return fmt.Sprintf("<ent.graph %d>", v.graph.Len()) }
func (v *graphValue) Type() vm.ValueType { return entGraphType }
func (v *graphValue) Unbox() any         { return v }
func (v *graphValue) Hash() uint32       { return uint32(v.graph.Len()) }
func (v *graphValue) Equals(other vm.Value) bool {
	o, ok := other.(*graphValue)
	return ok && o.graph == v.graph
}

// entGraphType is the ValueType of graphValue. It exists so error messages and
// equality read "ent.graph"; it intentionally cannot construct values from Go.
type theEntGraphType struct{}

func (t *theEntGraphType) String() string     { return t.Name() }
func (t *theEntGraphType) Type() vm.ValueType { return vm.TypeType }
func (t *theEntGraphType) Unbox() any         { return reflect.TypeFor[*theEntGraphType]() }
func (t *theEntGraphType) Name() string       { return "ent.graph" }
func (t *theEntGraphType) Box(any) (vm.Value, error) {
	return vm.NIL, fmt.Errorf("ent.graph values cannot be boxed from Go")
}

var entGraphType vm.ValueType = &theEntGraphType{}

// nodeValue is the opaque let-go value returned by node construction. It wraps
// the graph node so a node can never be confused with a string or a sequential
// collection.
type nodeValue struct {
	node *Node
}

func (v *nodeValue) String() string     { return fmt.Sprintf("<ent.node %d>", v.node.ID) }
func (v *nodeValue) Type() vm.ValueType { return entNodeType }
func (v *nodeValue) Unbox() any         { return v }
func (v *nodeValue) Hash() uint32       { return uint32(v.node.ID) }
func (v *nodeValue) Equals(other vm.Value) bool {
	o, ok := other.(*nodeValue)
	return ok && o.node == v.node
}

// nodeData returns the node's data map, treating a nil map as empty.
func (v *nodeValue) nodeData() *vm.PersistentMap {
	if v.node.Data == nil {
		return vm.EmptyPersistentMap
	}
	return v.node.Data
}

// ValueAt implements vm.Lookup, backing (get node k).
func (v *nodeValue) ValueAt(k vm.Value) vm.Value {
	return v.ValueAtOr(k, vm.NIL)
}

// ValueAtOr implements vm.Lookup, backing (get node k default).
func (v *nodeValue) ValueAtOr(k vm.Value, dflt vm.Value) vm.Value {
	return v.nodeData().ValueAtOr(k, dflt)
}

// ValueAtKeyword implements vm.KeywordLookup, the fast path for (:k node).
func (v *nodeValue) ValueAtKeyword(k vm.Keyword) vm.Value {
	return v.ValueAtKeywordOr(k, vm.NIL)
}

// ValueAtKeywordOr implements vm.KeywordLookup for (:k node default).
func (v *nodeValue) ValueAtKeywordOr(k vm.Keyword, dflt vm.Value) vm.Value {
	return v.nodeData().ValueAtKeywordOr(k, dflt)
}

// Contains implements vm.Keyed, backing (contains? node k).
func (v *nodeValue) Contains(k vm.Value) vm.Boolean {
	return v.nodeData().Contains(k)
}

// Assoc implements vm.Associative. It returns a new ent.node wrapping a
// shallow-copied node with an updated data map; the receiver is never mutated.
func (v *nodeValue) Assoc(k, val vm.Value) vm.Associative {
	copy := *v.node
	copy.Data = v.nodeData().Assoc(k, val).(*vm.PersistentMap)
	return &nodeValue{node: &copy}
}

// Dissoc implements vm.Associative with the same copy-on-write discipline.
func (v *nodeValue) Dissoc(k vm.Value) vm.Associative {
	copy := *v.node
	copy.Data = v.nodeData().Dissoc(k).(*vm.PersistentMap)
	return &nodeValue{node: &copy}
}

// entNodeType is the ValueType of nodeValue. It exists so error messages and
// equality read "ent.node"; it intentionally cannot construct values from Go.
type theEntNodeType struct{}

func (t *theEntNodeType) String() string     { return t.Name() }
func (t *theEntNodeType) Type() vm.ValueType { return vm.TypeType }
func (t *theEntNodeType) Unbox() any         { return reflect.TypeFor[*theEntNodeType]() }
func (t *theEntNodeType) Name() string       { return "ent.node" }
func (t *theEntNodeType) Box(any) (vm.Value, error) {
	return vm.NIL, fmt.Errorf("ent.node values cannot be boxed from Go")
}

var entNodeType vm.ValueType = &theEntNodeType{}
