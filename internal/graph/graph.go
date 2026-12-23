// Package graph defines Ent's generic node model and ordered node
// construction.
package graph

import (
	"fmt"
	"reflect"
	"strings"
	"unicode"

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
	name  string
	nodes []*Node
}

// New returns an empty graph.
func New() *Graph { return &Graph{} }

// NewWithNodes returns a graph holding the given existing nodes in order. It
// does not reassign IDs or validate membership: it is how a single node or an
// already-loaded file graph becomes a graph-valued component.
func NewWithNodes(nodes ...*Node) *Graph {
	return &Graph{nodes: append([]*Node(nil), nodes...)}
}

// AppendNodes appends existing nodes to the graph without reassigning IDs. It
// is how component graphs are concatenated for sequential composition.
func (g *Graph) AppendNodes(nodes ...*Node) {
	g.nodes = append(g.nodes, nodes...)
}

// Name returns the graph's optional display label (for example the source
// file's base name set by internal/load). It is empty for anonymous inline
// graphs.
func (g *Graph) Name() string { return g.name }

// SetName stores an optional display label for the graph. It never validates:
// the label is for reporting and error messages only.
func (g *Graph) SetName(name string) { g.name = name }

// ValidNodeName reports whether name is a valid unqualified node name: it must
// be non-empty, must not start with ':', must not contain '/', and must not
// contain whitespace. The same contract is enforced whether a name is supplied
// as a string or a keyword, so vm.Keyword(name) is always a valid simple
// keyword.
func ValidNodeName(name string) bool {
	if name == "" || strings.HasPrefix(name, ":") || strings.Contains(name, "/") {
		return false
	}
	for _, r := range name {
		if unicode.IsSpace(r) {
			return false
		}
	}
	return true
}

// SetNodeName tags node with name in the graph. It is the single explicit way
// a node acquires a name. It rejects invalid names, nodes that are not
// registered in this graph, renaming a node, and duplicate names within the
// graph.
func (g *Graph) SetNodeName(node *Node, name string) error {
	if node == nil {
		return fmt.Errorf("graph: node is nil")
	}
	if !ValidNodeName(name) {
		return fmt.Errorf("graph: invalid node name %q", name)
	}
	registered := false
	for _, n := range g.nodes {
		if n == node {
			registered = true
			break
		}
	}
	if !registered {
		return fmt.Errorf("graph: node is not in the active graph")
	}
	if node.Name != "" && node.Name != name {
		return fmt.Errorf("node %d is already named %q, cannot rename to %q", node.ID, node.Name, name)
	}
	for _, n := range g.nodes {
		if n != node && n.Name == name {
			return fmt.Errorf("duplicate node name %q in graph", name)
		}
	}
	node.Name = name
	return nil
}

// SetDetachedNodeName names a synthetic component node (for example a file or
// composition node produced by coercion) that is not registered in this graph.
// It applies the same name validation and duplicate check as SetNodeName but
// does not require membership, and it permits overriding a synthetic default
// name (for example a file node's basename), so `named` can name a path/graph
// component.
func (g *Graph) SetDetachedNodeName(node *Node, name string) error {
	if node == nil {
		return fmt.Errorf("graph: node is nil")
	}
	if !ValidNodeName(name) {
		return fmt.Errorf("graph: invalid node name %q", name)
	}
	for _, n := range g.nodes {
		if n != node && n.Name == name {
			return fmt.Errorf("duplicate node name %q in graph", name)
		}
	}
	node.Name = name
	return nil
}

// NamedNodes returns a shallow snapshot map of the graph's direct nodes that
// have a name, keyed by node name. It deliberately does not recurse into the
// sub-graphs of nested with-cleanup or parallel nodes.
func (g *Graph) NamedNodes() map[string]*Node {
	out := make(map[string]*Node)
	for _, n := range g.nodes {
		if n.Name != "" {
			out[n.Name] = n
		}
	}
	return out
}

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
	return g.AppendWithData(n, n.Data)
}

// AppendWithData registers a draft node (ID 0) in the graph with an explicit
// data map, assigning it the next ID. It has the same validation as Append but
// stores data instead of the node's own Data, so a defnode `prepare` that
// returns an ent.node carrying an updated data override is committed intact.
// A nil data map becomes vm.EmptyPersistentMap; the args slice is copied.
func (g *Graph) AppendWithData(n *Node, data *vm.PersistentMap) (*Node, error) {
	if n == nil {
		return nil, fmt.Errorf("graph: node is nil")
	}
	if n.Op == nil {
		return nil, fmt.Errorf("graph: node has no operator")
	}
	if n.ID != 0 {
		return nil, fmt.Errorf("graph: node %d is already registered", n.ID)
	}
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

// WrapNode returns the opaque ent.node let-go value wrapping n. A nil node
// wraps as vm.NIL so a Go nil never crosses the VM boundary.
func WrapNode(n *Node) vm.Value {
	if n == nil {
		return vm.NIL
	}
	return &nodeValue{node: n}
}

// WrapNodeWithData returns the opaque ent.node value wrapping n with an
// explicit immutable data override. It is how a runtime node snapshot is handed
// back into the VM: the canonical *Node pointer is preserved, so unwrapping
// still yields the node the graph registered. A nil node wraps as vm.NIL; a nil
// data map becomes vm.EmptyPersistentMap, distinguishing an explicit empty
// override from the data == nil fallback that WrapNode uses.
func WrapNodeWithData(n *Node, data *vm.PersistentMap) vm.Value {
	if n == nil {
		return vm.NIL
	}
	if data == nil {
		data = vm.EmptyPersistentMap
	}
	return &nodeValue{node: n, data: data}
}

// UnwrapNodeData extracts the effective immutable data map from a wrapped
// ent.node value. It reports false for nil, vm.NIL, non-node values, and a
// wrapper whose node is nil. The result is the explicit override when one is
// present, otherwise the node's load-time Data (or an empty map).
func UnwrapNodeData(v vm.Value) (*vm.PersistentMap, bool) {
	nv, ok := v.(*nodeValue)
	if !ok || nv == nil || nv.node == nil {
		return nil, false
	}
	return nv.nodeData(), true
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
	node *Node             // canonical *Node pointer, preserved across Assoc/Dissoc
	data *vm.PersistentMap // optional immutable override; nil falls back to node.Data
}

func (v *nodeValue) String() string     { return fmt.Sprintf("<ent.node %d>", v.node.ID) }
func (v *nodeValue) Type() vm.ValueType { return entNodeType }
func (v *nodeValue) Unbox() any         { return v }

// Hash must stay derived from the canonical node ID and never call
// (*vm.PersistentMap).Hash(): let-go v1.13.0's PersistentMap.Hash lazily writes
// non-atomic _hash/_hasHash fields, which would race under -race when
// concurrent engine.Run calls share a Graph. uint32(v.node.ID) preserves the
// Equals => Hash invariant because equal nodes share the same pointer/ID.
func (v *nodeValue) Hash() uint32 { return uint32(v.node.ID) }

func (v *nodeValue) Equals(other vm.Value) bool {
	o, ok := other.(*nodeValue)
	if !ok {
		return false
	}
	if v == nil || o == nil || v.node == nil || o.node == nil {
		return v == o
	}
	return o.node == v.node && o.nodeData().Equals(v.nodeData())
}

// nodeData returns the node's effective immutable data map: the explicit
// override when present, otherwise the node's load-time Data (treating a nil
// node or nil map as empty).
func (v *nodeValue) nodeData() *vm.PersistentMap {
	if v == nil {
		return vm.EmptyPersistentMap
	}
	if v.data != nil {
		return v.data
	}
	if v.node == nil || v.node.Data == nil {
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
	return &nodeValue{node: v.node, data: v.nodeData().Assoc(k, val).(*vm.PersistentMap)}
}

// Dissoc implements vm.Associative with the same copy-on-write discipline. It
// always yields a non-nil override, so removing the last prepared key cleanly
// shadows load-time Data rather than falling back to it.
func (v *nodeValue) Dissoc(k vm.Value) vm.Associative {
	return &nodeValue{node: v.node, data: v.nodeData().Dissoc(k).(*vm.PersistentMap)}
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
