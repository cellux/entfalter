package core

import (
	"errors"
	"strings"
	"testing"

	"github.com/nooga/let-go/pkg/vm"

	"ent/internal/graph"
)

// testLazySeq builds an unrealized LazySeq without touching the compiler.
func testLazySeq() *vm.LazySeq {
	thunk := vm.NewCtxNativeFn("thunk", func(*vm.ExecContext, []vm.Value) (vm.Value, error) {
		return vm.NIL, nil
	})
	return vm.NewLazySeq(thunk)
}

func testDelay() *vm.Delay {
	thunk := vm.NewCtxNativeFn("thunk", func(*vm.ExecContext, []vm.Value) (vm.Value, error) {
		return vm.NIL, nil
	})
	return vm.NewDelay(thunk)
}

func TestValidateBoundaryValueRejectsDeferred(t *testing.T) {
	lazy := testLazySeq()
	delay := testDelay()

	for name, v := range map[string]vm.Value{"lazy-seq": lazy, "delay": delay} {
		t.Run(name, func(t *testing.T) {
			err := ValidateBoundaryValue(v, "node.args[0]")
			if !errors.Is(err, ErrDeferredBoundaryValue) {
				t.Fatalf("err = %v, want ErrDeferredBoundaryValue", err)
			}
			if !strings.Contains(err.Error(), "node.args[0]") {
				t.Fatalf("err = %v, want the path", err)
			}
			if !strings.Contains(err.Error(), "*vm.") {
				t.Fatalf("err = %v, want the concrete type", err)
			}
		})
	}

	// Realization must not make a lazy value acceptable.
	lazy.Resolve()
	if _, err := delay.Force(); err != nil {
		t.Fatal(err)
	}
	if err := ValidateBoundaryValue(lazy, "node.args[0]"); !errors.Is(err, ErrDeferredBoundaryValue) {
		t.Fatalf("realized lazy seq err = %v, want rejection", err)
	}
	if err := ValidateBoundaryValue(delay, "node.args[0]"); !errors.Is(err, ErrDeferredBoundaryValue) {
		t.Fatalf("forced delay err = %v, want rejection", err)
	}
}

func TestValidateBoundaryValueRejectsNested(t *testing.T) {
	lazy := testLazySeq()

	vector := vm.NewPersistentVector([]vm.Value{vm.String("ok"), lazy})
	arrayVector := vm.ArrayVector{vm.String("ok"), lazy}
	list := vm.NewCons(vm.String("ok"), vm.NewCons(lazy, vm.EmptyList))
	mapValue := vm.NewPersistentMap([]vm.Value{vm.String("config"), lazy})
	mapKey := vm.NewPersistentMap([]vm.Value{lazy, vm.String("v")})
	set := vm.NewPersistentSet([]vm.Value{lazy})
	sortedMap := vm.NewSortedMap(vm.DefaultCompare, []vm.Value{vm.String("config"), lazy})
	sortedSet := vm.NewSortedSet(vm.DefaultCompare, []vm.Value{lazy})
	queue := vm.EmptyPersistentQueue.Conj(lazy).(*vm.PersistentQueue)
	goMap := vm.Map{vm.String("config"): lazy}
	goSet := vm.Set{lazy: struct{}{}}

	cases := map[string]struct {
		value vm.Value
		want  string
	}{
		"vector":       {vector, `v[1]`},
		"array vector": {arrayVector, `v[1]`},
		"list tail":    {list, `v[1]`},
		"map value":    {mapValue, `v["config"]`},
		"map key":      {mapKey, `v[*vm.LazySeq]`},
		"go map value": {goMap, `v["config"]`},
		"set":          {set, `v[0]`},
		"go set":       {goSet, `v[0]`},
		"sorted map":   {sortedMap, `v["config"]`},
		"sorted set":   {sortedSet, `v[0]`},
		"queue":        {queue, `v[0]`},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			err := ValidateBoundaryValue(tc.value, "v")
			if !errors.Is(err, ErrDeferredBoundaryValue) {
				t.Fatalf("err = %v, want ErrDeferredBoundaryValue", err)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want path %q", err, tc.want)
			}
		})
	}
}

func TestValidateBoundaryValueAllowsOpaqueHolders(t *testing.T) {
	lazy := testLazySeq()

	// Metadata is opaque: a lazy value hidden in metadata must not be rejected.
	withMeta := vm.ArrayVector{vm.String("ok")}.WithMeta(
		vm.NewPersistentMap([]vm.Value{vm.Keyword("hidden"), lazy}))
	if err := ValidateBoundaryValue(withMeta, "node.args[0]"); err != nil {
		t.Fatalf("metadata value rejected: %v", err)
	}

	// Mutable/opaque holders are allowed for this milestone.
	holders := map[string]vm.Value{
		"atom":     vm.NewAtom(lazy),
		"volatile": vm.NewVolatile(lazy),
	}
	for name, v := range holders {
		t.Run(name, func(t *testing.T) {
			if err := ValidateBoundaryValue(v, "node.args[0]"); err != nil {
				t.Fatalf("opaque holder rejected: %v", err)
			}
		})
	}

	// A plain scalar collection with no deferred value stays valid.
	clean := vm.NewPersistentMap([]vm.Value{
		vm.String("config"), vm.NewPersistentVector([]vm.Value{vm.MakeInt(1), vm.String("x")}),
	})
	if err := ValidateBoundaryValue(clean, "node.args[0]"); err != nil {
		t.Fatalf("clean value rejected: %v", err)
	}
}

func TestCommitRejectsDeferredArgumentAtomically(t *testing.T) {
	g, err := compileLoad("coretest.boundary-commit", `
(defnode n [v] (run [ctx node] (assoc node :result v)))
(n (map identity [1]))`)
	if err == nil || !errors.Is(err, ErrDeferredBoundaryValue) {
		t.Fatalf("compileLoad = %v, want ErrDeferredBoundaryValue", err)
	}
	if g.Len() != 0 {
		t.Fatalf("failed commit appended %d nodes", g.Len())
	}
}

func TestRunNodeRejectsGoCreatedDeferredArgument(t *testing.T) {
	node := graph.New().Add(ExecVar(), testLazySeq())
	err := RunNode(&fakeContext{}, node)
	if err == nil || !errors.Is(err, ErrDeferredBoundaryValue) {
		t.Fatalf("RunNode = %v, want ErrDeferredBoundaryValue", err)
	}
}

func TestRunNodeRejectsDeferredRuntimeData(t *testing.T) {
	node := graph.New().Add(ExecVar(), vm.String("x"))
	ctx := &fakeContext{}
	// A custom ExecContext bypassed SetNodeData validation; RunNode must still
	// reject the effective snapshot before exposing it to the VM.
	ctx.nodeState = map[*graph.Node]*vm.PersistentMap{
		node: vm.NewPersistentMap([]vm.Value{vm.Keyword("bad"), testLazySeq()}),
	}
	err := RunNode(ctx, node)
	if err == nil || !errors.Is(err, ErrDeferredBoundaryValue) {
		t.Fatalf("RunNode = %v, want ErrDeferredBoundaryValue", err)
	}
}

func TestEscapedCallbackFailsAfterScopeExpires(t *testing.T) {
	g := mustCompileLoad(t, "coretest.escaped-callback", `
(def ^:dynamic *slot* 42)
(defn read-value [_] *slot*)
(def holder (atom nil))
(reset! holder (map read-value [0]))
(defnode realize []
  (run [ctx node]
    (assoc node :result (first @holder))))
(realize)`)
	ctx := &fakeContext{}
	n := g.Nodes()[0]
	err := RunNode(ctx, n)
	if err == nil || !errors.Is(err, ErrDeferredBoundaryValue) {
		t.Fatalf("RunNode = %v, want ErrDeferredBoundaryValue", err)
	}
	if _, ok := ctx.LookupNodeData(n); ok {
		t.Fatal("failed node recorded runtime data")
	}
}
