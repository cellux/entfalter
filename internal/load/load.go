// Package load evaluates let-go .ent files and builds their node graph.
package load

import (
	"fmt"
	"io"
	"os"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/nooga/let-go/pkg/compiler"
	lgerrors "github.com/nooga/let-go/pkg/errors"
	"github.com/nooga/let-go/pkg/rt"
	"github.com/nooga/let-go/pkg/vm"

	"ent/internal/graph"
)

// loadMu serializes evaluation. let-go keeps process-global runtime state (the
// current namespace, the *out* dynamic-binding stack, the namespace registry),
// so concurrent load.Source calls must not interleave. Separate calls still get
// distinct graphs; they simply evaluate one at a time.
var loadMu sync.Mutex

// loadSeq gives every load a unique, fresh namespace name.
var loadSeq atomic.Uint64

// excludedCoreNames are unqualified core forms removed from a .ent namespace.
// They cover host I/O, dynamic evaluation/reading, namespace manipulation,
// process termination/concurrency, and compile-time printing (see the plan's
// hermeticity section). The var form of a restricted namespace is strategy:
// start from let-go's full core refer and unmap the dangerous names, which
// keeps every macro's transitive dependencies resolvable.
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

// File reads, evaluates, and returns the graph for a let-go .ent file.
func File(path string) (*graph.Graph, error) {
	src, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return Source(path, string(src))
}

// Source evaluates let-go source and returns the constructed graph. Each valid
// (exec ...) call appends one node in evaluation order; afterwards the file
// namespace's final non-private vars are inspected to name nodes.
func Source(filename, src string) (*graph.Graph, error) {
	loadMu.Lock()
	defer loadMu.Unlock()
	return source(filename, src)
}

func source(filename, src string) (g *graph.Graph, err error) {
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

	g = graph.New()

	// Save and restore rt.CurrentNS so removing the temporary namespace does
	// not leave CurrentNS pointing at a deleted namespace and retaining g.
	savedNS := rt.CurrentNS.Deref()
	defer rt.CurrentNS.SetRoot(savedNS)

	// A fresh namespace per load: core (plus the lg baseline namespaces) is
	// auto-referred, then the excluded names are unmapped and exec is bound.
	nsName := fmt.Sprintf("ent.ent-%d", loadSeq.Add(1))
	ns := rt.NS(nsName)
	defer rt.RemoveNS(nsName)

	for _, name := range excludedCoreNames {
		ns.Unmap(vm.Symbol(name))
	}
	execVal, err := vm.NativeFnType.Box(makeExec(g))
	if err != nil {
		return nil, err
	}
	ns.Def("exec", execVal)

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

	runErr := rt.WithFile(filename, func() error {
		_, _, cerr := ctx.CompileMultiple(strings.NewReader(src))
		return cerr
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
		if nv, ok := v.Root().(*nodeValue); ok {
			bindings[string(sym)] = nv.node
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

// makeExec builds the native exec builtin bound to g.
func makeExec(g *graph.Graph) func(vm.Value) (vm.Value, error) {
	return func(v vm.Value) (vm.Value, error) {
		cmd, err := command(v)
		if err != nil {
			return vm.NIL, err
		}
		return &nodeValue{node: g.Add(cmd)}, nil
	}
}

// command converts an exec argument into a graph command.
func command(v vm.Value) (graph.Command, error) {
	// A string is a shell command, checked before any sequence handling.
	if s, ok := v.(vm.String); ok {
		return graph.StringCommand(string(s)), nil
	}
	if !isSequential(v) {
		return graph.Command{}, fmt.Errorf(
			"exec: argument is %s, want a string or a sequential collection of strings", valueType(v))
	}
	argv, err := materialize(v)
	if err != nil {
		return graph.Command{}, err
	}
	if len(argv) == 0 {
		return graph.Command{}, fmt.Errorf("exec: command sequence is empty")
	}
	return graph.ListCommand(argv), nil
}

// materialize realizes a sequential collection into a []string, validating each
// element. It runs to completion before the caller appends a node, so a lazy
// sequence that fails partway through (or holds a non-string) never leaves a
// partial node in the graph.
func materialize(v vm.Value) (argv []string, err error) {
	defer vm.RecoverPanic(&err)
	seq := toSeq(v)
	if seq == nil {
		return nil, nil
	}
	var elems []string
	i := 0
	for s := seq; s != nil; s = s.Next() {
		elem := s.First()
		str, ok := elem.(vm.String)
		if !ok {
			return nil, fmt.Errorf("exec: command sequence element %d is %s, want string", i, valueType(elem))
		}
		elems = append(elems, string(str))
		i++
	}
	return elems, nil
}

// isSequential reports whether v is an ordered sequential collection (vector,
// list, cons, lazy seq, range, …) rather than a map, set, record, string, or
// scalar. It delegates to let-go's own sequential? so the accepted types track
// the runtime exactly.
func isSequential(v vm.Value) bool {
	if v == nil || v == vm.NIL {
		return false
	}
	fn := sequentialPredicate()
	if fn == nil {
		return false
	}
	res, err := fn.Invoke([]vm.Value{v})
	return err == nil && res == vm.TRUE
}

func sequentialPredicate() vm.Fn {
	if rt.CoreNS == nil {
		return nil
	}
	vr := rt.CoreNS.LookupLocal(vm.Symbol("sequential?"))
	if vr == nil || !vr.IsBound() {
		return nil
	}
	fn, _ := vr.Root().(vm.Fn)
	return fn
}

// toSeq returns a non-nil seq view of v, or nil for an empty collection. It
// mirrors the runtime's own sequential handling, including LazySeq realization.
func toSeq(v vm.Value) vm.Seq {
	if v == nil || v == vm.NIL || v == vm.EmptyList {
		return nil
	}
	if ls, ok := v.(*vm.LazySeq); ok {
		return ls.Resolve()
	}
	if c, ok := v.(vm.Counted); ok && c.RawCount() == 0 {
		return nil
	}
	if sq, ok := v.(vm.Sequable); ok {
		s := sq.Seq()
		if s == vm.EmptyList {
			return nil
		}
		return s
	}
	if s, ok := v.(vm.Seq); ok {
		return s
	}
	return nil
}

// valueType renders a value's type for error messages, tolerating Go nil.
func valueType(v vm.Value) string {
	if v == nil {
		return "nil"
	}
	return v.Type().Name()
}

// nodeValue is the opaque let-go value returned by exec. It wraps the graph
// node created by the call so a node can never be confused with a string or a
// sequential collection.
type nodeValue struct {
	node *graph.Node
}

func (v *nodeValue) String() string     { return fmt.Sprintf("<ent.node %d>", v.node.ID) }
func (v *nodeValue) Type() vm.ValueType { return entNodeType }
func (v *nodeValue) Unbox() any         { return v }
func (v *nodeValue) Hash() uint32       { return uint32(v.node.ID) }
func (v *nodeValue) Equals(other vm.Value) bool {
	o, ok := other.(*nodeValue)
	return ok && o.node == v.node
}

// entNodeType is the ValueType of nodeValue. It exists so error messages and
// equality read "ent.node"; it intentionally cannot construct values from Go.
type theEntNodeType struct{}

func (t *theEntNodeType) String() string     { return t.Name() }
func (t *theEntNodeType) Type() vm.ValueType { return vm.TypeType }
func (t *theEntNodeType) Unbox() any         { return reflect.TypeFor[*theEntNodeType]() }
func (t *theEntNodeType) Name() string       { return "ent.node" }
func (t *theEntNodeType) Box(any) (vm.Value, error) {
	return vm.NIL, fmt.Errorf("ent.node values cannot be boxed from Go")
}

var entNodeType vm.ValueType = &theEntNodeType{}
