package pygen

import (
	"os/exec"
	"strings"
	"testing"

	"github.com/nooga/let-go/pkg/compiler"
	"github.com/nooga/let-go/pkg/rt"
	"github.com/nooga/let-go/pkg/vm"
)

func compileNS(t *testing.T, nsName, src string) *vm.Namespace {
	t.Helper()
	ns := rt.NS(nsName)
	t.Cleanup(func() { rt.RemoveNS(nsName) })
	ns.Alias(vm.Symbol("py"), Namespace())
	rt.CurrentNS.SetRoot(ns)
	defer rt.CurrentNS.SetRoot(rt.LookupNS("user"))
	c := compiler.NewCompiler(vm.NewConsts(), ns)
	c.SetSource(nsName)
	if _, _, err := c.CompileMultiple(strings.NewReader(src)); err != nil {
		t.Fatalf("compile: %v", err)
	}
	return ns
}

func TestLinkOpVar(t *testing.T) {
	ns := compileNS(t, "pygentest.link", `
(def default-env (py/value {"PATH" "/usr/bin"}))
(def run-command
  (py/function [cmd]
    (return (py-tuple cmd ::default-env))))
(def main
  (py/function []
    (return (::run-command "date"))))
`)
	mainVar := ns.LookupLocal(vm.Symbol("main"))
	if mainVar == nil {
		t.Fatal("main var missing")
	}
	name, err := OpName(mainVar)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("main wire op: %s", name)
	src, err := TranspileOp(mainVar)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("transpiled:\n%s", src)
	if !strings.Contains(src, "def run_command__") {
		t.Errorf("missing linked dep:\n%s", src)
	}
	if !strings.Contains(src, "OPERATORS[\""+name+"\"] = "+name) {
		t.Errorf("missing registration:\n%s", src)
	}
	if !strings.Contains(src, "def main__") {
		t.Errorf("missing self:\n%s", src)
	}
}

func TestLinkFromImports(t *testing.T) {
	ns := compileNS(t, "pygentest.fromimport", `
(py/define (fi x)
  {:imports [[:from urllib.parse urlparse] [:from mod a [b c]]]}
  (return (urlparse x)))`)
	v := ns.LookupLocal(vm.Symbol("fi"))
	src, err := TranspileOp(v)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"from urllib.parse import urlparse",
		"from mod import a",
		"from mod import b as c",
	} {
		if !strings.Contains(src, want) {
			t.Errorf("transpiled source missing %q:\n%s", want, src)
		}
	}
}

func TestTranspileOpAfterNamespaceRemoved(t *testing.T) {
	ns := compileNS(t, "pygentest.unloaded", `
(py/define (unloaded-helper x)
  (return (* x 2)))
(py/define (unloaded-main x)
  (return (::unloaded-helper x)))`)
	main := ns.LookupLocal(vm.Symbol("unloaded-main"))
	if main == nil {
		t.Fatal("unloaded-main not defined")
	}
	// Simulate internal/load's defer rt.RemoveNS when a .ent file finishes.
	rt.RemoveNS("pygentest.unloaded")
	if rt.LookupNS("pygentest.unloaded") != nil {
		t.Fatal("namespace was not removed")
	}
	src, err := TranspileOp(main)
	if err != nil {
		t.Fatalf("TranspileOp after RemoveNS: %v", err)
	}
	if !strings.Contains(src, "def unloaded_helper__") {
		t.Fatalf("missing linked helper after namespace removal:\n%s", src)
	}
}

func TestTranspileOpExecutesInPython(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 is not available")
	}
	ns := compileNS(t, "pygentest.run", `
(py/define (run-helper x)
  {:imports [math]}
  (return (math.floor (/ x 2))))
(py/define (run-main x)
  (return {"value" (::run-helper x)
           "bytes" ((. (py-bytes [0 65]) hex))
           "tuple" (py-tuple 1 2)}))`)
	main := ns.LookupLocal(vm.Symbol("run-main"))
	name, err := OpName(main)
	if err != nil {
		t.Fatal(err)
	}
	src, err := TranspileOp(main)
	if err != nil {
		t.Fatal(err)
	}
	prog := "OPERATORS = {}\n" + src + "\nimport json\nprint(json.dumps(" + name + "(9)))\n"
	cmd := exec.Command("python3", "-c", prog)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("python3: %v\n%s\nsource:\n%s", err, out, src)
	}
	got := strings.TrimSpace(string(out))
	want := `{"value": 4, "bytes": "0041", "tuple": [1, 2]}`
	if got != want {
		t.Fatalf("python output = %q, want %q", got, want)
	}
}

func TestLinkNamespacedSymbolAlias(t *testing.T) {
	lib := compileNS(t, "pygentest.symlib", `
(py/define (sym-helper x)
  (return (* x 5)))`)
	consumer := compileNS(t, "pygentest.symuse", `
(py/define (sym-main x)
  (return (symlib/sym-helper x)))`)
	consumer.Alias(vm.Symbol("symlib"), lib)

	main := consumer.LookupLocal(vm.Symbol("sym-main"))
	if main == nil {
		t.Fatal("sym-main not defined")
	}
	src, err := TranspileOp(main)
	if err != nil {
		t.Fatalf("TranspileOp: %v", err)
	}
	if !strings.Contains(src, "def sym_helper__") {
		t.Errorf("aliased namespaced-symbol dependency was not linked:\n%s", src)
	}
}

func TestLinkNamespacedSymbolFullyQualified(t *testing.T) {
	_ = compileNS(t, "pygentest.fqlib", `
(py/define (fq-helper x)
  (return (+ x 1)))`)
	consumer := compileNS(t, "pygentest.fquse", `
(py/define (fq-main x)
  (return (pygentest.fqlib/fq-helper x)))`)

	main := consumer.LookupLocal(vm.Symbol("fq-main"))
	if main == nil {
		t.Fatal("fq-main not defined")
	}
	src, err := TranspileOp(main)
	if err != nil {
		t.Fatalf("TranspileOp: %v", err)
	}
	if !strings.Contains(src, "def fq_helper__") {
		t.Errorf("fully-qualified namespaced-symbol dependency was not linked:\n%s", src)
	}
}

func TestUnresolvedNamespacedSymbolTranspiles(t *testing.T) {
	consumer := compileNS(t, "pygentest.unresolved", `
(py/define (u-main x)
  (return (missinglib/thing x)))`)
	main := consumer.LookupLocal(vm.Symbol("u-main"))
	if main == nil {
		t.Fatal("u-main not defined")
	}
	if _, err := TranspileOp(main); err != nil {
		t.Fatalf("an unresolved namespaced symbol must not fail transpilation: %v", err)
	}
}

func TestLinkNamespacedSymbolExecutesInPython(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 is not available")
	}
	lib := compileNS(t, "pygentest.symrunlib", `
(py/define (triple x)
  (return (* x 3)))`)
	consumer := compileNS(t, "pygentest.symrunuse", `
(py/define (symrun-main x)
  (return (symlib/triple x)))`)
	consumer.Alias(vm.Symbol("symlib"), lib)

	main := consumer.LookupLocal(vm.Symbol("symrun-main"))
	if main == nil {
		t.Fatal("symrun-main not defined")
	}
	name, err := OpName(main)
	if err != nil {
		t.Fatal(err)
	}
	src, err := TranspileOp(main)
	if err != nil {
		t.Fatal(err)
	}
	prog := "OPERATORS = {}\n" + src + "\nprint(" + name + "(7))\n"
	out, err := exec.Command("python3", "-c", prog).CombinedOutput()
	if err != nil {
		t.Fatalf("python3: %v\n%s\nsource:\n%s", err, out, src)
	}
	if got := strings.TrimSpace(string(out)); got != "21" {
		t.Fatalf("python output = %q, want 21", got)
	}
}

func TestNonPygenNamespacedSymbolNotLinked(t *testing.T) {
	plain := compileNS(t, "pygentest.plainlib", `
(def plain-value 1)`)
	consumer := compileNS(t, "pygentest.plainuse", `
(py/define (plain-main x)
  (return (plainlib/plain-value x)))`)
	consumer.Alias(vm.Symbol("plainlib"), plain)

	main := consumer.LookupLocal(vm.Symbol("plain-main"))
	if main == nil {
		t.Fatal("plain-main not defined")
	}
	if _, err := TranspileOp(main); err != nil {
		t.Fatalf("a namespaced symbol naming a non-pygen var must not be linked: %v", err)
	}
}

func TestDefineMetadataForms(t *testing.T) {
	ns := compileNS(t, "pygentest.define", `
(py/define ^:private meta-value 5)
(py/define ^:private (meta-outer x) (return x))
(py/define (^:private meta-inner x) (return x))
(py/define (meta-public x) (return x))`)
	for _, name := range []string{"meta-value", "meta-outer", "meta-inner"} {
		v := ns.LookupLocal(vm.Symbol(name))
		if v == nil {
			t.Fatalf("%s is not defined", name)
		}
		if !v.IsPrivate() {
			t.Errorf("%s is not private", name)
		}
	}
	pub := ns.LookupLocal(vm.Symbol("meta-public"))
	if pub == nil || pub.IsPrivate() {
		t.Fatalf("meta-public should be public, got %v", pub)
	}
	if root, ok := pub.Root().(vm.Value); !ok || root == nil {
		t.Fatal("meta-public has no root")
	}
}

func TestOpNameAndTranspileOpRejectValueVar(t *testing.T) {
	ns := compileNS(t, "pygentest.value_reject", `
(py/define just-a-val 42)`)
	v := ns.LookupLocal(vm.Symbol("just-a-val"))
	if v == nil {
		t.Fatal("just-a-val not defined")
	}
	if _, err := OpName(v); err == nil {
		t.Error("OpName accepted a :pygen/kind :value var, want an error")
	}
	if _, err := TranspileOp(v); err == nil {
		t.Error("TranspileOp accepted a :pygen/kind :value var, want an error")
	}
}
