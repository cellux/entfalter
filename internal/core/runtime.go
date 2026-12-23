package core

import (
	"fmt"
	"slices"
	"sync/atomic"

	"github.com/nooga/let-go/pkg/rt"
	"github.com/nooga/let-go/pkg/vm"
)

// let-go v1.13.0 realizes lazy values through Fn.Invoke, which has no
// ExecContext parameter. A lazy callback created inside one load or node call
// therefore needs the context that was active when it was created. The runtime
// binds the call's context in an expiring scope: the callback uses it while the
// call is live and fails with ErrDeferredBoundaryValue once the scope is gone,
// instead of silently retaining a stale context or looking one up by goroutine.
type callbackPrimitive struct {
	v  *vm.Var
	fn vm.Fn
}

var callbacks []callbackPrimitive

func initNodeRuntime() error {
	// let-go lazily caches print-method without synchronization. Initialize
	// it before parallel pygen calls can race on their first pr-str.
	if _, err := rt.CorePrStr(vm.String("")); err != nil {
		return fmt.Errorf("initializing let-go printer: %w", err)
	}

	for _, name := range []string{"map*", "lazy-seq*", "delay*", "transformer-seq*"} {
		v := rt.LookupCoreVar(name)
		if v == nil {
			return fmt.Errorf("let-go core/%s is missing", name)
		}
		fn, ok := v.Root().(vm.Fn)
		if !ok {
			return fmt.Errorf("let-go core/%s is not callable", name)
		}
		callbacks = append(callbacks, callbackPrimitive{v, fn})
	}
	return nil
}

// bindCallbacks installs the adapters for one load or node call without
// changing var roots, and returns a cleanup that expires the call's scope.
// Clearing the pointer before returning means an escaped callback can never
// observe a completed execution context.
func bindCallbacks(ec *vm.ExecContext) func() {
	scope := new(atomic.Pointer[vm.ExecContext])
	scope.Store(ec)
	for _, prim := range callbacks {
		name := prim.v.VarName()
		ec.PushBinding(prim.v, vm.NewCtxNativeFn(name, func(caller *vm.ExecContext, args []vm.Value) (vm.Value, error) {
			if len(args) > 0 {
				if fn, ok := vm.AsFn(args[0]); ok {
					args = slices.Clone(args)
					args[0] = deferredCallback(scope, fn, name == "transformer-seq*")
				}
			}
			return caller.Invoke(prim.fn, args)
		}))
	}
	return func() {
		scope.Store(nil)
		for _, prim := range callbacks {
			ec.PopBinding(prim.v)
		}
	}
}

// invokeNode runs fn on a fresh child ExecContext seeded from the root, so
// concurrent parallel branches each get an isolated dynamic-binding stack. For
// the dynamic extent of the call it binds the private ent.core/*ctx* var to
// entCtx (the same wrapped context passed as run-node's first argument), then
// restores the previous binding on return.
func invokeNode(entCtx vm.Value, fn vm.Fn, args []vm.Value) (result vm.Value, err error) {
	ec := vm.RootExecContext.Child()
	defer bindCallbacks(ec)()
	cv, err := ctxVar()
	if err != nil {
		return vm.NIL, err
	}
	ec.PushBinding(cv, entCtx)
	defer ec.PopBinding(cv)
	return ec.Invoke(fn, args)
}

// deferredCallback wraps fn so it runs under the context that was active when
// the callback was created. Once that scope expires the callback returns an
// error wrapping ErrDeferredBoundaryValue; it never falls back to another
// context.
func deferredCallback(scope *atomic.Pointer[vm.ExecContext], fn vm.Fn, transformer bool) vm.Fn {
	return vm.NewCtxNativeFn("ent-callback", func(ec *vm.ExecContext, args []vm.Value) (vm.Value, error) {
		creator := scope.Load()
		if creator == nil {
			return vm.NIL, fmt.Errorf("%w: deferred callback invoked after its execution scope ended", ErrDeferredBoundaryValue)
		}
		ec = creator
		// Var.Invoke also drops the context. Resolve #'f at call time.
		target := fn
		if v, ok := fn.(*vm.Var); ok {
			if f, ok := ec.Deref(v).(vm.Fn); ok {
				target = f
			}
		}
		result, err := ec.Invoke(target, args)
		// sequence stores the reducing function returned by the transducer.
		if transformer && err == nil {
			if step, ok := result.(vm.Fn); ok {
				return deferredCallback(scope, step, false), nil
			}
		}
		return result, err
	})
}
