package core

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nooga/let-go/pkg/compiler"
	"github.com/nooga/let-go/pkg/rt"
	"github.com/nooga/let-go/pkg/vm"

	"ent/internal/graph"
	"ent/internal/pygen"
)

// primFn returns the root Fn of a private ent.core var.
func primFn(t *testing.T, name string) vm.Fn {
	t.Helper()
	ns := Namespace()
	if ns == nil {
		t.Fatal("ent.core namespace is not registered")
	}
	v := ns.LookupLocal(vm.Symbol(name))
	if v == nil {
		t.Fatalf("ent.core/%s is not defined", name)
	}
	fn, ok := v.Root().(vm.Fn)
	if !ok {
		t.Fatalf("ent.core/%s root is %T, want vm.Fn", name, v.Root())
	}
	return fn
}

// fakeContext records RPC calls and returns canned values. It implements the
// full ExecContext surface so it can drive both rpc* and the composition
// primitives.
type rpcCall struct {
	node *graph.Node
	op   string
	args []vm.Value
}

type fakeContext struct {
	calls []rpcCall
	ret   vm.Value
	err   error

	ensured   []string
	loadedOps map[string]bool
	subGraphs []*graph.Graph
	runOn     []*graph.Node
	targets   map[*graph.Node]Target
	nodeState map[*graph.Node]*vm.PersistentMap

	ensureErr  error
	runSubErr  error
	runOnErr   error
	setNodeErr error

	// subErrFor, when set, overrides runSubErr per sub-graph.
	subErrFor func(g *graph.Graph) error

	// parallel recording.
	parallelNode     *graph.Node
	parallelBranches []*graph.Graph
	parallelErr      error
	parallelOutcomes []BranchOutcome
}

func (c *fakeContext) RPC(node *graph.Node, op string, args []vm.Value) (vm.Value, error) {
	c.calls = append(c.calls, rpcCall{node: node, op: op, args: append([]vm.Value(nil), args...)})
	return c.ret, c.err
}

func (c *fakeContext) EnsurePythonOp(name, source string) error {
	c.ensured = append(c.ensured, name)
	return c.ensureErr
}

func (c *fakeContext) HasPythonOp(name string) bool {
	return c.loadedOps[name]
}

func (c *fakeContext) RunSubGraph(g *graph.Graph) error {
	c.subGraphs = append(c.subGraphs, g)
	if c.subErrFor != nil {
		return c.subErrFor(g)
	}
	return c.runSubErr
}

func (c *fakeContext) RegisterTarget(node *graph.Node, target Target) {
	if c.targets == nil {
		c.targets = make(map[*graph.Node]Target)
	}
	c.targets[node] = target
}

func (c *fakeContext) LookupTarget(node *graph.Node) (Target, bool) {
	target, ok := c.targets[node]
	return target, ok
}

func (c *fakeContext) SetNodeData(node *graph.Node, data *vm.PersistentMap) error {
	if c.setNodeErr != nil {
		return c.setNodeErr
	}
	if c.nodeState == nil {
		c.nodeState = make(map[*graph.Node]*vm.PersistentMap)
	}
	c.nodeState[node] = data
	return nil
}

func (c *fakeContext) LookupNodeData(node *graph.Node) (*vm.PersistentMap, bool) {
	data, ok := c.nodeState[node]
	return data, ok
}

func (c *fakeContext) RunOnTarget(node *graph.Node, target Target, subGraph *graph.Graph) error {
	c.runOn = append(c.runOn, node)
	return c.runOnErr
}

func (c *fakeContext) RunTestSuite(node *graph.Node, branches []*graph.Graph) ([]BranchOutcome, error) {
	return c.RunParallel(node, branches)
}

func (c *fakeContext) RunParallel(node *graph.Node, branches []*graph.Graph) ([]BranchOutcome, error) {
	c.parallelNode = node
	c.parallelBranches = branches
	if c.parallelErr != nil {
		return c.parallelOutcomes, c.parallelErr
	}
	if c.parallelOutcomes != nil {
		return c.parallelOutcomes, nil
	}
	outcomes := make([]BranchOutcome, len(branches))
	for i, b := range branches {
		name := b.Name()
		if name == "" {
			name = fmt.Sprintf("branch-%d", i)
		}
		outcomes[i] = BranchOutcome{Index: i, Name: name, Status: "ok"}
	}
	return outcomes, nil
}

func TestCoreInitializesEagerly(t *testing.T) {
	if err := InitErr(); err != nil {
		t.Fatalf("InitErr() = %v, want nil", err)
	}
	if Namespace() == nil {
		t.Fatal("ent.core namespace is not registered")
	}
	if cur, ok := rt.CurrentNS.Deref().(*vm.Namespace); ok && cur == Namespace() {
		t.Fatal("init left rt.CurrentNS pointing at ent.core")
	}
}

func TestExecVarIdentity(t *testing.T) {
	v := ExecVar()
	if v == nil {
		t.Fatal("ExecVar() = nil")
	}
	if v.NS() != NamespaceName || v.VarName() != "exec" {
		t.Fatalf("ExecVar() = %s, want #'ent.core/exec", v)
	}
	if v.IsPrivate() {
		t.Fatal("exec must be public")
	}
}

func TestPublicAndPrivateVars(t *testing.T) {
	pub := Namespace().PublicVars()
	want := []string{
		"exec", "graph", "with-cleanup", "run", "qemu-vm", "defnode", "py-rpc",
		"resolve-node", "named", "parallel", "check", "check-node", "test-suite",
		"require",
	}
	if len(pub) != len(want) {
		t.Fatalf("ent.core has %d public vars (%v), want %v", len(pub), keys(pub), want)
	}
	for _, name := range want {
		if _, ok := pub[vm.Symbol(name)]; !ok {
			t.Errorf("public vars = %v, want it to include %s", keys(pub), name)
		}
	}

	priv := []string{
		"add-node*", "node-op*", "node-args*", "rpc*",
		"active-base-dir*", "compose-graph*", "compose-parallel*", "compose-test-suite*",
		"coerce-component*", "coerce-node*", "run-branches*", "run-test-suite*",
		"with-cleanup*", "ensure-python-op*", "register-target*", "run-targets*", "run-with-cleanup*",
		"graph?*", "node?*", "run-node", "file-node", "test-suite-op",
		"make-node*", "commit-node*", "attach-node-run*", "lookup-node-run*", "has-python-op?*",
		"resolve-node*", "name-node*", "run-parallel*", "require*",
	}
	for _, name := range priv {
		v := Namespace().LookupLocal(vm.Symbol(name))
		if v == nil {
			t.Fatalf("ent.core/%s is not defined", name)
		}
		if !v.IsPrivate() {
			t.Errorf("ent.core/%s is not private", name)
		}
	}
}

func TestRunNodeMultiFnName(t *testing.T) {
	mm, err := runNodeMultiFn()
	if err != nil {
		t.Fatal(err)
	}
	if got, want := mm.String(), "<multifn run-node>"; got != want {
		t.Fatalf("run-node = %q, want %q", got, want)
	}
}

func TestAddNodeRequiresVar(t *testing.T) {
	add := primFn(t, "add-node*")
	var typedNil *vm.Var
	cases := map[string]vm.Value{
		"string":    vm.String("exec"),
		"nil":       vm.NIL,
		"go nil":    nil,
		"typed nil": typedNil,
		"int":       vm.MakeInt(1),
	}
	for name, op := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := add.Invoke([]vm.Value{op, vm.String("date")}); err == nil {
				t.Fatalf("add-node* accepted %T, want an error", op)
			}
		})
	}
}

func TestAddNodeRequiresActiveGraph(t *testing.T) {
	add := primFn(t, "add-node*")
	if _, err := add.Invoke([]vm.Value{ExecVar(), vm.String("date")}); err == nil {
		t.Fatal("add-node* succeeded with no active graph")
	}
}

func TestWithActiveGraphValidation(t *testing.T) {
	if err := WithActiveGraph(nil, func() error { return nil }); err == nil {
		t.Fatal("WithActiveGraph(nil, fn) succeeded, want an error")
	}
	if err := WithActiveGraph(graph.New(), nil); err == nil {
		t.Fatal("WithActiveGraph(g, nil) succeeded, want an error")
	}
}

func TestAddNodeBuildsIntoActiveGraph(t *testing.T) {
	g := graph.New()
	var built *graph.Node
	err := WithActiveGraph(g, func() error {
		v, err := primFn(t, "add-node*").Invoke([]vm.Value{ExecVar(), vm.String("date")})
		if err != nil {
			return err
		}
		n, ok := graph.UnwrapNode(v)
		if !ok {
			return fmt.Errorf("add-node* did not return an ent.node")
		}
		built = n
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if g.Len() != 1 || built == nil {
		t.Fatalf("graph has %d nodes, built = %v", g.Len(), built)
	}
	if built.Op != ExecVar() {
		t.Fatalf("node op = %v, want #'ent.core/exec", built.Op)
	}
	if s, ok := built.Args[0].(vm.String); !ok || string(s) != "date" {
		t.Fatalf("node arg = %#v, want date", built.Args[0])
	}
	// The active graph must be cleared once fn returns.
	if _, err := primFn(t, "add-node*").Invoke([]vm.Value{ExecVar(), vm.String("date")}); err == nil {
		t.Fatal("add-node* still has an active graph after WithActiveGraph returned")
	}
}

func TestNodeAccessors(t *testing.T) {
	g := graph.New()
	node := g.Add(ExecVar(), vm.String("date"), vm.MakeInt(2))

	op, err := primFn(t, "node-op*").Invoke([]vm.Value{graph.WrapNode(node)})
	if err != nil {
		t.Fatal(err)
	}
	if op != vm.Value(ExecVar()) {
		t.Fatalf("node-op* = %v, want #'ent.core/exec", op)
	}

	args, err := primFn(t, "node-args*").Invoke([]vm.Value{graph.WrapNode(node)})
	if err != nil {
		t.Fatal(err)
	}
	vec, ok := args.(vm.ArrayVector)
	if !ok {
		t.Fatalf("node-args* = %T, want vm.ArrayVector", args)
	}
	if len(vec) != 2 {
		t.Fatalf("node-args* = %v, want 2 elements", vec)
	}
}

func TestNodeAccessorsRejectNonNodes(t *testing.T) {
	for _, name := range []string{"node-op*", "node-args*"} {
		t.Run(name, func(t *testing.T) {
			if _, err := primFn(t, name).Invoke([]vm.Value{vm.String("x")}); err == nil {
				t.Fatalf("%s accepted a string", name)
			}
			if _, err := primFn(t, name).Invoke(nil); err == nil {
				t.Fatalf("%s accepted zero arguments", name)
			}
		})
	}
}

func TestRunNodeDispatchesExec(t *testing.T) {
	ctx := &fakeContext{ret: vm.NIL}
	node := graph.New().Add(ExecVar(), vm.String("date"))

	if err := RunNode(ctx, node); err != nil {
		t.Fatalf("RunNode: %v", err)
	}
	if len(ctx.calls) != 1 {
		t.Fatalf("RPC called %d times, want 1", len(ctx.calls))
	}
	execOp := Namespace().LookupLocal(vm.Symbol("exec-op"))
	wantOp, err := pygen.OpName(execOp)
	if err != nil {
		t.Fatal(err)
	}
	if len(ctx.ensured) != 1 || ctx.ensured[0] != wantOp {
		t.Errorf("EnsurePythonOp calls = %v, want [%s]", ctx.ensured, wantOp)
	}
	call := ctx.calls[0]
	if call.op != wantOp {
		t.Errorf("wire op = %q, want %s", call.op, wantOp)
	}
	if call.node != node {
		t.Errorf("RPC node = %p, want %p", call.node, node)
	}
	if len(call.args) != 1 || call.args[0] != vm.Value(vm.String("date")) {
		t.Errorf("RPC args = %v, want [date]", call.args)
	}
}

func TestExecRunStoresResult(t *testing.T) {
	ret := pmap(vm.String("stdout"), vm.String("hi"))
	ctx := &fakeContext{ret: ret}
	node := graph.New().Add(ExecVar(), vm.String("date"))
	if err := RunNode(ctx, node); err != nil {
		t.Fatal(err)
	}
	data, ok := ctx.LookupNodeData(node)
	if !ok {
		t.Fatal("exec did not store a runtime snapshot")
	}
	if got := data.ValueAt(vm.Keyword("result")); got != ret {
		t.Fatalf("exec :result = %v, want the RPC result", got)
	}
	// The stored snapshot stays readable through resolve-node*.
	resolved := resolveNodePrim(t, ctx, node)
	if got := resolved.(vm.Lookup).ValueAt(vm.Keyword("result")); got != ret {
		t.Fatalf("resolve-node* :result = %v, want the RPC result", got)
	}
}

func TestRunNodeRejectsWrongArgCount(t *testing.T) {
	for name, args := range map[string][]vm.Value{
		"zero": nil,
		"two":  {vm.String("a"), vm.String("b")},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := &fakeContext{}
			node := graph.New().Add(ExecVar(), args...)
			err := RunNode(ctx, node)
			if err == nil {
				t.Fatal("RunNode succeeded, want an error")
			}
			if !strings.Contains(err.Error(), "exec: expected 1 argument") {
				t.Fatalf("err = %v, want an exec arity error", err)
			}
			if len(ctx.calls) != 0 {
				t.Fatalf("RPC called %d times, want 0", len(ctx.calls))
			}
		})
	}
}

func TestRunNodeValidation(t *testing.T) {
	ctx := &fakeContext{}
	valid := graph.New().Add(ExecVar(), vm.String("date"))

	if err := RunNode(nil, valid); err == nil {
		t.Error("RunNode(nil ctx) succeeded")
	}
	if err := RunNode(ctx, nil); err == nil {
		t.Error("RunNode(nil node) succeeded")
	}
	if err := RunNode(ctx, &graph.Node{ID: 1}); err == nil {
		t.Error("RunNode(node with nil Op) succeeded")
	}
}

func TestRunNodeMissingMethod(t *testing.T) {
	other := vm.NewVar(nil, "ent.test", "other")
	node := graph.New().Add(other, vm.String("x"))
	err := RunNode(&fakeContext{}, node)
	if err == nil {
		t.Fatal("RunNode succeeded for an unregistered op")
	}
	if !strings.Contains(err.Error(), "run-node") {
		t.Fatalf("err = %v, want it to mention run-node", err)
	}
}

func TestRunNodePreservesGoErrors(t *testing.T) {
	sentinel := errors.New("sentinel")
	for name, ctxErr := range map[string]error{
		"direct":  sentinel,
		"wrapped": fmt.Errorf("wrapped: %w", sentinel),
	} {
		t.Run(name, func(t *testing.T) {
			ctx := &fakeContext{err: ctxErr}
			node := graph.New().Add(ExecVar(), vm.String("date"))
			err := RunNode(ctx, node)
			if !errors.Is(err, sentinel) {
				t.Fatalf("err = %v, want it to wrap the sentinel", err)
			}
		})
	}
}

func TestRunNodeNormalizesNilResult(t *testing.T) {
	ctx := &fakeContext{ret: nil, err: nil}
	node := graph.New().Add(ExecVar(), vm.String("date"))
	if err := RunNode(ctx, node); err != nil {
		t.Fatalf("RunNode: %v", err)
	}
}

func TestRegisterRemoveMethodValidation(t *testing.T) {
	fn, err := vm.NativeFnType.Wrap(func([]vm.Value) (vm.Value, error) { return vm.NIL, nil })
	if err != nil {
		t.Fatal(err)
	}
	if err := RegisterMethod(nil, fn.(vm.Fn)); err == nil {
		t.Error("RegisterMethod(nil, fn) succeeded")
	}
	op := vm.NewVar(nil, "ent.test", "custom")
	if err := RegisterMethod(op, nil); err == nil {
		t.Error("RegisterMethod(op, nil) succeeded")
	}
	if err := RemoveMethod(nil); err == nil {
		t.Error("RemoveMethod(nil) succeeded")
	}
}

func TestRegisterMethodExecutesThroughRunNode(t *testing.T) {
	op := vm.NewVar(nil, "ent.test", "custom")
	fn, err := vm.NativeFnType.Wrap(func(args []vm.Value) (vm.Value, error) {
		ctx, ok := UnwrapContext(args[0])
		if !ok {
			return vm.NIL, fmt.Errorf("method: no execution context")
		}
		node, ok := graph.UnwrapNode(args[1])
		if !ok {
			return vm.NIL, fmt.Errorf("method: no node")
		}
		return ctx.RPC(node, "custom-wire", node.Args)
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := RegisterMethod(op, fn.(vm.Fn)); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := RemoveMethod(op); err != nil {
			t.Fatalf("RemoveMethod: %v", err)
		}
	}()

	ctx := &fakeContext{ret: vm.NIL}
	node := graph.New().Add(op, vm.String("x"))
	if err := RunNode(ctx, node); err != nil {
		t.Fatalf("RunNode: %v", err)
	}
	if len(ctx.calls) != 1 || ctx.calls[0].op != "custom-wire" {
		t.Fatalf("RPC calls = %+v, want one custom-wire call", ctx.calls)
	}
	if len(ctx.calls[0].args) != 1 || ctx.calls[0].args[0] != vm.Value(vm.String("x")) {
		t.Fatalf("RPC args = %v, want [x]", ctx.calls[0].args)
	}

	// A Go-registered method calling ctx.RPC directly must also preserve
	// Go sentinel errors and normalize (nil, nil) returns.
	sentinel := errors.New("custom rpc failed")
	failCtx := &fakeContext{err: sentinel}
	if err := RunNode(failCtx, node); !errors.Is(err, sentinel) {
		t.Fatalf("RunNode on failing Go op = %v, want it to wrap %v", err, sentinel)
	}
	nilCtx := &fakeContext{ret: nil, err: nil}
	if err := RunNode(nilCtx, node); err != nil {
		t.Fatalf("RunNode on (nil, nil) Go op = %v, want nil", err)
	}
}

func TestUnwrapContextRejections(t *testing.T) {
	cases := map[string]vm.Value{
		"go nil":     nil,
		"nil value":  vm.NIL,
		"string":     vm.String("<ent.ctx>"),
		"wrong type": vm.MakeInt(1),
	}
	for name, v := range cases {
		t.Run(name, func(t *testing.T) {
			if got, ok := UnwrapContext(v); ok || got != nil {
				t.Fatalf("UnwrapContext(%#v) = (%v, true), want (nil, false)", v, got)
			}
		})
	}
	if got, ok := UnwrapContext(&ctxValue{ctx: nil}); ok || got != nil {
		t.Fatalf("UnwrapContext(nil-ctx wrapper) = (%v, true), want (nil, false)", got)
	}
}

func TestContextValueSemantics(t *testing.T) {
	ctx := &fakeContext{}
	v := wrapContext(ctx)
	if got, want := v.String(), "<ent.ctx>"; got != want {
		t.Errorf("String() = %q, want %q", got, want)
	}
	if got, want := v.Type().Name(), "ent.ctx"; got != want {
		t.Errorf("Type().Name() = %q, want %q", got, want)
	}
	if v.Unbox() != v {
		t.Errorf("Unbox() = %#v, want the wrapper itself", v.Unbox())
	}
	if !v.(interface{ Equals(vm.Value) bool }).Equals(v) {
		t.Errorf("Equals on the same wrapper = false, want true")
	}
	if v.(interface{ Equals(vm.Value) bool }).Equals(wrapContext(ctx)) {
		t.Errorf("Equals on a distinct wrapper = true, want false")
	}
	if _, err := v.Type().Box(nil); err == nil {
		t.Errorf("ent.ctx Box succeeded, want an error")
	}
}

func keys(m map[vm.Symbol]*vm.Var) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, string(k))
	}
	return out
}

// --- Load context and composition primitives ---

func TestWithNestedLoadContext(t *testing.T) {
	if err := WithNestedLoadContext(graph.New(), "", func() error { return nil }); err == nil {
		t.Fatal("WithNestedLoadContext outside a load succeeded, want an error")
	}

	outer := graph.New()
	inner := graph.New()
	called := false
	err := WithLoadContext(outer, "/outer", nil, func() error {
		if dir, ok := activeBaseDir(); !ok || dir != "/outer" {
			return fmt.Errorf("outer base dir = %q (ok=%v), want /outer", dir, ok)
		}
		if err := WithNestedLoadContext(inner, "/inner", func() error {
			called = true
			if dir, ok := activeBaseDir(); !ok || dir != "/inner" {
				return fmt.Errorf("inner base dir = %q (ok=%v), want /inner", dir, ok)
			}
			if _, err := primFn(t, "add-node*").Invoke([]vm.Value{ExecVar(), vm.String("inner")}); err != nil {
				return err
			}
			return nil
		}); err != nil {
			return err
		}
		if dir, ok := activeBaseDir(); !ok || dir != "/outer" {
			return fmt.Errorf("base dir not restored: %q (ok=%v)", dir, ok)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !called {
		t.Fatal("nested callback was not called")
	}
	if inner.Len() != 1 {
		t.Fatalf("inner graph has %d nodes, want 1", inner.Len())
	}
	if outer.Len() != 0 {
		t.Fatalf("outer graph has %d nodes, want 0", outer.Len())
	}
}

func TestActiveBaseDirPrim(t *testing.T) {
	if _, err := primFn(t, "active-base-dir*").Invoke(nil); err == nil {
		t.Fatal("active-base-dir* succeeded with no load")
	}
	err := WithLoadContext(graph.New(), "/base", nil, func() error {
		v, err := primFn(t, "active-base-dir*").Invoke(nil)
		if err != nil {
			return err
		}
		if v != vm.Value(vm.String("/base")) {
			return fmt.Errorf("active-base-dir* = %v, want /base", v)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestComposeGraphPrim(t *testing.T) {
	outer := graph.New()
	newThunk := func(cmd string) vm.Value {
		fn, err := vm.NativeFnType.Wrap(func([]vm.Value) (vm.Value, error) {
			return primFn(t, "add-node*").Invoke([]vm.Value{ExecVar(), vm.String(cmd)})
		})
		if err != nil {
			t.Fatal(err)
		}
		return fn
	}
	thunks := vm.NewArrayVector([]vm.Value{newThunk("x"), newThunk("y")})

	var node *graph.Node
	err := WithLoadContext(outer, "", nil, func() error {
		v, err := primFn(t, "compose-graph*").Invoke([]vm.Value{vm.NIL, thunks})
		if err != nil {
			return err
		}
		node, _ = graph.UnwrapNode(v)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if node == nil || node.Op.VarName() != "graph" {
		t.Fatalf("compose-graph* = %v, want a graph composition node", node)
	}
	args, ok := node.Args[0].(vm.ArrayVector)
	if !ok || len(args) != 2 {
		t.Fatalf("graph branches = %v, want 2 component graphs", node.Args[0])
	}
	if outer.Len() != 0 {
		t.Fatalf("outer graph has %d nodes, want 0", outer.Len())
	}

	if _, err := primFn(t, "compose-graph*").Invoke([]vm.Value{vm.NIL, thunks}); err == nil {
		t.Fatal("compose-graph* succeeded with no load")
	}
}

func TestCoerceComponentPrim(t *testing.T) {
	imported := graph.New()
	imported.Add(ExecVar(), vm.String("imported"))
	node := graph.New().Add(ExecVar(), vm.String("node"))

	assertGraph := func(v vm.Value, wantLen int, what string) *graph.Graph {
		t.Helper()
		g, ok := graph.UnwrapGraph(v)
		if !ok {
			t.Fatalf("%s: coerce-component* = %T, want an ent.graph", what, v)
		}
		if g.Len() != wantLen {
			t.Fatalf("%s: graph has %d nodes, want %d", what, g.Len(), wantLen)
		}
		return g
	}

	v, err := primFn(t, "coerce-component*").Invoke([]vm.Value{graph.WrapGraph(imported)})
	if err != nil {
		t.Fatal(err)
	}
	if g := assertGraph(v, 1, "graph"); g.Nodes()[0] != imported.Nodes()[0] {
		t.Fatal("graph component lost node identity")
	}

	v, err = primFn(t, "coerce-component*").Invoke([]vm.Value{graph.WrapNode(node)})
	if err != nil {
		t.Fatal(err)
	}
	if g := assertGraph(v, 1, "node"); g.Nodes()[0] != node {
		t.Fatal("node component lost node identity")
	}

	v, err = primFn(t, "coerce-component*").Invoke([]vm.Value{vm.NewArrayVector([]vm.Value{graph.WrapNode(node), graph.WrapGraph(imported)})})
	if err != nil {
		t.Fatal(err)
	}
	assertGraph(v, 2, "vector")

	if _, err := primFn(t, "coerce-component*").Invoke([]vm.Value{vm.MakeInt(7)}); err == nil {
		t.Fatal("coerce-component* accepted an integer")
	}
}

func TestWithCleanupPrim(t *testing.T) {
	body := graph.New()
	cleanup := graph.New()
	err := WithActiveGraph(graph.New(), func() error {
		v, err := primFn(t, "with-cleanup*").Invoke([]vm.Value{graph.WrapGraph(body), graph.WrapGraph(cleanup)})
		if err != nil {
			return err
		}
		node, ok := graph.UnwrapNode(v)
		if !ok {
			return fmt.Errorf("with-cleanup* did not return a node")
		}
		if node.Op.VarName() != "with-cleanup" {
			return fmt.Errorf("op = %s, want with-cleanup", node.Op.VarName())
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := primFn(t, "with-cleanup*").Invoke([]vm.Value{vm.String("x"), graph.WrapGraph(cleanup)}); err == nil {
		t.Fatal("with-cleanup* accepted a non-graph body")
	}
}

func TestRunWithCleanupDualFailureRules(t *testing.T) {
	body := graph.New()
	cleanup := graph.New()
	plain := errors.New("plain")

	cases := []struct {
		name             string
		bodyErr          error
		cleanupErr       error
		wantNil          bool
		wantIs           error
		wantMsg          string
		forbidNodeFailed bool
	}{
		{name: "both nil", wantNil: true},
		{name: "body only", bodyErr: plain, wantIs: plain},
		{name: "cleanup only", cleanupErr: plain, wantIs: plain},
		{name: "both node failures", bodyErr: ErrNodeFailed, cleanupErr: ErrNodeFailed, wantIs: ErrNodeFailed},
		{name: "body node failure cleanup plain", bodyErr: ErrNodeFailed, cleanupErr: plain, wantMsg: "cleanup failed after node failure", forbidNodeFailed: true},
		{name: "body plain cleanup node failure", bodyErr: plain, cleanupErr: ErrNodeFailed, wantIs: plain, wantMsg: "cleanup also failed", forbidNodeFailed: true},
		{name: "both plain", bodyErr: plain, cleanupErr: errors.New("other"), wantMsg: "cleanup failed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := &fakeContext{}
			ctx.subErrFor = func(g *graph.Graph) error {
				if g == body {
					return tc.bodyErr
				}
				return tc.cleanupErr
			}
			v, err := primFn(t, "run-with-cleanup*").Invoke([]vm.Value{wrapContext(ctx), graph.WrapGraph(body), graph.WrapGraph(cleanup)})
			_ = v
			if tc.wantNil {
				if err != nil {
					t.Fatalf("err = %v, want nil", err)
				}
				return
			}
			if err == nil {
				t.Fatal("expected an error")
			}
			if tc.wantIs != nil && !errors.Is(err, tc.wantIs) {
				t.Fatalf("err = %v, want it to wrap %v", err, tc.wantIs)
			}
			if tc.forbidNodeFailed && errors.Is(err, ErrNodeFailed) {
				t.Fatalf("err = %v, must not be ErrNodeFailed", err)
			}
			if tc.wantMsg != "" && !strings.Contains(err.Error(), tc.wantMsg) {
				t.Fatalf("err = %v, want %q", err, tc.wantMsg)
			}
			if len(ctx.subGraphs) != 2 {
				t.Fatalf("RunSubGraph called %d times, want 2 (cleanup must always run)", len(ctx.subGraphs))
			}
		})
	}
}

func TestEnsurePythonOpPrim(t *testing.T) {
	ctx := &fakeContext{}
	v, err := primFn(t, "ensure-python-op*").Invoke([]vm.Value{wrapContext(ctx), vm.String("qemu_vm"), vm.String("source")})
	if err != nil {
		t.Fatal(err)
	}
	if v != vm.NIL {
		t.Fatalf("result = %v, want nil", v)
	}
	if len(ctx.ensured) != 1 || ctx.ensured[0] != "qemu_vm" {
		t.Fatalf("ensured = %v", ctx.ensured)
	}
	if _, err := primFn(t, "ensure-python-op*").Invoke([]vm.Value{wrapContext(ctx), vm.String(""), vm.String("s")}); err == nil {
		t.Fatal("empty name accepted")
	}
	if _, err := primFn(t, "ensure-python-op*").Invoke([]vm.Value{wrapContext(ctx), vm.String("n"), vm.String("")}); err == nil {
		t.Fatal("empty source accepted")
	}
}

func TestRegisterTargetPrim(t *testing.T) {
	ctx := &fakeContext{}
	node := graph.New().Add(ExecVar(), vm.String("x"))
	target := vm.Map{
		vm.Keyword("host"):     vm.String("127.0.0.1"),
		vm.Keyword("port"):     vm.MakeInt(2222),
		vm.Keyword("user"):     vm.String("ent"),
		vm.Keyword("key_path"): vm.String("/k"),
	}
	if _, err := primFn(t, "register-target*").Invoke([]vm.Value{wrapContext(ctx), graph.WrapNode(node), target}); err != nil {
		t.Fatal(err)
	}
	got, ok := ctx.targets[node]
	if !ok || got.Host != "127.0.0.1" || got.Port != 2222 || got.User != "ent" || got.IdentityFile != "/k" {
		t.Fatalf("target = %+v (ok=%v)", got, ok)
	}

	for name, bad := range map[string]vm.Map{
		"missing host": {vm.Keyword("port"): vm.MakeInt(1), vm.Keyword("user"): vm.String("u"), vm.Keyword("key_path"): vm.String("k")},
		"port zero":    {vm.Keyword("host"): vm.String("h"), vm.Keyword("port"): vm.MakeInt(0), vm.Keyword("user"): vm.String("u"), vm.Keyword("key_path"): vm.String("k")},
		"empty user":   {vm.Keyword("host"): vm.String("h"), vm.Keyword("port"): vm.MakeInt(1), vm.Keyword("user"): vm.String(""), vm.Keyword("key_path"): vm.String("k")},
		"empty key":    {vm.Keyword("host"): vm.String("h"), vm.Keyword("port"): vm.MakeInt(1), vm.Keyword("user"): vm.String("u"), vm.Keyword("key_path"): vm.String("")},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := primFn(t, "register-target*").Invoke([]vm.Value{wrapContext(ctx), graph.WrapNode(node), bad}); err == nil {
				t.Fatal("expected an error")
			}
		})
	}
}

func TestRunTargetsPrim(t *testing.T) {
	ctx := &fakeContext{}
	runNode := graph.New().Add(ExecVar(), vm.String("run"))
	targetNode := graph.New().Add(ExecVar(), vm.String("vm"))
	targetNode.Name = "vm"
	ctx.RegisterTarget(targetNode, Target{Host: "127.0.0.1", Port: 2222, User: "ent", IdentityFile: "/k"})
	sub := graph.New()

	v, err := primFn(t, "run-targets*").Invoke([]vm.Value{
		wrapContext(ctx),
		graph.WrapNode(runNode),
		vm.NewArrayVector([]vm.Value{graph.WrapNode(targetNode)}),
		graph.WrapGraph(sub),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(ctx.runOn) != 1 || ctx.runOn[0] != targetNode {
		t.Fatalf("runOn = %v, want the target node", ctx.runOn)
	}
	result, ok := v.(*vm.PersistentMap)
	if !ok {
		t.Fatalf("result = %T", v)
	}
	refs, ok := result.ValueAt(vm.Keyword("targets")).(vm.ArrayVector)
	if !ok || len(refs) != 1 {
		t.Fatalf("targets = %#v", result.ValueAt(vm.Keyword("targets")))
	}

	// An unregistered target is rejected.
	other := graph.New().Add(ExecVar(), vm.String("other"))
	if _, err := primFn(t, "run-targets*").Invoke([]vm.Value{
		wrapContext(ctx),
		graph.WrapNode(runNode),
		vm.NewArrayVector([]vm.Value{graph.WrapNode(other)}),
		graph.WrapGraph(sub),
	}); err == nil {
		t.Fatal("unregistered target accepted")
	}
}

func TestGraphAndNodePredicates(t *testing.T) {
	g := graph.New()
	node := g.Add(ExecVar(), vm.String("x"))
	cases := []struct {
		name    string
		pred    string
		val     vm.Value
		wantYes bool
	}{
		{"graph yes", "graph?*", graph.WrapGraph(g), true},
		{"graph no", "graph?*", graph.WrapNode(node), false},
		{"node yes", "node?*", graph.WrapNode(node), true},
		{"node no", "node?*", graph.WrapGraph(g), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v, err := primFn(t, tc.pred).Invoke([]vm.Value{tc.val})
			if err != nil {
				t.Fatal(err)
			}
			want := vm.FALSE
			if tc.wantYes {
				want = vm.TRUE
			}
			if vm.Value(v) != want {
				t.Fatalf("%s = %v, want %v", tc.pred, v, want)
			}
		})
	}
}

func TestMarkingContextMarksEveryMethod(t *testing.T) {
	sentinel := errors.New("marked")
	inner := &fakeContext{
		err:         sentinel,
		ensureErr:   sentinel,
		runSubErr:   sentinel,
		runOnErr:    sentinel,
		setNodeErr:  sentinel,
		parallelErr: sentinel,
	}
	ctx, ok := UnwrapContext(wrapContext(inner))
	if !ok {
		t.Fatal("UnwrapContext rejected a wrapped context")
	}
	node := graph.New().Add(ExecVar(), vm.String("x"))

	if _, err := ctx.RPC(node, "op", nil); !errors.Is(err, sentinel) {
		t.Errorf("RPC err = %v", err)
	}
	if err := ctx.EnsurePythonOp("n", "s"); !errors.Is(err, sentinel) {
		t.Errorf("EnsurePythonOp err = %v", err)
	}
	if err := ctx.RunSubGraph(graph.New()); !errors.Is(err, sentinel) {
		t.Errorf("RunSubGraph err = %v", err)
	}
	if err := ctx.RunOnTarget(node, Target{}, graph.New()); !errors.Is(err, sentinel) {
		t.Errorf("RunOnTarget err = %v", err)
	}
	if _, err := ctx.RunParallel(node, []*graph.Graph{graph.New()}); !errors.Is(err, sentinel) {
		t.Errorf("RunParallel err = %v", err)
	}

	// SetNodeData must mark a non-nil error so a Go-registered VM function can
	// recover it through the VM wrappers, and LookupNodeData must forward to the
	// inner context.
	setErr := ctx.SetNodeData(node, vm.EmptyPersistentMap)
	if !errors.Is(setErr, sentinel) {
		t.Errorf("SetNodeData err = %v, want the sentinel", setErr)
	}
	if _, ok := setErr.(*rpcError); !ok {
		t.Errorf("SetNodeData err = %T, want *rpcError", setErr)
	}

	stored := vm.NewPersistentMap([]vm.Value{vm.Keyword("result"), vm.String("ok")})
	inner.setNodeErr = nil
	if err := ctx.SetNodeData(node, stored); err != nil {
		t.Errorf("SetNodeData err = %v, want nil", err)
	}
	gotData, ok := ctx.LookupNodeData(node)
	if !ok || gotData != stored {
		t.Errorf("LookupNodeData = (%v, %v), want the stored map", gotData, ok)
	}
	if inner.nodeState[node] != stored {
		t.Errorf("SetNodeData did not reach the inner context")
	}
}

// --- qemu-vm surface validation (invoked directly, without a full load) ---

func qemuVMFn(t *testing.T) vm.Fn {
	t.Helper()
	v := Namespace().LookupLocal(vm.Symbol("qemu-vm"))
	if v == nil {
		t.Fatal("ent.core/qemu-vm is not defined")
	}
	fn, ok := v.Root().(vm.Fn)
	if !ok {
		t.Fatalf("qemu-vm root is %T", v.Root())
	}
	return fn
}

func invokeQemuVM(t *testing.T, baseDir string, cfg vm.Value) (*graph.Node, error) {
	t.Helper()
	fn := qemuVMFn(t)
	var built *graph.Node
	err := WithLoadContext(graph.New(), baseDir, nil, func() error {
		v, err := fn.Invoke([]vm.Value{cfg})
		if err != nil {
			return unwrapLispErr(err)
		}
		node, ok := graph.UnwrapNode(v)
		if !ok {
			return fmt.Errorf("qemu-vm returned %T, want ent.node", v)
		}
		built = node
		return nil
	})
	return built, err
}

// unwrapLispErr flattens a let-go error chain into a plain Go error so tests can
// assert on the message.
func unwrapLispErr(err error) error {
	return errors.New(err.Error())
}

// pmap builds a persistent map value, the representation .ent map literals use.
func pmap(kvs ...vm.Value) vm.Value { return vm.NewPersistentMap(kvs) }

func TestQemuVMValidation(t *testing.T) {
	t.Run("valid defaults", func(t *testing.T) {
		node, err := invokeQemuVM(t, "/base", pmap(vm.Keyword("name"), vm.String("vm1"), vm.Keyword("image"), vm.String("http://example.com/x.qcow2")))
		if err != nil {
			t.Fatal(err)
		}
		if node.Op.VarName() != "qemu-vm" {
			t.Fatalf("op = %s", node.Op.VarName())
		}
		m, ok := asMapLike(node.Data.ValueAt(vm.Keyword("cfg")))
		if !ok {
			t.Fatalf("normalized config = %T", node.Data.ValueAt(vm.Keyword("cfg")))
		}
		want := map[string]any{
			"name": "vm1", "state": "running", "image": "http://example.com/x.qcow2",
			"memory": "1024M", "cpus": int64(2), "user": "ent",
			"boot_timeout": int64(120), "cache_dir": nil, "state_dir": nil, "base_dir": "/base",
		}
		for k, w := range want {
			got, _ := m.mapGet(k)
			if intf := valueToGo(got); !reflect.DeepEqual(intf, w) {
				t.Errorf("config[%q] = %#v, want %#v", k, intf, w)
			}
		}
	})

	t.Run("stopped does not require image", func(t *testing.T) {
		if _, err := invokeQemuVM(t, "", pmap(vm.Keyword("name"), vm.String("vm1"), vm.Keyword("state"), vm.Keyword("stopped"))); err != nil {
			t.Fatalf("stopped without image: %v", err)
		}
	})

	for name, cfg := range map[string]vm.Value{
		"non-map":          vm.String("x"),
		"missing name":     pmap(vm.Keyword("image"), vm.String("i")),
		"bad name":         pmap(vm.Keyword("name"), vm.String("bad name"), vm.Keyword("image"), vm.String("i")),
		"missing image":    pmap(vm.Keyword("name"), vm.String("vm1")),
		"unknown key":      pmap(vm.Keyword("name"), vm.String("vm1"), vm.Keyword("bogus"), vm.MakeInt(1)),
		"bad state":        pmap(vm.Keyword("name"), vm.String("vm1"), vm.Keyword("state"), vm.Keyword("paused"), vm.Keyword("image"), vm.String("i")),
		"bad cpus":         pmap(vm.Keyword("name"), vm.String("vm1"), vm.Keyword("image"), vm.String("i"), vm.Keyword("cpus"), vm.MakeInt(0)),
		"bad user":         pmap(vm.Keyword("name"), vm.String("vm1"), vm.Keyword("image"), vm.String("i"), vm.Keyword("user"), vm.String("Bad")),
		"bad boot timeout": pmap(vm.Keyword("name"), vm.String("vm1"), vm.Keyword("image"), vm.String("i"), vm.Keyword("boot-timeout"), vm.MakeInt(-1)),
		"bad cache dir":    pmap(vm.Keyword("name"), vm.String("vm1"), vm.Keyword("image"), vm.String("i"), vm.Keyword("cache-dir"), vm.String("")),
		"bad state dir":    pmap(vm.Keyword("name"), vm.String("vm1"), vm.Keyword("image"), vm.String("i"), vm.Keyword("state-dir"), vm.String("")),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := invokeQemuVM(t, "", cfg); err == nil {
				t.Fatal("expected a validation error")
			}
		})
	}
}

// valueToGo renders common let-go scalars for DeepEqual assertions.
func valueToGo(v vm.Value) any {
	switch x := v.(type) {
	case nil:
		return nil
	case vm.String:
		return string(x)
	case vm.Int:
		return int64(x)
	}
	if v == nil || v == vm.NIL {
		return nil
	}
	return fmt.Sprintf("%v", v)
}

// --- named and parallel ---

// compileLoad compiles and evaluates src in a fresh coretest.* namespace inside
// an active load context, returning the constructed graph. It mirrors how a
// real .ent file reaches ent.core without depending on internal/load.
func compileLoad(nsName, src string) (*graph.Graph, error) {
	if err := InitErr(); err != nil {
		return nil, err
	}
	g := graph.New()
	ns := rt.NS(nsName)
	defer rt.RemoveNS(nsName)
	ns.Refer(Namespace(), "", true)
	if pygenNS := pygen.Namespace(); pygenNS != nil {
		ns.Alias(vm.Symbol("py"), pygenNS)
	}
	prev := rt.CurrentNS.Deref()
	rt.CurrentNS.SetRoot(ns)
	defer rt.CurrentNS.SetRoot(prev)
	err := WithLoadContext(g, "", nil, func() error {
		c := compiler.NewCompiler(vm.NewConsts(), ns)
		c.SetSource(nsName)
		_, _, cerr := c.CompileMultiple(strings.NewReader(src))
		if cerr == nil {
			return nil
		}
		if recovered, ok := RecoverMarkedError(cerr); ok {
			return recovered
		}
		return cerr
	})
	return g, err
}

func mustCompileLoad(t *testing.T, nsName, src string) *graph.Graph {
	t.Helper()
	g, err := compileLoad(nsName, src)
	if err != nil {
		t.Fatalf("compileLoad(%q): %v", src, err)
	}
	return g
}

func TestNameNodePrim(t *testing.T) {
	g := graph.New()
	x := g.Add(ExecVar(), vm.String("x"))
	foreign := graph.New().Add(ExecVar(), vm.String("f"))

	// No load active.
	if _, err := primFn(t, "name-node*").Invoke([]vm.Value{vm.String("a"), graph.WrapNode(x)}); err == nil {
		t.Fatal("name-node* succeeded outside a load")
	}

	err := WithActiveGraph(g, func() error {
		v, err := primFn(t, "name-node*").Invoke([]vm.Value{vm.String("first"), graph.WrapNode(x)})
		if err != nil {
			return err
		}
		// The node value is returned unchanged (same canonical node).
		got, ok := graph.UnwrapNode(v)
		if !ok || got != x {
			return fmt.Errorf("name-node* returned %v, want the canonical node", v)
		}
		if _, err := primFn(t, "name-node*").Invoke([]vm.Value{vm.String("b"), graph.WrapNode(foreign)}); err == nil {
			t.Error("name-node* accepted a node from another graph")
		}
		if _, err := primFn(t, "name-node*").Invoke([]vm.Value{vm.String("second"), graph.WrapNode(x)}); err == nil {
			t.Error("name-node* renamed an already-named node")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if x.Name != "first" {
		t.Fatalf("x.Name = %q, want first", x.Name)
	}

	for name, args := range map[string][]vm.Value{
		"no args":    nil,
		"one arg":    {vm.String("a")},
		"empty name": {vm.String(""), graph.WrapNode(x)},
		"non-string": {vm.MakeInt(1), graph.WrapNode(x)},
		"non-node":   {vm.String("a"), vm.String("x")},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := primFn(t, "name-node*").Invoke(args); err == nil {
				t.Fatal("expected an error")
			}
		})
	}
}

func TestParallelMacroInlineBranches(t *testing.T) {
	g := mustCompileLoad(t, "coretest.par-inline", `(parallel (named :a (exec "one")) (named :b (exec "two")))`)
	if g.Len() != 1 {
		t.Fatalf("outer graph has %d nodes, want 1", g.Len())
	}
	p := g.Nodes()[0]
	if p.Op.VarName() != "parallel" {
		t.Fatalf("op = %s, want parallel", p.Op.VarName())
	}
	if len(p.Args) != 1 {
		t.Fatalf("args = %d, want 1", len(p.Args))
	}
	vec, ok := p.Args[0].(vm.ArrayVector)
	if !ok || len(vec) != 2 {
		t.Fatalf("args[0] = %#v, want a two-branch vector", p.Args[0])
	}
	wantNames := []string{"a", "b"}
	for i, e := range vec {
		b, ok := graph.UnwrapGraph(e)
		if !ok || b.Len() != 1 {
			t.Fatalf("branch %d = %v (ok=%v), want a one-node graph", i, b, ok)
		}
		if b.Nodes()[0].Name != wantNames[i] {
			t.Fatalf("branch %d node name = %q, want %q", i, b.Nodes()[0].Name, wantNames[i])
		}
	}
	m, ok := p.Data.ValueAt(vm.Keyword("nodes")).(*vm.PersistentMap)
	if !ok {
		t.Fatalf(":nodes = %T, want a map", p.Data.ValueAt(vm.Keyword("nodes")))
	}
	for _, name := range wantNames {
		node, ok := graph.UnwrapNode(m.ValueAt(vm.Keyword(name)))
		if !ok || node.Name != name {
			t.Fatalf(":nodes[%s] = %v (ok=%v)", name, node, ok)
		}
	}
}

func TestParallelMacroExplicitComponents(t *testing.T) {
	g := mustCompileLoad(t, "coretest.par-vec", `
(def a (graph (named :a (exec "one"))))
(def b (graph (named :b (exec "two"))))
(parallel a b)
`)
	if g.Len() != 1 {
		t.Fatalf("outer graph has %d nodes, want 1", g.Len())
	}
	vec, ok := g.Nodes()[0].Args[0].(vm.ArrayVector)
	if !ok || len(vec) != 2 {
		t.Fatalf("branches = %#v, want 2", g.Nodes()[0].Args[0])
	}
}

func TestParallelLoadValidation(t *testing.T) {
	// Empty forms are no-ops, not errors.
	for name, src := range map[string]string{
		"zero branches":    `(parallel)`,
		"empty collection": `(parallel [])`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := compileLoad("coretest.par-empty", src); err != nil {
				t.Fatalf("compileLoad(%q): %v, want an empty no-op", src, err)
			}
		})
	}

	for name, src := range map[string]string{
		"non-graph branch": `(parallel 5)`,
		"duplicate names":  `(parallel (named :a (exec "x")) (named :a (exec "y")))`,
	} {
		t.Run(name, func(t *testing.T) {
			g, err := compileLoad("coretest.par-bad", src)
			if err == nil {
				t.Fatalf("compileLoad(%q) succeeded, want an error", src)
			}
			if g != nil && g.Len() != 0 {
				t.Fatalf("failed load left %d nodes", g.Len())
			}
		})
	}
}

func TestParallelLazyNodesNeedRealization(t *testing.T) {
	g, err := compileLoad("coretest.lazy", `(parallel (map exec ["a" "b"]))`)
	if err == nil || !strings.Contains(err.Error(), "(graph (doall (map exec") {
		t.Fatalf("want actionable lazy sequence error, got %v", err)
	}
	if g.Len() != 0 {
		t.Fatalf("failed branch leaked %d nodes", g.Len())
	}

	// Forcing the collection inside the component graph realizes both commands
	// as one sequential branch.
	g = mustCompileLoad(t, "coretest.realized", `(parallel (graph (doall (map exec ["a" "b"]))) (exec "z"))`)
	branches := g.Nodes()[0].Args[0].(vm.ArrayVector)
	if len(branches) != 2 {
		t.Fatalf("expected two branches, got %v", branches)
	}
	branch, ok := graph.UnwrapGraph(branches[0])
	if !ok || branch.Len() != 2 {
		t.Fatalf("expected the realized branch to hold both commands, got %v", branches[0])
	}
}

func TestRunNodeLazyCallbacksSeeDynamicBindings(t *testing.T) {
	g := mustCompileLoad(t, "coretest.lazy-bindings", `
(def ^:dynamic *slot* 42)
(defn read-value [_] *slot*)
(defnode read-slot []
  (run [ctx node]
    (let [pending (map read-value [0])]
      (binding [*slot* 7]
        (assoc node :result
          [(first pending)
           (first (map read-value [0]))
           (first (map #'read-value [0]))
           (first (map (fn [x y] *slot*) [0] [0]))
           (first (filter #(= % *slot*) [7]))
           (force (delay *slot*))
           (first (sequence (map read-value) [0]))])))))
(read-slot)`)
	ctx := &fakeContext{}
	n := g.Nodes()[0]
	if err := RunNode(ctx, n); err != nil {
		t.Fatal(err)
	}
	data, _ := ctx.LookupNodeData(n)
	got, err := seqValues(data.ValueAt(vm.Keyword("result")))
	if err != nil || len(got) != 7 {
		t.Fatalf("unexpected callback results %v: %v", got, err)
	}
	for _, v := range got {
		if v != vm.MakeInt(7) {
			t.Fatalf("callback values = %v, want every callback to observe the binding 7", got)
		}
	}
}

func TestRunNodeParallelAttachesResult(t *testing.T) {
	g := mustCompileLoad(t, "coretest.par-run", `(parallel (named :a (exec "x")) (named :b (exec "y")))`)
	p := g.Nodes()[0]
	ctx := &fakeContext{}
	if err := RunNode(ctx, p); err != nil {
		t.Fatalf("RunNode: %v", err)
	}
	if ctx.parallelNode != p || len(ctx.parallelBranches) != 2 {
		t.Fatalf("RunParallel saw node=%v branches=%d", ctx.parallelNode, len(ctx.parallelBranches))
	}
	resolved := resolveNodePrim(t, ctx, p)
	res, ok := resolved.(vm.Lookup).ValueAt(vm.Keyword("result")).(*vm.PersistentMap)
	if !ok {
		t.Fatalf(":result = %v, want a map", resolved.(vm.Lookup).ValueAt(vm.Keyword("result")))
	}
	if got := res.ValueAt(vm.Keyword("status")); got != vm.Keyword("ok") {
		t.Fatalf(":result status = %v, want :ok", got)
	}
	brs, ok := res.ValueAt(vm.Keyword("children")).(vm.ArrayVector)
	if !ok || len(brs) != 2 {
		t.Fatalf(":result children = %#v, want 2", res.ValueAt(vm.Keyword("children")))
	}
}

// rendezvous releases every participant only once all have arrived.
type rendezvous struct {
	remaining int32
	ch        chan struct{}
}

func newRendezvous(n int32) *rendezvous {
	return &rendezvous{remaining: n, ch: make(chan struct{})}
}

func (r *rendezvous) arrive() {
	if atomic.AddInt32(&r.remaining, -1) == 0 {
		close(r.ch)
	}
	<-r.ch
}

// TestRunNodeIsolatesDynamicBindings proves concurrent RunNode calls each get a
// per-goroutine dynamic-binding stack: both nodes push *slot* before either
// reads it, so a shared global stack would make both read the same value.
func TestRunNodeIsolatesDynamicBindings(t *testing.T) {
	t.Run("direct", func(t *testing.T) {
		checkConcurrentBindings(t, `(read-slot v)`, "1", "2")
	})
	t.Run("lazy map", func(t *testing.T) {
		checkConcurrentBindings(t, `(first (map read-slot [v]))`, "1", "2")
	})
}

func checkConcurrentBindings(t *testing.T, expr, first, second string) {
	t.Helper()
	if err := InitErr(); err != nil {
		t.Fatal(err)
	}
	g := graph.New()
	nsName := "coretest.bindings"
	ns := rt.NS(nsName)
	defer rt.RemoveNS(nsName)
	ns.Refer(Namespace(), "", true)

	r := newRendezvous(2)
	var usedRoot atomic.Bool
	prim := vm.NewCtxNativeFn("wait-here", func(ec *vm.ExecContext, _ []vm.Value) (vm.Value, error) {
		if ec == vm.RootExecContext {
			usedRoot.Store(true)
		}
		r.arrive()
		return vm.NIL, nil
	})
	ns.Def("wait-here", prim)

	prev := rt.CurrentNS.Deref()
	rt.CurrentNS.SetRoot(ns)
	defer rt.CurrentNS.SetRoot(prev)

	src := `
(def ^:dynamic *slot* nil)
(defn read-slot [v]
  (binding [*slot* v]
    (wait-here)
    *slot*))
(defnode binder [v]
  (run [ctx node]
    (assoc node :result ` + expr + `)))
(binder ` + first + `)
(binder ` + second + `)
`
	err := WithLoadContext(g, "", nil, func() error {
		c := compiler.NewCompiler(vm.NewConsts(), ns)
		c.SetSource(nsName)
		_, _, cerr := c.CompileMultiple(strings.NewReader(src))
		return cerr
	})
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	if g.Len() != 2 {
		t.Fatalf("graph has %d nodes, want 2", g.Len())
	}

	nodes := g.Nodes()
	errs := make([]error, len(nodes))
	results := make([]vm.Value, len(nodes))
	var wg sync.WaitGroup
	for i, n := range nodes {
		wg.Add(1)
		go func(i int, n *graph.Node) {
			defer wg.Done()
			ctx := &fakeContext{}
			if err := RunNode(ctx, n); err != nil {
				errs[i] = err
				return
			}
			data, _ := ctx.LookupNodeData(n)
			results[i] = data.ValueAt(vm.Keyword("result"))
		}(i, n)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("node %d: %v", i, err)
		}
	}
	if results[0] != vm.MakeInt(1) || results[1] != vm.MakeInt(2) {
		t.Fatalf("binding results = [%v %v], want [1 2] (dynamic bindings leaked across goroutines)", results[0], results[1])
	}
	if usedRoot.Load() {
		t.Fatal("RunNode invoked the method on the shared RootExecContext; concurrent branches are not isolated")
	}
}

func TestResolveNodeReadsParallelNamedChild(t *testing.T) {
	g := mustCompileLoad(t, "coretest.par-resolve", `(parallel (named :a (exec "x")) (named :b (exec "y")))`)
	p := g.Nodes()[0]
	m := p.Data.ValueAt(vm.Keyword("nodes")).(*vm.PersistentMap)
	child, ok := graph.UnwrapNode(m.ValueAt(vm.Keyword("a")))
	if !ok {
		t.Fatal(":nodes[:a] is not a node")
	}
	ctx := &fakeContext{}
	stored := vm.NewPersistentMap([]vm.Value{vm.Keyword("result"), vm.String("ok")})
	ctx.SetNodeData(child, stored)
	resolved := resolveNodePrim(t, ctx, child)
	if got := resolved.(vm.Lookup).ValueAt(vm.Keyword("result")); got != vm.String("ok") {
		t.Fatalf("resolve-node child :result = %v, want ok", got)
	}
}

func TestQemuVMDefmethodInstallsOperatorAndRegistersTarget(t *testing.T) {
	node, err := invokeQemuVM(t, "/base", pmap(
		vm.Keyword("name"), vm.String("vm1"),
		vm.Keyword("image"), vm.String("image.qcow2"),
	))
	if err != nil {
		t.Fatal(err)
	}
	qemuOp := Namespace().LookupLocal(vm.Symbol("qemu-vm-op"))
	wantOp, err := pygen.OpName(qemuOp)
	if err != nil {
		t.Fatal(err)
	}

	for _, state := range []string{"running", "stopped", "absent"} {
		t.Run(state, func(t *testing.T) {
			ret := pmap(
				vm.Keyword("state"), vm.String(state),
				vm.Keyword("host"), vm.String("127.0.0.1"),
				vm.Keyword("port"), vm.MakeInt(2222),
				vm.Keyword("user"), vm.String("ent"),
				vm.Keyword("key_path"), vm.String("/k"),
			)
			ctx := &fakeContext{ret: ret}
			if err := RunNode(ctx, node); err != nil {
				t.Fatalf("RunNode: %v", err)
			}
			resolved := resolveNodePrim(t, ctx, node)
			if got := resolved.(vm.Lookup).ValueAt(vm.Keyword("result")); got != ret {
				t.Fatalf("resolve-node* :result = %v, want the RPC result", got)
			}
			if len(ctx.ensured) != 1 || ctx.ensured[0] != wantOp {
				t.Fatalf("EnsurePythonOp calls = %v, want [%s]", ctx.ensured, wantOp)
			}
			if len(ctx.calls) != 1 || ctx.calls[0].op != wantOp {
				t.Fatalf("RPC calls = %+v, want one %s call", ctx.calls, wantOp)
			}
			target, registered := ctx.targets[node]
			if wantRegistered := state == "running"; registered != wantRegistered {
				t.Fatalf("target registered = %v, want %v", registered, wantRegistered)
			}
			if registered && (target.Host != "127.0.0.1" || target.Port != 2222 || target.IdentityFile != "/k") {
				t.Fatalf("registered target = %+v", target)
			}
		})
	}
}
