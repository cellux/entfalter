package core

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/nooga/let-go/pkg/rt"
	"github.com/nooga/let-go/pkg/vm"

	"ent/internal/graph"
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

// fakeContext records RPC calls and returns canned values.
type rpcCall struct {
	node *graph.Node
	op   string
	args []vm.Value
}

type fakeContext struct {
	calls []rpcCall
	ret   vm.Value
	err   error
}

func (c *fakeContext) RPC(node *graph.Node, op string, args []vm.Value) (vm.Value, error) {
	c.calls = append(c.calls, rpcCall{node: node, op: op, args: append([]vm.Value(nil), args...)})
	return c.ret, c.err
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

func TestOnlyExecIsPublic(t *testing.T) {
	pub := Namespace().PublicVars()
	if len(pub) != 1 {
		t.Fatalf("ent.core has %d public vars (%v), want only exec", len(pub), keys(pub))
	}
	if _, ok := pub[vm.Symbol("exec")]; !ok {
		t.Fatalf("public vars = %v, want exec", keys(pub))
	}
	for _, name := range []string{"add-node*", "node-op*", "node-args*", "rpc*", "run-node"} {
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
	call := ctx.calls[0]
	if call.op != "exec" {
		t.Errorf("wire op = %q, want exec", call.op)
	}
	if call.node != node {
		t.Errorf("RPC node = %p, want %p", call.node, node)
	}
	if len(call.args) != 1 || call.args[0] != vm.Value(vm.String("date")) {
		t.Errorf("RPC args = %v, want [date]", call.args)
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
