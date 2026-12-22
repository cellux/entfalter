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

func TestGraphName(t *testing.T) {
	g := New()
	if g.Name() != "" {
		t.Fatalf("New().Name() = %q, want empty", g.Name())
	}
	g.SetName("exec.ent")
	if g.Name() != "exec.ent" {
		t.Fatalf("Name() = %q, want exec.ent", g.Name())
	}
}

func TestValidNodeName(t *testing.T) {
	valid := []string{"a", "date2", "date-2", "install-pkg!", "_x", "x_1"}
	for _, name := range valid {
		if !ValidNodeName(name) {
			t.Errorf("ValidNodeName(%q) = false, want true", name)
		}
	}
	invalid := []string{"", ":a", "a/b", "a b", "a\tb", "a\nb", " a", "a "}
	for _, name := range invalid {
		if ValidNodeName(name) {
			t.Errorf("ValidNodeName(%q) = true, want false", name)
		}
	}
}

func TestSetNodeName(t *testing.T) {
	g := New()
	a := g.Add(execVar(), vm.String("a"))
	b := g.Add(execVar(), vm.String("b"))
	if err := g.SetNodeName(a, "first"); err != nil {
		t.Fatal(err)
	}
	if a.Name != "first" {
		t.Fatalf("a.Name = %q, want first", a.Name)
	}
	// Setting the same name again is idempotent.
	if err := g.SetNodeName(a, "first"); err != nil {
		t.Fatalf("re-setting the same name: %v", err)
	}
	if err := g.SetNodeName(b, "second"); err != nil {
		t.Fatal(err)
	}
	if b.Name != "second" {
		t.Fatalf("b.Name = %q, want second", b.Name)
	}
}

func TestSetNodeNameRejectsBadNames(t *testing.T) {
	g := New()
	n := g.Add(execVar(), vm.String("a"))
	for _, name := range []string{"", ":a", "a/b", "a b"} {
		if err := g.SetNodeName(n, name); err == nil {
			t.Errorf("SetNodeName(%q) succeeded, want an error", name)
		}
	}
	if n.Name != "" {
		t.Fatalf("rejected name mutated the node: %q", n.Name)
	}
}

func TestSetNodeNameRejectsForeignNode(t *testing.T) {
	g := New()
	g.Add(execVar(), vm.String("a"))
	foreign := New().Add(execVar(), vm.String("b"))
	if err := g.SetNodeName(foreign, "x"); err == nil {
		t.Fatal("SetNodeName accepted a node from another graph")
	}
	if err := g.SetNodeName(nil, "x"); err == nil {
		t.Fatal("SetNodeName accepted a nil node")
	}
}

func TestSetNodeNameRejectsRenameAndDuplicate(t *testing.T) {
	g := New()
	a := g.Add(execVar(), vm.String("a"))
	b := g.Add(execVar(), vm.String("b"))
	if err := g.SetNodeName(a, "alpha"); err != nil {
		t.Fatal(err)
	}
	if err := g.SetNodeName(a, "beta"); err == nil {
		t.Fatal("renaming a node succeeded, want an error")
	}
	if err := g.SetNodeName(b, "alpha"); err == nil {
		t.Fatal("duplicate name succeeded, want an error")
	}
	if b.Name != "" {
		t.Fatalf("failed SetNodeName mutated b: %q", b.Name)
	}
}

func TestNamedNodes(t *testing.T) {
	g := New()
	a := g.Add(execVar(), vm.String("a"))
	g.Add(execVar(), vm.String("b"))
	c := g.Add(execVar(), vm.String("c"))
	if err := g.SetNodeName(a, "alpha"); err != nil {
		t.Fatal(err)
	}
	if err := g.SetNodeName(c, "gamma"); err != nil {
		t.Fatal(err)
	}
	got := g.NamedNodes()
	if len(got) != 2 || got["alpha"] != a || got["gamma"] != c {
		t.Fatalf("NamedNodes() = %v, want {alpha:a gamma:c}", got)
	}
	// The snapshot is independent of later name changes.
	if err := g.SetNodeName(c, "gamma"); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("snapshot changed size: %v", got)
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

func TestNodeAssocPreservesCanonicalIdentity(t *testing.T) {
	g := New()
	n := g.Add(execVar(), vm.String("date"))
	base := WrapNode(n)

	updated := base.(vm.Associative).Assoc(vm.Keyword("result"), vm.String("ok"))

	got, ok := UnwrapNode(updated)
	if !ok {
		t.Fatal("UnwrapNode rejected the assoc'd node")
	}
	if got != n {
		t.Fatalf("UnwrapNode(assoc'd) = %p, want the canonical node %p", got, n)
	}
	if n.Data.RawCount() != 0 {
		t.Fatalf("Assoc mutated the canonical node Data: %v", n.Data)
	}
	data, ok := UnwrapNodeData(updated)
	if !ok {
		t.Fatal("UnwrapNodeData rejected the assoc'd node")
	}
	if got := data.ValueAt(vm.Keyword("result")); got != vm.String("ok") {
		t.Fatalf("assoc'd :result = %v, want ok", got)
	}

	// Dissoc on the override still yields the canonical pointer.
	dropped := updated.(vm.Associative).Dissoc(vm.Keyword("result"))
	if got, _ := UnwrapNode(dropped); got != n {
		t.Fatalf("UnwrapNode(dissoc'd) = %p, want %p", got, n)
	}
}

func TestNodeDissocOverridesLoadTimeData(t *testing.T) {
	g := New()
	n, err := g.AppendWithData(NewNode(execVar(), vm.String("x")), pmap(vm.Keyword("k"), vm.String("v")))
	if err != nil {
		t.Fatal(err)
	}
	if got := n.Data.ValueAt(vm.Keyword("k")); got != vm.String("v") {
		t.Fatalf("registered Data[:k] = %v, want v", got)
	}

	// Removing the last prepared key must produce a non-nil empty override so
	// the load-time value does not reappear through the fallback.
	dropped := WrapNode(n).(vm.Associative).Dissoc(vm.Keyword("k"))
	if got := dropped.(vm.Lookup).ValueAt(vm.Keyword("k")); got != vm.NIL {
		t.Fatalf("dissoc'd (get node :k) = %v, want nil", got)
	}
	data, ok := UnwrapNodeData(dropped)
	if !ok {
		t.Fatal("UnwrapNodeData rejected the dissoc'd node")
	}
	if data == nil || data.RawCount() != 0 {
		t.Fatalf("dissoc'd data = %v, want a non-nil empty override", data)
	}
}

func TestWrapNodeWithData(t *testing.T) {
	g := New()
	n := g.Add(execVar(), vm.String("x"))

	if got := WrapNodeWithData(nil, nil); got != vm.NIL {
		t.Fatalf("WrapNodeWithData(nil, nil) = %#v, want vm.NIL", got)
	}

	v := WrapNodeWithData(n, nil)
	data, ok := UnwrapNodeData(v)
	if !ok || data == nil || data.RawCount() != 0 {
		t.Fatalf("WrapNodeWithData(n, nil) data = %v (ok=%v), want an empty map override", data, ok)
	}
	if got, _ := UnwrapNode(v); got != n {
		t.Fatalf("UnwrapNode = %p, want the canonical node %p", got, n)
	}

	override := pmap(vm.Keyword("result"), vm.String("ok"))
	wv := WrapNodeWithData(n, override)
	got, ok := UnwrapNodeData(wv)
	if !ok || got != override {
		t.Fatalf("UnwrapNodeData = %v (ok=%v), want the explicit override", got, ok)
	}
}

func TestUnwrapNodeDataRejections(t *testing.T) {
	cases := map[string]vm.Value{
		"go nil":     nil,
		"nil value":  vm.NIL,
		"string":     vm.String("<ent.node 1>"),
		"wrong type": vm.MakeInt(1),
	}
	for name, v := range cases {
		t.Run(name, func(t *testing.T) {
			if got, ok := UnwrapNodeData(v); ok || got != nil {
				t.Fatalf("UnwrapNodeData(%#v) = (%v, true), want (nil, false)", v, got)
			}
		})
	}
	if got, ok := UnwrapNodeData(&nodeValue{node: nil}); ok || got != nil {
		t.Fatalf("UnwrapNodeData(nil-node wrapper) = (%v, true), want (nil, false)", got)
	}
	// With no override, the load-time Data is returned.
	g := New()
	n := g.Add(execVar(), vm.String("x"))
	if got, ok := UnwrapNodeData(WrapNode(n)); !ok || got != n.Data {
		t.Fatalf("UnwrapNodeData = %v (ok=%v), want n.Data %v", got, ok, n.Data)
	}
}

func TestNodeEqualsWithData(t *testing.T) {
	g := New()
	n := g.Add(execVar(), vm.String("x"))
	d := pmap(vm.Keyword("result"), vm.String("ok"))

	base := WrapNode(n)
	if base.(interface{ Equals(vm.Value) bool }).Equals(WrapNodeWithData(n, d)) {
		t.Fatal("WrapNode(n) Equals WrapNodeWithData(n, d) = true, want false")
	}
	if !WrapNodeWithData(n, d).(interface{ Equals(vm.Value) bool }).Equals(WrapNodeWithData(n, d)) {
		t.Fatal("equal overrides compare unequal, want true")
	}
	if WrapNodeWithData(n, d).(interface{ Equals(vm.Value) bool }).Equals(WrapNodeWithData(n, pmap(vm.Keyword("result"), vm.String("no")))) {
		t.Fatal("different overrides compare equal, want false")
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

// pmap builds a persistent map value from alternating keys and values.
func pmap(kvs ...vm.Value) *vm.PersistentMap {
	return vm.NewPersistentMap(kvs)
}
