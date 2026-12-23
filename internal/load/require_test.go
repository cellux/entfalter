package load

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/nooga/let-go/pkg/rt"
	"github.com/nooga/let-go/pkg/vm"
)

// --- builtin requirements -------------------------------------------------

func TestRequireBuiltinBare(t *testing.T) {
	g := mustLoad(t, `(require '[ent.pygen])`)
	if g.Len() != 0 {
		t.Fatalf("bare require produced %d nodes, want 0", g.Len())
	}
}

func TestRequireBuiltinAliasAndRefer(t *testing.T) {
	g := mustLoad(t, `(require '[ent.core :as c]) (c/exec "echo")`)
	if g.Len() != 1 {
		t.Fatalf("alias require produced %d nodes, want 1", g.Len())
	}
	mustLoad(t, `(require '[ent.core :refer [exec]]) (exec "echo")`)
	mustLoad(t, `(require '[ent.core :refer :all]) (exec "echo")`)
}

func TestRequireBuiltinRenameAndExclude(t *testing.T) {
	// :rename replaces the referred local name.
	mustLoad(t, `(require '[ent.pygen :refer [transpile] :rename {transpile tp}])
	             (def code (tp '[(function [x] (return x))]))`)
	if _, err := Source("test.ent", `(require '[ent.pygen :refer [transpile] :rename {transpile tp}])
	                                 (transpile '[(function [x] (return x))])`); err == nil {
		t.Fatal("renamed-away transpile still resolved")
	}
	// :exclude removes a name from a :refer :all selection.
	mustLoad(t, `(require '[ent.pygen :refer :all :exclude [transpile]])`)
	if _, err := Source("test.ent", `(require '[ent.pygen :refer :all :exclude [transpile]])
	                                 (transpile '[(function [x] (return x))])`); err == nil {
		t.Fatal("excluded transpile still resolved")
	}
	// :refer :all (unexcluded) makes a public fn available unqualified.
	mustLoad(t, `(require '[ent.pygen :refer :all])
	             (def code (transpile '[(function [x] (return x))]))`)
}

func TestRequireMultipleLibspecs(t *testing.T) {
	mustLoad(t, `(require '[ent.core :as c] '[ent.pygen :refer [transpile]])
	             (c/exec "echo")
	             (def code (transpile '[(function [x] (return x))]))`)
}

func TestRequireBuiltinAllowlist(t *testing.T) {
	for _, spec := range []string{
		"ent.pygen.ast", "ent.pygen.parser", "ent.pygen.emit", "ent.pygen.linker",
		"io", "string", "hash", "let-go.core", "clojure.core", "ent.scripts.foo",
	} {
		t.Run(spec, func(t *testing.T) {
			if _, err := Source("test.ent", `(require '[`+spec+`])`); err == nil {
				t.Fatalf("require %s succeeded, want an allowlist error", spec)
			}
		})
	}
}

func TestRequirePrivateAndUnknownVars(t *testing.T) {
	cases := []string{
		`(require '[ent.pygen :refer [as-module]])`,
		`(require '[ent.pygen :refer [does-not-exist]])`,
		`(require '[ent.pygen :as p]) (p/as-module 1)`,
	}
	for _, src := range cases {
		t.Run(src, func(t *testing.T) {
			if _, err := Source("test.ent", src); err == nil {
				t.Fatalf("Source(%q) succeeded, want an error", src)
			}
		})
	}
}

func TestRequireInvalidLibspecs(t *testing.T) {
	cases := []string{
		`(require 1)`,
		`(require '[ent.pygen :as a :as b])`,
		`(require '[ent.pygen :bogus 1])`,
		`(require '[ent.pygen :as 1])`,
		`(require '[ent.pygen :as "a"])`,
		`(require '[ent.pygen :refer 1])`,
		`(require '[ent.pygen :refer [transpile] :rename {does-not-exist tp}])`,
		`(require '[ent.pygen :rename {does-not-exist tp}])`,
		`(require '[ent.pygen :as])`,
	}
	for _, src := range cases {
		t.Run(src, func(t *testing.T) {
			if _, err := Source("test.ent", src); err == nil {
				t.Fatalf("Source(%q) succeeded, want an error", src)
			}
		})
	}
}

func TestRequireAliasConflict(t *testing.T) {
	if _, err := Source("test.ent", `(require '[ent.core :as x] '[ent.pygen :as x])`); err == nil {
		t.Fatal("conflicting aliases in one form succeeded")
	}
	if _, err := Source("test.ent", `(require '[ent.core :as x])
	                                 (require '[ent.pygen :as x])`); err == nil {
		t.Fatal("conflicting aliases across forms succeeded")
	}
	// Re-aliasing to the same target is idempotent.
	mustLoad(t, `(require '[ent.pygen :as py]) (require '[ent.pygen :as py])`)
}

// --- path requirements ----------------------------------------------------

func TestRequirePathModule(t *testing.T) {
	dir := t.TempDir()
	writeEnt(t, dir, "lib.ent", `(def answer 42)
	                             (defn make [x] (exec x))
	                             (defmacro twice [x] (list '+ x x))
	                             (defnode builder [x] (run [ctx node] nil))
	                             (def node-value (exec "module-node"))
	                             (exec "standalone")`)
	writeEnt(t, dir, "main.ent", `(require '["./lib.ent" :as lib :refer [answer twice]])
	                              (lib/make "caller-node")
	                              (def a answer)
	                              (def m (twice 21))
	                              (def n lib/node-value)`)

	g, err := File(filepath.Join(dir, "main.ent"))
	if err != nil {
		t.Fatalf("File: %v", err)
	}
	if g.Len() != 1 {
		t.Fatalf("requiring graph has %d nodes, want 1 (module standalone nodes must not leak)", g.Len())
	}
	if got := string(g.Nodes()[0].Args[0].(vm.String)); got != "caller-node" {
		t.Fatalf("node arg = %q, want caller-node", got)
	}
}

func TestRequirePathModuleErrors(t *testing.T) {
	dir := t.TempDir()
	writeEnt(t, dir, "lib.ent", `(def answer 42)`)

	cases := map[string]string{
		"missing file":    `(require '["./nope.ent"])`,
		"non-ent suffix":  `(require '["./lib.txt"])`,
		"empty path":      `(require '[""])`,
		"malformed":       `(require '["./malformed.ent"])`,
		"runtime error":   `(require '["./runtime.ent"])`,
		"second missing":  `(require '["./a.ent"])`,
		"unknown refer":   `(require '["./lib.ent" :refer [nope]])`,
		"bad refer value": `(require '["./lib.ent" :refer 1])`,
	}
	writeEnt(t, dir, "malformed.ent", `(def x 1`)
	writeEnt(t, dir, "runtime.ent", `(throw (ex-info "module boom" {}))`)
	for name, src := range cases {
		t.Run(name, func(t *testing.T) {
			writeEnt(t, dir, "main.ent", src)
			if _, err := File(filepath.Join(dir, "main.ent")); err == nil {
				t.Fatalf("File(%q) succeeded, want an error", src)
			}
		})
	}
}

func TestRequirePathAbsolute(t *testing.T) {
	dir := t.TempDir()
	lib := filepath.Join(dir, "lib.ent")
	writeEnt(t, dir, "lib.ent", `(def v 7)`)
	writeEnt(t, dir, "main.ent", `(require '["`+lib+`" :refer [v]]) (exec (str v))`)

	g, err := File(filepath.Join(dir, "main.ent"))
	if err != nil {
		t.Fatalf("absolute require: %v", err)
	}
	if got := string(g.Nodes()[0].Args[0].(vm.String)); got != "7" {
		t.Fatalf("node arg = %q, want 7", got)
	}
}

func TestRequirePathNestedRelative(t *testing.T) {
	dir := t.TempDir()
	if err := mkdir(filepath.Join(dir, "sub")); err != nil {
		t.Fatal(err)
	}
	writeEnt(t, filepath.Join(dir, "sub"), "c.ent", `(def from-c 3)`)
	writeEnt(t, filepath.Join(dir, "sub"), "b.ent", `(require '["./c.ent" :refer [from-c]]) (def from-b (+ from-c 1))`)
	writeEnt(t, dir, "main.ent", `(require '["./sub/b.ent" :as b]) (exec (str b/from-b))`)

	g, err := File(filepath.Join(dir, "main.ent"))
	if err != nil {
		t.Fatalf("nested relative require: %v", err)
	}
	if g.Len() != 1 {
		t.Fatalf("graph has %d nodes, want 1", g.Len())
	}
	// Both the direct dependency and its transitive dependency are cached.
	for _, rel := range []string{"sub/b.ent", "sub/c.ent"} {
		canon, err := resolveModulePath(dir, rel)
		if err != nil {
			t.Fatal(err)
		}
		if moduleCache[canon] == nil {
			t.Errorf("nested dependency %s was not cached", rel)
		}
	}
}

func TestRequirePathSameBasenameDistinct(t *testing.T) {
	dir := t.TempDir()
	if err := mkdir(filepath.Join(dir, "a")); err != nil {
		t.Fatal(err)
	}
	if err := mkdir(filepath.Join(dir, "b")); err != nil {
		t.Fatal(err)
	}
	writeEnt(t, filepath.Join(dir, "a"), "lib.ent", `(def v 1)`)
	writeEnt(t, filepath.Join(dir, "b"), "lib.ent", `(def v 2)`)
	writeEnt(t, dir, "main.ent", `(require '["./a/lib.ent" :as la])
	                               (require '["./b/lib.ent" :as lb])
	                               (exec (str la/v ":" lb/v))`)

	g, err := File(filepath.Join(dir, "main.ent"))
	if err != nil {
		t.Fatalf("File: %v", err)
	}
	if g.Len() != 1 {
		t.Fatalf("graph has %d nodes, want 1", g.Len())
	}
	if got := string(g.Nodes()[0].Args[0].(vm.String)); got != "1:2" {
		t.Fatalf("node arg = %q, want 1:2", got)
	}
}

func TestRequirePathCacheIdentity(t *testing.T) {
	dir := t.TempDir()
	writeEnt(t, dir, "lib.ent", `(def v 1) (defn make [] (exec "x"))`)
	writeEnt(t, dir, "main.ent", `(require '["./lib.ent" :as r1])
	                               (require '["./lib.ent" :as r2])
	                               (exec (str (identical? r1/v r2/v)))`)

	g, err := File(filepath.Join(dir, "main.ent"))
	if err != nil {
		t.Fatalf("File: %v", err)
	}
	if got := string(g.Nodes()[0].Args[0].(vm.String)); got != "true" {
		t.Fatalf("var identity = %q, want true (module must be cached)", got)
	}

	canon, err := resolveModulePath(dir, "lib.ent")
	if err != nil {
		t.Fatal(err)
	}
	ns := moduleCache[canon]
	if ns == nil {
		t.Fatalf("module %s is not in the cache", canon)
	}
	if rt.LookupNS(moduleNSName(canon)) != ns {
		t.Fatalf("cached namespace is not registered under %s", moduleNSName(canon))
	}
}

func TestRequirePathSymlinkSharesCache(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "real.ent")
	writeEnt(t, dir, "real.ent", `(def v 1)`)
	if err := symlink(real, filepath.Join(dir, "alias.ent")); err != nil {
		t.Fatal(err)
	}
	writeEnt(t, dir, "main.ent", `(require '["./real.ent" :as r1])
	                              (require '["./alias.ent" :as r2])
	                              (exec (str (identical? r1/v r2/v)))`)

	g, err := File(filepath.Join(dir, "main.ent"))
	if err != nil {
		t.Fatalf("File: %v", err)
	}
	if got := string(g.Nodes()[0].Args[0].(vm.String)); got != "true" {
		t.Fatalf("symlink alias identity = %q, want true", got)
	}
}

func TestRequirePathCycle(t *testing.T) {
	dir := t.TempDir()
	writeEnt(t, dir, "a.ent", `(require '["./b.ent"])`)
	writeEnt(t, dir, "b.ent", `(require '["./c.ent"])`)
	writeEnt(t, dir, "c.ent", `(require '["./a.ent"])`)
	_, err := File(filepath.Join(dir, "a.ent"))
	if err == nil {
		t.Fatal("expected a cycle error")
	}
	if !strings.Contains(err.Error(), "require cycle") {
		t.Fatalf("err = %v, want it to mention a require cycle", err)
	}
}

func TestRequirePathFailedModuleNotCached(t *testing.T) {
	dir := t.TempDir()
	writeEnt(t, dir, "bad.ent", `(throw (ex-info "module boom" {}))`)
	writeEnt(t, dir, "main.ent", `(require '["./bad.ent"])`)
	if _, err := File(filepath.Join(dir, "main.ent")); err == nil {
		t.Fatal("expected a module error")
	}
	canon, err := resolveModulePath(dir, "bad.ent")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := moduleCache[canon]; ok {
		t.Fatal("failed module was published to the cache")
	}
	if rt.LookupNS(moduleNSName(canon)) != nil {
		t.Fatal("failed module namespace was left registered")
	}
}

func TestRequireReferredNameConflict(t *testing.T) {
	dir := t.TempDir()
	writeEnt(t, dir, "a.ent", `(def shared 1)`)
	writeEnt(t, dir, "b.ent", `(def shared 2)`)
	writeEnt(t, dir, "main.ent", `(require '["./a.ent" :refer [shared]])
	                               (require '["./b.ent" :refer [shared]])`)
	if _, err := File(filepath.Join(dir, "main.ent")); err == nil {
		t.Fatal("conflicting referred names succeeded, want an error")
	}
}

// --- compatibility and isolation ------------------------------------------

func TestRequireGraphImportDoesNotPopulateCache(t *testing.T) {
	dir := t.TempDir()
	writeEnt(t, dir, "lib.ent", `(exec "lib")`)
	writeEnt(t, dir, "main.ent", `(with-cleanup (graph "lib.ent") (exec "main"))`)

	g, err := File(filepath.Join(dir, "main.ent"))
	if err != nil {
		t.Fatalf("File: %v", err)
	}
	if g.Len() != 1 {
		t.Fatalf("graph has %d nodes, want 1", g.Len())
	}
	canon, err := resolveModulePath(dir, "lib.ent")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := moduleCache[canon]; ok {
		t.Fatal("(graph ...) populated the require cache")
	}
}

func TestRequireNamespaceLifetimes(t *testing.T) {
	dir := t.TempDir()
	writeEnt(t, dir, "lib.ent", `(def x 1)`)
	writeEnt(t, dir, "main.ent", `(require '["./lib.ent"])`)
	if _, err := File(filepath.Join(dir, "main.ent")); err != nil {
		t.Fatalf("File: %v", err)
	}
	canon, err := resolveModulePath(dir, "lib.ent")
	if err != nil {
		t.Fatal(err)
	}
	if rt.LookupNS("ent.scripts.main") != nil {
		t.Fatal("top-level script namespace was not cleaned up")
	}
	if moduleCache[canon] == nil {
		t.Fatal("required module namespace did not survive")
	}
}

func TestRequireConcurrentLoads(t *testing.T) {
	dir := t.TempDir()
	writeEnt(t, dir, "lib.ent", `(def x 1) (defn make [] (exec "x"))`)
	writeEnt(t, dir, "main.ent", `(require '["./lib.ent" :as lib]) (lib/make)`)

	const n = 8
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, errs[i] = File(filepath.Join(dir, "main.ent"))
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Errorf("concurrent load %d: %v", i, err)
		}
	}
}

func mkdir(path string) error { return os.MkdirAll(path, 0o755) }

func symlink(oldname, newname string) error { return os.Symlink(oldname, newname) }
