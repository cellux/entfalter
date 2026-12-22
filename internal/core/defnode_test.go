package core

import (
	"strings"
	"testing"

	"github.com/nooga/let-go/pkg/compiler"
	"github.com/nooga/let-go/pkg/rt"
	"github.com/nooga/let-go/pkg/vm"

	"ent/internal/graph"
	"ent/internal/pygen"
)

// evalNS compiles src into a fresh ent.coretest.* namespace that refers
// ent.core and aliases py -> ent.pygen, mirroring how a user .ent file starts.
func evalNS(t *testing.T, nsName, src string) *vm.Namespace {
	t.Helper()
	if err := InitErr(); err != nil {
		t.Fatal(err)
	}
	ns := rt.NS(nsName)
	ns.Refer(Namespace(), "", true)
	if pygenNS := pygen.Namespace(); pygenNS != nil {
		ns.Alias(vm.Symbol("py"), pygenNS)
	}
	prev := rt.CurrentNS.Deref()
	rt.CurrentNS.SetRoot(ns)
	defer rt.CurrentNS.SetRoot(prev)
	c := compiler.NewCompiler(vm.NewConsts(), ns)
	c.SetSource(nsName)
	if _, _, err := c.CompileMultiple(strings.NewReader(src)); err != nil {
		t.Fatalf("compile %s: %v", nsName, err)
	}
	return ns
}

func nsFn(t *testing.T, ns *vm.Namespace, name string) vm.Fn {
	t.Helper()
	v := ns.LookupLocal(vm.Symbol(name))
	if v == nil {
		t.Fatalf("%s/%s is not defined", ns.Name(), name)
	}
	fn, ok := v.Root().(vm.Fn)
	if !ok {
		t.Fatalf("%s/%s root is %T, want vm.Fn", ns.Name(), name, v.Root())
	}
	return fn
}

// buildNode invokes a defnode constructor inside a load context and returns the
// registered node.
func buildNode(t *testing.T, fn vm.Fn, args ...vm.Value) *graph.Node {
	t.Helper()
	g := graph.New()
	var got *graph.Node
	err := WithLoadContext(g, "", nil, func() error {
		v, err := fn.Invoke(args)
		if err != nil {
			return err
		}
		n, ok := graph.UnwrapNode(v)
		if !ok {
			t.Fatalf("constructor returned %s, want ent.node", argType(v))
		}
		got = n
		return nil
	})
	if err != nil {
		t.Fatalf("build node: %v", err)
	}
	return got
}

func TestDefnodePrepareAndRun(t *testing.T) {
	ns := evalNS(t, "coretest.defnode1", `
(py/define (adder-op a b) (return (+ a b)))
(defnode adder [a b]
  (prepare [node] (assoc node :sum (+ a b)))
  (run [ctx node] (py-rpc ctx node #'adder-op a b (:sum node))))`)
	fn := nsFn(t, ns, "adder")
	node := buildNode(t, fn, vm.Int(2), vm.Int(3))

	if node.ID != 1 {
		t.Fatalf("node ID = %d, want 1", node.ID)
	}
	if got := node.Data.ValueAt(vm.Keyword("sum")); got != vm.Int(5) {
		t.Fatalf("prepared :sum = %v, want 5", got)
	}
	if len(node.Args) != 2 || node.Args[0] != vm.Int(2) || node.Args[1] != vm.Int(3) {
		t.Fatalf("node args = %v, want [2 3]", node.Args)
	}

	wantOp, err := pygen.OpName(ns.LookupLocal(vm.Symbol("adder-op")))
	if err != nil {
		t.Fatal(err)
	}
	ctx := &fakeContext{ret: vm.Int(7)}
	if err := RunNode(ctx, node); err != nil {
		t.Fatal(err)
	}
	if len(ctx.ensured) != 1 || ctx.ensured[0] != wantOp {
		t.Fatalf("ensured = %v, want [%s]", ctx.ensured, wantOp)
	}
	if len(ctx.calls) != 1 {
		t.Fatalf("rpc calls = %d, want 1", len(ctx.calls))
	}
	if ctx.calls[0].op != wantOp {
		t.Fatalf("wire op = %q, want %q", ctx.calls[0].op, wantOp)
	}
	want := []vm.Value{vm.Int(2), vm.Int(3), vm.Int(5)}
	if len(ctx.calls[0].args) != len(want) {
		t.Fatalf("rpc args = %v, want %v", ctx.calls[0].args, want)
	}
	for i := range want {
		if ctx.calls[0].args[i] != want[i] {
			t.Fatalf("rpc args[%d] = %v, want %v", i, ctx.calls[0].args[i], want[i])
		}
	}
}

func TestDefnodeSkipsTranspileWhenInstalled(t *testing.T) {
	ns := evalNS(t, "coretest.defnode_installed", `
(py/define (inst-op x) (return x))
(defnode inst-node [x]
  (run [ctx node] (py-rpc ctx node #'inst-op x)))`)
	node := buildNode(t, nsFn(t, ns, "inst-node"), vm.String("hi"))
	opName, err := pygen.OpName(ns.LookupLocal(vm.Symbol("inst-op")))
	if err != nil {
		t.Fatal(err)
	}
	ctx := &fakeContext{ret: vm.NIL, loadedOps: map[string]bool{opName: true}}
	if err := RunNode(ctx, node); err != nil {
		t.Fatal(err)
	}
	if len(ctx.ensured) != 0 {
		t.Fatalf("ensured = %v, want none (already installed)", ctx.ensured)
	}
	if len(ctx.calls) != 1 {
		t.Fatalf("rpc calls = %d, want 1", len(ctx.calls))
	}
}

func TestDefnodeWithoutPrepare(t *testing.T) {
	ns := evalNS(t, "coretest.defnode2", `
(py/define (noop-op x) (return x))
(defnode noop [x]
  (run [ctx node] (py-rpc ctx node #'noop-op x)))`)
	node := buildNode(t, nsFn(t, ns, "noop"), vm.String("hi"))
	if node.ID != 1 {
		t.Fatalf("node ID = %d, want 1", node.ID)
	}
	if node.Data.RawCount() != 0 {
		t.Fatalf("node data = %v, want empty", node.Data)
	}
	ctx := &fakeContext{ret: vm.NIL}
	if err := RunNode(ctx, node); err != nil {
		t.Fatal(err)
	}
	if len(ctx.calls) != 1 {
		t.Fatalf("calls = %v", ctx.calls)
	}
}

func TestDefnodePrivateNameAndParamShadowing(t *testing.T) {
	ns := evalNS(t, "coretest.defnode3", `
(py/define (shadow-op x) (return x))
(defnode ^:private draft [draft prepared args]
  (run [ctx node]
    (let [args (list draft prepared args)]
      (py-rpc ctx node #'shadow-op args))))`)
	opVar := ns.LookupLocal(vm.Symbol("draft"))
	if opVar == nil {
		t.Fatal("draft var missing")
	}
	if !opVar.IsPrivate() {
		t.Fatal("draft var is not private")
	}
	node := buildNode(t, nsFn(t, ns, "draft"), vm.Int(1), vm.Int(2), vm.Int(3))
	ctx := &fakeContext{ret: vm.NIL}
	if err := RunNode(ctx, node); err != nil {
		t.Fatal(err)
	}
	if len(ctx.calls) != 1 {
		t.Fatalf("calls = %v", ctx.calls)
	}
}

func TestDefnodeOuterMeta(t *testing.T) {
	ns := evalNS(t, "coretest.defnode4", `
(py/define (inner-op x) (return x))
(defnode ^:private inner [x]
  (run [ctx node] (py-rpc ctx node #'inner-op x)))`)
	opVar := ns.LookupLocal(vm.Symbol("inner"))
	if opVar == nil {
		t.Fatal("inner var missing")
	}
	if !opVar.IsPrivate() {
		t.Fatal("inner var is not private")
	}
}

func TestDefnodeValidationAbortsWithoutRegistering(t *testing.T) {
	ns := evalNS(t, "coretest.defnode5", `
(py/define (failing-op x) (return x))
(defnode failing [x]
  (prepare [node] (throw (ex-info "boom" {})))
  (run [ctx node] (py-rpc ctx node #'failing-op x)))`)
	fn := nsFn(t, ns, "failing")
	g := graph.New()
	err := WithLoadContext(g, "", nil, func() error {
		_, err := fn.Invoke([]vm.Value{vm.Int(1)})
		return err
	})
	if err == nil {
		t.Fatal("expected prepare error")
	}
	if g.Len() != 0 {
		t.Fatalf("graph has %d nodes, want 0", g.Len())
	}
}

func TestDefnodeWrongArgCount(t *testing.T) {
	ns := evalNS(t, "coretest.defnode6", `
(py/define (arity-op x) (return x))
(defnode arity1 [x]
  (run [ctx node] (py-rpc ctx node #'arity-op x)))`)
	opVar := ns.LookupLocal(vm.Symbol("arity1"))
	n := graph.New().Add(opVar, vm.Int(1), vm.Int(2))
	err := RunNode(&fakeContext{ret: vm.NIL}, n)
	if err == nil || !strings.Contains(err.Error(), "expected 1 argument, got 2") {
		t.Fatalf("err = %v, want wrong-arg-count", err)
	}
}

func TestDefnodeRejectsBadHeader(t *testing.T) {
	cases := map[string]string{
		"bad params":     `(defnode bad 1 (run [ctx node] nil))`,
		"rest params":    `(defnode bad [x & xs] (run [ctx node] nil))`,
		"unknown clause": `(defnode bad [x] (frobnicate [y] y))`,
		"no run":         `(defnode bad [x] (prepare [node] node))`,
		"duplicate run":  `(defnode bad [x] (run [ctx node] nil) (run [ctx node] nil))`,
		"prepare collision": `(defnode bad [x]
		                         (prepare [x] x)
		                         (run [ctx node] nil))`,
		"run ctx collision": `(defnode bad [ctx]
		                         (run [ctx node] nil))`,
		"empty run body": `(defnode bad [x] (run [ctx node]))`,
	}
	for name, src := range cases {
		t.Run(name, func(t *testing.T) {
			ns := rt.NS("coretest.badnode")
			ns.Refer(Namespace(), "", true)
			prev := rt.CurrentNS.Deref()
			rt.CurrentNS.SetRoot(ns)
			defer rt.CurrentNS.SetRoot(prev)
			c := compiler.NewCompiler(vm.NewConsts(), ns)
			if _, _, err := c.CompileMultiple(strings.NewReader(src)); err == nil {
				t.Fatalf("expected a compile/macro error for %q", src)
			}
		})
	}
}

func TestDefnodeDoesNotLeakMultimethod(t *testing.T) {
	_, mm, err := runNodeVar()
	if err != nil {
		t.Fatal(err)
	}
	beforeCount := mm.Methods().RawCount()
	for i := 0; i < 5; i++ {
		evalNS(t, "coretest.leak", `
(py/define (leaky-op x) (return x))
(defnode leaky [x]
  (run [ctx node] (py-rpc ctx node #'leaky-op x)))`)
	}
	_, mm2, err := runNodeVar()
	if err != nil {
		t.Fatal(err)
	}
	if after := mm2.Methods().RawCount(); after != beforeCount {
		t.Fatalf("run-node methods grew from %d to %d", beforeCount, after)
	}
}

func TestDefnodeRegisterMethodStillWins(t *testing.T) {
	ns := evalNS(t, "coretest.defnode_override", `
(defnode overridden [x]
  (run [ctx node] (throw (ex-info "run handler must not fire" {}))))`)
	opVar := ns.LookupLocal(vm.Symbol("overridden"))
	node := buildNode(t, nsFn(t, ns, "overridden"), vm.Int(1))

	called := false
	wrapped, err := vm.NativeFnType.Wrap(func(vs []vm.Value) (vm.Value, error) {
		called = true
		return vm.NIL, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	fn, ok := wrapped.(vm.Fn)
	if !ok {
		t.Fatalf("wrapped native is %T, want vm.Fn", wrapped)
	}
	if err := RegisterMethod(opVar, fn); err != nil {
		t.Fatal(err)
	}
	defer RemoveMethod(opVar)
	if err := RunNode(&fakeContext{ret: vm.NIL}, node); err != nil {
		t.Fatal(err)
	}
	if !called {
		t.Fatal("RegisterMethod override was not honored")
	}
}
