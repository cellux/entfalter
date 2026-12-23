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
  (run [ctx node]
    (let [res (py-rpc ctx node #'adder-op a b (:sum node))]
      (assoc node :result res))))`)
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
  (run [ctx node] (assoc node :result (py-rpc ctx node #'inst-op x))))`)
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
  (run [ctx node] (assoc node :result (py-rpc ctx node #'noop-op x))))`)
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
    (let [args (list draft prepared args)
          res (py-rpc ctx node #'shadow-op args)]
      (assoc node :result res))))`)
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

// resolveNodePrim invokes the private ent.core/resolve-node* primitive.
func resolveNodePrim(t *testing.T, ctx ExecContext, node *graph.Node) vm.Value {
	t.Helper()
	v, err := primFn(t, "resolve-node*").Invoke([]vm.Value{wrapContext(ctx), graph.WrapNode(node)})
	if err != nil {
		t.Fatalf("resolve-node*: %v", err)
	}
	return v
}

func TestDefnodeRunStoresRuntimeData(t *testing.T) {
	ns := evalNS(t, "coretest.runtime_data", `
(py/define (noop-op x) (return x))
(defnode storer [x]
  (prepare [node] (assoc node :x x))
  (run [ctx node] (assoc node :result :stored)))`)
	node := buildNode(t, nsFn(t, ns, "storer"), vm.Int(1))

	ctx := &fakeContext{}
	if err := RunNode(ctx, node); err != nil {
		t.Fatal(err)
	}

	data, ok := ctx.LookupNodeData(node)
	if !ok {
		t.Fatal("run did not record runtime data")
	}
	if got := data.ValueAt(vm.Keyword("result")); got != vm.Value(vm.Keyword("stored")) {
		t.Fatalf("runtime :result = %v, want :stored", got)
	}
	// The load-time prepare data stays on the canonical node and is preserved
	// in the snapshot.
	if got := data.ValueAt(vm.Keyword("x")); got != vm.Value(vm.Int(1)) {
		t.Fatalf("runtime :x = %v, want 1", got)
	}
	if node.Data.ValueAt(vm.Keyword("result")) != vm.NIL {
		t.Fatalf("run mutated node.Data: %v", node.Data)
	}

	// resolve-node* returns the stored snapshot.
	resolved := resolveNodePrim(t, ctx, node)
	if got, _ := graph.UnwrapNode(resolved); got != node {
		t.Fatalf("resolve-node* lost canonical node identity")
	}
	rd, ok := graph.UnwrapNodeData(resolved)
	if !ok || rd.ValueAt(vm.Keyword("result")) != vm.Value(vm.Keyword("stored")) {
		t.Fatalf("resolve-node* data = %v, want :result :stored", rd)
	}
}

func TestDefnodeRunNilLeavesStateUnchanged(t *testing.T) {
	ns := evalNS(t, "coretest.runtime_nil", `
(py/define (noop-op x) (return x))
(defnode nils [x]
  (run [ctx node] nil))`)
	node := buildNode(t, nsFn(t, ns, "nils"), vm.Int(1))

	ctx := &fakeContext{}
	if err := RunNode(ctx, node); err != nil {
		t.Fatal(err)
	}
	if _, ok := ctx.LookupNodeData(node); ok {
		t.Fatal("run returning nil recorded runtime data, want none")
	}
}

func TestDefnodeRunDissocOverridesPrepareData(t *testing.T) {
	ns := evalNS(t, "coretest.runtime_dissoc", `
(py/define (noop-op x) (return x))
(defnode dropper [x]
  (prepare [node] (assoc node :k :v))
  (run [ctx node] (dissoc node :k)))`)
	node := buildNode(t, nsFn(t, ns, "dropper"), vm.Int(1))
	if got := node.Data.ValueAt(vm.Keyword("k")); got != vm.Value(vm.Keyword("v")) {
		t.Fatalf("prepared :k = %v, want :v", got)
	}

	ctx := &fakeContext{}
	if err := RunNode(ctx, node); err != nil {
		t.Fatal(err)
	}
	resolved := resolveNodePrim(t, ctx, node)
	data, ok := graph.UnwrapNodeData(resolved)
	if !ok {
		t.Fatal("resolve-node* did not return a node with data")
	}
	if data == nil || data.RawCount() != 0 {
		t.Fatalf("dissoc snapshot = %v, want a non-nil empty override", data)
	}
	if got := resolved.(vm.Lookup).ValueAt(vm.Keyword("k")); got != vm.NIL {
		t.Fatalf("(get resolved :k) = %v, want nil (must not fall back to prepare data)", got)
	}
}

func TestDefnodeRunRejectsNonNodeReturn(t *testing.T) {
	ns := evalNS(t, "coretest.runtime_badret", `
(py/define (noop-op x) (return x))
(defnode badret [x]
  (run [ctx node] "oops"))`)
	node := buildNode(t, nsFn(t, ns, "badret"), vm.Int(1))

	ctx := &fakeContext{}
	err := RunNode(ctx, node)
	if err == nil || !strings.Contains(err.Error(), "want ent.node or nil") {
		t.Fatalf("err = %v, want a return-contract error", err)
	}
	if _, ok := ctx.LookupNodeData(node); ok {
		t.Fatal("a rejected return value must not be recorded")
	}
}

func TestDefnodeRunRejectsDifferentNode(t *testing.T) {
	ns := evalNS(t, "coretest.runtime_other", `
(defnode plain [x] (run [ctx node] nil))
(defnode evil [n] (run [ctx node] n))`)
	plain := buildNode(t, nsFn(t, ns, "plain"), vm.Int(1))
	evil := buildNode(t, nsFn(t, ns, "evil"), graph.WrapNode(plain))

	err := RunNode(&fakeContext{}, evil)
	if err == nil || !strings.Contains(err.Error(), "returned a different node") {
		t.Fatalf("err = %v, want a different-node error", err)
	}
}

func TestDefnodeReRunReceivesStoredSnapshot(t *testing.T) {
	ns := evalNS(t, "coretest.runtime_rerun", `
(py/define (noop-op x) (return x))
(defnode counter [x]
  (run [ctx node]
    (assoc node :n (inc (get node :n 0)))))`)
	node := buildNode(t, nsFn(t, ns, "counter"), vm.Int(1))

	ctx := &fakeContext{}
	if err := RunNode(ctx, node); err != nil {
		t.Fatal(err)
	}
	if err := RunNode(ctx, node); err != nil {
		t.Fatal(err)
	}
	data, ok := ctx.LookupNodeData(node)
	if !ok {
		t.Fatal("no runtime data after re-run")
	}
	if got := data.ValueAt(vm.Keyword("n")); got != vm.Value(vm.Int(2)) {
		t.Fatalf("re-run :n = %v, want 2 (second run must see the first snapshot)", got)
	}
}

func TestResolveNodeFallsBackToPrepareData(t *testing.T) {
	ns := evalNS(t, "coretest.runtime_fallback", `
(py/define (noop-op x) (return x))
(defnode withpre [x]
  (prepare [node] (assoc node :pre :p))
  (run [ctx node] nil))`)
	node := buildNode(t, nsFn(t, ns, "withpre"), vm.Int(1))

	// Before any run, resolve-node* falls back to the prepare data.
	ctx := &fakeContext{}
	resolved := resolveNodePrim(t, ctx, node)
	data, _ := graph.UnwrapNodeData(resolved)
	if got := data.ValueAt(vm.Keyword("pre")); got != vm.Value(vm.Keyword("p")) {
		t.Fatalf("fallback :pre = %v, want :p", got)
	}
	if got, _ := graph.UnwrapNode(resolved); got != node {
		t.Fatal("fallback lost canonical node identity")
	}
}

// TestNodeHelpersReadPredecessor proves a downstream node can call node-status
// and node-result without a ctx argument and observe a predecessor's runtime
// snapshot, including a missing field resolving to nil.
func TestNodeHelpersReadPredecessor(t *testing.T) {
	ns := evalNS(t, "coretest.node_helpers", `
(py/define (noop-op x) (return x))
(defnode producer [x]
  (run [ctx node] (assoc node :result {:value x})))
(defnode consumer [ran never]
  (run [ctx node]
    (assoc node :result {:value (node-result ran :value)
                         :status (node-status ran)
                         :absent (node-status never)})))`)
	producer := buildNode(t, nsFn(t, ns, "producer"), vm.Int(41))
	never := buildNode(t, nsFn(t, ns, "producer"), vm.Int(0))
	consumer := buildNode(t, nsFn(t, ns, "consumer"), graph.WrapNode(producer), graph.WrapNode(never))

	ctx := &fakeContext{}
	if err := RunNode(ctx, producer); err != nil {
		t.Fatalf("run producer: %v", err)
	}
	if err := RunNode(ctx, consumer); err != nil {
		t.Fatalf("run consumer: %v", err)
	}

	data, ok := ctx.LookupNodeData(consumer)
	if !ok {
		t.Fatal("consumer did not store a runtime snapshot")
	}
	res, ok := data.ValueAt(vm.Keyword("result")).(*vm.PersistentMap)
	if !ok {
		t.Fatalf("consumer :result = %v, want a map", data.ValueAt(vm.Keyword("result")))
	}
	if got := res.ValueAt(vm.Keyword("value")); got != vm.Int(41) {
		t.Errorf("node-result :value = %v, want 41", got)
	}
	if got := res.ValueAt(vm.Keyword("status")); got != vm.NIL {
		t.Errorf("node-status of a snapshot without :status = %v, want nil", got)
	}
	if got := res.ValueAt(vm.Keyword("absent")); got != vm.NIL {
		t.Errorf("node-status of a node that never ran = %v, want nil", got)
	}
}

// TestNodeHelpersHonorPrepareFallback proves the helpers use the same
// effective-snapshot semantics as resolve-node: when no runtime snapshot
// exists, the node's load-time prepare data is the fallback.
func TestNodeHelpersHonorPrepareFallback(t *testing.T) {
	ns := evalNS(t, "coretest.node_helpers_prepare", `
(py/define (noop-op x) (return x))
(defnode prepared []
  (prepare [node] (assoc node :status :prepared :result {:value :pre}))
  (run [ctx node] nil))
(defnode reader [p]
  (run [ctx node]
    (assoc node :result {:status (node-status p)
                         :value (node-result p :value)})))`)
	prepared := buildNode(t, nsFn(t, ns, "prepared"))
	reader := buildNode(t, nsFn(t, ns, "reader"), graph.WrapNode(prepared))

	ctx := &fakeContext{}
	if err := RunNode(ctx, reader); err != nil {
		t.Fatalf("run reader: %v", err)
	}
	data, ok := ctx.LookupNodeData(reader)
	if !ok {
		t.Fatal("reader did not store a runtime snapshot")
	}
	res := data.ValueAt(vm.Keyword("result")).(*vm.PersistentMap)
	if got := res.ValueAt(vm.Keyword("status")); got != vm.Keyword("prepared") {
		t.Errorf("node-status fallback = %v, want :prepared", got)
	}
	if got := res.ValueAt(vm.Keyword("value")); got != vm.Keyword("pre") {
		t.Errorf("node-result fallback = %v, want :pre", got)
	}
}

// TestNodeResultArities covers every node-result arity: the whole :result map,
// direct-key lookup, vector-path lookup, defaults, missing values, and the rule
// that only vectors select get-in path semantics.
func TestNodeResultArities(t *testing.T) {
	ns := evalNS(t, "coretest.node_result_arities", `
(defnode producer []
  (run [ctx node]
    (assoc node :result {:a {:b {:c 1}} :k :top})))
(defnode reader [p]
  (run [ctx node]
    (assoc node :result
           {:whole-map? (map? (node-result p))
            :key (node-result p :k)
            :path (node-result p [:a :b :c])
            :key-default (node-result p :absent "dk")
            :path-default (node-result p [:a :absent] "dp")
            :key-missing (node-result p :absent)
            :list-direct (node-result p '(:a :b) "dl")})))`)
	producer := buildNode(t, nsFn(t, ns, "producer"))
	reader := buildNode(t, nsFn(t, ns, "reader"), graph.WrapNode(producer))

	ctx := &fakeContext{}
	if err := RunNode(ctx, producer); err != nil {
		t.Fatalf("run producer: %v", err)
	}
	if err := RunNode(ctx, reader); err != nil {
		t.Fatalf("run reader: %v", err)
	}
	data, ok := ctx.LookupNodeData(reader)
	if !ok {
		t.Fatal("reader did not store a runtime snapshot")
	}
	res := data.ValueAt(vm.Keyword("result")).(*vm.PersistentMap)
	want := map[string]vm.Value{
		"whole-map?":   vm.TRUE,
		"key":          vm.Keyword("top"),
		"path":         vm.Int(1),
		"key-default":  vm.String("dk"),
		"path-default": vm.String("dp"),
		"key-missing":  vm.NIL,
		"list-direct":  vm.String("dl"),
	}
	for key, expected := range want {
		if got := res.ValueAt(vm.Keyword(key)); got != expected {
			t.Errorf("node-result %s = %v, want %v", key, got, expected)
		}
	}
}

func TestResolveNodePrimValidation(t *testing.T) {
	ctx := &fakeContext{}
	node := graph.New().Add(ExecVar(), vm.String("x"))
	fn := primFn(t, "resolve-node*")

	if _, err := fn.Invoke([]vm.Value{graph.WrapNode(node)}); err == nil {
		t.Error("resolve-node* accepted one argument")
	}
	if _, err := fn.Invoke([]vm.Value{vm.String("nope"), graph.WrapNode(node)}); err == nil {
		t.Error("resolve-node* accepted a non-context first argument")
	}
	if _, err := fn.Invoke([]vm.Value{wrapContext(ctx), vm.String("nope")}); err == nil {
		t.Error("resolve-node* accepted a non-node second argument")
	}
}
