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
)

// NamespaceName is the internal namespace that owns the node surface.
const NamespaceName = "ent.core"

//go:embed core.lg
var coreSrc string

// initErr is set if compiling the embedded ent.core source fails at init.
var initErr error

func init() {
	initErr = initCore()
}

// initCore creates ent.core, installs the private primitives, and compiles the
// embedded core.lg into it. It saves and restores rt.CurrentNS so package
// initialization does not leave the runtime pointed at ent.core.
func initCore() error {
	prev := rt.CurrentNS.Deref()
	defer rt.CurrentNS.SetRoot(prev)

	ns := rt.NS(NamespaceName)
	if err := registerPrimitives(ns); err != nil {
		return err
	}

	ctx := compiler.NewCompiler(vm.NewConsts(), ns)
	ctx.SetSource("ent.core/core.lg")
	if _, _, err := ctx.CompileMultiple(strings.NewReader(coreSrc)); err != nil {
		return fmt.Errorf("compiling ent.core/core.lg: %w", err)
	}
	return nil
}

// registerPrimitives installs the private Go natives backing the node surface.
func registerPrimitives(ns *vm.Namespace) error {
	prims := map[string]func([]vm.Value) (vm.Value, error){
		"add-node*":  addNode,
		"node-op*":   nodeOp,
		"node-args*": nodeArgs,
		"rpc*":       rpc,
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

// activeGraph is the graph appended to by add-node*. It is non-nil only for the
// duration of a WithActiveGraph call; graphMu serializes callers while the
// atomic pointer lets add-node* read it without re-entering the lock.
var (
	activeGraph atomic.Pointer[graph.Graph]
	graphMu     sync.Mutex
)

// WithActiveGraph runs fn with g as the graph appended to by the add-node*
// primitive. Calls are serialized; the active graph is always cleared.
func WithActiveGraph(g *graph.Graph, fn func() error) error {
	if g == nil {
		return fmt.Errorf("core: active graph is nil")
	}
	if fn == nil {
		return fmt.Errorf("core: callback is nil")
	}
	graphMu.Lock()
	defer graphMu.Unlock()
	activeGraph.Store(g)
	defer activeGraph.Store(nil)
	return fn()
}

// RPCContext executes one node over a transport. It is the opaque value passed
// to run-node methods so dispatch stays inside let-go while I/O stays in Go.
type RPCContext interface {
	RPC(node *graph.Node, op string, args []vm.Value) (vm.Value, error)
}

// RunNode dispatches node through the ent.core/run-node multimethod. The
// receiver is wrapped as an opaque ent.ctx value; rpc* unwraps it back.
//
// A Go error returned by RPCContext.RPC is recovered from the let-go error
// chain and returned directly, preserving errors.Is/errors.As for callers.
func RunNode(ctx RPCContext, node *graph.Node) (err error) {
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

	defer vm.RecoverPanic(&err)
	if _, err := mm.Invoke([]vm.Value{wrapContext(ctx), graph.WrapNode(node)}); err != nil {
		if rpcErr, ok := findRPCError(err); ok {
			return rpcErr
		}
		return err
	}
	return nil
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
	g := activeGraph.Load()
	if g == nil {
		return vm.NIL, fmt.Errorf("add-node*: no load is active")
	}
	return graph.WrapNode(g.Add(op, vs[1:]...)), nil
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

// findRPCError traverses mixed let-go (lgerrors.Error.GetCause) and Go
// (errors.Unwrap) error chains looking for an *rpcError marker.
func findRPCError(err error) (error, bool) {
	for err != nil {
		if re, ok := err.(*rpcError); ok {
			return re.err, true
		}
		if le, ok := err.(lgerrors.Error); ok && le.GetCause() != nil {
			err = le.GetCause()
			continue
		}
		err = errors.Unwrap(err)
	}
	return nil, false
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

// markingContext adapts an RPCContext so errors returned via RPC are marked
// with *rpcError and (nil, nil) returns are normalized to (vm.NIL, nil),
// whether RPC is called through the Lisp rpc* primitive or directly from a
// Go-registered vm.Fn method after UnwrapContext.
type markingContext struct {
	inner RPCContext
}

func (c markingContext) RPC(node *graph.Node, op string, args []vm.Value) (vm.Value, error) {
	val, err := c.inner.RPC(node, op, args)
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

// ctxValue is the opaque let-go value wrapping an RPCContext.
type ctxValue struct {
	ctx RPCContext
}

// wrapContext boxes ctx as an opaque ent.ctx value.
func wrapContext(ctx RPCContext) vm.Value {
	if ctx == nil {
		return &ctxValue{}
	}
	return &ctxValue{ctx: markingContext{inner: ctx}}
}

// UnwrapContext extracts the RPCContext from a wrapped ent.ctx value, reporting
// false for nil, vm.NIL, non-context values, and a wrapper with a nil context.
func UnwrapContext(v vm.Value) (RPCContext, bool) {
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
