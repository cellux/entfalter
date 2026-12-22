package core

import (
	"fmt"
	"slices"
	"sync/atomic"

	"github.com/jtolds/gls"
	"github.com/nooga/let-go/pkg/rt"
	"github.com/nooga/let-go/pkg/vm"
)

// let-go v1.13.0 realizes lazy values through Fn.Invoke, which has no
// ExecContext parameter. A sequence may be built during loading and forced
// by a different node, so its callback needs the context of the consumer.
type callbackPrimitive struct {
	v  *vm.Var
	fn vm.Fn
}

var (
	callbacks      []callbackPrimitive
	nodeContexts   = gls.NewContextManager()
	nodeContextKey = gls.GenSym()
)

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

// Install the adapters for one load or node call without changing var roots.
// Clear the pointer on return so escaped thunks don't retain a stale context.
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

func invokeNode(fn vm.Fn, args []vm.Value) (result vm.Value, err error) {
	ec := vm.RootExecContext.Child()
	defer bindCallbacks(ec)()
	// SetValues restores the previous context on return, including nested
	// RunSubGraph calls and panic unwinding. Each branch has its own stack.
	nodeContexts.SetValues(gls.Values{nodeContextKey: ec}, func() {
		result, err = ec.Invoke(fn, args)
	})
	return result, err
}

func deferredCallback(scope *atomic.Pointer[vm.ExecContext], fn vm.Fn, transformer bool) vm.Fn {
	return vm.NewCtxNativeFn("ent-callback", func(ec *vm.ExecContext, args []vm.Value) (vm.Value, error) {
		// Usually the callback runs in the same call that created it. Only
		// look up the consuming node if the callback outlives that call.
		if creator := scope.Load(); creator != nil {
			ec = creator
		} else if current, ok := nodeContexts.GetValue(nodeContextKey); ok {
			ec = current.(*vm.ExecContext)
		}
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
