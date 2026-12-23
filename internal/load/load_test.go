package load

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/nooga/let-go/pkg/rt"
	"github.com/nooga/let-go/pkg/vm"

	"ent/internal/core"
	"ent/internal/graph"
)

// stdoutChildEnv turns the test binary into a subprocess that loads the source
// in its value, so stdout cleanliness can be observed at the process boundary.
const stdoutChildEnv = "ENT_LOAD_STDOUT_CHILD"

func TestMain(m *testing.M) {
	if src := os.Getenv(stdoutChildEnv); src != "" {
		if _, err := Source("child.ent", src); err != nil {
			fmt.Fprintln(os.Stderr, "child load error:", err)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// nodeSpec describes the expected shape of one graph node. shell is true for a
// string command (Args[0] is a single vm.String); otherwise Args[0] is a
// sequential collection flattened into argv.
type nodeSpec struct {
	name  string
	shell bool
	argv  []string
}

// mustLoad loads src from "test.ent" and fails on error.
func mustLoad(t *testing.T, src string) *graph.Graph {
	t.Helper()
	g, err := Source("test.ent", src)
	if err != nil {
		t.Fatalf("Source(%q): %v", src, err)
	}
	return g
}

// flattenArg converts a node's single argument into an argument vector.
func flattenArg(t *testing.T, v vm.Value) []string {
	t.Helper()
	if s, ok := v.(vm.String); ok {
		return []string{string(s)}
	}
	var seq vm.Seq
	switch x := v.(type) {
	case vm.Seq:
		seq = x
	case vm.Sequable:
		seq = x.Seq()
	default:
		t.Fatalf("node arg has type %T, want string or sequential", v)
	}
	var out []string
	for s := seq; s != nil; s = s.Next() {
		if s == vm.EmptyList {
			break
		}
		str, ok := s.First().(vm.String)
		if !ok {
			t.Fatalf("node arg element has type %T, want vm.String", s.First())
		}
		out = append(out, string(str))
	}
	return out
}

// checkNodes compares the graph's nodes with want, in order.
func checkNodes(t *testing.T, g *graph.Graph, want []nodeSpec) {
	t.Helper()
	nodes := g.Nodes()
	if len(nodes) != len(want) {
		t.Fatalf("got %d nodes, want %d", len(nodes), len(want))
	}
	for i, w := range want {
		n := nodes[i]
		if n.ID != i+1 {
			t.Errorf("node %d ID = %d, want %d", i, n.ID, i+1)
		}
		if n.Op != core.ExecVar() {
			t.Errorf("node %d op = %v, want #'ent.core/exec", i, n.Op)
		}
		if n.Name != w.name {
			t.Errorf("node %d name = %q, want %q", i, n.Name, w.name)
		}
		if len(n.Args) != 1 {
			t.Fatalf("node %d has %d args, want 1", i, len(n.Args))
		}
		_, isString := n.Args[0].(vm.String)
		if isString != w.shell {
			t.Errorf("node %d shell = %v, want %v", i, isString, w.shell)
		}
		if got := flattenArg(t, n.Args[0]); !reflect.DeepEqual(got, w.argv) {
			t.Errorf("node %d argv = %v, want %v", i, got, w.argv)
		}
	}
}

// shellCommands returns the single string argument of every node, in order.
// It is used where every node is known to be a string command.
func shellCommands(g *graph.Graph) []string {
	var out []string
	for _, n := range g.Nodes() {
		s, ok := n.Args[0].(vm.String)
		if !ok {
			out = append(out, "<non-string>")
			continue
		}
		out = append(out, string(s))
	}
	return out
}

func TestStringAndVectorCommands(t *testing.T) {
	g := mustLoad(t, `
(exec "date")
(named :date2 (exec ["date" "+%Y%m%d-%H%M%S"]))
(exec "")
(exec ["echo" ""])
`)
	checkNodes(t, g, []nodeSpec{
		{name: "", shell: true, argv: []string{"date"}},
		{name: "date2", shell: false, argv: []string{"date", "+%Y%m%d-%H%M%S"}},
		{name: "", shell: true, argv: []string{""}},
		{name: "", shell: false, argv: []string{"echo", ""}},
	})
}

func TestOtherOrderedSequentialCollections(t *testing.T) {
	g := mustLoad(t, `
(exec '("echo" "hi"))
(exec (list "echo" "hi"))
(exec (cons "echo" ["hi"]))
(exec (rest ["skip" "echo" "hi"]))
`)
	checkNodes(t, g, []nodeSpec{
		{shell: false, argv: []string{"echo", "hi"}},
		{shell: false, argv: []string{"echo", "hi"}},
		{shell: false, argv: []string{"echo", "hi"}},
		{shell: false, argv: []string{"echo", "hi"}},
	})
}

// TestLazyCommandArgumentsRejected proves a lazy sequence produced at load time
// cannot cross into a node. The value must be realized before it is passed as an
// argument (for example with vec or doall).
func TestLazyCommandArgumentsRejected(t *testing.T) {
	for _, src := range []string{
		`(exec (map str ["echo" 1]))`,
		`(exec (concat ["echo"] ["hi"]))`,
	} {
		g, err := Source("test.ent", src)
		if err == nil || !errors.Is(err, core.ErrDeferredBoundaryValue) {
			t.Fatalf("Source(%q) = %v, want ErrDeferredBoundaryValue", src, err)
		}
		if g != nil {
			t.Fatalf("Source(%q) returned a graph on failure", src)
		}
	}
}

// TestExecNormalizesToVector verifies every accepted sequential form is stored
// as a plain let-go vector on the node's prepared :cmd data, while the raw
// argument stays untouched in node.Args[0].
func TestExecNormalizesToVector(t *testing.T) {
	g := mustLoad(t, `
(exec '("a" "b"))
(exec (list "a" "b"))
(exec (cons "a" ["b"]))
(exec (rest ["x" "a" "b"]))
`)
	for _, n := range g.Nodes() {
		if len(n.Args) != 1 {
			t.Errorf("node %d has %d args, want 1", n.ID, len(n.Args))
		}
		cmd := n.Data.ValueAt(vm.Keyword("cmd"))
		switch cmd.(type) {
		case vm.ArrayVector, vm.PersistentVector, *vm.PersistentVector:
		default:
			t.Errorf("node %d :cmd type = %T, want a vector", n.ID, cmd)
		}
	}
}

func TestCreationOrderAcrossControlFlow(t *testing.T) {
	g := mustLoad(t, `
(defn run [x] (exec x))
(run "a")
(doseq [x ["b" "c"]] (exec x))
(when true (exec "d"))
(if true (exec "e") (exec "never"))
(do (exec "f"))
(let [y "g"] (exec y))
(defmacro mk [x] (list 'exec x))
(mk "h")
`)
	if got, want := shellCommands(g), []string{"a", "b", "c", "d", "e", "f", "g", "h"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("commands = %v, want %v", got, want)
	}
	for _, n := range g.Nodes() {
		if n.Name != "" {
			t.Errorf("node %d unexpectedly named %q", n.ID, n.Name)
		}
	}
}

func TestOpaqueNodeValueSemantics(t *testing.T) {
	g := mustLoad(t, `
(def a (exec "x"))
(def b (exec "x"))
(when (= a a) (exec "alias-eq"))
(when (not= (exec "p") (exec "q")) (exec "distinct"))
(when (if (exec "t") true false) (exec "truthy"))
(when (= 2 (count (set [a b]))) (exec "set-hash"))
(when (= 2 (count #{(exec "s") (exec "s")})) (exec "set-literal"))
(when (= "A" (get {a "A"} a)) (exec "map-hash"))
(when (not= (hash a) (hash b)) (exec "hash-distinct"))
`)
	want := []string{"x", "x", "alias-eq", "p", "q", "distinct", "t", "truthy", "set-hash", "s", "s", "set-literal", "map-hash", "hash-distinct"}
	if got := shellCommands(g); !reflect.DeepEqual(got, want) {
		t.Fatalf("commands = %v, want %v", got, want)
	}
}

// TestDefDoesNotNameNodes pins the explicit-naming contract: plain def has zero
// graph-naming side effects, so several names may refer to one node.
func TestDefDoesNotNameNodes(t *testing.T) {
	g := mustLoad(t, `
(def a (exec "x"))
(def b a)
(def c (assoc a :extra 1))
`)
	checkNodes(t, g, []nodeSpec{{name: "", shell: true, argv: []string{"x"}}})
}

// TestNamedTagsNodes covers (named key node) at top level with keyword and
// string keys, and verifies unnamed nodes stay unnamed.
func TestNamedTagsNodes(t *testing.T) {
	g := mustLoad(t, `
(named :first (exec "a"))
(named "second" (exec "b"))
(exec "c")
`)
	checkNodes(t, g, []nodeSpec{
		{name: "first", shell: true, argv: []string{"a"}},
		{name: "second", shell: true, argv: []string{"b"}},
		{name: "", shell: true, argv: []string{"c"}},
	})
}

// TestNamedReturnsNodeIdentity proves named returns the same canonical node so
// its value can be bound and reused.
func TestNamedReturnsNodeIdentity(t *testing.T) {
	g := mustLoad(t, `
(def a (named :a (exec "x")))
(def b a)
`)
	if g.Len() != 1 || g.Nodes()[0].Name != "a" {
		t.Fatalf("nodes = %v, want one node named a", g.Nodes())
	}
}

// TestNamedInsideGraphMacro verifies (graph ...) captures the node in its own
// sub-graph, so the name is attached inside the sub-graph, not the outer graph.
func TestNamedInsideGraphMacro(t *testing.T) {
	g := mustLoad(t, `(with-cleanup (graph (named :x (exec "y"))) (exec "c"))`)
	body, ok := graph.UnwrapGraph(g.Nodes()[0].Args[0])
	if !ok {
		t.Fatal("body is not an ent.graph")
	}
	if body.Nodes()[0].Name != "x" {
		t.Fatalf("body node name = %q, want x", body.Nodes()[0].Name)
	}
	if g.Nodes()[0].Name != "" {
		t.Fatalf("outer with-cleanup node name = %q, want empty", g.Nodes()[0].Name)
	}
}

// TestNamedInsideParallel verifies each branch names its own node and the
// parallel node exposes them through :nodes.
func TestNamedInsideParallel(t *testing.T) {
	g := mustLoad(t, `(parallel (named :a (exec "x")) (named :b (exec "y")))`)
	if g.Len() != 1 {
		t.Fatalf("outer graph has %d nodes, want 1", g.Len())
	}
	p := g.Nodes()[0]
	if p.Op.VarName() != "parallel" {
		t.Fatalf("op = %s, want parallel", p.Op.VarName())
	}
	m, ok := p.Data.ValueAt(vm.Keyword("nodes")).(*vm.PersistentMap)
	if !ok {
		t.Fatalf(":nodes = %T, want a map", p.Data.ValueAt(vm.Keyword("nodes")))
	}
	for _, name := range []string{"a", "b"} {
		node, ok := graph.UnwrapNode(m.ValueAt(vm.Keyword(name)))
		if !ok || node.Name != name {
			t.Fatalf(":nodes[%s] = %v (ok=%v), want the named node", name, node, ok)
		}
	}
}

func TestNamedRejectsInvalidKeys(t *testing.T) {
	for name, src := range map[string]string{
		"namespaced keyword": `(named :a/b (exec "x"))`,
		"empty string":       `(named "" (exec "x"))`,
		"leading colon":      `(named ":a" (exec "x"))`,
		"slash":              `(named "a/b" (exec "x"))`,
		"space":              `(named "a b" (exec "x"))`,
		"non-key":            `(named 5 (exec "x"))`,
		"non-node":           `(named :a "x")`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := Source("test.ent", src); err == nil {
				t.Fatalf("Source(%q) succeeded, want an error", src)
			}
		})
	}
}

func TestNamedRejectsDuplicateAndRename(t *testing.T) {
	if _, err := Source("test.ent", `(named :a (exec "x")) (named :a (exec "y"))`); err == nil {
		t.Fatal("duplicate name succeeded, want an error")
	} else if !strings.Contains(err.Error(), "duplicate") {
		t.Fatalf("error = %q, want a duplicate-name error", err)
	}

	if _, err := Source("test.ent", `(def n (exec "x")) (named :a n) (named :b n)`); err == nil {
		t.Fatal("rename succeeded, want an error")
	} else if !strings.Contains(err.Error(), "already named") {
		t.Fatalf("error = %q, want a rename error", err)
	}
}

// TestAssocSharesCanonicalIdentity proves the pointer-identity invariant end to
// end: (assoc (named :a node) :k v) still wraps the same canonical graph node,
// so naming it again is a rename and is rejected.
func TestAssocSharesCanonicalIdentity(t *testing.T) {
	_, err := Source("test.ent", `(named :b (assoc (named :a (exec "x")) :extra 1))`)
	if err == nil {
		t.Fatal("expected a rename error")
	}
	if !strings.Contains(err.Error(), "already named") {
		t.Errorf("error = %q, want a rename error", err)
	}

	// An unnamed node remains nameable through assoc.
	g := mustLoad(t, `(named :b (assoc (exec "x") :extra 1))`)
	if g.Len() != 1 || g.Nodes()[0].Name != "b" {
		t.Fatalf("nodes = %v, want one node named b", g.Nodes())
	}
}

func TestInternalPrimitivesAreNotAccessible(t *testing.T) {
	for _, name := range []string{
		"add-node*", "node-op*", "node-args*", "rpc*", "run-node",
		"active-base-dir*", "compose-graph*", "compose-parallel*", "compose-test-suite*",
		"coerce-component*", "coerce-node*", "run-branches*", "run-test-suite*", "with-cleanup*",
		"ensure-python-op*", "run-targets*", "run-with-cleanup*",
		"graph?*", "node?*", "file-node", "test-suite-op", "*ctx*",
		"make-node*", "commit-node*", "attach-node-run*", "lookup-node-run*", "has-python-op?*",
		"node-field*", "resolve-node*", "name-node*", "run-parallel*",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Source("test.ent", fmt.Sprintf("(%s)", name))
			if err == nil {
				t.Fatalf("%s resolved in a .ent file, want an unresolved-symbol error", name)
			}
			if !strings.Contains(err.Error(), name) {
				t.Errorf("error = %q, want it to mention %s", err, name)
			}
		})
	}
}

// TestNodeHelpersArePublic proves the two convenience helpers are referable
// from a .ent file while the shared primitive and binding var stay private.
func TestNodeHelpersArePublic(t *testing.T) {
	for _, name := range []string{"node-status", "node-result"} {
		t.Run(name, func(t *testing.T) {
			src := fmt.Sprintf("(defn probe [n] (%s n))", name)
			if _, err := Source("test.ent", src); err != nil {
				t.Fatalf("%s is not resolvable from a .ent file: %v", name, err)
			}
		})
	}
}

func TestInvalidExecArguments(t *testing.T) {
	// wantType is a substring expected in the error, or "" to skip the check.
	cases := map[string]struct {
		src      string
		wantType string
		wantIdx  string
	}{
		"zero args":            {src: `(exec)`},
		"two args":             {src: `(exec "a" "b")`},
		"nil":                  {src: `(exec nil)`, wantType: "nil"},
		"integer":              {src: `(exec 1)`, wantType: "Int"},
		"boolean":              {src: `(exec true)`, wantType: "Boolean"},
		"keyword":              {src: `(exec :k)`, wantType: "Keyword"},
		"function":             {src: `(exec (fn [] 1))`, wantType: "Fn"},
		"node":                 {src: `(exec (exec "a"))`, wantType: "ent.node"},
		"map":                  {src: `(exec {:a "b"})`, wantType: "Map"},
		"set":                  {src: `(exec #{"a" "b"})`, wantType: "Set"},
		"record":               {src: `(do (defrecord Point [x y]) (exec (Point. 1 2)))`, wantType: "Point"},
		"empty vector":         {src: `(exec [])`},
		"empty list":           {src: `(exec '())`},
		"empty rest":           {src: `(exec (rest ["a"]))`},
		"non-string element":   {src: `(exec ["a" 2])`, wantType: "Int", wantIdx: "element 1"},
		"nil argv element":     {src: `(exec ["a" nil])`, wantType: "nil", wantIdx: "element 1"},
		"mid-sequence failure": {src: `(exec (cons "ok" (lazy-seq (throw (ex-info "boom" {})))))`},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			g, err := Source("test.ent", tc.src)
			if err == nil {
				t.Fatalf("Source(%q) succeeded, want error", tc.src)
			}
			if g != nil {
				t.Errorf("graph = %v, want nil on error", g)
			}
			msg := err.Error()
			if !strings.Contains(msg, "test.ent") {
				t.Errorf("error = %q, want it to include the filename", msg)
			}
			if tc.wantType != "" && !strings.Contains(msg, tc.wantType) {
				t.Errorf("error = %q, want it to mention type %q", msg, tc.wantType)
			}
			if tc.wantIdx != "" && !strings.Contains(msg, tc.wantIdx) {
				t.Errorf("error = %q, want it to mention %q", msg, tc.wantIdx)
			}
		})
	}
}

func TestExecAtomicValidationOnCaughtError(t *testing.T) {
	g := mustLoad(t, `
(try (exec ["ok" 2]) (catch Exception _ nil))
(try (exec (cons "ok" (lazy-seq (throw (ex-info "boom" {}))))) (catch Exception _ nil))
`)
	if g.Len() != 0 {
		t.Fatalf("got %d nodes after caught exec failures, want 0", g.Len())
	}
}

func TestEmptyAndCommentOnlyFiles(t *testing.T) {
	for _, src := range []string{"", "   \n", ";; only a comment\n", "#_ (exec \"discarded\")\n"} {
		g := mustLoad(t, src)
		if g.Len() != 0 {
			t.Errorf("Source(%q) produced %d nodes, want 0", src, g.Len())
		}
	}
}

func TestSyntaxAndRuntimeErrors(t *testing.T) {
	cases := map[string]string{
		"unclosed paren":             `(def a`,
		"unclosed vector":            `[1 2`,
		"unclosed map":               `{:a 1`,
		"unclosed string":            `"unclosed`,
		"dangling discard":           `#_`,
		"stray delimiter":            `(def a))`,
		"stray delimiter then form":  `)(def a 1)`,
		"stray delimiter then space": `) `,
		"unbound symbol":             `(undefined-symbol-xyz)`,
		"thrown error":               `(throw (ex-info "boom" {}))`,
	}
	for name, src := range cases {
		t.Run(name, func(t *testing.T) {
			g, err := Source("test.ent", src)
			if err == nil {
				t.Fatalf("Source(%q) succeeded, want error", src)
			}
			if g != nil {
				t.Errorf("graph = %v, want nil on error", g)
			}
			if !strings.Contains(err.Error(), "test.ent") {
				t.Errorf("error = %q, want it to include the filename", err)
			}
		})
	}
}

func TestHermeticAllowedPureForms(t *testing.T) {
	g := mustLoad(t, `
(def a (str "x" 1))
(def b (pr-str [1 2]))
(def c (prn-str [1 2]))
(def d (print-str "x" 1))
(def e (println-str "x" 1))
`)
	if g.Len() != 0 {
		t.Fatalf("got %d nodes, want 0", g.Len())
	}
}

func TestHermeticExcludedUnqualifiedForms(t *testing.T) {
	cases := []string{
		`(println "hi")`,
		`(print "hi")`,
		`(pr 1)`,
		`(prn 1)`,
		`(printf "hi")`,
		`(newline)`,
		`(slurp "x")`,
		`(spit "x" "y")`,
		`(load-file "x")`,
		`(load "x")`,
		`(read-line)`,
		`(eval '(+ 1 2))`,
		`(load-string "(+ 1 2)")`,
		`(read)`,
		`(read-string "1")`,
		`(ns foo)`,
		`(in-ns 'foo)`,
		`(require 'foo)`,
		`(use 'foo)`,
		`(refer 'foo)`,
		`(find-ns 'foo)`,
		`(all-ns)`,
		`(the-ns 'core)`,
		`(resolve 'x)`,
		`(ns-resolve 'foo 'x)`,
		`(intern 'foo 'x 1)`,
		`(create-ns 'foo)`,
		`(remove-ns 'foo)`,
		`(alias 'a 'foo)`,
		`(alter-var-root #'x identity)`,
		`(with-redefs [str (fn [] "")] (str))`,
		`(with-redefs-fn {} (fn [] 1))`,
		`(exit 0)`,
		`(sleep 1)`,
		`(go 1)`,
		`(go* (fn [] 1))`,
		`(go-loop [] 1)`,
		`(future 1)`,
		`(future* (fn [] 1))`,
		`(pmap identity [1])`,
		`(pmapv identity [1])`,
		`(send (atom 0) inc)`,
		`(send-off (atom 0) inc)`,
	}
	for _, src := range cases {
		t.Run(src, func(t *testing.T) {
			if _, err := Source("test.ent", src); err == nil {
				t.Fatalf("Source(%q) succeeded, want error", src)
			}
		})
	}
}

// TestHermeticStdoutStaysClean proves at the process boundary that loading a
// .ent file writes nothing to stdout. It uses core/println's qualified name
// because that path is reachable even though unqualified println is unmapped;
// the *out* binding pushed by load must swallow it.
func TestHermeticStdoutStaysClean(t *testing.T) {
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), stdoutChildEnv+`=(core/println "this must not reach stdout")`)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("child failed: %v (stderr: %s)", err, stderr.String())
	}
	if stdout.Len() != 0 {
		t.Fatalf("loading wrote %d bytes to stdout: %q", stdout.Len(), stdout.String())
	}
}

func TestNamespaceIsolationBetweenLoads(t *testing.T) {
	first := mustLoad(t, `(named :leaked (exec "a"))`)
	if first.Nodes()[0].Name != "leaked" {
		t.Fatalf("first load node name = %q, want leaked", first.Nodes()[0].Name)
	}

	if _, err := Source("second.ent", `leaked`); err == nil {
		t.Fatal("second load resolved var leaked from first load, want error")
	}

	second := mustLoad(t, `(exec "b")`)
	if name := second.Nodes()[0].Name; name != "" {
		t.Fatalf("second load saw leaked binding; node name = %q, want empty", name)
	}
}

func TestCurrentNSRestored(t *testing.T) {
	before := rt.CurrentNS.Deref()
	mustLoad(t, `(def a (exec "x"))`)
	if after := rt.CurrentNS.Deref(); after != before {
		t.Fatalf("CurrentNS changed after successful load: got %v, want %v", after, before)
	}
	if _, err := Source("bad.ent", `(undefined-symbol-xyz)`); err == nil {
		t.Fatal("expected error for unbound symbol")
	}
	if after := rt.CurrentNS.Deref(); after != before {
		t.Fatalf("CurrentNS changed after failed load: got %v, want %v", after, before)
	}
}

func TestScriptNamespaceName(t *testing.T) {
	cases := map[string]string{
		"examples/exec.ent":       "ent.scripts.exec",
		"../../examples/exec.ent": "ent.scripts.exec",
		"core.ent":                "ent.scripts.core",
		"my-host_1.ent":           "ent.scripts.my-host_1",
		"script":                  "ent.scripts.script",
	}
	for filename, wantNS := range cases {
		g, err := Source(filename, `(exec (str *ns*))`)
		if err != nil {
			t.Fatalf("Source(%q): %v", filename, err)
		}
		if got := flattenArg(t, g.Nodes()[0].Args[0]); len(got) != 1 || !strings.Contains(got[0], wantNS) {
			t.Errorf("Source(%q) namespace = %v, want it to contain %q", filename, got, wantNS)
		}
	}
}

func TestInvalidScriptFilenames(t *testing.T) {
	for i, filename := range []string{"", ".", "..", "dir/", ".ent", "123.ent", "foo.bar.ent", "foo.lg", "my file.ent"} {
		t.Run(fmt.Sprintf("%d_%q", i, filename), func(t *testing.T) {
			g, err := Source(filename, `(exec "date")`)
			if err == nil {
				t.Fatalf("Source(%q) succeeded, want a validation error", filename)
			}
			if g != nil {
				t.Errorf("graph = %v, want nil on validation error", g)
			}
			if !strings.Contains(err.Error(), filename) {
				t.Errorf("error = %q, want it to include %q", err, filename)
			}
		})
	}
}

func TestEntCoreSurvivesLoads(t *testing.T) {
	if rt.LookupNS(core.NamespaceName) == nil {
		t.Fatal("ent.core was not created at init")
	}
	for i := 0; i < 5; i++ {
		mustLoad(t, `(exec "date")`)
	}
	if rt.LookupNS(core.NamespaceName) == nil {
		t.Fatal("ent.core was removed by a load")
	}
	// exec must still work after many script namespaces were created/removed.
	g := mustLoad(t, `(exec "uptime")`)
	if g.Len() != 1 {
		t.Fatalf("got %d nodes, want 1", g.Len())
	}
}

func TestNamespacesDoNotLeak(t *testing.T) {
	before := len(rt.AllNSes())
	for i := 0; i < 25; i++ {
		if _, err := Source("test.ent", `(def a (exec "x"))`); err != nil {
			t.Fatalf("load %d: %v", i, err)
		}
	}
	after := len(rt.AllNSes())
	if after > before {
		t.Fatalf("namespace registry grew from %d to %d across loads", before, after)
	}
}

func TestConcurrentLoads(t *testing.T) {
	const workers = 8

	for _, sameName := range []bool{true, false} {
		t.Run(fmt.Sprintf("sameName=%v", sameName), func(t *testing.T) {
			var wg sync.WaitGroup
			results := make([]*graph.Graph, workers)
			errs := make([]error, workers)
			for i := 0; i < workers; i++ {
				wg.Add(1)
				go func(i int) {
					defer wg.Done()
					filename := "test.ent"
					if !sameName {
						filename = fmt.Sprintf("worker_%d.ent", i)
					}
					results[i], errs[i] = Source(filename, `(named :only (exec "date"))`)
				}(i)
			}
			wg.Wait()
			for i, err := range errs {
				if err != nil {
					t.Fatalf("worker %d: %v", i, err)
				}
				if results[i].Len() != 1 {
					t.Fatalf("worker %d: got %d nodes, want 1", i, results[i].Len())
				}
				if results[i].Nodes()[0].Name != "only" {
					t.Fatalf("worker %d: node name = %q, want only", i, results[i].Nodes()[0].Name)
				}
			}
		})
	}
}

// TestQemuFixturesLoad compiles every repository-owned QEMU example and
// integration fixture, proving they were migrated to the explicit
// ent.modules.qemu require and qemu/vm form. Loading constructs nodes but never
// runs them, so no VM is started.
func TestQemuFixturesLoad(t *testing.T) {
	for _, f := range []string{
		"../../examples/qemu_exec.ent",
		"../../tests/integration/qemu-exec.ent",
		"../../tests/integration/qemu-idempotent.ent",
		"../../tests/integration/qemu-parallel.ent",
		"../../tests/integration/qemu-python-node.ent",
		"../../tests/integration/main.ent",
	} {
		t.Run(f, func(t *testing.T) {
			if _, err := File(f); err != nil {
				t.Fatalf("load %s: %v", f, err)
			}
		})
	}
}

func TestExampleFile(t *testing.T) {
	g, err := File("../../examples/exec.ent")
	if err != nil {
		t.Fatalf("File: %v", err)
	}
	checkNodes(t, g, []nodeSpec{
		{name: "", shell: true, argv: []string{"date"}},
		{name: "date2", shell: false, argv: []string{"date", "+%Y%m%d-%H%M%S"}},
	})
}

// --- Graph composition: (graph ...), (parallel ...), (with-cleanup ...), paths ---

func TestGraphMacroCapturesNodes(t *testing.T) {
	g := mustLoad(t, `(with-cleanup (graph (exec "a") (exec "b")) (exec "c"))`)
	if g.Len() != 1 {
		t.Fatalf("outer graph has %d nodes, want 1", g.Len())
	}
	n := g.Nodes()[0]
	if n.Op.VarName() != "with-cleanup" {
		t.Fatalf("outer op = %s, want with-cleanup", n.Op.VarName())
	}
	if len(n.Args) != 2 {
		t.Fatalf("with-cleanup args = %d, want 2", len(n.Args))
	}
	body, ok := graph.UnwrapGraph(n.Args[0])
	if !ok || body.Len() != 1 {
		t.Fatalf("body = %v (ok=%v), want a one-node component graph", body, ok)
	}
	comp := body.Nodes()[0]
	if comp.Op.VarName() != "graph" {
		t.Fatalf("body node op = %s, want graph", comp.Op.VarName())
	}
	branches, ok := comp.Args[0].(vm.ArrayVector)
	if !ok || len(branches) != 2 {
		t.Fatalf("graph branches = %v, want 2", comp.Args[0])
	}
	cleanup, ok := graph.UnwrapGraph(n.Args[1])
	if !ok || cleanup.Len() != 1 {
		t.Fatalf("cleanup graph = %v (ok=%v), want 1 node", cleanup, ok)
	}
}

func TestWithCleanupSingleNodeBodyAndCleanup(t *testing.T) {
	g := mustLoad(t, `(with-cleanup (exec "a") (exec "b"))`)
	n := g.Nodes()[0]
	if n.Name != "" {
		t.Fatalf("with-cleanup node name = %q, want empty", n.Name)
	}
	if body, ok := graph.UnwrapGraph(n.Args[0]); !ok || body.Len() != 1 {
		t.Fatalf("body = %v (ok=%v)", body, ok)
	}
	if cl, ok := graph.UnwrapGraph(n.Args[1]); !ok || cl.Len() != 1 {
		t.Fatalf("cleanup = %v (ok=%v)", cl, ok)
	}
}

func TestRunValidation(t *testing.T) {
	// A single node is normalized to a one-element target vector.
	g := mustLoad(t, `(def t (exec "target")) (run t (graph (exec "x")))`)
	if g.Len() != 2 {
		t.Fatalf("graph has %d nodes, want 2", g.Len())
	}
	runNode := g.Nodes()[1]
	if runNode.Op.VarName() != "run" {
		t.Fatalf("second op = %s, want run", runNode.Op.VarName())
	}
	targets, ok := runNode.Args[0].(vm.ArrayVector)
	if !ok || len(targets) != 1 {
		t.Fatalf("targets = %#v, want a one-element vector", runNode.Args[0])
	}
	if _, ok := graph.UnwrapNode(targets[0]); !ok {
		t.Fatalf("target element = %T, want ent.node", targets[0])
	}
	if _, ok := graph.UnwrapGraph(runNode.Args[1]); !ok {
		t.Fatalf("sub-graph = %T, want ent.graph", runNode.Args[1])
	}

	// A vector of nodes is accepted.
	if _, err := Source("test.ent", `(def a (exec "a")) (def b (exec "b")) (run [a b] (graph (exec "x")))`); err != nil {
		t.Fatalf("vector targets: %v", err)
	}
	if _, err := Source("test.ent", `(def a (exec "a")) (run (list a) (graph (exec "x")))`); err != nil {
		t.Fatalf("list targets: %v", err)
	}

	for name, src := range map[string]string{
		"empty vector":       `(run [] (graph (exec "x")))`,
		"empty list":         `(run '() (graph (exec "x")))`,
		"non-node element":   `(run ["x"] (graph (exec "x")))`,
		"map targets":        `(run {:a 1} (graph (exec "x")))`,
		"set targets":        `(run #{"x"} (graph (exec "x")))`,
		"non-graph subgraph": `(def a (exec "a")) (run a "x")`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := Source("test.ent", src); err == nil {
				t.Fatalf("Source(%q) succeeded, want an error", src)
			}
		})
	}
}

func TestFilePathLoadsRelativeFile(t *testing.T) {
	dir := t.TempDir()
	writeEnt(t, dir, "lib.ent", `(named :lib-node (exec "lib"))`)
	writeEnt(t, dir, "main.ent", `(with-cleanup (graph "lib.ent") (exec "cleanup"))`)

	g, err := File(filepath.Join(dir, "main.ent"))
	if err != nil {
		t.Fatalf("File: %v", err)
	}
	if g.Len() != 1 {
		t.Fatalf("outer graph has %d nodes, want 1", g.Len())
	}
	body, ok := graph.UnwrapGraph(g.Nodes()[0].Args[0])
	if !ok || body.Len() != 1 {
		t.Fatalf("body = %v (ok=%v), want one file-composition node", body, ok)
	}
	fileNode := body.Nodes()[0]
	if fileNode.Name != "lib" {
		t.Fatalf("file node name = %q, want lib", fileNode.Name)
	}
	loaded, ok := graph.UnwrapGraph(fileNode.Args[0])
	if !ok || loaded.Len() != 1 || loaded.Nodes()[0].Name != "lib-node" {
		t.Fatalf("loaded graph nodes = %v", loaded)
	}
}

func TestFilePathNested(t *testing.T) {
	dir := t.TempDir()
	writeEnt(t, dir, "c.ent", `(exec "c")`)
	writeEnt(t, dir, "b.ent", `(with-cleanup (graph "c.ent") (exec "bc"))`)
	writeEnt(t, dir, "a.ent", `(with-cleanup (graph "b.ent") (exec "ac"))`)

	if _, err := File(filepath.Join(dir, "a.ent")); err != nil {
		t.Fatalf("nested file reference: %v", err)
	}
}

func TestFilePathDirectCycle(t *testing.T) {
	dir := t.TempDir()
	writeEnt(t, dir, "a.ent", `(with-cleanup (graph "b.ent") (exec "ac"))`)
	writeEnt(t, dir, "b.ent", `(with-cleanup (graph "a.ent") (exec "bc"))`)

	_, err := File(filepath.Join(dir, "a.ent"))
	if err == nil {
		t.Fatal("expected a cycle error")
	}
	if !strings.Contains(err.Error(), "import cycle") {
		t.Fatalf("err = %v, want it to mention an import cycle", err)
	}
}

func TestFilePathIndirectCycle(t *testing.T) {
	dir := t.TempDir()
	writeEnt(t, dir, "a.ent", `(with-cleanup (graph "b.ent") (exec "a"))`)
	writeEnt(t, dir, "b.ent", `(with-cleanup (graph "c.ent") (exec "b"))`)
	writeEnt(t, dir, "c.ent", `(with-cleanup (graph "a.ent") (exec "c"))`)

	if _, err := File(filepath.Join(dir, "a.ent")); err == nil || !strings.Contains(err.Error(), "import cycle") {
		t.Fatalf("err = %v, want an import cycle", err)
	}
}

func TestFilePathActiveNamespaceCollision(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "a"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "b"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeEnt(t, filepath.Join(dir, "a"), "foo.ent", `(with-cleanup (graph "../b/foo.ent") (exec "a"))`)
	writeEnt(t, filepath.Join(dir, "b"), "foo.ent", `(exec "b")`)

	_, err := File(filepath.Join(dir, "a", "foo.ent"))
	if err == nil {
		t.Fatal("expected an active-namespace collision error")
	}
	if !strings.Contains(err.Error(), "namespace collision") {
		t.Fatalf("err = %v, want a namespace collision error", err)
	}
}

func TestFilePathValidation(t *testing.T) {
	for name, src := range map[string]string{
		"empty string":   `(graph "")`,
		"non-string":     `(graph 1)`,
		"missing file":   `(graph "does-not-exist.ent")`,
		"invalid name":   `(graph "no/../bad name.ent")`,
		"no .ent suffix": `(graph "noext")`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := Source("test.ent", src); err == nil {
				t.Fatalf("Source(%q) succeeded, want an error", src)
			}
		})
	}
}

func TestNamedCoercesFilePath(t *testing.T) {
	dir := t.TempDir()
	writeEnt(t, dir, "lib.ent", `(exec "lib")`)
	writeEnt(t, dir, "main.ent", `(with-cleanup (graph (named :custom "lib.ent")) (exec "cleanup"))`)

	g, err := File(filepath.Join(dir, "main.ent"))
	if err != nil {
		t.Fatalf("File: %v", err)
	}
	body, ok := graph.UnwrapGraph(g.Nodes()[0].Args[0])
	if !ok || body.Len() != 1 {
		t.Fatalf("body = %v (ok=%v), want one named file node", body, ok)
	}
	if got := body.Nodes()[0].Name; got != "custom" {
		t.Fatalf("file node name = %q, want custom", got)
	}
}

func writeEnt(t *testing.T, dir, name, src string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestScriptPyDefineAndDefnode verifies a .ent file can define target-side
// Python operators with py/define (including ::helper deps) and wrap them with
// defnode + py-rpc, without leaking a namespace or a run-node method.
func TestScriptPyDefineAndDefnode(t *testing.T) {
	before := len(rt.AllNSes())
	beforeMethods := runNodeMethodCount(t)

	g, err := Source("py_user.ent", `
(py/define (helper-op x)
  (return (* x 2)))

(py/define (main-op x)
  (return (::helper-op x)))

(defnode doubler [x]
  (prepare [node] (assoc node :x x))
  (run [ctx node]
    (py-rpc ctx node #'main-op (get node :x x))))

(doubler 21)
`)
	if err != nil {
		t.Fatal(err)
	}
	if g.Len() != 1 {
		t.Fatalf("graph has %d nodes, want 1", g.Len())
	}
	if got := g.Nodes()[0].Data.ValueAt(vm.Keyword("x")); got != vm.MakeInt(21) {
		t.Fatalf("prepared :x = %v, want 21", got)
	}
	if after := len(rt.AllNSes()); after > before {
		t.Fatalf("namespace registry grew from %d to %d", before, after)
	}
	if after := runNodeMethodCount(t); after != beforeMethods {
		t.Fatalf("run-node methods grew from %d to %d", beforeMethods, after)
	}
}

// runNodeMethodCount returns the number of explicit ent.core/run-node methods.
func runNodeMethodCount(t *testing.T) int {
	t.Helper()
	v := core.Namespace().LookupLocal(vm.Symbol("run-node"))
	if v == nil {
		t.Fatal("ent.core/run-node is not defined")
	}
	mm, ok := v.Root().(*vm.MultiFn)
	if !ok {
		t.Fatalf("ent.core/run-node root is %T", v.Root())
	}
	return mm.Methods().RawCount()
}

func TestNamespacesDoNotLeakWithPyDefineDefnode(t *testing.T) {
	before := len(rt.AllNSes())
	for i := 0; i < 25; i++ {
		src := fmt.Sprintf(`
(py/define (op-%d x) (return (* x 2)))
(defnode node-%d [x]
  (run [ctx node] (py-rpc ctx node #'op-%d x)))
(node-%d %d)
`, i, i, i, i, i)
		if _, err := Source("leak.ent", src); err != nil {
			t.Fatalf("load %d: %v", i, err)
		}
	}
	after := len(rt.AllNSes())
	if after > before {
		t.Fatalf("namespace registry grew from %d to %d across loads", before, after)
	}
}
