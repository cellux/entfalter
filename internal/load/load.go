// Package load evaluates let-go .ent files and builds their node graph.
package load

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"

	"github.com/nooga/let-go/pkg/compiler"
	lgerrors "github.com/nooga/let-go/pkg/errors"
	"github.com/nooga/let-go/pkg/rt"
	"github.com/nooga/let-go/pkg/vm"

	"ent/internal/core"
	"ent/internal/graph"
	"ent/internal/modules"
	"ent/internal/pygen"
)

// loadMu serializes evaluation. let-go keeps process-global runtime state (the
// current namespace, the *out* dynamic-binding stack, the namespace registry),
// so concurrent load.Source calls must not interleave. Recursive imports happen
// under the same lock (load.Source holds it for the whole top-level load) and
// must never re-acquire it.
var loadMu sync.Mutex

// moduleCache maps a canonical .ent path to its loaded module namespace. It is
// process-global and protected by loadMu, which is held for the whole
// top-level load and therefore for every nested require. A module's namespace
// (and its vars) persists for the process lifetime, matching Clojure's loaded
// libraries; the top-level script namespace remains temporary.
var moduleCache = map[string]*vm.Namespace{}

// builtinModuleCache maps a builtin module namespace (ent.modules.qemu) to its
// lazily initialized namespace. Like moduleCache it is process-global and
// protected by loadMu. Success is cached; a failed initialization is removed so
// a later independent require can retry.
var builtinModuleCache = map[string]*vm.Namespace{}

// builtinLoadStack is the in-progress builtin initialization stack used for
// cycle detection, tracked separately from the namespace registry so a
// recursive builtin require reports a clear cycle instead of observing a
// partially compiled namespace. loadMu is held for its whole lifetime.
var builtinLoadStack []string

// scriptNSPrefix namespaces every loaded .ent file as ent.scripts.<NAME>,
// keeping user scripts cleanly separated from ent.core and future ent.* system
// namespaces.
const scriptNSPrefix = "ent.scripts."

// loadFrame is one active top-level load or import on the import stack.
type loadFrame struct {
	// path is the canonical absolute path used for cycle detection. It may be
	// empty when a file is loaded from memory without a usable path.
	path string
	// ns is the active ent.scripts.<NAME> namespace name.
	ns string
}

// loadSession tracks the active import stack for one top-level load. Because
// loadMu is held for the whole top-level load, it needs no lock of its own.
type loadSession struct {
	frames []loadFrame
}

func (s *loadSession) push(f loadFrame) { s.frames = append(s.frames, f) }
func (s *loadSession) pop()             { s.frames = s.frames[:len(s.frames)-1] }

func (s *loadSession) findPath(path string) (int, bool) {
	if path == "" {
		return 0, false
	}
	for i, f := range s.frames {
		if f.path == path {
			return i, true
		}
	}
	return 0, false
}

func (s *loadSession) findNS(ns string) (int, bool) {
	for i, f := range s.frames {
		if f.ns == ns {
			return i, true
		}
	}
	return 0, false
}

// pathChain renders the active import stack plus the offending path for a
// cycle error.
func (s *loadSession) pathChain(path string) string {
	names := make([]string, 0, len(s.frames)+1)
	for _, f := range s.frames {
		names = append(names, filepath.Base(f.path))
	}
	names = append(names, filepath.Base(path))
	return strings.Join(names, " -> ")
}

// File reads, evaluates, and returns the graph for a let-go .ent file.
func File(path string) (*graph.Graph, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		abs = path
	}
	loadMu.Lock()
	defer loadMu.Unlock()
	return loadFileLocked(abs, abs, &loadSession{}, false, false)
}

// Source evaluates let-go source in the script namespace derived from filename
// and returns the constructed graph. Nodes are appended in evaluation order.
// Only (named key node) assigns a node name. Ordinary def bindings have no
// effect on graph names.
func Source(filename, src string) (*graph.Graph, error) {
	loadMu.Lock()
	defer loadMu.Unlock()
	canonical, err := filepath.Abs(filename)
	if err != nil {
		canonical = filename
	}
	return sourceLocked(filename, src, filepath.Dir(filename), canonical, &loadSession{}, false, false)
}

// loadFileLocked reads and evaluates an already-resolved file. It must be
// called with loadMu held and never acquires it itself.
func loadFileLocked(absPath, displayPath string, sess *loadSession, nested, embedded bool) (*graph.Graph, error) {
	src, err := os.ReadFile(absPath)
	if err != nil {
		return nil, withFile(displayPath, err)
	}
	return sourceLocked(displayPath, string(src), filepath.Dir(absPath), absPath, sess, nested, embedded)
}

// sourceLocked evaluates src for filename and returns its graph. nested
// selects the nested load-context form so recursive imports do not re-lock
// graphMu; top-level entries pass false. embedded marks builtin module source
// (filesystem-relative requires are rejected).
func sourceLocked(filename, src, baseDir, canonical string, sess *loadSession, nested, embedded bool) (*graph.Graph, error) {
	nsName, err := scriptNamespace(filename)
	if err != nil {
		return nil, err
	}
	g, _, err := evalScriptLocked(filename, src, baseDir, canonical, nsName, sess, nested, true, embedded)
	return g, err
}

// evalScriptLocked prepares a namespace, evaluates src in an isolated load
// context, and returns both the graph and the namespace. It must be called
// with loadMu held. nested selects the nested load-context form so recursive
// loads do not re-lock graphMu; top-level entries pass false. temporary=true
// removes nsName after a successful load (top-level scripts); required modules
// pass false so they persist for the module cache. embedded marks builtin
// module source so filesystem-relative requires are rejected. Failed loads
// always remove the namespace, so a partial module is never published.
//
// The namespace preparation (core refer, excluded-name unmapping, `py` alias,
// *out* redirection, *file* binding) is deliberately shared by path modules
// and builtin modules: promoting a user module to a builtin must not change the
// environment it compiles against.
func evalScriptLocked(filename, src, baseDir, canonical, nsName string, sess *loadSession, nested, temporary, embedded bool) (g *graph.Graph, ns *vm.Namespace, err error) {
	if err := core.InitErr(); err != nil {
		return nil, nil, err
	}

	// Outer defer runs after RecoverPanic (LIFO): any error—including a
	// recovered panic—returns a nil graph and carries filename.
	defer func() {
		if err != nil {
			g = nil
			ns = nil
			err = withFile(filename, err)
		}
	}()
	// Recover panics escaping let-go (malformed input, runtime failures) so a
	// bad .ent file can never crash ent with an unhandled panic.
	defer vm.RecoverPanic(&err)

	g = graph.New()
	g.SetName(filepath.Base(filename))

	// A fresh script namespace per load. The built-in ent.core surface is
	// referred in (its ^:private add-node* stays hidden) and the excluded core
	// names are unmapped before evaluation.
	ns = rt.NS(nsName)
	succeeded := false
	defer func() {
		if !succeeded || temporary {
			rt.RemoveNS(nsName)
		}
	}()

	coreNS := core.Namespace()
	if coreNS == nil {
		return nil, nil, fmt.Errorf("%s: %s is not registered", filename, core.NamespaceName)
	}
	ns.Refer(coreNS, "", true)
	for _, name := range excludedCoreNames {
		ns.Unmap(vm.Symbol(name))
	}

	// Pre-alias `py` -> ent.pygen so a .ent file can write (py/define ...)
	// without a filesystem require.
	pygenNS := pygen.Namespace()
	if pygenNS == nil {
		return nil, nil, fmt.Errorf("%s: %s is not registered", filename, pygen.NamespaceName)
	}
	ns.Alias(vm.Symbol("py"), pygenNS)

	// rt.CurrentNS must point at the script namespace before the reader sees
	// any source so auto-resolved keywords (::helper, ::py/foo) bind to this
	// namespace and its aliases.
	prevNS := rt.CurrentNS.Deref()
	rt.CurrentNS.SetRoot(ns)
	defer rt.CurrentNS.SetRoot(prevNS)

	// Defense in depth: route let-go printing at *out* to io.Discard for the
	// duration of the load so a .ent file can never corrupt ent's JSONL stdout.
	if out := rt.LookupCoreVar("*out*"); out != nil {
		out.PushBinding(vm.NewBoxed(rt.NewWriterHandle("ent.load", io.Discard)))
		defer out.PopBinding()
	}

	// Track this load on the import stack for cycle and namespace-collision
	// detection. The frame is popped when evaluation finishes.
	sess.push(loadFrame{path: canonical, ns: nsName})
	defer sess.pop()

	// The loader resolves a path-valued component against the referencing
	// file's base directory and evaluates the target under the same lock.
	loader := func(baseDir, relPath string) (*graph.Graph, error) {
		return importLocked(baseDir, relPath, sess)
	}
	// The module loader backs the controlled `require` form: a path libspec is
	// resolved against the referencing file's directory and its public vars are
	// made available without appending its standalone nodes to this graph.
	modules := func(baseDir, relPath string) (*vm.Namespace, error) {
		return requireModuleLocked(baseDir, relPath, sess)
	}
	// The builtin loader lazily compiles an allowlisted builtin module on first
	// require and caches its namespace for the process lifetime.
	builtins := func(nsName string) (*vm.Namespace, error) {
		return requireBuiltinLocked(nsName)
	}

	evaluate := func() error {
		// Let-go's CompileMultiple treats end-of-input mid-form as a clean stop
		// (REPL semantics), so an unclosed form would silently truncate the
		// file. Pre-validate with the code reader (NewLispReader, not the EDN
		// data reader) so valid code literals like #{(exec "x") (exec "x")}
		// pass while incomplete forms and stray closing delimiters fail.
		if perr := validateSyntax(filename, src); perr != nil {
			return perr
		}
		ctx := compiler.NewCompiler(vm.NewConsts(), ns)
		ctx.SetSource(filename)
		return rt.WithFile(filename, func() error {
			_, _, cerr := ctx.CompileMultiple(strings.NewReader(src))
			if cerr == nil {
				return nil
			}
			// let-go wraps Go errors in ExecutionError values that do not
			// implement Unwrap. Recover the marked Go error so callers can keep
			// using errors.Is (for example core.ErrDeferredBoundaryValue).
			if recovered, ok := core.RecoverMarkedError(cerr); ok {
				return recovered
			}
			return cerr
		})
	}

	var runErr error
	if nested {
		runErr = core.WithNestedLoadContextEmbedded(g, baseDir, embedded, evaluate)
	} else {
		runErr = core.WithLoadContextRequirer(g, baseDir, loader, modules, builtins, evaluate)
	}
	if runErr != nil {
		return nil, nil, runErr
	}
	succeeded = true
	return g, ns, nil
}

// requireModuleLocked loads a path .ent module for the controlled `require`
// primitive and returns its namespace. It must be called with loadMu held.
// Successful modules are cached process-globally by canonical path; the module
// namespace persists, but its standalone graph nodes are discarded. A cycle in
// the active load stack is reported with the path chain.
func requireModuleLocked(baseDir, relPath string, sess *loadSession) (*vm.Namespace, error) {
	canon, err := resolveModulePath(baseDir, relPath)
	if err != nil {
		return nil, err
	}
	if ns, ok := moduleCache[canon]; ok {
		return ns, nil
	}
	if _, ok := sess.findPath(canon); ok {
		return nil, fmt.Errorf("require cycle: %s", sess.pathChain(canon))
	}
	src, err := os.ReadFile(canon)
	if err != nil {
		return nil, withFile(canon, err)
	}
	_, ns, err := evalScriptLocked(canon, string(src), filepath.Dir(canon), canon, moduleNSName(canon), sess, true, false, false)
	if err != nil {
		return nil, err
	}
	moduleCache[canon] = ns
	return ns, nil
}

// requireBuiltinLocked lazily initializes one builtin module and returns its
// namespace. It must be called with loadMu held and an active load context. The
// embedded source is prepared and compiled with the same baseline environment
// as a path module, but with the embedded marker set so a filesystem-relative
// require is rejected. Success is cached; a failed initialization removes any
// partial namespace and cache entry so a later independent require retries.
func requireBuiltinLocked(nsName string) (*vm.Namespace, error) {
	if ns, ok := builtinModuleCache[nsName]; ok {
		return ns, nil
	}
	src, ok := modules.Lookup(nsName)
	if !ok {
		return nil, fmt.Errorf("require: %s is not a builtin module", nsName)
	}
	if idx, ok := findBuiltinInProgress(nsName); ok {
		chain := append(append([]string(nil), builtinLoadStack[idx:]...), nsName)
		return nil, fmt.Errorf("require cycle: builtin module %s (chain: %s)", nsName, strings.Join(chain, " -> "))
	}
	builtinLoadStack = append(builtinLoadStack, nsName)
	defer func() { builtinLoadStack = builtinLoadStack[:len(builtinLoadStack)-1] }()

	// A failed load must not leave a partially defined builtin behind, and a
	// retry must start from a fresh namespace.
	rt.RemoveNS(nsName)
	_, ns, err := evalScriptLocked(src.File, src.Code, filepath.Dir(src.File), src.File, nsName, &loadSession{}, true, false, true)
	if err != nil {
		rt.RemoveNS(nsName)
		return nil, err
	}
	builtinModuleCache[nsName] = ns
	return ns, nil
}

// findBuiltinInProgress reports whether nsName is already being initialized and
// returns its index in the in-progress stack.
func findBuiltinInProgress(nsName string) (int, bool) {
	for i, name := range builtinLoadStack {
		if name == nsName {
			return i, true
		}
	}
	return 0, false
}

// importLocked resolves and evaluates one file-component reference. It must be
// called with loadMu held and an active load context.
func importLocked(baseDir, relPath string, sess *loadSession) (*graph.Graph, error) {
	targetPath, err := resolveImport(baseDir, relPath)
	if err != nil {
		return nil, err
	}
	if _, ok := sess.findPath(targetPath); ok {
		return nil, fmt.Errorf("import cycle: %s", sess.pathChain(targetPath))
	}
	nsName, err := scriptNamespace(targetPath)
	if err != nil {
		return nil, err
	}
	if idx, ok := sess.findNS(nsName); ok {
		return nil, fmt.Errorf(
			"import: active namespace collision: %s is already active (imported from %s)",
			nsName, sess.frames[idx].path)
	}
	return loadFileLocked(targetPath, targetPath, sess, true, false)
}

// resolveImport turns (baseDir, relPath) into an absolute, cleaned path.
func resolveImport(baseDir, relPath string) (string, error) {
	if strings.TrimSpace(relPath) == "" {
		return "", fmt.Errorf("import: path is empty")
	}
	var p string
	if filepath.IsAbs(relPath) {
		p = filepath.Clean(relPath)
	} else {
		p = filepath.Clean(filepath.Join(baseDir, relPath))
	}
	if abs, err := filepath.Abs(p); err == nil {
		return abs, nil
	}
	return p, nil
}

// resolveModulePath turns a required .ent path into its canonical absolute
// form: relative paths resolve against baseDir, the result is made absolute
// and cleaned, and symlinks are resolved so a file and its symlink aliases
// share one cache entry. The required path must be non-empty and end in .ent.
func resolveModulePath(baseDir, relPath string) (string, error) {
	if strings.TrimSpace(relPath) == "" {
		return "", fmt.Errorf("require: module path is empty")
	}
	if !strings.HasSuffix(relPath, ".ent") {
		return "", fmt.Errorf("require: module path %q must end in .ent", relPath)
	}
	p := relPath
	if !filepath.IsAbs(p) {
		p = filepath.Join(baseDir, p)
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", fmt.Errorf("require: resolving %q: %w", relPath, err)
	}
	canon, err := filepath.EvalSymlinks(filepath.Clean(abs))
	if err != nil {
		return "", withFile(filepath.Clean(abs), err)
	}
	return canon, nil
}

// moduleNSName derives the deterministic namespace name for a required module
// from its canonical path. Hashing keeps same-basename files in different
// directories distinct while remaining stable across loads.
func moduleNSName(canonical string) string {
	sum := sha256.Sum256([]byte(canonical))
	return scriptNSPrefix + "path_" + hex.EncodeToString(sum[:])
}

// validateSyntax parses src with let-go's code reader wrapped in a synthetic
// (do ...) form so EOF inside an unclosed form and stray closing delimiters
// are rejected without invoking EDN data-reader restrictions.
func validateSyntax(filename, src string) error {
	r := compiler.NewLispReader(strings.NewReader("(do "+src+"\n)"), filename)
	if _, err := r.Read(); err != nil {
		return withFile(filename, err)
	}
	if _, err := r.Read(); err != nil {
		if lgerrors.IsCausedBy(err, io.EOF) {
			return nil
		}
		return withFile(filename, err)
	}
	return fmt.Errorf("%s: unexpected closing delimiter", filename)
}

// scriptNameRE is the strict grammar for the <NAME> segment of
// ent.scripts.<NAME>: a leading ASCII letter followed by letters, digits,
// '-' or '_'. Dots are reserved for future multi-level namespaces.
var scriptNameRE = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]*$`)

// scriptNamespace derives and validates ent.scripts.<NAME> from filename. All
// errors include filename and are returned before any namespace is created.
func scriptNamespace(filename string) (string, error) {
	if filename == "" {
		return "", fmt.Errorf("empty filename cannot name a namespace")
	}
	if strings.HasSuffix(filename, "/") || strings.HasSuffix(filename, string(os.PathSeparator)) {
		return "", fmt.Errorf("%s: filename ends with a path separator", filename)
	}
	base := filepath.Base(filename)
	if base == "." || base == ".." {
		return "", fmt.Errorf("%s: invalid filename", filename)
	}
	name := strings.TrimSuffix(base, ".ent")
	if !scriptNameRE.MatchString(name) {
		return "", fmt.Errorf(
			"%s: %q is not a valid script name (want a letter followed by letters, digits, '-' or '_')",
			filename, name)
	}
	return scriptNSPrefix + name, nil
}

// withFile prefixes err with filename unless the error (from let-go's reader,
// compiler, or executor) already carries it.
func withFile(filename string, err error) error {
	if err == nil {
		return nil
	}
	if strings.Contains(err.Error(), filename) {
		return err
	}
	return fmt.Errorf("%s: %w", filename, err)
}

// excludedCoreNames are unqualified core forms removed from a .ent namespace.
// They cover host I/O, dynamic evaluation/reading, namespace manipulation,
// process termination/concurrency, and compile-time printing (see the previous
// milestone's plan). The restricted namespace is built by starting from
// let-go's full core refer and unmapping the dangerous names, which keeps every
// macro's transitive dependencies resolvable.
//
// `import` is unmapped: graph composition is now expressed with path-valued
// components in graph-taking positions, and let-go's namespace import must not
// leak back in under that name.
//
// Qualified lookups into let-go's global namespace registry (for example
// (io/slurp ...) or (core/println ...)) remain reachable; hardening against
// them is explicitly deferred to a later milestone.
var excludedCoreNames = []string{
	"import",
	// Host filesystem and resource I/O.
	"slurp", "spit", "load-file", "load", "read-line",
	// Dynamic evaluation and reading.
	"eval", "load-string", "read", "read-string",
	// Namespace loading, switching, introspection, and mutation. `require` is
	// NOT here: it is replaced by ent.core/require, a controlled loader with an
	// explicit builtin allowlist and the .ent path-module semantics.
	"ns", "in-ns", "use", "refer",
	"find-ns", "all-ns", "the-ns", "resolve", "ns-resolve",
	"intern", "create-ns", "remove-ns", "alias", "alter-var-root",
	"with-redefs", "with-redefs-fn",
	// Process termination, blocking, and concurrency.
	"exit", "sleep",
	"go", "go*", "go-loop",
	"future", "future*",
	"pmap", "pmapv",
	"send", "send-off",
	// Compile-time printing.
	"print", "println", "pr", "prn", "printf", "newline",
}
