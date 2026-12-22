package load

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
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
(def date2 (exec ["date" "+%Y%m%d-%H%M%S"]))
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
(exec (concat ["echo"] ["hi"]))
(exec (cons "echo" ["hi"]))
(exec (map str ["echo" 1]))
(exec (rest ["skip" "echo" "hi"]))
`)
	checkNodes(t, g, []nodeSpec{
		{shell: false, argv: []string{"echo", "hi"}},
		{shell: false, argv: []string{"echo", "hi"}},
		{shell: false, argv: []string{"echo", "hi"}},
		{shell: false, argv: []string{"echo", "hi"}},
		{shell: false, argv: []string{"echo", "1"}},
		{shell: false, argv: []string{"echo", "hi"}},
	})
}

// TestExecNormalizesToVector verifies every accepted sequential form is stored
// as a plain let-go vector, not the original list/lazy seq.
func TestExecNormalizesToVector(t *testing.T) {
	g := mustLoad(t, `
(exec '("a" "b"))
(exec (list "a" "b"))
(exec (concat ["a"] ["b"]))
(exec (cons "a" ["b"]))
(exec (map str ["a" "b"]))
(exec (rest ["x" "a" "b"]))
`)
	for _, n := range g.Nodes() {
		switch n.Args[0].(type) {
		case vm.ArrayVector, vm.PersistentVector, *vm.PersistentVector:
		default:
			t.Errorf("node %d arg type = %T, want a vector", n.ID, n.Args[0])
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

func TestNamingNestedDefs(t *testing.T) {
	g := mustLoad(t, `
(when true (def w (exec "w")))
(do (def d (exec "d")))
(if true (def i (exec "i")))
`)
	checkNodes(t, g, []nodeSpec{
		{name: "w", shell: true, argv: []string{"w"}},
		{name: "d", shell: true, argv: []string{"d"}},
		{name: "i", shell: true, argv: []string{"i"}},
	})
}

func TestNamingLexicalBindingsDoNotName(t *testing.T) {
	g := mustLoad(t, `(let [x (exec "x")] x)`)
	checkNodes(t, g, []nodeSpec{{name: "", shell: true, argv: []string{"x"}}})
}

func TestNamingSkipsPrivateVars(t *testing.T) {
	g := mustLoad(t, `
(def ^:private step (exec "date"))
(def public (exec "uptime"))
`)
	checkNodes(t, g, []nodeSpec{
		{name: "", shell: true, argv: []string{"date"}},
		{name: "public", shell: true, argv: []string{"uptime"}},
	})
}

func TestNamingSkipsUnboundVars(t *testing.T) {
	g := mustLoad(t, `(def a)`)
	if g.Len() != 0 {
		t.Fatalf("got %d nodes, want 0", g.Len())
	}
}

func TestNamingIgnoresNonNodeVars(t *testing.T) {
	g := mustLoad(t, `
(def s "x")
(def n 5)
(def f (fn [] 1))
(def v [(exec "a")])
`)
	checkNodes(t, g, []nodeSpec{{name: "", shell: true, argv: []string{"a"}}})
}

func TestNamingLispSymbolCharacters(t *testing.T) {
	g := mustLoad(t, `
(def date-2 (exec "a"))
(def install-pkg! (exec "b"))
`)
	checkNodes(t, g, []nodeSpec{
		{name: "date-2", shell: true, argv: []string{"a"}},
		{name: "install-pkg!", shell: true, argv: []string{"b"}},
	})
}

// TestNamingShadowingSemantics pins the standard Clojure :refer :all behavior:
// a var shadowing refer fails when the def name is interned before the RHS is
// evaluated, while a let-bound value may be def'd under exec's name.
func TestNamingShadowingSemantics(t *testing.T) {
	if _, err := Source("test.ent", `(def exec (exec "date"))`); err == nil {
		t.Fatal("(def exec (exec \"date\")) succeeded, want a clean error")
	}

	g := mustLoad(t, `(let [n (exec "date")] (def exec n))`)
	checkNodes(t, g, []nodeSpec{{name: "exec", shell: true, argv: []string{"date"}}})

	// The next load must still see the original ent.core/exec intact.
	again := mustLoad(t, `(exec "uptime")`)
	checkNodes(t, again, []nodeSpec{{name: "", shell: true, argv: []string{"uptime"}}})
}

func TestNamingFinalBindingWinsNodeToNode(t *testing.T) {
	g := mustLoad(t, `
(def a (exec "first"))
(def a (exec "second"))
`)
	checkNodes(t, g, []nodeSpec{
		{name: "", shell: true, argv: []string{"first"}},
		{name: "a", shell: true, argv: []string{"second"}},
	})
}

func TestNamingFinalBindingWinsNodeToNonNode(t *testing.T) {
	g := mustLoad(t, `
(def a (exec "first"))
(def a "not-a-node")
`)
	checkNodes(t, g, []nodeSpec{{name: "", shell: true, argv: []string{"first"}}})
}

func TestNamingMultipleNamesError(t *testing.T) {
	_, err := Source("test.ent", `
(def a (exec "x"))
(def b a)
`)
	if err == nil {
		t.Fatal("expected an error")
	}
	if !strings.Contains(err.Error(), "a, b") {
		t.Errorf("error = %q, want it to list names a, b", err)
	}
	if !strings.Contains(err.Error(), "test.ent") {
		t.Errorf("error = %q, want it to include the filename", err)
	}
}

func TestInternalPrimitivesAreNotAccessible(t *testing.T) {
	for _, name := range []string{"add-node*", "node-op*", "node-args*", "rpc*", "run-node"} {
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
		`(import 'foo)`,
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
	first := mustLoad(t, `(def leaked (exec "a"))`)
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
					results[i], errs[i] = Source(filename, `(def only (exec "date"))`)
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
