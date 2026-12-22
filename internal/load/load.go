// Package load evaluates let-go .ent files and builds their node graph.
package load

import (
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
)

// loadMu serializes evaluation. let-go keeps process-global runtime state (the
// current namespace, the *out* dynamic-binding stack, the namespace registry),
// so concurrent load.Source calls must not interleave. Separate calls still get
// distinct graphs; they simply evaluate one at a time.
var loadMu sync.Mutex

// scriptNSPrefix namespaces every loaded .ent file as ent.scripts.<NAME>,
// keeping user scripts cleanly separated from ent.core and future ent.* system
// namespaces.
const scriptNSPrefix = "ent.scripts."

// File reads, evaluates, and returns the graph for a let-go .ent file.
func File(path string) (*graph.Graph, error) {
	src, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return Source(path, string(src))
}

// Source evaluates let-go source in the script namespace derived from filename
// and returns the constructed graph. Each valid (exec ...) call appends one
// node in evaluation order; afterwards the file namespace's final non-private
// vars are inspected to name nodes.
func Source(filename, src string) (*graph.Graph, error) {
	loadMu.Lock()
	defer loadMu.Unlock()
	return source(filename, src)
}

func source(filename, src string) (g *graph.Graph, err error) {
	if err := core.InitErr(); err != nil {
		return nil, err
	}

	// Outer defer runs after RecoverPanic (LIFO): any error—including a
	// recovered panic—returns a nil graph and carries filename.
	defer func() {
		if err != nil {
			g = nil
			err = withFile(filename, err)
		}
	}()
	// Recover panics escaping let-go (malformed input, runtime failures) so a
	// bad .ent file can never crash ent with an unhandled panic.
	defer vm.RecoverPanic(&err)

	nsName, err := scriptNamespace(filename)
	if err != nil {
		return nil, err
	}

	g = graph.New()

	// A fresh script namespace per load. The built-in ent.core surface is
	// referred in (its ^:private add-node* stays hidden) and the excluded core
	// names are unmapped before evaluation.
	ns := rt.NS(nsName)
	defer rt.RemoveNS(nsName)

	coreNS := core.Namespace()
	if coreNS == nil {
		return nil, fmt.Errorf("%s: %s is not registered", filename, core.NamespaceName)
	}
	ns.Refer(coreNS, "", true)
	for _, name := range excludedCoreNames {
		ns.Unmap(vm.Symbol(name))
	}

	prevNS := rt.CurrentNS.Deref()
	defer rt.CurrentNS.SetRoot(prevNS)

	// Defense in depth: route let-go printing at *out* to io.Discard for the
	// duration of the load so a .ent file can never corrupt ent's JSONL stdout.
	if out := rt.LookupCoreVar("*out*"); out != nil {
		out.PushBinding(vm.NewBoxed(rt.NewWriterHandle("ent.load", io.Discard)))
		defer out.PopBinding()
	}

	// Let-go's CompileMultiple treats end-of-input mid-form as a clean stop
	// (REPL semantics), so an unclosed form would silently truncate the file.
	// Pre-validate with the code reader (NewLispReader, not the EDN data
	// reader) so valid code literals like #{(exec "x") (exec "x")} pass while
	// incomplete forms and stray closing delimiters fail cleanly.
	if perr := validateSyntax(filename, src); perr != nil {
		return nil, perr
	}

	ctx := compiler.NewCompiler(vm.NewConsts(), ns)
	ctx.SetSource(filename)

	runErr := core.WithActiveGraph(g, func() error {
		return rt.WithFile(filename, func() error {
			_, _, cerr := ctx.CompileMultiple(strings.NewReader(src))
			return cerr
		})
	})
	if runErr != nil {
		return nil, runErr
	}

	// Name nodes from the namespace's final vars. Lexical bindings never
	// intern a var, and redefinitions leave only the final root, so this
	// naturally implements final-binding-wins.
	bindings := make(map[string]*graph.Node)
	for sym, v := range ns.AllVars() {
		if v.IsPrivate() || !v.IsBound() {
			continue
		}
		if node, ok := graph.UnwrapNode(v.Root()); ok {
			bindings[string(sym)] = node
		}
	}
	if err := g.AssignNames(bindings); err != nil {
		return nil, err
	}
	return g, nil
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
// Qualified lookups into let-go's global namespace registry (for example
// (io/slurp ...) or (core/println ...)) remain reachable; hardening against
// them is explicitly deferred to a later milestone.
var excludedCoreNames = []string{
	// Host filesystem and resource I/O.
	"slurp", "spit", "load-file", "load", "read-line",
	// Dynamic evaluation and reading.
	"eval", "load-string", "read", "read-string",
	// Namespace loading, switching, introspection, and mutation.
	"ns", "in-ns", "require", "use", "refer", "import",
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
