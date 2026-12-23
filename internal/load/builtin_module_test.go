package load

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/nooga/let-go/pkg/rt"
	"github.com/nooga/let-go/pkg/vm"

	"ent/internal/core"
	"ent/internal/graph"
	"ent/internal/modules"
)

// resetBuiltin drops a builtin module's namespace and cache entry so a test can
// observe lazy initialization from a clean slate.
func resetBuiltin(t *testing.T, ns string) {
	t.Helper()
	rt.RemoveNS(ns)
	delete(builtinModuleCache, ns)
}

func TestBuiltinQemuIsLazy(t *testing.T) {
	resetBuiltin(t, "ent.modules.qemu")
	if rt.LookupNS("ent.modules.qemu") != nil {
		t.Fatal("ent.modules.qemu is registered before its first require")
	}

	// Requiring the eager builtins must not initialize the QEMU module.
	if _, err := Source("eager_only.ent", `(require '[ent.core] '[ent.pygen])`); err != nil {
		t.Fatal(err)
	}
	if rt.LookupNS("ent.modules.qemu") != nil {
		t.Fatal("requiring ent.core/ent.pygen initialized ent.modules.qemu")
	}

	g, err := Source("use_qemu.ent", `(require '[ent.modules.qemu :as qemu])`)
	if err != nil {
		t.Fatalf("require ent.modules.qemu: %v", err)
	}
	if g.Len() != 0 {
		t.Fatalf("bare require produced %d nodes, want 0", g.Len())
	}
	ns := rt.LookupNS("ent.modules.qemu")
	if ns == nil {
		t.Fatal("ent.modules.qemu was not created lazily")
	}
	// It received the same baseline environment as a user module.
	if ns.LookupLocal(vm.Symbol("vm")) == nil {
		t.Fatal("ent.modules.qemu/vm is not defined")
	}
	if ns.ResolveAlias(vm.Symbol("py")) == nil {
		t.Fatal("ent.modules.qemu has no py alias")
	}
}

func TestBuiltinQemuRequireIsIdempotent(t *testing.T) {
	mustLoad(t, `(require '[ent.modules.qemu :as qemu])`)
	mustLoad(t, `(require '[ent.modules.qemu :as qemu])
	             (require '[ent.modules.qemu :as q2 :refer [vm]])`)
	// The old unqualified constructor is gone from ent.core.
	if v := namespaceOf(t, "ent.core").LookupLocal(vm.Symbol("qemu-vm")); v != nil {
		t.Fatal("ent.core/qemu-vm still exists")
	}
}

func namespaceOf(t *testing.T, name string) *vm.Namespace {
	t.Helper()
	ns := rt.LookupNS(name)
	if ns == nil {
		t.Fatalf("namespace %s is not registered", name)
	}
	return ns
}

func TestQemuVMAbsentWithoutRequire(t *testing.T) {
	if _, err := Source("norequire.ent", `(qemu-vm {:name "x" :image "i"})`); err == nil {
		t.Fatal("unqualified qemu-vm resolved without requiring the module")
	}
	if _, err := Source("withrequire.ent",
		`(require '[ent.modules.qemu :as qemu]) (qemu/vm {:name "x" :image "i"})`); err != nil {
		t.Fatalf("qemu/vm after require: %v", err)
	}
}

// TestQemuSourceEvaluatesAsPathModule proves the builtin source is ordinary
// module code: it compiles and runs as a filesystem .ent module without any
// builtin-only alias or primitive.
func TestQemuSourceEvaluatesAsPathModule(t *testing.T) {
	src, ok := modules.Lookup("ent.modules.qemu")
	if !ok {
		t.Fatal("ent.modules.qemu source is not registered")
	}
	dir := t.TempDir()
	writeEnt(t, dir, "qemu_copy.ent", src.Code)
	writeEnt(t, dir, "main.ent",
		`(require '["./qemu_copy.ent" :as q]) (q/vm {:name "x" :image "i"})`)
	if _, err := File(filepath.Join(dir, "main.ent")); err != nil {
		t.Fatalf("qemu.ent as a path module: %v", err)
	}
}

// TestBuiltinRequireCycleDetected proves a recursive builtin require reports a
// clear cycle instead of returning a partially compiled namespace.
func TestBuiltinRequireCycleDetected(t *testing.T) {
	resetBuiltin(t, "ent.modules.qemu")
	builtinLoadStack = append(builtinLoadStack, "ent.modules.qemu")
	defer func() { builtinLoadStack = builtinLoadStack[:0] }()

	_, err := requireBuiltinLocked("ent.modules.qemu")
	if err == nil {
		t.Fatal("recursive builtin require succeeded")
	}
	if !strings.Contains(err.Error(), "cycle") {
		t.Fatalf("err = %v, want a cycle error", err)
	}
}

// TestBuiltinRequireRejectsRelativePathFromEmbeddedSource proves an embedded
// module may not pull in a filesystem-relative module. It compiles a synthetic
// embedded source through the same loader path a builtin uses, with the
// embedded marker set.
func TestBuiltinRequireRejectsRelativePathFromEmbeddedSource(t *testing.T) {
	dir := t.TempDir()
	writeEnt(t, dir, "other.ent", `(def x 1)`)

	loadMu.Lock()
	defer loadMu.Unlock()
	var err error
	outer := core.WithLoadContext(graph.New(), dir, nil, func() error {
		_, _, err = evalScriptLocked(
			"embedded.ent",
			`(require '["./other.ent"])`,
			dir,
			"embedded.ent",
			"ent.scripts.embedded_test",
			&loadSession{},
			true,
			true,
			true,
		)
		return nil
	})
	if outer != nil {
		t.Fatalf("outer load: %v", outer)
	}
	if err == nil {
		t.Fatal("embedded relative require succeeded")
	}
	if !strings.Contains(err.Error(), "not allowed from a builtin module") {
		t.Fatalf("err = %v, want an embedded-relative-require error", err)
	}
}
