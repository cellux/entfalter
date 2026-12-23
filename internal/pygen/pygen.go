// Package pygen embeds a let-go port of omkamra.pygen: an S-expression ->
// Python 3 code generator plus the dependency linker used to compile `::dep`
// closures on demand.
//
// It depends only on github.com/nooga/let-go and the Go standard library; it
// has no knowledge of graphs, nodes, exec, or builtin modules. internal/core
// wires the public ent.pygen surface into `ent.core` and `.ent` scripts.
package pygen

import (
	_ "embed"
	"fmt"
	"strings"

	"github.com/nooga/let-go/pkg/compiler"
	"github.com/nooga/let-go/pkg/rt"
	"github.com/nooga/let-go/pkg/vm"
)

// NamespaceName is the public entry namespace of the pygen port.
const NamespaceName = "ent.pygen"

//go:embed ast.lg
var astSrc string

//go:embed parser.lg
var parserSrc string

//go:embed emit.lg
var emitSrc string

//go:embed linker.lg
var linkerSrc string

//go:embed core.lg
var coreSrc string

var initErr error

func init() { initErr = initPygen() }

// InitErr returns any error encountered while initializing the ent.pygen
// namespaces. internal/core surfaces it through core.InitErr.
func InitErr() error { return initErr }

// Namespace returns the ent.pygen namespace, or nil if it is not registered.
func Namespace() *vm.Namespace { return rt.LookupNS(NamespaceName) }

func initPygen() error {
	prev := rt.CurrentNS.Deref()
	defer rt.CurrentNS.SetRoot(prev)

	strNS := rt.LookupNS("string")
	if strNS == nil {
		return fmt.Errorf("pygen: let-go string namespace is not registered")
	}
	hashNS := rt.LookupNS("hash")
	if hashNS == nil {
		return fmt.Errorf("pygen: let-go hash namespace is not registered")
	}

	// ent.pygen.ast
	astNS := rt.NS("ent.pygen.ast")
	astNS.Exclude("alias")
	astNS.Exclude("compare")
	astNS.Alias(vm.Symbol("str"), strNS)
	if err := compileFile(astNS, "ent.pygen/ast.lg", astSrc); err != nil {
		return err
	}

	// ent.pygen.parser
	parserNS := rt.NS("ent.pygen.parser")
	parserNS.Alias(vm.Symbol("str"), strNS)
	parserNS.Alias(vm.Symbol("ast"), astNS)
	if err := compileFile(parserNS, "ent.pygen/parser.lg", parserSrc); err != nil {
		return err
	}

	// ent.pygen.emit
	emitNS := rt.NS("ent.pygen.emit")
	emitNS.Alias(vm.Symbol("str"), strNS)
	emitNS.Alias(vm.Symbol("ast"), astNS)
	if err := compileFile(emitNS, "ent.pygen/emit.lg", emitSrc); err != nil {
		return err
	}

	// ent.pygen.linker
	linkerNS := rt.NS("ent.pygen.linker")
	linkerNS.Alias(vm.Symbol("str"), strNS)
	linkerNS.Alias(vm.Symbol("hash"), hashNS)
	if err := registerLinkerPrimitives(linkerNS); err != nil {
		return err
	}
	if err := compileFile(linkerNS, "ent.pygen/linker.lg", linkerSrc); err != nil {
		return err
	}

	// ent.pygen
	pyNS := rt.NS(NamespaceName)
	pyNS.Alias(vm.Symbol("emit"), emitNS)
	pyNS.Alias(vm.Symbol("linker"), linkerNS)
	pyNS.Alias(vm.Symbol("parser"), parserNS)
	if err := compileFile(pyNS, "ent.pygen/core.lg", coreSrc); err != nil {
		return err
	}

	return nil
}

// compileFile compiles one embedded .lg file into ns. It points rt.CurrentNS at
// ns for the duration so `::auto-resolved` keywords bind to ns.
func compileFile(ns *vm.Namespace, name, src string) error {
	rt.CurrentNS.SetRoot(ns)
	ctx := compiler.NewCompiler(vm.NewConsts(), ns)
	ctx.SetSource(name)
	if _, _, err := ctx.CompileMultiple(strings.NewReader(src)); err != nil {
		return fmt.Errorf("compiling %s: %w", name, err)
	}
	return nil
}

func registerLinkerPrimitives(ns *vm.Namespace) error {
	prims := map[string]func([]vm.Value) (vm.Value, error){
		"var-ns*":          varNS,
		"var-name*":        varName,
		"resolve-dep-var*": resolveDepVar,
		"resolve-sym-var*": resolveSymVar,
	}
	for name, fn := range prims {
		prim, err := vm.NativeFnType.Wrap(fn)
		if err != nil {
			return fmt.Errorf("pygen: registering %s: %w", name, err)
		}
		ns.Def(name, prim).SetPrivate()
	}
	return nil
}

// varNS implements ent.pygen.linker/var-ns*: (var-ns* v) -> v's namespace name.
func varNS(vs []vm.Value) (vm.Value, error) {
	v, err := singleVar("var-ns*", vs)
	if err != nil {
		return vm.NIL, err
	}
	return vm.String(v.NS()), nil
}

// varName implements ent.pygen.linker/var-name*: (var-name* v) -> v's name.
func varName(vs []vm.Value) (vm.Value, error) {
	v, err := singleVar("var-name*", vs)
	if err != nil {
		return vm.NIL, err
	}
	return vm.String(v.VarName()), nil
}

func singleVar(name string, vs []vm.Value) (*vm.Var, error) {
	if len(vs) != 1 {
		return nil, fmt.Errorf("%s: expected 1 argument, got %d", name, len(vs))
	}
	v, ok := vs[0].(*vm.Var)
	if !ok || v == nil {
		return nil, fmt.Errorf("%s: argument is %T, want a var", name, vs[0])
	}
	return v, nil
}

// resolveDepVar implements ent.pygen.linker/resolve-dep-var*:
//
//	(resolve-dep-var* origin-var dep-kw) -> *vm.Var or nil
//
// origin-var may be nil. When it names the same namespace as dep-kw, the
// keyword is resolved against that namespace (which stays alive through the
// var's NSRef even after rt.RemoveNS drops it from the registry); otherwise
// dep-kw is resolved through rt.LookupNS.
func resolveDepVar(vs []vm.Value) (vm.Value, error) {
	if len(vs) != 2 {
		return vm.NIL, fmt.Errorf("resolve-dep-var*: expected 2 arguments, got %d", len(vs))
	}
	var origin *vm.Var
	if vs[0] != nil && vs[0] != vm.NIL {
		v, ok := vs[0].(*vm.Var)
		if !ok || v == nil {
			return vm.NIL, fmt.Errorf("resolve-dep-var*: first argument is %T, want a var or nil", vs[0])
		}
		origin = v
	}
	kw, ok := vs[1].(vm.Keyword)
	if !ok {
		return vm.NIL, fmt.Errorf("resolve-dep-var*: second argument is %T, want a keyword", vs[1])
	}
	depNSKw, depNameKw, hasNS := kw.NamespacedRaw()
	if !hasNS {
		return vm.NIL, fmt.Errorf("resolve-dep-var*: %s is not a namespaced keyword", kw)
	}
	depNS := string(depNSKw)
	depName := string(depNameKw)

	if origin != nil && origin.NSRef() != nil && origin.NS() == depNS {
		if v := origin.NSRef().LookupLocal(vm.Symbol(depName)); v != nil {
			return v, nil
		}
	}
	if ns := rt.LookupNS(depNS); ns != nil {
		if v := ns.LookupLocal(vm.Symbol(depName)); v != nil {
			return v, nil
		}
	}
	return vm.NIL, nil
}

// resolveSymVar implements ent.pygen.linker/resolve-sym-var*:
//
//	(resolve-sym-var* origin-var sym) -> *vm.Var or nil
//
// It resolves a namespaced symbol used as a dependency reference inside a
// py/define body. The namespace is resolved through origin-var's namespace
// alias table first (so `report/start` can name an aliased require), then
// through the global namespace registry (so `ent.report/start` works without
// an alias). Unqualified symbols are locals/parameters, never dependencies,
// and return nil; an unresolvable namespace or name also returns nil so the
// caller can fall back to emitting the symbol unchanged.
func resolveSymVar(vs []vm.Value) (vm.Value, error) {
	if len(vs) != 2 {
		return vm.NIL, fmt.Errorf("resolve-sym-var*: expected 2 arguments, got %d", len(vs))
	}
	var origin *vm.Var
	if vs[0] != nil && vs[0] != vm.NIL {
		v, ok := vs[0].(*vm.Var)
		if !ok || v == nil {
			return vm.NIL, fmt.Errorf("resolve-sym-var*: first argument is %T, want a var or nil", vs[0])
		}
		origin = v
	}
	sym, ok := vs[1].(vm.Symbol)
	if !ok {
		return vm.NIL, fmt.Errorf("resolve-sym-var*: second argument is %T, want a symbol", vs[1])
	}
	nsName, name, hasNS := sym.NamespacedRaw()
	if !hasNS {
		return vm.NIL, nil
	}

	var target *vm.Namespace
	if origin != nil && origin.NSRef() != nil {
		target = origin.NSRef().ResolveAlias(nsName)
	}
	if target == nil {
		target = rt.LookupNS(string(nsName))
	}
	if target == nil {
		return vm.NIL, nil
	}
	if v := target.LookupLocal(name); v != nil {
		return v, nil
	}
	return vm.NIL, nil
}

// publicVar returns a public var of the ent.pygen namespace.
func publicVar(name string) (*vm.Var, error) {
	if initErr != nil {
		return nil, initErr
	}
	ns := Namespace()
	if ns == nil {
		return nil, fmt.Errorf("pygen: namespace %s is not registered", NamespaceName)
	}
	v := ns.LookupLocal(vm.Symbol(name))
	if v == nil {
		return nil, fmt.Errorf("pygen: %s/%s is not defined", NamespaceName, name)
	}
	return v, nil
}

// OpName returns the deterministic mangled Python function name for the
// :pygen/kind :function map held by v. It errors unless v is a var whose root
// is such a map.
func OpName(v *vm.Var) (string, error) {
	f, err := publicVar("op-name")
	if err != nil {
		return "", err
	}
	return invokeString(f, "op-name", v)
}

// TranspileOp compiles v (and its transitive ::dep closure, hoisted imports,
// and OPERATORS registration line) to a self-contained Python 3 source string.
func TranspileOp(v *vm.Var) (string, error) {
	f, err := publicVar("transpile-op")
	if err != nil {
		return "", err
	}
	return invokeString(f, "transpile-op", v)
}

// TranspileForms compiles module-level forms to Python 3 source. A single form
// that is an AST map is passed through; otherwise the forms are parsed (and, if
// they are a sequence of top-level forms, linked first).
func TranspileForms(forms vm.Value) (string, error) {
	f, err := publicVar("transpile")
	if err != nil {
		return "", err
	}
	return invokeString(f, "transpile", forms)
}

func invokeString(f *vm.Var, name string, arg vm.Value) (s string, err error) {
	defer vm.RecoverPanic(&err)
	res, err := f.Invoke([]vm.Value{arg})
	if err != nil {
		return "", err
	}
	str, ok := res.(vm.String)
	if !ok {
		return "", fmt.Errorf("pygen: %s returned %T, want a string", name, res)
	}
	return string(str), nil
}
