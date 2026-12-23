// Package core owns the embedded `ent.core` namespace: the public `exec`
// surface, the private Go primitives that build and describe nodes, and the
// open `run-node` multimethod that dispatches node execution.
package core

import (
	_ "embed"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/nooga/let-go/pkg/compiler"
	lgerrors "github.com/nooga/let-go/pkg/errors"
	"github.com/nooga/let-go/pkg/rt"
	"github.com/nooga/let-go/pkg/vm"

	"ent/internal/graph"
	"ent/internal/pygen"
)

// NamespaceName is the internal namespace that owns the node surface.
const NamespaceName = "ent.core"

//go:embed core.lg
var coreSrc string

//go:embed exec.lg
var execLg string

// initErr is set if compiling the embedded ent.core source fails at init.
var initErr error

func init() {
	initErr = initCore()
}

// initCore creates ent.core, installs the private primitives, and compiles the
// embedded core.lg and exec.lg into it. Builtin modules (for example
// ent.modules.qemu) are deliberately not compiled here: they are initialized
// lazily on first require. It saves and restores rt.CurrentNS so package
// initialization does not leave the runtime pointed at ent.core.
func initCore() error {
	prev := rt.CurrentNS.Deref()
	defer rt.CurrentNS.SetRoot(prev)

	if err := initNodeRuntime(); err != nil {
		return err
	}

	ns := rt.NS(NamespaceName)
	if err := registerPrimitives(ns); err != nil {
		return err
	}

	// core.lg defines a controlled, public `require` that intentionally shadows
	// clojure.core/require. Exclude the name so let-go's warn-on-core-shadow
	// check stays silent for this deliberate replacement.
	ns.Exclude("require")

	// Pre-alias `py` -> ent.pygen so core.lg and every .ent script can write
	// (py/define ...) without a filesystem require.
	if pygenNS := pygen.Namespace(); pygenNS != nil {
		ns.Alias(vm.Symbol("py"), pygenNS)
	}

	for _, src := range []struct{ name, text string }{
		{"ent.core/core.lg", coreSrc},
		{"ent.core/exec.lg", execLg},
	} {
		ctx := compiler.NewCompiler(vm.NewConsts(), ns)
		ctx.SetSource(src.name)
		if _, _, err := ctx.CompileMultiple(strings.NewReader(src.text)); err != nil {
			return fmt.Errorf("compiling %s: %w", src.name, err)
		}
	}
	return nil
}

// registerPrimitives installs the private Go natives backing the node surface.
func registerPrimitives(ns *vm.Namespace) error {
	prims := map[string]func([]vm.Value) (vm.Value, error){
		"add-node*":           addNode,
		"node-op*":            nodeOp,
		"node-args*":          nodeArgs,
		"rpc*":                rpc,
		"active-base-dir*":    activeBaseDirPrim,
		"compose-graph*":      composeGraphPrim,
		"compose-parallel*":   composeParallelPrim,
		"compose-test-suite*": composeTestSuitePrim,
		"coerce-component*":   coerceComponentPrim,
		"coerce-node*":        coerceNodePrim,
		"run-branches*":       runBranchesPrim,
		"run-test-suite*":     runTestSuitePrim,
		"with-cleanup*":       withCleanup,
		"ensure-python-op*":   ensurePythonOp,
		"run-targets*":        runTargets,
		"run-with-cleanup*":   runWithCleanup,
		"graph?*":             graphPred,
		"node?*":              nodePred,
		"make-node*":          makeNode,
		"commit-node*":        commitNode,
		"attach-node-run*":    attachNodeRun,
		"lookup-node-run*":    lookupNodeRun,
		"has-python-op?*":     hasPythonOpPrim,
		"node-field*":         nodeField,
		"resolve-node*":       resolveNode,
		"name-node*":          nameNode,
		"run-parallel*":       runParallelPrim,
		"require*":            requirePrim,
	}
	for name, fn := range prims {
		prim, err := vm.NativeFnType.Wrap(fn)
		if err != nil {
			return fmt.Errorf("registering %s: %w", name, err)
		}
		ns.Def(name, prim).SetPrivate()
	}
	return nil
}

// InitErr returns any error encountered while initializing ent.core.
func InitErr() error { return initErr }

// Namespace returns the ent.core namespace, or nil if it is not registered.
func Namespace() *vm.Namespace { return rt.LookupNS(NamespaceName) }

// ExecVar returns #'ent.core/exec, the operator var every `exec` call records
// on its node.
func ExecVar() *vm.Var {
	ns := Namespace()
	if ns == nil {
		return nil
	}
	return ns.LookupLocal(vm.Symbol("exec"))
}

// FileLoader loads a .ent file's graph relative to baseDir. internal/load
// supplies the implementation; internal/core only invokes it, keeping the
// package DAG acyclic.
type FileLoader func(baseDir, relPath string) (*graph.Graph, error)

// ModuleLoader loads a path .ent module relative to baseDir and returns its
// public namespace. internal/load supplies the implementation; the controlled
// `require` primitive invokes it. It is nil outside a .ent file load.
type ModuleLoader func(baseDir, relPath string) (*vm.Namespace, error)

// BuiltinLoader lazily initializes one builtin module namespace by name. It is
// supplied by internal/load on the active load context so the controlled
// `require` primitive can initialize builtin source without internal/core
// depending on the compiler or internal/modules. It is nil outside a .ent file
// load or when no builtin resolver is wired.
type BuiltinLoader func(nsName string) (*vm.Namespace, error)

// loadState is the active load pushed onto activeLoad for the duration of a
// WithLoadContext call. It carries the graph appended to by add-node*, the base
// directory used to resolve relative path components, the loader that
// recursive file references use, the loader that path `require`s use, the
// lazy builtin-module resolver, and whether the current source is embedded
// (builtin) so filesystem-relative requires can be rejected.
type loadState struct {
	graph    *graph.Graph
	baseDir  string
	loader   FileLoader
	modules  ModuleLoader
	builtins BuiltinLoader
	embedded bool
}

// activeLoad is the current load. It is non-nil only for the duration of a
// WithLoadContext or WithNestedLoadContext call; graphMu serializes top-level
// callers while the atomic pointer lets add-node* and the path primitives read
// it without re-entering the lock.
var (
	activeLoad atomic.Pointer[loadState]
	graphMu    sync.Mutex
)

// WithLoadContext runs fn with g as the graph appended to by add-node*, baseDir
// as the base directory for relative imports, and loader as the recursive file
// loader. Top-level calls are serialized by graphMu; the active load is always
// cleared.
func WithLoadContext(g *graph.Graph, baseDir string, loader FileLoader, fn func() error) error {
	return WithLoadContextRequirer(g, baseDir, loader, nil, nil, fn)
}

// WithLoadContextRequirer is WithLoadContext plus the path-module loader and
// the lazy builtin-module resolver used by the controlled `require` primitive.
// internal/load supplies both; all other callers pass nil through
// WithLoadContext. It labels the source as non-embedded; builtin compilation
// uses WithNestedLoadContextEmbedded so filesystem-relative requires can be
// rejected.
func WithLoadContextRequirer(g *graph.Graph, baseDir string, loader FileLoader, modules ModuleLoader, builtins BuiltinLoader, fn func() error) error {
	if g == nil {
		return fmt.Errorf("core: active graph is nil")
	}
	if fn == nil {
		return fmt.Errorf("core: callback is nil")
	}
	graphMu.Lock()
	defer graphMu.Unlock()
	defer bindCallbacks(vm.RootExecContext)()
	prev := activeLoad.Swap(&loadState{graph: g, baseDir: baseDir, loader: loader, modules: modules, builtins: builtins})
	defer activeLoad.Store(prev)
	return fn()
}

// WithActiveGraph runs fn with g as the graph appended to by the add-node*
// primitive. It is the loader-less convenience form of WithLoadContext.
func WithActiveGraph(g *graph.Graph, fn func() error) error {
	return WithLoadContext(g, "", nil, fn)
}

// WithNestedLoadContext swaps the active graph and base directory for the
// duration of fn, keeping the current loader, and restores the previous values
// afterwards. It never locks graphMu: it is called from inside an already-active
// top-level load, so recursive file references and nested (graph ...) calls
// cannot deadlock. It reports an error when no load context is active, which also
// protects the shared pointer from unsynchronized mutation under -race.
func WithNestedLoadContext(g *graph.Graph, baseDir string, fn func() error) error {
	return WithNestedLoadContextEmbedded(g, baseDir, false, fn)
}

// WithNestedLoadContextEmbedded is WithNestedLoadContext plus the embedded
// marker. Builtin module compilation passes embedded=true so a
// filesystem-relative `require` from embedded source is rejected before it can
// resolve against the caller's baseDir. Nested file imports and (graph ...)
// composition pass embedded=false.
func WithNestedLoadContextEmbedded(g *graph.Graph, baseDir string, embedded bool, fn func() error) error {
	if g == nil {
		return fmt.Errorf("core: nested active graph is nil")
	}
	if fn == nil {
		return fmt.Errorf("core: callback is nil")
	}
	prev := activeLoad.Load()
	if prev == nil {
		return fmt.Errorf("core: no load is active")
	}
	activeLoad.Store(&loadState{
		graph:    g,
		baseDir:  baseDir,
		loader:   prev.loader,
		modules:  prev.modules,
		builtins: prev.builtins,
		embedded: embedded,
	})
	defer activeLoad.Store(prev)
	return fn()
}

// activeBaseDir returns the base directory of the current load, or "" when the
// caller is not inside a load context.
func activeBaseDir() (string, bool) {
	state := activeLoad.Load()
	if state == nil {
		return "", false
	}
	return state.baseDir, true
}

// RPCContext executes one node over a transport. It is the opaque value passed
// to run-node methods so dispatch stays inside let-go while I/O stays in Go.
type RPCContext interface {
	RPC(node *graph.Node, op string, args []vm.Value) (vm.Value, error)
}

// Target identifies one locally-hosted execution target (a running VM) that a
// sub-graph can be run against. IdentityFile is the SSH identity file: it is
// named "key_path" in a target descriptor.
type Target struct {
	Host         string
	Port         int
	User         string
	IdentityFile string
}

// BranchOutcome summarizes one completed branch of a parallel node.
type BranchOutcome struct {
	Index  int
	Name   string // branch graph's Name() if non-empty, else "branch-<Index>"
	Status string // "ok" or "failed"
	Err    error  // nil when Status == "ok"
}

// ExecContext is the full execution surface available to node operators. It
// extends RPCContext with per-session operator installation, reporting,
// sub-graph execution, target execution, and parallel branch execution. Target
// descriptors are ordinary node data (:target), not a separate registry, so
// the context exposes node-data reads/writes rather than target storage.
type ExecContext interface {
	RPCContext
	EnsurePythonOp(name, source string) error
	HasPythonOp(name string) bool
	RunSubGraph(g *graph.Graph) error
	SetNodeData(node *graph.Node, data *vm.PersistentMap) error
	LookupNodeData(node *graph.Node) (*vm.PersistentMap, bool)
	RunOnTarget(targetNode *graph.Node, target Target, subGraph *graph.Graph) error
	RunParallel(node *graph.Node, branches []*graph.Graph) ([]BranchOutcome, error)
	// RunTestSuite runs the branches concurrently with permissive status
	// handling so domain failures stay inspectable. It always waits for every
	// branch and cleanup and reports branch outcomes instead of aborting.
	RunTestSuite(node *graph.Node, branches []*graph.Graph) ([]BranchOutcome, error)
}

// ErrNodeFailed signals that a failing node response was reported and the run
// must stop with a nonzero exit status. The caller must not print another error
// for it. internal/engine re-exports this exact sentinel, so errors.Is is
// compatible across both packages without an import cycle.
var ErrNodeFailed = errors.New("node failed")

// RunNode dispatches node through the ent.core/run-node multimethod. The
// receiver is wrapped as an opaque ent.ctx value; rpc* unwraps it back.
//
// A Go error returned by RPCContext.RPC is recovered from the let-go error
// chain and returned directly, preserving errors.Is/errors.As for callers.
func RunNode(ctx ExecContext, node *graph.Node) (err error) {
	if e := InitErr(); e != nil {
		return e
	}
	if ctx == nil {
		return fmt.Errorf("core: RPC context is nil")
	}
	if node == nil {
		return fmt.Errorf("core: node is nil")
	}
	if node.Op == nil {
		return fmt.Errorf("core: node %d has no operator", node.ID)
	}

	mm, err := runNodeMultiFn()
	if err != nil {
		return err
	}

	// Defensive boundary validation: a node reached through RunNode may have
	// been created through a Go API (graph.New().Add/AppendWithData) that never
	// passed through the commit primitives, and LookupNodeData may come from a
	// custom ExecContext. Validate before exposing anything to the VM.
	runtimeData, hasRuntimeData := ctx.LookupNodeData(node)
	effectiveData := node.Data
	if hasRuntimeData {
		effectiveData = runtimeData
	}
	if err := validateNodeArgsBoundary(node.Args); err != nil {
		return err
	}
	if err := validateNodeDataBoundary(effectiveData); err != nil {
		return err
	}

	// Hand the node's latest runtime snapshot to `run` (falling back to its
	// load-time prepare data), preserving the canonical node pointer.
	var in vm.Value
	if hasRuntimeData {
		in = graph.WrapNodeWithData(node, runtimeData)
	} else {
		in = graph.WrapNode(node)
	}

	defer vm.RecoverPanic(&err)
	// Invoke under a per-call child ExecContext so concurrent parallel branches
	// using (binding [...]) each get an isolated dynamic-binding stack rather
	// than corrupting the shared process-global one. The same invocation binds
	// the private *ctx* var to this wrapped context for node-status/node-result.
	entCtx := wrapContext(ctx)
	ret, err := invokeNode(entCtx, mm, []vm.Value{entCtx, in})
	if err != nil {
		if rpcErr, ok := findRPCError(err); ok {
			return rpcErr
		}
		return err
	}
	return recordNodeReturn(ctx, node, ret)
}

// recordNodeReturn enforces the `run` return contract. A node's run clause must
// return either nil (leave runtime data unchanged) or an ent.node for the node
// currently executing (whose effective data becomes the node's runtime
// snapshot). Anything else, including a different node, is a runtime error.
func recordNodeReturn(ctx ExecContext, node *graph.Node, ret vm.Value) error {
	if ret == nil || ret == vm.NIL {
		return nil
	}
	if retNode, ok := graph.UnwrapNode(ret); ok {
		if retNode != node {
			return fmt.Errorf("core: node %d run returned a different node (node %d)", node.ID, retNode.ID)
		}
		data, _ := graph.UnwrapNodeData(ret)
		// Validate the reserved :target shape here, before any context stores it,
		// so a custom ExecContext cannot persist a malformed target descriptor.
		if err := validateNodeDataBoundary(data); err != nil {
			return err
		}
		if err := ctx.SetNodeData(node, data); err != nil {
			return err
		}
		return nil
	}
	return fmt.Errorf("core: node %d run returned %s, want ent.node or nil", node.ID, argType(ret))
}

// ctxVarName is the private dynamic var bound to the active execution context
// for the dynamic extent of each node run.
const ctxVarName = "*ctx*"

// ctxVar returns ent.core/*ctx*, the private dynamic var that node-status and
// node-result read through. A missing var is an initialization error: node
// execution must fail loudly rather than run with no context binding.
func ctxVar() (*vm.Var, error) {
	v := coreVar(ctxVarName)
	if v == nil {
		return nil, fmt.Errorf("core: %s/%s is not defined", NamespaceName, ctxVarName)
	}
	return v, nil
}

// runNodeMultiFn looks up ent.core/run-node's current root value. The var's root
// is replaced by every defmethod, so it is resolved fresh on each call.
func runNodeMultiFn() (*vm.MultiFn, error) {
	_, mm, err := runNodeVar()
	return mm, err
}

// methodMu serializes RegisterMethod/RemoveMethod updates to the shared
// run-node multimethod.
var methodMu sync.Mutex

// RegisterMethod installs a Go-defined method for op on ent.core/run-node. It
// is the extension point for built-in node types implemented outside core.
func RegisterMethod(op *vm.Var, fn vm.Fn) error {
	if err := InitErr(); err != nil {
		return err
	}
	if op == nil {
		return fmt.Errorf("core: operator var is nil")
	}
	if fn == nil {
		return fmt.Errorf("core: method is nil")
	}
	methodMu.Lock()
	defer methodMu.Unlock()
	v, mm, err := runNodeVar()
	if err != nil {
		return err
	}
	v.SetRoot(mm.AddMethod(op, fn))
	return nil
}

// RemoveMethod unregisters the method for op from ent.core/run-node.
func RemoveMethod(op *vm.Var) error {
	if err := InitErr(); err != nil {
		return err
	}
	if op == nil {
		return fmt.Errorf("core: operator var is nil")
	}
	methodMu.Lock()
	defer methodMu.Unlock()
	v, mm, err := runNodeVar()
	if err != nil {
		return err
	}
	v.SetRoot(mm.RemoveMethod(op))
	return nil
}

// runNodeVar returns the ent.core/run-node var and its current MultiFn root.
func runNodeVar() (*vm.Var, *vm.MultiFn, error) {
	ns := Namespace()
	if ns == nil {
		return nil, nil, fmt.Errorf("core: namespace %s is not registered", NamespaceName)
	}
	v := ns.LookupLocal(vm.Symbol("run-node"))
	if v == nil {
		return nil, nil, fmt.Errorf("core: %s/run-node is not defined", NamespaceName)
	}
	mm, ok := v.Root().(*vm.MultiFn)
	if !ok {
		return nil, nil, fmt.Errorf("core: %s/run-node is %T, want *vm.MultiFn", NamespaceName, v.Root())
	}
	return v, mm, nil
}

// addNode implements ent.core/add-node*: (add-node* op & args). It validates
// that op is a non-nil *vm.Var, appends a node to the active graph, and returns
// the opaque ent.node value.
func addNode(vs []vm.Value) (vm.Value, error) {
	if len(vs) == 0 {
		return vm.NIL, fmt.Errorf("add-node*: expected an operator argument")
	}
	op, ok := vs[0].(*vm.Var)
	if !ok {
		return vm.NIL, fmt.Errorf("add-node*: operator must be a var, got %s", argType(vs[0]))
	}
	if op == nil {
		return vm.NIL, fmt.Errorf("add-node*: operator must be a non-nil var")
	}
	state := activeLoad.Load()
	if state == nil || state.graph == nil {
		return vm.NIL, fmt.Errorf("add-node*: no load is active")
	}
	if err := validateNodeArgsBoundary(vs[1:]); err != nil {
		return vm.NIL, err
	}
	return graph.WrapNode(state.graph.Add(op, vs[1:]...)), nil
}

// nodeOp implements ent.core/node-op*: (node-op* node) -> the node's operator
// var.
func nodeOp(vs []vm.Value) (vm.Value, error) {
	if len(vs) != 1 {
		return vm.NIL, fmt.Errorf("node-op*: expected 1 argument, got %d", len(vs))
	}
	node, ok := graph.UnwrapNode(vs[0])
	if !ok {
		return vm.NIL, fmt.Errorf("node-op*: argument is %s, want an ent.node", argType(vs[0]))
	}
	if node.Op == nil {
		return vm.NIL, fmt.Errorf("node-op*: node %d has no operator", node.ID)
	}
	return node.Op, nil
}

// nodeArgs implements ent.core/node-args*: (node-args* node) -> the node's
// arguments as a vector.
func nodeArgs(vs []vm.Value) (vm.Value, error) {
	if len(vs) != 1 {
		return vm.NIL, fmt.Errorf("node-args*: expected 1 argument, got %d", len(vs))
	}
	node, ok := graph.UnwrapNode(vs[0])
	if !ok {
		return vm.NIL, fmt.Errorf("node-args*: argument is %s, want an ent.node", argType(vs[0]))
	}
	return vm.NewArrayVector(node.Args), nil
}

// makeNode implements ent.core/make-node*: (make-node* op & args). It builds a
// draft node (ID 0) without touching any graph. defnode calls it in a
// constructor function so `prepare` can run before commit-node* registers it.
func makeNode(vs []vm.Value) (vm.Value, error) {
	if len(vs) == 0 {
		return vm.NIL, fmt.Errorf("make-node*: expected an operator argument")
	}
	op, ok := vs[0].(*vm.Var)
	if !ok || op == nil {
		return vm.NIL, fmt.Errorf("make-node*: operator must be a non-nil var, got %s", argType(vs[0]))
	}
	return graph.WrapNode(graph.NewNode(op, vs[1:]...)), nil
}

// commitNode implements ent.core/commit-node*: (commit-node* expected-op node).
// It validates the draft and appends it to the active graph, returning the
// registered node. Because a node only reaches the graph through this call, a
// failed `prepare` can never leave a half-registered node behind.
func commitNode(vs []vm.Value) (vm.Value, error) {
	if len(vs) != 2 {
		return vm.NIL, fmt.Errorf("commit-node*: expected 2 arguments, got %d", len(vs))
	}
	expected, ok := vs[0].(*vm.Var)
	if !ok || expected == nil {
		return vm.NIL, fmt.Errorf("commit-node*: first argument is %s, want a non-nil var", argType(vs[0]))
	}
	node, ok := graph.UnwrapNode(vs[1])
	if !ok {
		return vm.NIL, fmt.Errorf("commit-node*: second argument is %s, want an ent.node", argType(vs[1]))
	}
	if node.ID != 0 {
		return vm.NIL, fmt.Errorf("commit-node*: node %d is already registered", node.ID)
	}
	if node.Op != expected {
		return vm.NIL, fmt.Errorf("commit-node*: node operator %v does not match %v", node.Op, expected)
	}
	state := activeLoad.Load()
	if state == nil || state.graph == nil {
		return vm.NIL, fmt.Errorf("commit-node*: no load is active")
	}
	// A `prepare` clause may return an ent.node carrying an explicit data
	// override (via Assoc/Dissoc), so read both the canonical node and the
	// effective data and commit them together. Validate both before mutating
	// the graph so a rejected node is never partially appended.
	data, _ := graph.UnwrapNodeData(vs[1])
	if err := validateNodeArgsBoundary(node.Args); err != nil {
		return vm.NIL, err
	}
	if err := validateNodeDataBoundary(data); err != nil {
		return vm.NIL, err
	}
	registered, err := state.graph.AppendWithData(node, data)
	if err != nil {
		return vm.NIL, err
	}
	return graph.WrapNode(registered), nil
}

// runFnMetaKey is the var metadata key defnode stores its execution handler at.
var runFnMetaKey = vm.Keyword("ent.core/run-fn")

// attachNodeRun implements ent.core/attach-node-run*: (attach-node-run* op-var
// run-fn). It stores run-fn in op-var's metadata so node dispatch needs no
// global multimethod entry and leaks nothing across repeated loads.
func attachNodeRun(vs []vm.Value) (vm.Value, error) {
	if len(vs) != 2 {
		return vm.NIL, fmt.Errorf("attach-node-run*: expected 2 arguments, got %d", len(vs))
	}
	op, ok := vs[0].(*vm.Var)
	if !ok || op == nil {
		return vm.NIL, fmt.Errorf("attach-node-run*: first argument is %s, want a non-nil var", argType(vs[0]))
	}
	fn, ok := vs[1].(vm.Fn)
	if !ok {
		return vm.NIL, fmt.Errorf("attach-node-run*: second argument is %s, want a function", argType(vs[1]))
	}
	meta := op.Meta()
	var pm *vm.PersistentMap
	switch m := meta.(type) {
	case nil:
		pm = vm.EmptyPersistentMap
	case *vm.PersistentMap:
		pm = m
	default:
		if meta == vm.NIL {
			pm = vm.EmptyPersistentMap
		} else {
			return vm.NIL, fmt.Errorf("attach-node-run*: var metadata is %s, want a map", argType(meta))
		}
	}
	op.SetMeta(pm.Assoc(runFnMetaKey, fn).(*vm.PersistentMap))
	return vm.NIL, nil
}

// lookupNodeRun implements ent.core/lookup-node-run*: (lookup-node-run* op-var)
// -> the stored run function, or nil.
func lookupNodeRun(vs []vm.Value) (vm.Value, error) {
	if len(vs) != 1 {
		return vm.NIL, fmt.Errorf("lookup-node-run*: expected 1 argument, got %d", len(vs))
	}
	op, ok := vs[0].(*vm.Var)
	if !ok || op == nil {
		return vm.NIL, fmt.Errorf("lookup-node-run*: argument is %s, want a non-nil var", argType(vs[0]))
	}
	pm, ok := op.Meta().(*vm.PersistentMap)
	if !ok {
		return vm.NIL, nil
	}
	val := pm.ValueAt(runFnMetaKey)
	if val == nil {
		return vm.NIL, nil
	}
	return val, nil
}

// resolveNode implements ent.core/resolve-node*: (resolve-node* ctx node). It
// returns the node's latest snapshot in ctx (carrying runtime data attached by
// an earlier `run`, or its load-time prepare data when none is stored yet),
// always wrapping the canonical *Node pointer so downstream nodes keep exact
// node identity.
func resolveNode(vs []vm.Value) (vm.Value, error) {
	if len(vs) != 2 {
		return vm.NIL, fmt.Errorf("resolve-node*: expected 2 arguments, got %d", len(vs))
	}
	ctx, ok := UnwrapContext(vs[0])
	if !ok {
		return vm.NIL, fmt.Errorf("resolve-node*: first argument is %s, want an execution context", argType(vs[0]))
	}
	node, ok := graph.UnwrapNode(vs[1])
	if !ok {
		return vm.NIL, fmt.Errorf("resolve-node*: second argument is %s, want an ent.node", argType(vs[1]))
	}
	if data, ok := ctx.LookupNodeData(node); ok {
		return graph.WrapNodeWithData(node, data), nil
	}
	return graph.WrapNode(node), nil
}

// nodeField implements ent.core/node-field*: (node-field* helper ctx node key).
// It is the shared lookup and validation path behind the public node-status and
// node-result helpers. The active context is validated before the node so an
// inactive-context error wins when both inputs are invalid, and its errors name
// the public helper that reached it. It reads the node's effective snapshot
// with the same precedence as resolve-node (runtime data first, prepared data
// as fallback) and never mutates the node.
func nodeField(vs []vm.Value) (vm.Value, error) {
	if len(vs) != 4 {
		return vm.NIL, fmt.Errorf("node-field*: expected 4 arguments, got %d", len(vs))
	}
	name, ok := vs[0].(vm.String)
	if !ok || name == "" {
		return vm.NIL, fmt.Errorf("node-field*: first argument is %s, want a non-empty string", argType(vs[0]))
	}
	helper := string(name)
	ctx, ok := UnwrapContext(vs[1])
	if !ok {
		return vm.NIL, fmt.Errorf("%s: requires an active node execution context", helper)
	}
	node, ok := graph.UnwrapNode(vs[2])
	if !ok {
		return vm.NIL, fmt.Errorf("%s: argument is %s, want an ent.node", helper, argType(vs[2]))
	}
	key, ok := vs[3].(vm.Keyword)
	if !ok {
		return vm.NIL, fmt.Errorf("node-field*: fourth argument is %s, want a keyword", argType(vs[3]))
	}
	data, ok := effectiveNodeData(ctx, node)
	if !ok || data == nil {
		return vm.NIL, nil
	}
	if val := data.ValueAt(key); val != nil {
		return val, nil
	}
	return vm.NIL, nil
}

// hasPythonOpPrim implements ent.core/has-python-op?*: (has-python-op?* ctx
// name). It lets py-rpc skip transpilation when the operator is already
// installed in the current session.
func hasPythonOpPrim(vs []vm.Value) (vm.Value, error) {
	if len(vs) != 2 {
		return vm.NIL, fmt.Errorf("has-python-op?*: expected 2 arguments, got %d", len(vs))
	}
	ctx, ok := UnwrapContext(vs[0])
	if !ok {
		return vm.NIL, fmt.Errorf("has-python-op?*: first argument is %s, want an execution context", argType(vs[0]))
	}
	name, ok := vs[1].(vm.String)
	if !ok || name == "" {
		return vm.NIL, fmt.Errorf("has-python-op?*: second argument is %s, want a non-empty string", argType(vs[1]))
	}
	if ctx.HasPythonOp(string(name)) {
		return vm.TRUE, nil
	}
	return vm.FALSE, nil
}

// coreVar returns a public ent.core var by name, or nil if it is not defined.
func coreVar(name string) *vm.Var {
	ns := Namespace()
	if ns == nil {
		return nil
	}
	return ns.LookupLocal(vm.Symbol(name))
}

// activeBaseDirPrim implements ent.core/active-base-dir*: it returns the base
// directory of the current load as a vm.String.
func activeBaseDirPrim(vs []vm.Value) (vm.Value, error) {
	if len(vs) != 0 {
		return vm.NIL, fmt.Errorf("active-base-dir*: expected 0 arguments, got %d", len(vs))
	}
	dir, ok := activeBaseDir()
	if !ok {
		return vm.NIL, fmt.Errorf("active-base-dir*: no load is active")
	}
	return vm.String(dir), nil
}

// nameNode implements ent.core/name-node*: (name-node* name node). It tags node
// with name in the active load's graph, rejecting invalid names, nodes outside
// the active graph, renames, and duplicate names. It returns the node value
// itself, preserving any data override and canonical identity.
func nameNode(vs []vm.Value) (vm.Value, error) {
	if len(vs) != 2 {
		return vm.NIL, fmt.Errorf("name-node*: expected 2 arguments, got %d", len(vs))
	}
	name, ok := vs[0].(vm.String)
	if !ok || name == "" {
		return vm.NIL, fmt.Errorf("name-node*: first argument is %s, want a non-empty string", argType(vs[0]))
	}
	node, ok := graph.UnwrapNode(vs[1])
	if !ok {
		return vm.NIL, fmt.Errorf("name-node*: second argument is %s, want an ent.node", argType(vs[1]))
	}
	state := activeLoad.Load()
	if state == nil || state.graph == nil {
		return vm.NIL, fmt.Errorf("name-node*: no load is active")
	}
	registered := false
	for _, n := range state.graph.Nodes() {
		if n == node {
			registered = true
			break
		}
	}
	switch {
	case registered:
		if err := state.graph.SetNodeName(node, string(name)); err != nil {
			return vm.NIL, err
		}
	case node.ID == 0:
		// A synthetic component (file/composition node) is not a member of the
		// active graph; name it directly with the same name rules.
		if err := state.graph.SetDetachedNodeName(node, string(name)); err != nil {
			return vm.NIL, err
		}
	default:
		return vm.NIL, fmt.Errorf("name-node*: node %d is not in the active graph", node.ID)
	}
	return vs[1], nil
}

// withCleanup implements ent.core/with-cleanup*: (with-cleanup* body cleanup).
// It validates both arguments are ent.graph values and appends a with-cleanup
// node carrying them.
func withCleanup(vs []vm.Value) (vm.Value, error) {
	if len(vs) != 2 {
		return vm.NIL, fmt.Errorf("with-cleanup*: expected 2 arguments, got %d", len(vs))
	}
	body, err := coerceComponent(vs[0])
	if err != nil {
		return vm.NIL, fmt.Errorf("with-cleanup*: body: %w", err)
	}
	cleanup, err := coerceComponent(vs[1])
	if err != nil {
		return vm.NIL, fmt.Errorf("with-cleanup*: cleanup: %w", err)
	}
	op := coreVar("with-cleanup")
	if op == nil {
		return vm.NIL, fmt.Errorf("with-cleanup*: ent.core/with-cleanup is not defined")
	}
	return addNode([]vm.Value{op, graph.WrapGraph(body), graph.WrapGraph(cleanup)})
}

// ensurePythonOp implements ent.core/ensure-python-op*: it installs a Python
// operator into the current session exactly once.
func ensurePythonOp(vs []vm.Value) (vm.Value, error) {
	if len(vs) != 3 {
		return vm.NIL, fmt.Errorf("ensure-python-op*: expected 3 arguments, got %d", len(vs))
	}
	ctx, ok := UnwrapContext(vs[0])
	if !ok {
		return vm.NIL, fmt.Errorf("ensure-python-op*: first argument is %s, want an execution context", argType(vs[0]))
	}
	name, ok := vs[1].(vm.String)
	if !ok || name == "" {
		return vm.NIL, fmt.Errorf("ensure-python-op*: second argument is %s, want a non-empty string", argType(vs[1]))
	}
	source, ok := vs[2].(vm.String)
	if !ok || source == "" {
		return vm.NIL, fmt.Errorf("ensure-python-op*: third argument is %s, want a non-empty string", argType(vs[2]))
	}
	if err := ctx.EnsurePythonOp(string(name), string(source)); err != nil {
		return vm.NIL, err
	}
	return vm.NIL, nil
}

// effectiveNodeData returns a node's effective data: its latest runtime
// snapshot when one is recorded, otherwise its load-time prepare data. It is
// how run-targets* reads declarative :target data without a registry.
func effectiveNodeData(ctx ExecContext, node *graph.Node) (*vm.PersistentMap, bool) {
	if data, ok := ctx.LookupNodeData(node); ok {
		return data, true
	}
	if node.Data != nil {
		return node.Data, true
	}
	return nil, false
}

// ValidateTargetData structurally validates the reserved :target node-data key:
// when present it must be a map carrying a keyword :type. It is enforced on
// every runtime node-data write (and at commit) so malformed reserved target
// data can never be stored. Type-specific field validation happens when
// (run ...) consumes the descriptor.
func ValidateTargetData(data *vm.PersistentMap) error {
	if data == nil {
		return nil
	}
	val := data.ValueAt(vm.Keyword("target"))
	if val == nil || val == vm.NIL {
		return nil
	}
	mapper, ok := asMapLike(val)
	if !ok {
		return fmt.Errorf(":target is %s, want a map", argType(val))
	}
	typeVal, ok := mapper.mapGet("type")
	if !ok {
		return fmt.Errorf(":target is missing :type")
	}
	if _, ok := typeVal.(vm.Keyword); !ok {
		return fmt.Errorf(":target :type is %s, want a keyword", argType(typeVal))
	}
	return nil
}

// targetFromNode reads a target node's effective :target data, validates the
// selected type's required fields, and converts an :ssh descriptor into the
// internal Target. Missing, malformed, or unsupported data produces an
// actionable error and never reuses stale target information.
func targetFromNode(ctx ExecContext, node *graph.Node) (Target, error) {
	data, ok := effectiveNodeData(ctx, node)
	if !ok {
		return Target{}, fmt.Errorf("node %d has no :target data (run the target node before using it)", node.ID)
	}
	val := data.ValueAt(vm.Keyword("target"))
	if val == nil || val == vm.NIL {
		return Target{}, fmt.Errorf("node %d has no :target (a running target node produces a typed descriptor)", node.ID)
	}
	mapper, ok := asMapLike(val)
	if !ok {
		return Target{}, fmt.Errorf("node %d :target is %s, want a map", node.ID, argType(val))
	}
	typeVal, ok := mapper.mapGet("type")
	if !ok {
		return Target{}, fmt.Errorf("node %d :target is missing :type", node.ID)
	}
	kw, ok := typeVal.(vm.Keyword)
	if !ok || kw == "" {
		return Target{}, fmt.Errorf("node %d :target :type is %s, want a keyword", node.ID, argType(typeVal))
	}
	switch string(kw) {
	case "ssh":
		host, err := stringField(mapper, "host")
		if err != nil {
			return Target{}, fmt.Errorf("node %d :ssh target: %w", node.ID, err)
		}
		user, err := stringField(mapper, "user")
		if err != nil {
			return Target{}, fmt.Errorf("node %d :ssh target: %w", node.ID, err)
		}
		key, err := stringField(mapper, "key_path")
		if err != nil {
			return Target{}, fmt.Errorf("node %d :ssh target: %w", node.ID, err)
		}
		portVal, ok := mapper.mapGet("port")
		if !ok {
			return Target{}, fmt.Errorf("node %d :ssh target is missing %q", node.ID, "port")
		}
		port, ok := portVal.(vm.Int)
		if !ok || port <= 0 {
			return Target{}, fmt.Errorf("node %d :ssh target port is %s, want a positive integer", node.ID, argType(portVal))
		}
		return Target{Host: host, Port: int(port), User: user, IdentityFile: key}, nil
	default:
		return Target{}, fmt.Errorf("node %d :target :type %s is not supported (supported: :ssh)", node.ID, kw)
	}
}

// runTargets implements ent.core/run-targets*: (run-targets* ctx node targets
// sub-graph). It reads each target node's declarative :target from its
// effective runtime data and runs sub-graph sequentially against it, failing
// fast, then reports the run.
func runTargets(vs []vm.Value) (vm.Value, error) {
	if len(vs) != 4 {
		return vm.NIL, fmt.Errorf("run-targets*: expected 4 arguments, got %d", len(vs))
	}
	ctx, ok := UnwrapContext(vs[0])
	if !ok {
		return vm.NIL, fmt.Errorf("run-targets*: first argument is %s, want an execution context", argType(vs[0]))
	}
	node, ok := graph.UnwrapNode(vs[1])
	if !ok {
		return vm.NIL, fmt.Errorf("run-targets*: second argument is %s, want an ent.node", argType(vs[1]))
	}
	targets, err := seqValues(vs[2])
	if err != nil {
		return vm.NIL, fmt.Errorf("run-targets*: targets: %w", err)
	}
	subGraph, ok := graph.UnwrapGraph(vs[3])
	if !ok {
		return vm.NIL, fmt.Errorf("run-targets*: fourth argument is %s, want an ent.graph", argType(vs[3]))
	}

	refs := make([]map[string]any, 0, len(targets))
	for i, tv := range targets {
		targetNode, ok := graph.UnwrapNode(tv)
		if !ok {
			return vm.NIL, fmt.Errorf("run-targets*: target element %d is %s, want an ent.node", i, argType(tv))
		}
		target, err := targetFromNode(ctx, targetNode)
		if err != nil {
			return vm.NIL, fmt.Errorf("run-targets*: target %d: %w", i, err)
		}
		if err := ctx.RunOnTarget(targetNode, target, subGraph); err != nil {
			return vm.NIL, err
		}
		ref := map[string]any{"id": targetNode.ID}
		if targetNode.Name != "" {
			ref["name"] = targetNode.Name
		}
		refs = append(refs, ref)
	}

	_ = node
	kvs := make([]vm.Value, 0, len(refs)*2)
	kvs = append(kvs, vm.Keyword("targets"), targetRefsValue(refs), vm.Keyword("status"), vm.MakeInt(0))
	return vm.NewPersistentMap(kvs), nil
}

// targetRefsValue renders the run target refs as an Ent vector of maps.
func targetRefsValue(refs []map[string]any) vm.Value {
	out := make([]vm.Value, 0, len(refs))
	for _, ref := range refs {
		kvs := make([]vm.Value, 0, len(ref)*2)
		if id, ok := ref["id"].(int); ok {
			kvs = append(kvs, vm.Keyword("id"), vm.MakeInt(id))
		}
		if name, ok := ref["name"].(string); ok {
			kvs = append(kvs, vm.Keyword("name"), vm.String(name))
		}
		out = append(out, vm.NewPersistentMap(kvs))
	}
	return vm.NewArrayVector(out)
}

// runWithCleanup implements ent.core/run-with-cleanup*: it runs body and then
// always runs cleanup against the same execution context, applying the
// dual-failure precedence rule.
func runWithCleanup(vs []vm.Value) (vm.Value, error) {
	if len(vs) != 3 {
		return vm.NIL, fmt.Errorf("run-with-cleanup*: expected 3 arguments, got %d", len(vs))
	}
	ctx, ok := UnwrapContext(vs[0])
	if !ok {
		return vm.NIL, fmt.Errorf("run-with-cleanup*: first argument is %s, want an execution context", argType(vs[0]))
	}
	body, ok := graph.UnwrapGraph(vs[1])
	if !ok {
		return vm.NIL, fmt.Errorf("run-with-cleanup*: second argument is %s, want an ent.graph", argType(vs[1]))
	}
	cleanup, ok := graph.UnwrapGraph(vs[2])
	if !ok {
		return vm.NIL, fmt.Errorf("run-with-cleanup*: third argument is %s, want an ent.graph", argType(vs[2]))
	}

	bodyErr := ctx.RunSubGraph(body)
	cleanupErr := ctx.RunSubGraph(cleanup)
	return vm.NIL, markRPCError(combineCleanupErrors(bodyErr, cleanupErr))
}

// combineCleanupErrors applies the with-cleanup error precedence rule. The
// subtle case is a body that already emitted its failing JSONL line
// (ErrNodeFailed) followed by a cleanup failure that did NOT: the cleanup
// error must be surfaced and must NOT be wrapped in ErrNodeFailed, so main
// prints it instead of silently hiding a leaked resource.
func combineCleanupErrors(bodyErr, cleanupErr error) error {
	switch {
	case bodyErr == nil && cleanupErr == nil:
		return nil
	case bodyErr != nil && cleanupErr == nil:
		return bodyErr
	case bodyErr == nil && cleanupErr != nil:
		return cleanupErr
	}

	bodyFailed := errors.Is(bodyErr, ErrNodeFailed)
	cleanupFailed := errors.Is(cleanupErr, ErrNodeFailed)
	switch {
	case bodyFailed && cleanupFailed:
		return bodyErr
	case bodyFailed:
		return fmt.Errorf("cleanup failed after node failure: %w", cleanupErr)
	case cleanupFailed:
		// A real body error followed by an ErrNodeFailed cleanup: keep the body
		// error (and its errors.Is chain) intact while surfacing the cleanup
		// failure, and deliberately do NOT expose ErrNodeFailed in the chain so
		// main prints the real error to stderr.
		return fmt.Errorf("%w (cleanup also failed: %v)", bodyErr, cleanupErr)
	default:
		return errors.Join(bodyErr, fmt.Errorf("cleanup failed: %w", cleanupErr))
	}
}

// graphPred implements ent.core/graph?*.
func graphPred(vs []vm.Value) (vm.Value, error) {
	if len(vs) != 1 {
		return vm.NIL, fmt.Errorf("graph?*: expected 1 argument, got %d", len(vs))
	}
	if _, ok := graph.UnwrapGraph(vs[0]); ok {
		return vm.TRUE, nil
	}
	return vm.FALSE, nil
}

// nodePred implements ent.core/node?*.
func nodePred(vs []vm.Value) (vm.Value, error) {
	if len(vs) != 1 {
		return vm.NIL, fmt.Errorf("node?*: expected 1 argument, got %d", len(vs))
	}
	if _, ok := graph.UnwrapNode(vs[0]); ok {
		return vm.TRUE, nil
	}
	return vm.FALSE, nil
}

// mapLike is a small adapter over let-go's map representations used to read
// target descriptors and normalized vm configs. Keys are keywords, matching
// decoded executor results.
type mapLike interface {
	mapGet(key string) (vm.Value, bool)
	mapLen() int
}

type mapLikeValue struct{ v vm.Value }

func (m mapLikeValue) mapGet(key string) (vm.Value, bool) {
	// Decoded executor results use keyword keys, while the builtin vm config map
	// keeps string keys for JSON encoding; accept either.
	switch x := m.v.(type) {
	case vm.Map:
		if v, ok := x[vm.Keyword(key)]; ok {
			return v, true
		}
		v, ok := x[vm.String(key)]
		return v, ok
	case *vm.PersistentMap:
		if v := x.ValueAt(vm.Keyword(key)); v != nil && v != vm.NIL {
			return v, true
		}
		v := x.ValueAt(vm.String(key))
		return v, v != nil && v != vm.NIL
	case *vm.SortedMap:
		if v := x.ValueAt(vm.Keyword(key)); v != nil && v != vm.NIL {
			return v, true
		}
		v := x.ValueAt(vm.String(key))
		return v, v != nil && v != vm.NIL
	default:
		return nil, false
	}
}

func (m mapLikeValue) mapLen() int {
	switch x := m.v.(type) {
	case vm.Map:
		return len(x)
	case *vm.PersistentMap:
		return x.RawCount()
	case *vm.SortedMap:
		return x.RawCount()
	default:
		return 0
	}
}

func asMapLike(v vm.Value) (mapLike, bool) {
	if v == nil || v == vm.NIL {
		return nil, false
	}
	switch v.(type) {
	case vm.Map, *vm.PersistentMap, *vm.SortedMap:
		return mapLikeValue{v: v}, true
	default:
		return nil, false
	}
}

// stringField reads a required non-empty string field from a target map.
func stringField(m mapLike, key string) (string, error) {
	val, ok := m.mapGet(key)
	if !ok {
		return "", fmt.Errorf("map is missing %q", key)
	}
	s, ok := val.(vm.String)
	if !ok || s == "" {
		return "", fmt.Errorf("%s is %s, want a non-empty string", key, argType(val))
	}
	return string(s), nil
}

// seqValues materializes an ordered sequential collection into a slice,
// rejecting maps, sets, records, and opaque values.
func seqValues(v vm.Value) ([]vm.Value, error) {
	if v == nil || v == vm.NIL {
		return nil, fmt.Errorf("expected a sequential collection, got nil")
	}
	var seq vm.Seq
	switch x := v.(type) {
	case vm.ArrayVector:
		return append([]vm.Value(nil), x...), nil
	case vm.PersistentVector:
		seq = x.Seq()
	case *vm.PersistentVector:
		seq = x.Seq()
	case *vm.List:
		seq = x
	case *vm.Cons:
		seq = x
	case *vm.LazySeq:
		seq = x.Resolve()
	case *vm.Range:
		seq = x
	case *vm.ArrayVectorSeq:
		seq = x
	case *vm.PersistentVectorSeq:
		seq = x
	case *vm.ChunkedCons:
		seq = x
	case *vm.Repeat:
		seq = x
	default:
		return nil, fmt.Errorf("expected a sequential collection, got %s", argType(v))
	}
	var out []vm.Value
	for s := seq; s != nil && s != vm.EmptyList; {
		if c, ok := s.(vm.Counted); ok && c.RawCount() == 0 {
			break
		}
		if ls, ok := s.(*vm.LazySeq); ok {
			s = ls.Resolve()
			continue
		}
		out = append(out, s.First())
		s = s.Next()
	}
	return out, nil
}

// rpcError marks a Go error returned by RPCContext.RPC so RunNode can recover
// the exact error after it traverses let-go's VM error wrappers.
type rpcError struct {
	err error
}

func (e *rpcError) Error() string { return e.err.Error() }
func (e *rpcError) Unwrap() error { return e.err }

// rpc implements ent.core/rpc*: (rpc* ctx node wire-op & args). It unwraps the
// opaque execution context and node, then performs one node RPC.
func rpc(vs []vm.Value) (vm.Value, error) {
	if len(vs) < 3 {
		return vm.NIL, fmt.Errorf("rpc*: expected at least 3 arguments, got %d", len(vs))
	}
	ctx, ok := UnwrapContext(vs[0])
	if !ok {
		return vm.NIL, fmt.Errorf("rpc*: first argument is %s, want an execution context", argType(vs[0]))
	}
	node, ok := graph.UnwrapNode(vs[1])
	if !ok {
		return vm.NIL, fmt.Errorf("rpc*: second argument is %s, want an ent.node", argType(vs[1]))
	}
	wireOp, ok := vs[2].(vm.String)
	if !ok || wireOp == "" {
		return vm.NIL, fmt.Errorf("rpc*: third argument is %s, want a non-empty string", argType(vs[2]))
	}
	val, err := ctx.RPC(node, string(wireOp), vs[3:])
	if err != nil {
		if _, ok := err.(*rpcError); !ok {
			err = &rpcError{err: err}
		}
		return vm.NIL, err
	}
	if val == nil {
		return vm.NIL, nil
	}
	return val, nil
}

// maxErrorDepth bounds error-chain traversal so a pathological or cyclic chain
// cannot exhaust the stack.
const maxErrorDepth = 1000

// RecoverMarkedError traverses a mixed let-go (lgerrors.Error.GetCause) and Go
// (errors.Unwrap / Unwrap []error) error chain and returns the first recoverable
// Go error: an *rpcError marker's inner error, or an error matching
// ErrDeferredBoundaryValue. internal/load uses it so errors.Is survives a
// compile boundary, where let-go otherwise hides the cause behind wrappers that
// do not implement Unwrap.
func RecoverMarkedError(err error) (error, bool) {
	return findRPCError(err)
}

// findRPCError is the RunNode-side name for RecoverMarkedError. Multi-error
// chains (errors.Join) are searched in order. Traversal is depth-bounded rather
// than tracked in a set, so it never needs to compare opaque error values
// (which may not be comparable).
func findRPCError(err error) (error, bool) {
	return findRPCErrorDepth(err, 0)
}

func findRPCErrorDepth(err error, depth int) (error, bool) {
	if err == nil || depth > maxErrorDepth {
		return nil, false
	}
	if re, ok := err.(*rpcError); ok {
		return re.err, true
	}
	if errors.Is(err, ErrDeferredBoundaryValue) {
		return err, true
	}
	if le, ok := err.(lgerrors.Error); ok && le.GetCause() != nil {
		return findRPCErrorDepth(le.GetCause(), depth+1)
	}
	if multi, ok := err.(interface{ Unwrap() []error }); ok {
		for _, inner := range multi.Unwrap() {
			if found, ok := findRPCErrorDepth(inner, depth+1); ok {
				return found, true
			}
		}
		return nil, false
	}
	return findRPCErrorDepth(errors.Unwrap(err), depth+1)
}

// argType names a value's type for internal errors, tolerating Go nil and
// typed-nil pointers whose Type() would panic.
func argType(v vm.Value) string {
	if v == nil {
		return "nil"
	}
	rv := reflect.ValueOf(v)
	if rv.Kind() == reflect.Pointer && rv.IsNil() {
		return rv.Type().String()
	}
	if t := v.Type(); t != nil {
		return t.Name()
	}
	return fmt.Sprintf("%T", v)
}

// markRPCError wraps err in *rpcError unless it is already marked.
func markRPCError(err error) error {
	if err == nil {
		return nil
	}
	if _, ok := err.(*rpcError); ok {
		return err
	}
	return &rpcError{err: err}
}

// markingContext adapts an ExecContext so every error returned by an
// error-returning method is marked with *rpcError, and (nil, nil) returns from
// RPC are normalized to (vm.NIL, nil). The marking is what lets RunNode
// recover Go errors (ErrNodeFailed, reporter errors, transport errors) after
// they traverse let-go's VM wrappers, whether the method is reached through a
// Lisp primitive or directly from a Go-registered vm.Fn method.
type markingContext struct {
	inner ExecContext
}

func (c markingContext) RPC(node *graph.Node, op string, args []vm.Value) (vm.Value, error) {
	val, err := c.inner.RPC(node, op, args)
	if err != nil {
		return vm.NIL, markRPCError(err)
	}
	if val == nil {
		return vm.NIL, nil
	}
	return val, nil
}

func (c markingContext) EnsurePythonOp(name, source string) error {
	return markRPCError(c.inner.EnsurePythonOp(name, source))
}

func (c markingContext) HasPythonOp(name string) bool {
	return c.inner.HasPythonOp(name)
}

func (c markingContext) RunSubGraph(g *graph.Graph) error {
	return markRPCError(c.inner.RunSubGraph(g))
}

func (c markingContext) SetNodeData(node *graph.Node, data *vm.PersistentMap) error {
	return markRPCError(c.inner.SetNodeData(node, data))
}

func (c markingContext) LookupNodeData(node *graph.Node) (*vm.PersistentMap, bool) {
	return c.inner.LookupNodeData(node)
}

func (c markingContext) RunOnTarget(targetNode *graph.Node, target Target, subGraph *graph.Graph) error {
	return markRPCError(c.inner.RunOnTarget(targetNode, target, subGraph))
}

func (c markingContext) RunParallel(node *graph.Node, branches []*graph.Graph) ([]BranchOutcome, error) {
	outcomes, err := c.inner.RunParallel(node, branches)
	return outcomes, markRPCError(err)
}

func (c markingContext) RunTestSuite(node *graph.Node, branches []*graph.Graph) ([]BranchOutcome, error) {
	outcomes, err := c.inner.RunTestSuite(node, branches)
	return outcomes, markRPCError(err)
}

// ctxValue is the opaque let-go value wrapping an ExecContext.
type ctxValue struct {
	ctx ExecContext
}

// wrapContext boxes ctx as an opaque ent.ctx value.
func wrapContext(ctx ExecContext) vm.Value {
	if ctx == nil {
		return &ctxValue{}
	}
	return &ctxValue{ctx: markingContext{inner: ctx}}
}

// UnwrapContext extracts the ExecContext from a wrapped ent.ctx value,
// reporting false for nil, vm.NIL, non-context values, and a wrapper with a
// nil context.
func UnwrapContext(v vm.Value) (ExecContext, bool) {
	cv, ok := v.(*ctxValue)
	if !ok || cv == nil || cv.ctx == nil {
		return nil, false
	}
	return cv.ctx, true
}

func (v *ctxValue) String() string     { return "<ent.ctx>" }
func (v *ctxValue) Type() vm.ValueType { return entCtxType }
func (v *ctxValue) Unbox() any         { return v }
func (v *ctxValue) Hash() uint32       { return 0 }
func (v *ctxValue) Equals(other vm.Value) bool {
	o, ok := other.(*ctxValue)
	return ok && o == v
}

// entCtxType is the ValueType of ctxValue; it intentionally cannot construct
// values from Go.
type theEntCtxType struct{}

func (t *theEntCtxType) String() string     { return t.Name() }
func (t *theEntCtxType) Type() vm.ValueType { return vm.TypeType }
func (t *theEntCtxType) Unbox() any         { return reflect.TypeFor[*theEntCtxType]() }
func (t *theEntCtxType) Name() string       { return "ent.ctx" }
func (t *theEntCtxType) Box(any) (vm.Value, error) {
	return vm.NIL, fmt.Errorf("ent.ctx values cannot be boxed from Go")
}

var entCtxType vm.ValueType = &theEntCtxType{}
