package core

import (
	"fmt"
	"sort"
	"strings"

	"github.com/nooga/let-go/pkg/rt"
	"github.com/nooga/let-go/pkg/vm"

	"ent/internal/modules"
)

// builtinRequireNSes is the explicit allowlist of eagerly initialized builtin
// namespaces a .ent file may require by symbol. It is intentionally not derived
// from the runtime namespace registry, so let-go implementation namespaces (io,
// string, hash, let-go.*) and Entfalter's internal ent.pygen.* helpers stay
// unreachable. Lazily loaded builtin modules are allowlisted separately through
// internal/modules.
var builtinRequireNSes = map[string]bool{
	"ent.core":  true,
	"ent.pygen": true,
}

// allowedRequireNS reports whether ns is a requireable builtin namespace, either
// eagerly initialized (ent.core, ent.pygen) or a lazily loaded builtin module.
func allowedRequireNS(ns string) bool {
	return builtinRequireNSes[ns] || modules.IsBuiltin(ns)
}

// allowedRequireList renders the allowlist for error messages.
func allowedRequireList() string {
	names := make([]string, 0, len(builtinRequireNSes)+len(modules.Names()))
	for name := range builtinRequireNSes {
		names = append(names, name)
	}
	names = append(names, modules.Names()...)
	return strings.Join(sortedSymbolsStrings(names), ", ")
}

func sortedSymbolsStrings(in []string) []string {
	sort.Strings(in)
	return in
}

// requireLibspec is one parsed, validated libspec. Exactly one of nsName/path
// is set.
type requireLibspec struct {
	nsName string
	isPath bool
	path   string

	hasAlias bool
	alias    vm.Symbol

	hasRefer bool
	referAll bool
	refer    []vm.Symbol

	rename  map[vm.Symbol]vm.Symbol
	exclude map[vm.Symbol]bool
}

// requirePrim implements ent.core/require*: the controlled namespace loader
// behind the public `require` form. It parses every libspec before loading
// anything, then loads and applies bindings for each spec in order. Errors
// abort the whole load.
func requirePrim(vs []vm.Value) (vm.Value, error) {
	if len(vs) == 0 {
		return vm.NIL, nil
	}
	state := activeLoad.Load()
	if state == nil {
		return vm.NIL, fmt.Errorf("require: only available while loading a .ent file")
	}
	cur := currentNamespace()
	if cur == nil {
		return vm.NIL, fmt.Errorf("require: no current namespace")
	}

	specs := make([]requireLibspec, 0, len(vs))
	for i, v := range vs {
		ls, err := parseLibspec(v)
		if err != nil {
			return vm.NIL, fmt.Errorf("require: spec %d: %w", i, err)
		}
		specs = append(specs, ls)
	}
	for _, ls := range specs {
		target, err := resolveRequireTarget(state, ls)
		if err != nil {
			return vm.NIL, err
		}
		if err := applyLibspec(cur, target, ls); err != nil {
			return vm.NIL, err
		}
	}
	return vm.NIL, nil
}

// currentNamespace returns the active let-go namespace, or nil when none is
// bound (which cannot happen during a normal load).
func currentNamespace() *vm.Namespace {
	if v := rt.CurrentNS.Deref(); v != nil {
		if ns, ok := v.(*vm.Namespace); ok {
			return ns
		}
	}
	return nil
}

// parseLibspec turns one evaluated libspec value into a validated requireLibspec.
// A libspec is either a bare symbol/string or a vector starting with one.
func parseLibspec(v vm.Value) (requireLibspec, error) {
	var ls requireLibspec
	switch h := v.(type) {
	case vm.Symbol:
		if _, _, hasNS := h.NamespacedRaw(); hasNS {
			return ls, fmt.Errorf("namespace %s must be a simple symbol", h)
		}
		if h == "" {
			return ls, fmt.Errorf("namespace symbol is empty")
		}
		ls.nsName = string(h)
		return ls, nil
	case vm.String:
		ls.isPath = true
		ls.path = string(h)
		return ls, nil
	}

	vals, err := seqValues(v)
	if err != nil {
		return ls, fmt.Errorf("libspec must be a symbol, string, or vector, got %s", argType(v))
	}
	if len(vals) == 0 {
		return ls, fmt.Errorf("libspec is empty")
	}
	switch h := vals[0].(type) {
	case vm.Symbol:
		if _, _, hasNS := h.NamespacedRaw(); hasNS {
			return ls, fmt.Errorf("namespace %s must be a simple symbol", h)
		}
		if h == "" {
			return ls, fmt.Errorf("namespace symbol is empty")
		}
		ls.nsName = string(h)
	case vm.String:
		ls.isPath = true
		ls.path = string(h)
	default:
		return ls, fmt.Errorf("libspec must start with a namespace symbol or path string, got %s", argType(vals[0]))
	}

	opts := vals[1:]
	if len(opts)%2 != 0 {
		return ls, fmt.Errorf("libspec options must be key/value pairs")
	}
	seen := map[string]bool{}
	for i := 0; i < len(opts); i += 2 {
		kw, ok := opts[i].(vm.Keyword)
		if !ok {
			return ls, fmt.Errorf("libspec option key is %s, want a keyword", argType(opts[i]))
		}
		name := string(kw)
		if seen[name] {
			return ls, fmt.Errorf("duplicate libspec option :%s", name)
		}
		seen[name] = true
		val := opts[i+1]
		switch name {
		case "as":
			alias, err := simpleSymbol(":as", val)
			if err != nil {
				return ls, err
			}
			ls.hasAlias = true
			ls.alias = alias
		case "refer":
			ls.hasRefer = true
			if val == vm.Keyword("all") {
				ls.referAll = true
			} else {
				syms, err := symbolVector(":refer", val)
				if err != nil {
					return ls, err
				}
				ls.refer = syms
			}
		case "rename":
			renames, err := renameMap(val)
			if err != nil {
				return ls, err
			}
			ls.rename = renames
		case "exclude":
			syms, err := symbolVector(":exclude", val)
			if err != nil {
				return ls, err
			}
			ls.exclude = map[vm.Symbol]bool{}
			for _, s := range syms {
				ls.exclude[s] = true
			}
		default:
			return ls, fmt.Errorf("unknown libspec option :%s (supported: :as, :refer, :rename, :exclude)", name)
		}
	}
	return ls, nil
}

// simpleSymbol validates a binding-name symbol: non-empty and unqualified.
func simpleSymbol(opt string, v vm.Value) (vm.Symbol, error) {
	s, ok := v.(vm.Symbol)
	if !ok {
		return "", fmt.Errorf("%s expects a symbol, got %s", opt, argType(v))
	}
	if s == "" {
		return "", fmt.Errorf("%s expects a non-empty symbol", opt)
	}
	if _, _, hasNS := s.NamespacedRaw(); hasNS {
		return "", fmt.Errorf("%s expects a simple symbol, got %s", opt, s)
	}
	return s, nil
}

// symbolVector materializes a :refer/:exclude list of simple symbols.
func symbolVector(opt string, v vm.Value) ([]vm.Symbol, error) {
	vals, err := seqValues(v)
	if err != nil {
		return nil, fmt.Errorf("%s expects a vector of symbols, got %s", opt, argType(v))
	}
	out := make([]vm.Symbol, 0, len(vals))
	for _, val := range vals {
		s, err := simpleSymbol(opt, val)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, nil
}

// renameMap validates a :rename map of symbol -> symbol.
func renameMap(v vm.Value) (map[vm.Symbol]vm.Symbol, error) {
	out := map[vm.Symbol]vm.Symbol{}
	add := func(from, to vm.Value) error {
		f, err := simpleSymbol(":rename key", from)
		if err != nil {
			return err
		}
		t, err := simpleSymbol(":rename value", to)
		if err != nil {
			return err
		}
		if _, exists := out[f]; exists {
			return fmt.Errorf(":rename has duplicate source %s", f)
		}
		out[f] = t
		return nil
	}
	if v == nil || v == vm.NIL {
		return out, nil
	}
	switch m := v.(type) {
	case *vm.PersistentMap:
		for s := m.Seq(); s != nil && s != vm.EmptyList; s = s.Next() {
			e, ok := s.First().(vm.MapEntry)
			if !ok {
				return nil, fmt.Errorf(":rename expects a map of symbols, got a non-entry element")
			}
			if err := add(e.Key, e.Value); err != nil {
				return nil, err
			}
		}
	case vm.Map:
		for k, val := range m {
			if err := add(k, val); err != nil {
				return nil, err
			}
		}
	default:
		return nil, fmt.Errorf(":rename expects a map, got %s", argType(v))
	}
	return out, nil
}

// resolveRequireTarget resolves one libspec to its target namespace, loading
// path modules through the active load's module loader.
func resolveRequireTarget(state *loadState, ls requireLibspec) (*vm.Namespace, error) {
	if ls.isPath {
		if strings.TrimSpace(ls.path) == "" {
			return nil, fmt.Errorf("require: module path is empty")
		}
		if !strings.HasSuffix(ls.path, ".ent") {
			return nil, fmt.Errorf("require: module path %q must end in .ent", ls.path)
		}
		if state.embedded {
			return nil, fmt.Errorf("require: filesystem-relative module %q is not allowed from a builtin module (use a namespace libspec)", ls.path)
		}
		if state.modules == nil {
			return nil, fmt.Errorf("require: path modules are not available in this load")
		}
		ns, err := state.modules(state.baseDir, ls.path)
		if err != nil {
			return nil, err
		}
		if ns == nil {
			return nil, fmt.Errorf("require: module %q did not produce a namespace", ls.path)
		}
		return ns, nil
	}
	if ls.nsName == "" {
		return nil, fmt.Errorf("require: libspec has no namespace")
	}
	if !allowedRequireNS(ls.nsName) {
		return nil, fmt.Errorf("require: namespace %q is not allowed (allowed: %s)", ls.nsName, allowedRequireList())
	}
	// Lazily loaded builtin modules go through the active load's resolver first:
	// it owns the cache and the in-progress cycle stack, so a recursive require
	// reports a cycle instead of observing a partially compiled namespace that
	// rt.LookupNS would otherwise return.
	if modules.IsBuiltin(ls.nsName) {
		if state.builtins == nil {
			return nil, fmt.Errorf("require: builtin module %s is not available in this load", ls.nsName)
		}
		ns, err := state.builtins(ls.nsName)
		if err != nil {
			return nil, err
		}
		if ns == nil {
			return nil, fmt.Errorf("require: builtin module %s did not produce a namespace", ls.nsName)
		}
		return ns, nil
	}
	// Eagerly initialized builtins are already in the registry.
	if ns := rt.LookupNS(ls.nsName); ns != nil {
		return ns, nil
	}
	return nil, fmt.Errorf("require: namespace %s is not registered", ls.nsName)
}

// applyLibspec installs the alias, refers, renames, and excludes of one
// libspec into cur, enforcing Clojure visibility and conflict rules.
func applyLibspec(cur, target *vm.Namespace, ls requireLibspec) error {
	if target == nil {
		return fmt.Errorf("require: target namespace is nil")
	}
	if ls.hasAlias {
		if existing := cur.ResolveAlias(ls.alias); existing != nil && existing != target {
			return fmt.Errorf("require: alias %s already refers to namespace %s", ls.alias, existing.Name())
		}
		cur.Alias(ls.alias, target)
	}

	pubs := target.PublicVars()
	selected, err := selectedRefers(target, pubs, ls)
	if err != nil {
		return err
	}
	for _, name := range selected {
		if err := checkReferConflict(cur, target, name, name); err != nil {
			return err
		}
	}
	if len(selected) > 0 {
		cur.ReferList(target, selected)
	}

	for _, from := range sortedRenameSources(ls.rename) {
		to := ls.rename[from]
		v := pubs[from]
		if v == nil {
			return fmt.Errorf("require: %s/%s does not exist or is private", target.Name(), from)
		}
		if err := checkRenameConflict(cur, v, to); err != nil {
			return err
		}
		if !cur.ImportVar(target, from, to) {
			return fmt.Errorf("require: %s/%s is private", target.Name(), from)
		}
	}
	return nil
}

// selectedRefers computes the plain (non-renamed) refer set of a libspec. A
// renamed source is handled by ImportVar instead, so it is removed here.
func selectedRefers(target *vm.Namespace, pubs map[vm.Symbol]*vm.Var, ls requireLibspec) ([]vm.Symbol, error) {
	switch {
	case ls.referAll:
		out := make([]vm.Symbol, 0, len(pubs))
		for name := range pubs {
			if ls.exclude[name] {
				continue
			}
			if _, renamed := ls.rename[name]; renamed {
				continue
			}
			out = append(out, name)
		}
		return sortedSymbols(out), nil

	case ls.hasRefer:
		for _, name := range ls.refer {
			if pubs[name] == nil {
				return nil, fmt.Errorf("require: %s/%s does not exist or is private", target.Name(), name)
			}
		}
		for from := range ls.rename {
			if !containsSymbol(ls.refer, from) {
				return nil, fmt.Errorf("require: :rename source %s is not in :refer", from)
			}
		}
		out := make([]vm.Symbol, 0, len(ls.refer))
		for _, name := range ls.refer {
			if ls.exclude[name] {
				continue
			}
			if _, renamed := ls.rename[name]; renamed {
				continue
			}
			out = append(out, name)
		}
		return sortedSymbols(out), nil

	default:
		for from := range ls.rename {
			if pubs[from] == nil {
				return nil, fmt.Errorf("require: :rename source %s does not exist in %s", from, target.Name())
			}
		}
		return nil, nil
	}
}

// checkReferConflict rejects a plain refer that would replace a name already
// bound in cur. Referred baseline names (clojure.core and the let-go baselines)
// may be shadowed, matching Clojure; another explicit refer or an interned var
// is a conflict.
func checkReferConflict(cur, target *vm.Namespace, name, local vm.Symbol) error {
	v := target.LookupLocal(name)
	if v == nil {
		return nil
	}
	existing, ok := cur.Lookup(local).(*vm.Var)
	if !ok || existing == nil || existing == v {
		return nil
	}
	if existing.NSRef() == cur || !isBaselineNS(existing.NSRef()) {
		return fmt.Errorf("require: %s already refers to %s/%s", local, existing.NS(), existing.VarName())
	}
	return nil
}

// checkRenameConflict rejects a :rename target that would replace a name
// already bound in cur to a different var. Baseline names may be shadowed.
func checkRenameConflict(cur *vm.Namespace, v *vm.Var, to vm.Symbol) error {
	if existing := cur.LookupLocal(to); existing != nil && existing != v {
		return fmt.Errorf("require: %s already refers to %s/%s", to, cur.Name(), to)
	}
	if existing, ok := cur.Lookup(to).(*vm.Var); ok && existing != nil && existing != v {
		if existing.NSRef() == cur || !isBaselineNS(existing.NSRef()) {
			return fmt.Errorf("require: %s already refers to %s/%s", to, existing.NS(), existing.VarName())
		}
	}
	return nil
}

// isBaselineNS reports whether ns is an auto-refer'd baseline namespace whose
// names may be shadowed without conflict.
func isBaselineNS(ns *vm.Namespace) bool {
	if ns == nil {
		return false
	}
	name := ns.Name()
	return name == "clojure.core" || strings.HasPrefix(name, "let-go.")
}

func containsSymbol(syms []vm.Symbol, want vm.Symbol) bool {
	for _, s := range syms {
		if s == want {
			return true
		}
	}
	return false
}

// sortedSymbols returns the symbols sorted by name so refer order is
// deterministic. It sorts in place and returns the same slice.
func sortedSymbols(syms []vm.Symbol) []vm.Symbol {
	sort.Slice(syms, func(i, j int) bool { return syms[i] < syms[j] })
	return syms
}

// sortedRenameSources returns the rename map's source symbols in name order.
func sortedRenameSources(renames map[vm.Symbol]vm.Symbol) []vm.Symbol {
	out := make([]vm.Symbol, 0, len(renames))
	for from := range renames {
		out = append(out, from)
	}
	return sortedSymbols(out)
}
