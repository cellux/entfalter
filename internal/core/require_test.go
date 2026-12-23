package core

import (
	"strings"
	"testing"

	"github.com/nooga/let-go/pkg/vm"

	"ent/internal/graph"
)

// TestRequireOutsideLoadContext proves the controlled require primitive is
// unavailable unless a .ent file load is active, so a node's run callback (or
// any other execution-time call) cannot load namespaces.
func TestRequireOutsideLoadContext(t *testing.T) {
	fn := primFn(t, "require*")
	for _, spec := range []vm.Value{
		vm.ArrayVector{vm.Symbol("ent.pygen")},
		vm.ArrayVector{vm.String("./lib.ent")},
	} {
		_, err := fn.Invoke([]vm.Value{spec})
		if err == nil || !strings.Contains(err.Error(), "only available while loading") {
			t.Fatalf("require* outside a load: err = %v, want an only-available message", err)
		}
	}
}

// TestRequireBuiltinInsideLoadContextWithoutModuleLoader verifies builtin
// requires work in a bare load context (no path-module loader), while path
// requires are rejected rather than escaping to the host filesystem.
func TestRequireBuiltinInsideLoadContextWithoutModuleLoader(t *testing.T) {
	fn := primFn(t, "require*")
	err := WithLoadContext(graph.New(), "", nil, func() error {
		if _, err := fn.Invoke([]vm.Value{vm.ArrayVector{vm.Symbol("ent.pygen")}}); err != nil {
			t.Fatalf("builtin require: %v", err)
		}
		_, err := fn.Invoke([]vm.Value{vm.ArrayVector{vm.String("./lib.ent")}})
		if err == nil {
			t.Fatal("path require succeeded without a module loader")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
