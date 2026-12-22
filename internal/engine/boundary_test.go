package engine

import (
	"errors"
	"io"
	"testing"

	"github.com/nooga/let-go/pkg/vm"

	"ent/internal/core"
	"ent/internal/graph"
)

func testBoundaryLazySeq() vm.Value {
	thunk := vm.NewCtxNativeFn("thunk", func(*vm.ExecContext, []vm.Value) (vm.Value, error) {
		return vm.NIL, nil
	})
	return vm.NewLazySeq(thunk)
}

func TestSetNodeDataRejectsDeferredValueAtomically(t *testing.T) {
	ctx := newExecContext(nil, nil, nil)
	node := graph.New().Add(core.ExecVar(), vm.String("x"))
	prior := vm.NewPersistentMap([]vm.Value{vm.Keyword("k"), vm.String("prior")})
	if err := ctx.SetNodeData(node, prior); err != nil {
		t.Fatalf("SetNodeData(prior) = %v", err)
	}

	bad := vm.NewPersistentMap([]vm.Value{vm.Keyword("k"), testBoundaryLazySeq()})
	if err := ctx.SetNodeData(node, bad); !errors.Is(err, core.ErrDeferredBoundaryValue) {
		t.Fatalf("SetNodeData(bad) = %v, want ErrDeferredBoundaryValue", err)
	}

	got, ok := ctx.LookupNodeData(node)
	if !ok || got != prior {
		t.Fatalf("LookupNodeData = (%v, %v), want the prior snapshot", got, ok)
	}
}

func TestExecuteRejectsDeferredNodeData(t *testing.T) {
	op, cleanup := nativeOp(t, func(_ core.ExecContext, node *graph.Node) (vm.Value, error) {
		data := vm.NewPersistentMap([]vm.Value{vm.Keyword("bad"), testBoundaryLazySeq()})
		return graph.WrapNodeWithData(node, data), nil
	})
	defer cleanup()

	g := graph.New()
	g.Add(op, vm.String("x"))
	err := Execute(&fakeSession{}, g, NewJSONLReporter(io.Discard))
	if !errors.Is(err, ErrDeferredBoundaryValue) {
		t.Fatalf("Execute = %v, want ErrDeferredBoundaryValue", err)
	}
}

// TestExecuteRecoversSetNodeDataBoundaryError proves a Go-registered operation
// that calls the marking context's SetNodeData sees the sentinel recovered from
// the VM wrappers.
func TestExecuteRecoversSetNodeDataBoundaryError(t *testing.T) {
	op, cleanup := nativeOp(t, func(ctx core.ExecContext, node *graph.Node) (vm.Value, error) {
		bad := vm.NewPersistentMap([]vm.Value{vm.Keyword("bad"), testBoundaryLazySeq()})
		if err := ctx.SetNodeData(node, bad); err != nil {
			return vm.NIL, err
		}
		return nil, nil
	})
	defer cleanup()

	g := graph.New()
	g.Add(op, vm.String("x"))
	err := Execute(&fakeSession{}, g, NewJSONLReporter(io.Discard))
	if !errors.Is(err, ErrDeferredBoundaryValue) {
		t.Fatalf("Execute = %v, want ErrDeferredBoundaryValue", err)
	}
}
