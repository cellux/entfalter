package graph

import (
	"reflect"
	"testing"

	"github.com/nooga/let-go/pkg/rt"
	"github.com/nooga/let-go/pkg/vm"
)

// execVar builds a test operator var. It has no namespace pointer, which is
// allowed for Go-side fixtures.
func execVar() *vm.Var { return vm.NewVar(nil, "ent.core", "exec") }

func TestAddAssignsSequentialIDsAndPayload(t *testing.T) {
	g := New()
	op := execVar()
	a := g.Add(op, vm.String("date"))
	b := g.Add(op, vm.NewArrayVector([]vm.Value{vm.String("date"), vm.String("+%Y")}))

	if a.ID != 1 {
		t.Fatalf("first node ID = %d, want 1", a.ID)
	}
	if b.ID != 2 {
		t.Fatalf("second node ID = %d, want 2", b.ID)
	}
	if g.Len() != 2 {
		t.Fatalf("Len() = %d, want 2", g.Len())
	}
	if a.Op != op || b.Op != op {
		t.Errorf("ops = %v, %v; want the same operator var %v", a.Op, b.Op, op)
	}
	if s, ok := a.Args[0].(vm.String); !ok || string(s) != "date" {
		t.Errorf("a.Args[0] = %#v, want vm.String(date)", a.Args[0])
	}
	if vec, ok := b.Args[0].(vm.ArrayVector); !ok {
		t.Fatalf("b.Args[0] = %T, want vm.ArrayVector", b.Args[0])
	} else if got := []string{string(vec[0].(vm.String)), string(vec[1].(vm.String))}; !reflect.DeepEqual(got, []string{"date", "+%Y"}) {
		t.Errorf("b argv = %v, want [date +%%Y]", got)
	}
}

func TestAddCopiesArgs(t *testing.T) {
	g := New()
	args := []vm.Value{vm.String("a"), vm.String("b")}
	node := g.Add(execVar(), args...)
	args[0] = vm.String("mutated")
	if s, _ := node.Args[0].(vm.String); string(s) != "a" {
		t.Errorf("Add retained a reference to the caller's args slice: %q", s)
	}
}

func TestAssignNames(t *testing.T) {
	g := New()
	a := g.Add(execVar(), vm.String("a"))
	b := g.Add(execVar(), vm.String("b"))

	if err := g.AssignNames(map[string]*Node{"x": a, "y": b}); err != nil {
		t.Fatal(err)
	}
	if a.Name != "x" || b.Name != "y" {
		t.Fatalf("names = %q, %q; want x, y", a.Name, b.Name)
	}
}

func TestAssignNamesRejectsMultipleNames(t *testing.T) {
	g := New()
	a := g.Add(execVar(), vm.String("a"))
	g.Add(execVar(), vm.String("b"))

	err := g.AssignNames(map[string]*Node{"zeta": a, "alpha": a})
	if err == nil {
		t.Fatal("expected an error")
	}
	want := "node 1 is bound to multiple names: alpha, zeta"
	if err.Error() != want {
		t.Fatalf("error = %q, want %q", err, want)
	}
}

func TestWrapNodeNilIsNIL(t *testing.T) {
	if got := WrapNode(nil); got != vm.NIL {
		t.Fatalf("WrapNode(nil) = %#v, want vm.NIL", got)
	}
}

func TestWrapUnwrapNodeIdentity(t *testing.T) {
	n := New().Add(execVar(), vm.String("date"))

	v := WrapNode(n)
	got, ok := UnwrapNode(v)
	if !ok {
		t.Fatal("UnwrapNode rejected a wrapped node")
	}
	if got != n {
		t.Fatalf("UnwrapNode = %p, want %p", got, n)
	}
}

func TestWrapNodeValueSemantics(t *testing.T) {
	n := New().Add(execVar(), vm.String("date"))

	v := WrapNode(n)
	if got, want := v.String(), "<ent.node 1>"; got != want {
		t.Errorf("String() = %q, want %q", got, want)
	}
	if got, want := v.Type().Name(), "ent.node"; got != want {
		t.Errorf("Type().Name() = %q, want %q", got, want)
	}
	if v.Unbox() != v {
		t.Errorf("Unbox() = %#v, want the wrapper itself", v.Unbox())
	}
	if v.(interface{ Hash() uint32 }).Hash() != 1 {
		t.Errorf("Hash() = %d, want 1", v.(interface{ Hash() uint32 }).Hash())
	}
	if !v.(interface{ Equals(vm.Value) bool }).Equals(WrapNode(n)) {
		t.Errorf("Equals on the same node = false, want true")
	}
	if v.(interface{ Equals(vm.Value) bool }).Equals(WrapNode(New().Add(execVar()))) {
		t.Errorf("Equals on a distinct node = true, want false")
	}
	if v == vm.NIL || !vm.IsTruthy(v) {
		t.Errorf("wrapped node is not truthy")
	}
	if _, err := v.Type().Box(nil); err == nil {
		t.Errorf("ent.node Box succeeded, want an error")
	}
}

func TestWrapGraphNilIsNIL(t *testing.T) {
	if got := WrapGraph(nil); got != vm.NIL {
		t.Fatalf("WrapGraph(nil) = %#v, want vm.NIL", got)
	}
}

func TestWrapUnwrapGraphIdentity(t *testing.T) {
	g := New()
	g.Add(execVar(), vm.String("date"))

	v := WrapGraph(g)
	got, ok := UnwrapGraph(v)
	if !ok {
		t.Fatal("UnwrapGraph rejected a wrapped graph")
	}
	if got != g {
		t.Fatalf("UnwrapGraph = %p, want %p", got, g)
	}
}

func TestWrapGraphValueSemantics(t *testing.T) {
	g := New()
	g.Add(execVar(), vm.String("a"))
	g.Add(execVar(), vm.String("b"))

	v := WrapGraph(g)
	if got, want := v.String(), "<ent.graph 2>"; got != want {
		t.Errorf("String() = %q, want %q", got, want)
	}
	if got, want := v.Type().Name(), "ent.graph"; got != want {
		t.Errorf("Type().Name() = %q, want %q", got, want)
	}
	if v.Unbox() != v {
		t.Errorf("Unbox() = %#v, want the wrapper itself", v.Unbox())
	}
	if !v.(interface{ Equals(vm.Value) bool }).Equals(WrapGraph(g)) {
		t.Errorf("Equals on the same graph = false, want true")
	}
	if v.(interface{ Equals(vm.Value) bool }).Equals(WrapGraph(New())) {
		t.Errorf("Equals on a distinct graph = true, want false")
	}
	if v == vm.NIL || !vm.IsTruthy(v) {
		t.Errorf("wrapped graph is not truthy")
	}
	if _, err := v.Type().Box(nil); err == nil {
		t.Errorf("ent.graph Box succeeded, want an error")
	}
}

func TestUnwrapGraphRejections(t *testing.T) {
	cases := map[string]vm.Value{
		"go nil":     nil,
		"nil value":  vm.NIL,
		"string":     vm.String("<ent.graph 1>"),
		"wrong type": vm.MakeInt(1),
	}
	for name, v := range cases {
		t.Run(name, func(t *testing.T) {
			if got, ok := UnwrapGraph(v); ok || got != nil {
				t.Fatalf("UnwrapGraph(%#v) = (%v, true), want (nil, false)", v, got)
			}
		})
	}

	if got, ok := UnwrapGraph(&graphValue{graph: nil}); ok || got != nil {
		t.Fatalf("UnwrapGraph(nil-graph wrapper) = (%v, true), want (nil, false)", got)
	}
}

func TestUnwrapNodeRejections(t *testing.T) {
	cases := map[string]vm.Value{
		"go nil":     nil,
		"nil value":  vm.NIL,
		"string":     vm.String("<ent.node 1>"),
		"wrong type": vm.MakeInt(1),
	}
	for name, v := range cases {
		t.Run(name, func(t *testing.T) {
			if got, ok := UnwrapNode(v); ok || got != nil {
				t.Fatalf("UnwrapNode(%#v) = (%v, true), want (nil, false)", v, got)
			}
		})
	}

	// A wrapper whose node is nil must also be rejected.
	if got, ok := UnwrapNode(&nodeValue{node: nil}); ok || got != nil {
		t.Fatalf("UnwrapNode(nil-node wrapper) = (%v, true), want (nil, false)", got)
	}
}

func TestNewNodeIsDraft(t *testing.T) {
	n := NewNode(execVar(), vm.String("a"))
	if n.ID != 0 {
		t.Fatalf("draft node ID = %d, want 0", n.ID)
	}
	if n.Data == nil || n.Data.RawCount() != 0 {
		t.Fatalf("draft node Data = %v, want empty map", n.Data)
	}
}

func TestAppendAssignsIDAndValidates(t *testing.T) {
	g := New()
	draft := NewNode(execVar(), vm.String("a"))
	registered, err := g.Append(draft)
	if err != nil {
		t.Fatal(err)
	}
	if registered.ID != 1 {
		t.Fatalf("ID = %d, want 1", registered.ID)
	}
	if _, err := g.Append(registered); err == nil {
		t.Fatal("append of a registered node should fail")
	}
	if _, err := g.Append(nil); err == nil {
		t.Fatal("append of nil should fail")
	}
	if _, err := g.Append(&Node{}); err == nil {
		t.Fatal("append of a node without an operator should fail")
	}
	if len(g.Nodes()) != 1 {
		t.Fatalf("graph length = %d, want 1", len(g.Nodes()))
	}
}

func TestNodeDataLookupAndAssoc(t *testing.T) {
	g := New()
	n := g.Add(execVar(), vm.String("date"))
	base := WrapNode(n)
	assocd, ok := base.(vm.Associative)
	if !ok {
		t.Fatal("nodeValue does not implement vm.Associative")
	}
	updated := assocd.Assoc(vm.Keyword("cmd"), vm.String("ls"))

	// The original must be untouched (copy-on-write).
	if n.Data.RawCount() != 0 {
		t.Fatalf("original node data mutated: %v", n.Data)
	}

	lookup, ok := updated.(vm.Lookup)
	if !ok {
		t.Fatal("updated node does not implement vm.Lookup")
	}
	if got := lookup.ValueAt(vm.Keyword("cmd")); got != vm.String("ls") {
		t.Fatalf("(get node :cmd) = %v, want ls", got)
	}
	if got := lookup.ValueAtOr(vm.Keyword("missing"), vm.String("dflt")); got != vm.String("dflt") {
		t.Fatalf("(get node :missing :dflt) = %v, want dflt", got)
	}
	kl, ok := updated.(vm.KeywordLookup)
	if !ok {
		t.Fatal("updated node does not implement vm.KeywordLookup")
	}
	if got := kl.ValueAtKeyword(vm.Keyword("cmd")); got != vm.String("ls") {
		t.Fatalf("(:cmd node) = %v, want ls", got)
	}
	keyed, ok := updated.(vm.Keyed)
	if !ok {
		t.Fatal("updated node does not implement vm.Keyed")
	}
	if keyed.Contains(vm.Keyword("cmd")) != vm.TRUE {
		t.Fatal("(contains? node :cmd) = false, want true")
	}
	if keyed.Contains(vm.Keyword("nope")) != vm.FALSE {
		t.Fatal("(contains? node :nope) = true, want false")
	}

	dissocd := updated.(vm.Associative).Dissoc(vm.Keyword("cmd"))
	if dissocd.(vm.Keyed).Contains(vm.Keyword("cmd")) != vm.FALSE {
		t.Fatal("dissoc did not remove the key")
	}
	// The intermediate node is still intact.
	if keyed.Contains(vm.Keyword("cmd")) != vm.TRUE {
		t.Fatal("dissoc mutated the source node")
	}

	// An explicit nil value must NOT fall back to the default (standard Clojure
	// get / keyword-lookup semantics).
	withNil := assocd.Assoc(vm.Keyword("empty"), vm.NIL)
	if got := withNil.(vm.Lookup).ValueAtOr(vm.Keyword("empty"), vm.String("dflt")); got != vm.NIL {
		t.Fatalf("(get node :empty :dflt) = %v, want nil", got)
	}
	if got := withNil.(vm.KeywordLookup).ValueAtKeywordOr(vm.Keyword("empty"), vm.String("dflt")); got != vm.NIL {
		t.Fatalf("(:empty node :dflt) = %v, want nil", got)
	}
}

func TestNodeIsNotAMap(t *testing.T) {
	g := New()
	got, err := rt.CoreIsMap(WrapNode(g.Add(execVar())))
	if err != nil {
		t.Fatal(err)
	}
	if got != vm.FALSE {
		t.Fatal("(map? node) = true, want false")
	}
}
