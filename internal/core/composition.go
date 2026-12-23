package core

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/nooga/let-go/pkg/vm"

	"ent/internal/graph"
)

// This file implements uniform graph composition. Every graph-taking position
// coerces a value to a *component graph*:
//
//   - an ent.node becomes a single-node graph;
//   - an ent.graph is used as-is;
//   - a vector concatenates its coerced elements;
//   - a string loads a .ent file relative to the active load's base directory
//     and yields a single-node graph holding a synthetic file-composition node;
//   - an empty graph is a no-op.
//
// composeGraph/composeParallel build synthetic graph/parallel composition nodes
// from thunks evaluated in isolated nested load contexts; a single component
// collapses to that component and an empty form is an empty graph.

// isDeferredValue reports whether v is a lazy sequence or delay whose
// realization could create nodes after the component thunk returns.
func isDeferredValue(v vm.Value) bool {
	switch v.(type) {
	case *vm.LazySeq, *vm.Delay:
		return true
	default:
		return false
	}
}

// TestSuiteVar returns #'ent.core/test-suite-op, the operator var of the suite
// driver node.
func TestSuiteVar() *vm.Var { return coreVar("test-suite-op") }

// ParallelVar returns #'ent.core/parallel, the operator var of the parallel
// composition node. It is exported so integration tests outside this package
// can build parallel graphs directly.
func ParallelVar() *vm.Var { return coreVar("parallel") }

// IsTestSuiteNode reports whether node is the suite driver.
func IsTestSuiteNode(node *graph.Node) bool {
	op := TestSuiteVar()
	return op != nil && node != nil && node.Op == op
}

// structuralOpNames lists the core operator names that coordinate child work
// rather than performing leaf work. Structural nodes never consume a leaf
// execution permit and never appear in the live leaf-node UI.
var structuralOpNames = []string{"graph", "file-node", "parallel", "run", "with-cleanup", "test-suite-op"}

// IsStructuralNode reports whether node coordinates child graph execution. It
// returns true for graph composition, file composition, parallel execution,
// remote run, with-cleanup, and the test-suite driver. Every other node is a
// leaf that may be reported as an active UI entry and may consume a permit.
func IsStructuralNode(node *graph.Node) bool {
	if node == nil || node.Op == nil {
		return false
	}
	for _, name := range structuralOpNames {
		if op := coreVar(name); op != nil && node.Op == op {
			return true
		}
	}
	return false
}

// componentValue collapses a component graph to a single node when it holds
// exactly one, so a single-child composition collapses to its child.
func componentValue(g *graph.Graph) vm.Value {
	if g == nil || g.Len() == 0 {
		return graph.WrapGraph(graph.New())
	}
	if g.Len() == 1 {
		return graph.WrapNode(g.Nodes()[0])
	}
	return graph.WrapGraph(g)
}

// coerceComponent coerces v into a component graph.
func coerceComponent(v vm.Value) (*graph.Graph, error) {
	if v == nil || v == vm.NIL {
		return graph.New(), nil
	}
	if g, ok := graph.UnwrapGraph(v); ok {
		return g, nil
	}
	if n, ok := graph.UnwrapNode(v); ok {
		return graph.NewWithNodes(n), nil
	}
	if s, ok := v.(vm.String); ok {
		return fileComponent(string(s))
	}
	elems, err := seqValues(v)
	if err != nil {
		return nil, fmt.Errorf("graph-taking value is %s, want a node, graph, path string, or vector", argType(v))
	}
	out := graph.New()
	for i, e := range elems {
		g, err := coerceComponent(e)
		if err != nil {
			return nil, fmt.Errorf("component %d: %w", i, err)
		}
		out.AppendNodes(g.Nodes()...)
	}
	return out, nil
}

// coerceComponentPrim implements ent.core/coerce-component*.
func coerceComponentPrim(vs []vm.Value) (vm.Value, error) {
	if len(vs) != 1 {
		return vm.NIL, fmt.Errorf("coerce-component*: expected 1 argument, got %d", len(vs))
	}
	g, err := coerceComponent(vs[0])
	if err != nil {
		return vm.NIL, err
	}
	return graph.WrapGraph(g), nil
}

// coerceNodePrim implements ent.core/coerce-node*: it coerces a value to a
// single node, wrapping a multi-node component graph in a graph composition
// node so the result is always nameable.
func coerceNodePrim(vs []vm.Value) (vm.Value, error) {
	if len(vs) != 1 {
		return vm.NIL, fmt.Errorf("coerce-node*: expected 1 argument, got %d", len(vs))
	}
	g, err := coerceComponent(vs[0])
	if err != nil {
		return vm.NIL, err
	}
	if g.Len() == 0 {
		return vm.NIL, fmt.Errorf("coerce-node*: value coerces to an empty graph; no node to name")
	}
	if g.Len() == 1 {
		return graph.WrapNode(g.Nodes()[0]), nil
	}
	return compositionNode("graph", []*graph.Graph{g}, nil)
}

// fileComponent loads relPath and returns a single-node graph holding a
// synthetic file-composition node.
func fileComponent(relPath string) (*graph.Graph, error) {
	node, err := fileNode(relPath)
	if err != nil {
		return nil, err
	}
	return graph.NewWithNodes(node), nil
}

// fileNode resolves and loads relPath through the active load's loader, then
// builds a synthetic file-composition node whose name defaults to the basename
// without its .ent suffix.
func fileNode(relPath string) (*graph.Node, error) {
	if strings.TrimSpace(relPath) == "" {
		return nil, fmt.Errorf("file reference: path is empty")
	}
	if !strings.HasSuffix(relPath, ".ent") {
		return nil, fmt.Errorf("file reference: path %q must end in .ent", relPath)
	}
	state := activeLoad.Load()
	if state == nil {
		return nil, fmt.Errorf("file reference: no load is active")
	}
	if state.loader == nil {
		return nil, fmt.Errorf("file reference: no file loader is available")
	}
	loaded, err := state.loader(state.baseDir, relPath)
	if err != nil {
		return nil, err
	}
	op := coreVar("file-node")
	if op == nil {
		return nil, fmt.Errorf("file reference: ent.core/file-node is not defined")
	}
	name := strings.TrimSuffix(filepath.Base(relPath), ".ent")
	children, named, err := childStructure(loaded)
	if err != nil {
		return nil, fmt.Errorf("file reference %q: %w", relPath, err)
	}
	data := vm.EmptyPersistentMap.
		Assoc(vm.Keyword("children"), wrapNodes(children)).
		Assoc(vm.Keyword("nodes"), named).
		Assoc(vm.Keyword("path"), vm.String(relPath)).(*vm.PersistentMap)
	node := graph.NewNode(op, graph.WrapGraph(loaded))
	node.Name = name
	node.Data = data
	return node, nil
}

// childStructure flattens the nodes of the given component graphs and collects
// their named nodes, rejecting duplicate effective names.
func childStructure(branches ...*graph.Graph) ([]*graph.Node, *vm.PersistentMap, error) {
	var children []*graph.Node
	named := vm.EmptyPersistentMap
	seen := make(map[string]bool)
	for _, b := range branches {
		if b == nil {
			continue
		}
		for _, n := range b.Nodes() {
			children = append(children, n)
			if n.Name == "" {
				continue
			}
			if seen[n.Name] {
				return nil, nil, fmt.Errorf("duplicate node name %q in composition", n.Name)
			}
			seen[n.Name] = true
			named = named.Assoc(vm.Keyword(n.Name), graph.WrapNode(n)).(*vm.PersistentMap)
		}
	}
	return children, named, nil
}

func wrapNodes(nodes []*graph.Node) vm.Value {
	out := make([]vm.Value, len(nodes))
	for i, n := range nodes {
		out[i] = graph.WrapNode(n)
	}
	return vm.NewArrayVector(out)
}

// compositionNode builds a synthetic graph/parallel composition node over the
// given component graphs.
func compositionNode(kind string, branches []*graph.Graph, opts *vm.PersistentMap) (vm.Value, error) {
	op := coreVar(kind)
	if op == nil {
		return vm.NIL, fmt.Errorf("composition: ent.core/%s is not defined", kind)
	}
	children, named, err := childStructure(branches...)
	if err != nil {
		return vm.NIL, err
	}
	args := make([]vm.Value, len(branches))
	for i, b := range branches {
		args[i] = graph.WrapGraph(b)
	}
	data := vm.EmptyPersistentMap.
		Assoc(vm.Keyword("children"), wrapNodes(children)).
		Assoc(vm.Keyword("nodes"), named).(*vm.PersistentMap)
	if opts != nil {
		for s := opts.Seq(); s != nil && s != vm.EmptyList; s = s.Next() {
			entry, ok := s.First().(vm.MapEntry)
			if !ok {
				return vm.NIL, fmt.Errorf("composition options contain a non-entry")
			}
			data = data.Assoc(entry.Key, entry.Value).(*vm.PersistentMap)
		}
	}
	node := graph.NewNode(op, vm.NewArrayVector(args))
	node.Data = data
	return graph.WrapNode(node), nil
}

// composeOptions validates a composition options map, accepting only
// :continue-on-error. A nil value yields nil.
func composeOptions(v vm.Value) (*vm.PersistentMap, error) {
	if v == nil || v == vm.NIL {
		return nil, nil
	}
	m, ok := v.(*vm.PersistentMap)
	if !ok {
		return nil, fmt.Errorf("composition options are %s, want a map", argType(v))
	}
	for s := m.Seq(); s != nil && s != vm.EmptyList; s = s.Next() {
		entry, ok := s.First().(vm.MapEntry)
		if !ok {
			return nil, fmt.Errorf("composition options contain a non-entry")
		}
		key, ok := entry.Key.(vm.Keyword)
		if !ok || key != vm.Keyword("continue-on-error") {
			return nil, fmt.Errorf("composition options: unknown key %s", entry.Key)
		}
		if _, ok := entry.Value.(vm.Boolean); !ok {
			return nil, fmt.Errorf("composition options: :continue-on-error is %s, want a boolean", argType(entry.Value))
		}
	}
	return m, nil
}

// evalBranches evaluates each component thunk in its own nested load context and
// coerces the result to a component graph. Empty components are skipped.
func evalBranches(thunks []vm.Value) ([]*graph.Graph, error) {
	state := activeLoad.Load()
	if state == nil {
		return nil, fmt.Errorf("composition: no load is active")
	}
	var out []*graph.Graph
	for i, t := range thunks {
		f, ok := t.(vm.Fn)
		if !ok {
			return nil, fmt.Errorf("composition component %d is %s, want a function", i, argType(t))
		}
		sub := graph.New()
		var comp *graph.Graph
		err := WithNestedLoadContext(sub, state.baseDir, func() error {
			result, err := f.Invoke(nil)
			if err != nil {
				return err
			}
			if sub.Len() > 0 {
				comp = sub
				return nil
			}
			deferred := isDeferredValue(result)
			g, err := coerceComponent(result)
			if err != nil {
				return err
			}
			if deferred && sub.Len() > 0 {
				return fmt.Errorf("lazy sequence branch created nodes during realization; force it inside the graph, e.g. (graph (doall (map exec commands)))")
			}
			comp = g
			return nil
		})
		if err != nil {
			return nil, err
		}
		if comp != nil && comp.Len() > 0 {
			out = append(out, comp)
		}
	}
	return out, nil
}

// composeGraphPrim implements ent.core/compose-graph*.
func composeGraphPrim(vs []vm.Value) (vm.Value, error) {
	if len(vs) != 2 {
		return vm.NIL, fmt.Errorf("compose-graph*: expected 2 arguments, got %d", len(vs))
	}
	opts, err := composeOptions(vs[0])
	if err != nil {
		return vm.NIL, err
	}
	thunks, err := seqValues(vs[1])
	if err != nil {
		return vm.NIL, fmt.Errorf("compose-graph*: components: %w", err)
	}
	branches, err := evalBranches(thunks)
	if err != nil {
		return vm.NIL, err
	}
	if len(branches) == 0 {
		return graph.WrapGraph(graph.New()), nil
	}
	if len(branches) == 1 {
		return componentValue(branches[0]), nil
	}
	return compositionNode("graph", branches, opts)
}

// composeParallelPrim implements ent.core/compose-parallel*. A multi-component
// parallel is a node, so it is appended to the active graph (like other node
// constructors) and returned; a single component collapses to that component.
func composeParallelPrim(vs []vm.Value) (vm.Value, error) {
	if len(vs) != 1 {
		return vm.NIL, fmt.Errorf("compose-parallel*: expected 1 argument, got %d", len(vs))
	}
	thunks, err := seqValues(vs[0])
	if err != nil {
		return vm.NIL, fmt.Errorf("compose-parallel*: components: %w", err)
	}
	branches, err := evalBranches(thunks)
	if err != nil {
		return vm.NIL, err
	}
	if len(branches) == 0 {
		return graph.WrapGraph(graph.New()), nil
	}
	if len(branches) == 1 {
		return componentValue(branches[0]), nil
	}
	v, err := compositionNode("parallel", branches, nil)
	if err != nil {
		return vm.NIL, err
	}
	node, _ := graph.UnwrapNode(v)
	state := activeLoad.Load()
	if state == nil || state.graph == nil {
		return vm.NIL, fmt.Errorf("compose-parallel*: no load is active")
	}
	registered, err := state.graph.AppendWithData(node, node.Data)
	if err != nil {
		return vm.NIL, err
	}
	return graph.WrapNode(registered), nil
}

// composeTestSuitePrim implements ent.core/compose-test-suite*: it builds a
// suite driver node over the coerced case components and appends it to the
// active graph. An empty suite is a no-op; a single case stays a suite node.
func composeTestSuitePrim(vs []vm.Value) (vm.Value, error) {
	if len(vs) != 1 {
		return vm.NIL, fmt.Errorf("compose-test-suite*: expected 1 argument, got %d", len(vs))
	}
	thunks, err := seqValues(vs[0])
	if err != nil {
		return vm.NIL, fmt.Errorf("compose-test-suite*: cases: %w", err)
	}
	branches, err := evalBranches(thunks)
	if err != nil {
		return vm.NIL, err
	}
	if len(branches) == 0 {
		return vm.NIL, nil
	}
	op := TestSuiteVar()
	if op == nil {
		return vm.NIL, fmt.Errorf("compose-test-suite*: ent.core/test-suite-op is not defined")
	}
	children, named, err := childStructure(branches...)
	if err != nil {
		return vm.NIL, err
	}
	args := make([]vm.Value, len(branches))
	for i, b := range branches {
		args[i] = graph.WrapGraph(b)
	}
	data := vm.EmptyPersistentMap.
		Assoc(vm.Keyword("children"), wrapNodes(children)).
		Assoc(vm.Keyword("nodes"), named).(*vm.PersistentMap)
	node := graph.NewNode(op, vm.NewArrayVector(args))
	state := activeLoad.Load()
	if state == nil || state.graph == nil {
		return vm.NIL, fmt.Errorf("compose-test-suite*: no load is active")
	}
	registered, err := state.graph.AppendWithData(node, data)
	if err != nil {
		return vm.NIL, err
	}
	return graph.WrapNode(registered), nil
}

// runBranchesPrim implements ent.core/run-branches*: (run-branches* ctx node
// branches continue-on-error). It runs each component graph against ctx in
// order. Fail-fast returns the first error; continue-on-error aggregates
// ordinary node failures into the result map but still aborts on a genuine
// infrastructure error. It never reports directly: the calling node's
// :status/:result are reported by the engine after the handler returns.
func runBranchesPrim(vs []vm.Value) (vm.Value, error) {
	if len(vs) != 4 {
		return vm.NIL, fmt.Errorf("run-branches*: expected 4 arguments, got %d", len(vs))
	}
	ctx, ok := UnwrapContext(vs[0])
	if !ok {
		return vm.NIL, fmt.Errorf("run-branches*: first argument is %s, want an execution context", argType(vs[0]))
	}
	branches, err := graphList(vs[2], "run-branches*")
	if err != nil {
		return vm.NIL, err
	}
	continueOnError := vs[3] == vm.TRUE

	for _, b := range branches {
		if err := ctx.RunSubGraph(b); err != nil {
			if !continueOnError || !errors.Is(err, ErrNodeFailed) {
				return vm.NIL, err
			}
		}
	}
	children, failed := childrenResult(ctx, branches)
	status := vm.Keyword("ok")
	if failed {
		status = vm.Keyword("failed")
	}
	return vm.NewPersistentMap([]vm.Value{
		vm.Keyword("status"), status,
		vm.Keyword("children"), children,
	}), nil
}

// runParallelPrim implements ent.core/run-parallel*: (run-parallel* ctx node
// branches). It runs every branch concurrently via the engine and returns the
// aggregate result map.
func runParallelPrim(vs []vm.Value) (vm.Value, error) {
	if len(vs) != 3 {
		return vm.NIL, fmt.Errorf("run-parallel*: expected 3 arguments, got %d", len(vs))
	}
	ctx, ok := UnwrapContext(vs[0])
	if !ok {
		return vm.NIL, fmt.Errorf("run-parallel*: first argument is %s, want an execution context", argType(vs[0]))
	}
	node, ok := graph.UnwrapNode(vs[1])
	if !ok {
		return vm.NIL, fmt.Errorf("run-parallel*: second argument is %s, want an ent.node", argType(vs[1]))
	}
	branches, err := graphList(vs[2], "run-parallel*")
	if err != nil {
		return vm.NIL, err
	}
	if _, err := ctx.RunParallel(node, branches); err != nil {
		return vm.NIL, err
	}
	children, failed := childrenResult(ctx, branches)
	status := vm.Keyword("ok")
	if failed {
		status = vm.Keyword("failed")
	}
	return vm.NewPersistentMap([]vm.Value{
		vm.Keyword("status"), status,
		vm.Keyword("children"), children,
	}), nil
}

// runTestSuitePrim implements ent.core/run-test-suite*: (run-test-suite* ctx node
// branches). It runs the case graphs concurrently in permissive mode, collects
// every check, rejects vacuous cases, and returns the aggregate result map.
func runTestSuitePrim(vs []vm.Value) (vm.Value, error) {
	if len(vs) != 3 {
		return vm.NIL, fmt.Errorf("run-test-suite*: expected 3 arguments, got %d", len(vs))
	}
	ctx, ok := UnwrapContext(vs[0])
	if !ok {
		return vm.NIL, fmt.Errorf("run-test-suite*: first argument is %s, want an execution context", argType(vs[0]))
	}
	node, ok := graph.UnwrapNode(vs[1])
	if !ok {
		return vm.NIL, fmt.Errorf("run-test-suite*: second argument is %s, want an ent.node", argType(vs[1]))
	}
	branches, err := graphList(vs[2], "run-test-suite*")
	if err != nil {
		return vm.NIL, err
	}
	outcomes, err := ctx.RunTestSuite(node, branches)
	if err != nil {
		return vm.NIL, err
	}

	seen := make(map[*graph.Graph]bool)
	children := make([]vm.Value, 0, len(branches))
	failures := make([]vm.Value, 0)
	failed := false
	for i, b := range branches {
		name := branchName(b, i)
		var checks []vm.Value
		collectChecks(ctx, b, seen, &checks)
		caseFailed := false
		if len(checks) == 0 {
			caseFailed = true
			failures = append(failures, failureEntry(name, "test case contains no checks"))
		}
		for _, c := range checks {
			if !checkPassed(c) {
				caseFailed = true
				failures = append(failures, failureEntry(name, checkMessage(c)))
			}
		}
		if i < len(outcomes) && outcomes[i].Status != "ok" {
			caseFailed = true
		}
		if caseFailed {
			failed = true
		}
		status := vm.Keyword("ok")
		if caseFailed {
			status = vm.Keyword("failed")
		}
		children = append(children, vm.NewPersistentMap([]vm.Value{
			vm.Keyword("name"), vm.String(name),
			vm.Keyword("status"), status,
			vm.Keyword("result"), vm.NewPersistentMap([]vm.Value{
				vm.Keyword("checks"), vm.NewArrayVector(checks),
			}),
		}))
	}

	status := vm.Keyword("ok")
	if failed {
		status = vm.Keyword("failed")
	}
	return vm.NewPersistentMap([]vm.Value{
		vm.Keyword("status"), status,
		vm.Keyword("children"), vm.NewArrayVector(children),
		vm.Keyword("failures"), vm.NewArrayVector(failures),
	}), nil
}

// branchName picks a deterministic case name: the component graph's name, a
// single child node's name (for file nodes), or case-<i>.
func branchName(b *graph.Graph, i int) string {
	if b != nil {
		if n := b.Name(); n != "" {
			return n
		}
		if b.Len() == 1 && b.Nodes()[0].Name != "" {
			return b.Nodes()[0].Name
		}
	}
	return fmt.Sprintf("case-%d", i)
}

// collectChecks recursively collects the runtime outcome of every
// ent.core/check-node reachable from g through composition/container args.
func collectChecks(ctx ExecContext, g *graph.Graph, seen map[*graph.Graph]bool, out *[]vm.Value) {
	if g == nil || seen[g] {
		return
	}
	seen[g] = true
	checkOp := coreVar("check-node")
	for _, n := range g.Nodes() {
		if checkOp != nil && n.Op == checkOp {
			data, _ := ctx.LookupNodeData(n)
			passed := false
			message := ""
			if data != nil {
				if res, ok := data.ValueAt(vm.Keyword("result")).(*vm.PersistentMap); ok && res != nil {
					if b, ok := res.ValueAt(vm.Keyword("passed")).(vm.Boolean); ok {
						passed = bool(b)
					}
					if m, ok := res.ValueAt(vm.Keyword("message")).(vm.String); ok {
						message = string(m)
					}
				}
			}
			*out = append(*out, vm.NewPersistentMap([]vm.Value{
				vm.Keyword("message"), vm.String(message),
				vm.Keyword("passed"), vm.Boolean(passed),
			}))
			continue
		}
		for _, a := range n.Args {
			collectChecksValue(ctx, a, seen, out)
		}
	}
}

// collectChecksValue descends into ent.graph args and vectors of ent.graphs.
func collectChecksValue(ctx ExecContext, v vm.Value, seen map[*graph.Graph]bool, out *[]vm.Value) {
	if g, ok := graph.UnwrapGraph(v); ok {
		collectChecks(ctx, g, seen, out)
		return
	}
	elems, err := seqValues(v)
	if err != nil {
		return
	}
	for _, e := range elems {
		if g, ok := graph.UnwrapGraph(e); ok {
			collectChecks(ctx, g, seen, out)
		}
	}
}

func checkPassed(check vm.Value) bool {
	m, ok := check.(*vm.PersistentMap)
	if !ok || m == nil {
		return false
	}
	b, _ := m.ValueAt(vm.Keyword("passed")).(vm.Boolean)
	return bool(b)
}

func checkMessage(check vm.Value) string {
	m, ok := check.(*vm.PersistentMap)
	if !ok || m == nil {
		return ""
	}
	if s, ok := m.ValueAt(vm.Keyword("message")).(vm.String); ok {
		return string(s)
	}
	return ""
}

func failureEntry(name, message string) vm.Value {
	return vm.NewPersistentMap([]vm.Value{
		vm.Keyword("name"), vm.String(name),
		vm.Keyword("message"), vm.String(message),
	})
}

// graphList materializes a sequential collection of ent.graph values.
func graphList(v vm.Value, who string) ([]*graph.Graph, error) {
	elems, err := seqValues(v)
	if err != nil {
		return nil, fmt.Errorf("%s: branches: %w", who, err)
	}
	out := make([]*graph.Graph, 0, len(elems))
	for i, e := range elems {
		g, ok := graph.UnwrapGraph(e)
		if !ok {
			return nil, fmt.Errorf("%s: branch %d is %s, want an ent.graph", who, i, argType(e))
		}
		out = append(out, g)
	}
	return out, nil
}

// childrenResult builds the ordered :children outcome vector for the given
// component graphs from the current context's node snapshots.
func childrenResult(ctx ExecContext, branches []*graph.Graph) (vm.Value, bool) {
	out := make([]vm.Value, 0)
	failed := false
	for _, b := range branches {
		if b == nil {
			continue
		}
		for _, n := range b.Nodes() {
			data, _ := ctx.LookupNodeData(n)
			status := nodeStatusKeyword(data)
			if status == vm.Keyword("failed") {
				failed = true
			}
			kvs := []vm.Value{vm.Keyword("status"), status}
			if n.Name != "" {
				kvs = append(kvs, vm.Keyword("name"), vm.String(n.Name))
			}
			if result := nodeResultValue(data); result != nil {
				kvs = append(kvs, vm.Keyword("result"), result)
			}
			out = append(out, vm.NewPersistentMap(kvs))
		}
	}
	return vm.NewArrayVector(out), failed
}

// nodeStatusKeyword reads a node snapshot's reserved :status, defaulting to
// :ok.
func nodeStatusKeyword(data *vm.PersistentMap) vm.Value {
	if data != nil {
		if kw, ok := data.ValueAt(vm.Keyword("status")).(vm.Keyword); ok && kw == vm.Keyword("failed") {
			return vm.Keyword("failed")
		}
	}
	return vm.Keyword("ok")
}

// nodeResultValue reads a node snapshot's :result, or nil.
func nodeResultValue(data *vm.PersistentMap) vm.Value {
	if data == nil {
		return nil
	}
	v := data.ValueAt(vm.Keyword("result"))
	if v == nil || v == vm.NIL {
		return nil
	}
	return v
}
