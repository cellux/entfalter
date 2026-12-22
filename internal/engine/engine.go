// Package engine drives a node graph over an executor session.
package engine

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"

	"github.com/nooga/let-go/pkg/vm"

	"ent/internal/core"
	"ent/internal/graph"
	"ent/internal/protocol"
	"ent/internal/python"
	"ent/internal/remote"
)

// ErrNodeFailed signals that a failing node response was reported and the run
// must stop with a nonzero exit status. The caller must not print another error
// for it. It is the exact sentinel defined in internal/core, so core-side
// cleanup logic and engine callers share one value.
var ErrNodeFailed = core.ErrNodeFailed

// ErrDeferredBoundaryValue signals that a lazy value (*vm.LazySeq or *vm.Delay)
// would cross a node execution boundary. It is the exact sentinel defined in
// internal/core, so errors.Is is compatible across both packages.
var ErrDeferredBoundaryValue = core.ErrDeferredBoundaryValue

// Session is the subset of an executor session used by the engine. It is an
// interface so the protocol logic can be exercised without a live transport.
type Session interface {
	Send(protocol.Request) error
	Receive() ([]byte, error)
	Close() error
}

// SessionFactory opens one session for an Ent invocation. The engine is
// host-independent: SSH, local, and future Docker sessions all implement it.
type SessionFactory func() (Session, error)

// Reporter receives each validated node response as the graph executes. It is
// deliberately narrower than the transport: CLI, load, bootstrap, and close
// failures stay Go errors printed by main, while everything a node reports
// about itself flows through here.
type Reporter interface {
	// NodeResponse is called once per node response before the engine decides
	// whether to fail fast. Returning an error aborts execution immediately.
	NodeResponse(node *graph.Node, resp protocol.Response, raw []byte) error
	// NodeResult reports a controller-side command result (for example the
	// completion record emitted by run).
	NodeResult(node *graph.Node, result any) error
	// WithTarget returns a Reporter that attributes everything it reports to
	// target. A nested WithTarget replaces the current target.
	WithTarget(target *protocol.NodeRef) Reporter
}

// defaultOutput is the destination DefaultReporter writes to. It is a variable
// so tests can redirect the nil-Reporter fallback away from real os.Stdout.
var defaultOutput io.Writer = os.Stdout

// jsonlReporter writes each node response line to w, optionally splicing a
// "target" field into it.
type jsonlReporter struct {
	w      io.Writer
	target *protocol.NodeRef
	// mu serializes concurrent writes so parallel branches can never interleave
	// partial JSONL lines. It is shared across WithTarget copies.
	mu *sync.Mutex
}

// NewJSONLReporter returns a Reporter that writes raw JSONL response lines to w
// unchanged. A nil w falls back to defaultOutput.
func NewJSONLReporter(w io.Writer) Reporter {
	if w == nil {
		w = defaultOutput
	}
	return jsonlReporter{w: w, mu: &sync.Mutex{}}
}

// DefaultReporter returns the standard JSONL reporter writing to defaultOutput
// (os.Stdout in normal operation).
func DefaultReporter() Reporter { return NewJSONLReporter(defaultOutput) }

func (r jsonlReporter) WithTarget(target *protocol.NodeRef) Reporter {
	return jsonlReporter{w: r.w, target: target, mu: r.mu}
}

func (r jsonlReporter) NodeResponse(_ *graph.Node, _ protocol.Response, raw []byte) error {
	if r.mu != nil {
		r.mu.Lock()
		defer r.mu.Unlock()
	}
	out := raw
	if r.target != nil {
		spliced, err := spliceTarget(raw, r.target)
		if err != nil {
			return err
		}
		out = spliced
	}
	if _, err := r.w.Write(out); err != nil {
		return fmt.Errorf("writing response: %w", err)
	}
	return nil
}

// resultRecord is the stable field order for a controller-side result line.
type resultRecord struct {
	Target *protocol.NodeRef `json:"target,omitempty"`
	Node   *protocol.NodeRef `json:"node"`
	Result any               `json:"result"`
}

func (r jsonlReporter) NodeResult(node *graph.Node, result any) error {
	if r.mu != nil {
		r.mu.Lock()
		defer r.mu.Unlock()
	}
	rec := resultRecord{
		Node:   &protocol.NodeRef{ID: node.ID, Name: node.Name},
		Result: result,
	}
	if r.target != nil {
		rec.Target = r.target
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(rec); err != nil {
		return fmt.Errorf("encoding node result: %w", err)
	}
	if _, err := r.w.Write(buf.Bytes()); err != nil {
		return fmt.Errorf("writing result: %w", err)
	}
	return nil
}

// lockedReporter wraps any Reporter in a shared mutex so that concurrent
// parallel branches cannot race a lock-free custom Reporter's internal state.
// WithTarget returns a view sharing the same mutex.
type lockedReporter struct {
	inner Reporter
	mu    *sync.Mutex
}

// newLockedReporter wraps r, short-circuiting if it is already locked so nested
// parallel calls never stack redundant locks.
func newLockedReporter(r Reporter) Reporter {
	if _, ok := r.(*lockedReporter); ok {
		return r
	}
	return &lockedReporter{inner: r, mu: &sync.Mutex{}}
}

func (r *lockedReporter) NodeResponse(node *graph.Node, resp protocol.Response, raw []byte) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.inner.NodeResponse(node, resp, raw)
}

func (r *lockedReporter) NodeResult(node *graph.Node, result any) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.inner.NodeResult(node, result)
}

func (r *lockedReporter) WithTarget(target *protocol.NodeRef) Reporter {
	r.mu.Lock()
	defer r.mu.Unlock()
	return &lockedReporter{inner: r.inner.WithTarget(target), mu: r.mu}
}

// spliceTarget inserts `"target":<json>,` immediately after the leading `{` of
// a JSONL object, preserving every original byte after that point. The target
// object is marshaled with HTML escaping disabled.
func spliceTarget(raw []byte, target *protocol.NodeRef) ([]byte, error) {
	body := raw
	hadNewline := false
	if len(body) > 0 && body[len(body)-1] == '\n' {
		hadNewline = true
		body = body[:len(body)-1]
	}
	open := bytes.IndexByte(body, '{')
	if open < 0 {
		return nil, fmt.Errorf("cannot attribute a non-object response to a target: %q", strings.TrimSpace(string(raw)))
	}

	var tb bytes.Buffer
	enc := json.NewEncoder(&tb)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(target); err != nil {
		return nil, fmt.Errorf("encoding target: %w", err)
	}
	targetJSON := bytes.TrimRight(tb.Bytes(), "\n")

	out := make([]byte, 0, len(body)+len(targetJSON)+10)
	out = append(out, body[:open+1]...)
	out = append(out, `"target":`...)
	out = append(out, targetJSON...)
	out = append(out, ',')
	out = append(out, body[open+1:]...)
	if hadNewline {
		out = append(out, '\n')
	}
	return out, nil
}

// Run lazily opens a session via open and executes the graph in order. The
// session is only opened when a node actually performs an RPC or installs an
// operator. If it was opened, it is always closed; a close failure fails an
// otherwise successful run but never replaces an earlier execution error.
func Run(open SessionFactory, g *graph.Graph, reporter Reporter) error {
	ctx := newExecContext(open, nil, reporter)
	runErr := ctx.run(g)
	closeErr := ctx.close()
	if runErr != nil {
		return runErr
	}
	return closeErr
}

// Execute runs the graph using an already-connected session. The session is
// bootstrapped lazily on the first RPC or operator installation and is never
// closed here; the caller owns it.
func Execute(s Session, g *graph.Graph, reporter Reporter) error {
	if s == nil {
		return fmt.Errorf("engine: session is nil")
	}
	ctx := newExecContext(nil, s, reporter)
	return ctx.run(g)
}

func newExecContext(open SessionFactory, s Session, reporter Reporter) *execContext {
	if reporter == nil {
		reporter = DefaultReporter()
	}
	return &execContext{
		open:      open,
		session:   s,
		reporter:  reporter,
		loadedOps: make(map[string]bool),
		targets:   make(map[*graph.Node]core.Target),
		nodeState: make(map[*graph.Node]*vm.PersistentMap),
	}
}

// execContext carries one run's transport, reporter, request counter, installed
// operators, and registered targets. It implements core.ExecContext, so node
// operators drive all execution through the opaque context handed to
// ent.core/run-node methods.
type execContext struct {
	open      SessionFactory
	session   Session
	reporter  Reporter
	requestID int
	loadedOps map[string]bool
	targets   map[*graph.Node]core.Target
	// nodeState holds each node's latest runtime snapshot, keyed by the
	// canonical *graph.Node pointer. It lives on the context (never on the
	// immutable Graph), so repeated runs of the same sub-graph stay isolated.
	nodeState map[*graph.Node]*vm.PersistentMap
	// parentTargets and parentNodeState are read-only snapshots inherited by a
	// parallel branch context so it can see targets and node data registered
	// before the parallel node. Writes always go to the branch-local maps.
	parentTargets   map[*graph.Node]core.Target
	parentNodeState map[*graph.Node]*vm.PersistentMap
}

// run dispatches each node through ent.core/run-node strictly one at a time.
func (c *execContext) run(g *graph.Graph) error {
	if g == nil {
		return fmt.Errorf("engine: graph is nil")
	}
	for _, node := range g.Nodes() {
		if err := core.RunNode(c, node); err != nil {
			return err
		}
	}
	return nil
}

// ensureSession opens the session at most once. It does not happen until a
// node actually needs the transport; there is no bootstrap round-trip, every
// Python operator is installed lazily by py-rpc.
func (c *execContext) ensureSession() error {
	if c.session == nil {
		if c.open == nil {
			return fmt.Errorf("engine: no session factory")
		}
		s, err := c.open()
		if err != nil {
			return err
		}
		c.session = s
	}
	return nil
}

// close closes the session if one was opened.
func (c *execContext) close() error {
	if c.session == nil {
		return nil
	}
	return c.session.Close()
}

// RPC performs one node exchange: build the request, (lazily) open and
// bootstrap the session, send the request, validate the response, report it,
// fail fast on a node-level error or nonzero status, and otherwise return the
// decoded result to Lisp.
func (c *execContext) RPC(node *graph.Node, op string, args []vm.Value) (vm.Value, error) {
	next := c.requestID + 1
	req, err := protocol.NodeRequest(next, node, op, args...)
	if err != nil {
		return vm.NIL, err
	}
	c.requestID = next

	if err := c.ensureSession(); err != nil {
		return vm.NIL, err
	}
	if err := c.session.Send(req); err != nil {
		return vm.NIL, err
	}
	line, err := c.session.Receive()
	if err != nil {
		return vm.NIL, err
	}
	resp, err := decode(line)
	if err != nil {
		return vm.NIL, err
	}
	if resp.RequestID != next {
		return vm.NIL, fmt.Errorf("response request_id %d does not match request %d", resp.RequestID, next)
	}
	if resp.Error == nil && resp.Result == nil {
		return vm.NIL, fmt.Errorf("node %d response has neither result nor error", node.ID)
	}
	if err := c.reporter.NodeResponse(node, resp, line); err != nil {
		return vm.NIL, fmt.Errorf("reporting node %d response: %w", node.ID, err)
	}
	if resp.Error != nil {
		return vm.NIL, ErrNodeFailed
	}
	if status, ok := protocol.ResponseStatus(resp); ok && status != 0 {
		return vm.NIL, ErrNodeFailed
	}
	val, err := protocol.DecodeValue(resp.Result)
	if err != nil {
		return vm.NIL, fmt.Errorf("decoding node %d result: %w", node.ID, err)
	}
	return val, nil
}

// HasPythonOp reports whether name was already installed in this session, so
// py-rpc can skip transpilation and re-installation entirely.
func (c *execContext) HasPythonOp(name string) bool {
	return c.loadedOps[name]
}

// EnsurePythonOp installs a named Python operator into the session exactly
// once. The installation ack is internal and is never forwarded to the
// Reporter.
func (c *execContext) EnsurePythonOp(name, source string) error {
	if c.loadedOps[name] {
		return nil
	}
	if err := c.ensureSession(); err != nil {
		return err
	}
	c.requestID++
	id := c.requestID
	if err := c.session.Send(protocol.EvalRequest(id, source)); err != nil {
		return err
	}
	line, err := c.session.Receive()
	if err != nil {
		return err
	}
	resp, err := decode(line)
	if err != nil {
		return err
	}
	if resp.RequestID != id {
		return fmt.Errorf("installing python operator %q: response request_id %d does not match request %d", name, resp.RequestID, id)
	}
	if resp.Error != nil {
		return fmt.Errorf("installing python operator %q: %s", name, resp.Error)
	}
	c.loadedOps[name] = true
	return nil
}

// ReportNode reports a controller-side result attributed to node.
func (c *execContext) ReportNode(node *graph.Node, result any) error {
	return c.reporter.NodeResult(node, result)
}

// RunSubGraph executes each node of subGraph against this same context,
// reusing its session, installed operators, request counter, targets, and
// reporter.
func (c *execContext) RunSubGraph(subGraph *graph.Graph) error {
	if subGraph == nil {
		return fmt.Errorf("engine: sub-graph is nil")
	}
	for _, node := range subGraph.Nodes() {
		if err := core.RunNode(c, node); err != nil {
			return err
		}
	}
	return nil
}

// RegisterTarget records the SSH target for a target node.
func (c *execContext) RegisterTarget(node *graph.Node, target core.Target) {
	c.targets[node] = target
}

// LookupTarget returns the SSH target registered for node, falling back to the
// read-only parent snapshot inherited by a parallel branch context.
func (c *execContext) LookupTarget(node *graph.Node) (core.Target, bool) {
	if target, ok := c.targets[node]; ok {
		return target, true
	}
	target, ok := c.parentTargets[node]
	return target, ok
}

// SetNodeData records node's latest runtime data snapshot on this run's
// context. A nil map becomes an empty override so it never falls back to the
// node's load-time Data. The data is validated before nodeState changes, so a
// rejected update leaves the previous snapshot intact.
func (c *execContext) SetNodeData(node *graph.Node, data *vm.PersistentMap) error {
	if node == nil {
		return nil
	}
	if data == nil {
		data = vm.EmptyPersistentMap
	}
	if err := core.ValidateBoundaryValue(data, "node.data"); err != nil {
		return err
	}
	c.nodeState[node] = data
	return nil
}

// LookupNodeData returns node's runtime data snapshot, if one is recorded,
// falling back to the read-only parent snapshot inherited by a parallel branch
// context.
func (c *execContext) LookupNodeData(node *graph.Node) (*vm.PersistentMap, bool) {
	if node == nil {
		return nil, false
	}
	if data, ok := c.nodeState[node]; ok {
		return data, true
	}
	data, ok := c.parentNodeState[node]
	return data, ok
}

// RunOnTarget runs subGraph over SSH against one target, attributing every
// inner response to the target node. The session is opened lazily on the first
// inner RPC and closed afterwards.
func (c *execContext) RunOnTarget(targetNode *graph.Node, target core.Target, subGraph *graph.Graph) error {
	child := c.reporter.WithTarget(&protocol.NodeRef{ID: targetNode.ID, Name: targetNode.Name})
	factory := func() (Session, error) { return openTargetSession(target) }
	return Run(factory, subGraph, child)
}

// RunParallel executes every branch graph concurrently in an isolated child
// context, waits for all branches to finish (so a sibling's with-cleanup always
// runs), merges branch-local target and node-data writes back, reports a
// deterministic summary, and applies the parallel error-precedence rule.
func (c *execContext) RunParallel(node *graph.Node, branches []*graph.Graph) ([]core.BranchOutcome, error) {
	if len(branches) == 0 {
		return nil, fmt.Errorf("engine: parallel requires at least one branch")
	}
	for i, b := range branches {
		if b == nil {
			return nil, fmt.Errorf("engine: parallel branch %d is nil", i)
		}
	}

	locked := newLockedReporter(c.reporter)

	// Flattened read-only snapshots: inherited ancestors plus this context's own
	// state, so a nested parallel sees every ancestor too.
	snapTargets := make(map[*graph.Node]core.Target, len(c.parentTargets)+len(c.targets))
	for n, t := range c.parentTargets {
		snapTargets[n] = t
	}
	for n, t := range c.targets {
		snapTargets[n] = t
	}
	snapNodeState := make(map[*graph.Node]*vm.PersistentMap, len(c.parentNodeState)+len(c.nodeState))
	for n, d := range c.parentNodeState {
		snapNodeState[n] = d
	}
	for n, d := range c.nodeState {
		snapNodeState[n] = d
	}

	outcomes := make([]core.BranchOutcome, len(branches))
	children := make([]*execContext, len(branches))
	var wg sync.WaitGroup
	for i, branch := range branches {
		wg.Add(1)
		go func(i int, branch *graph.Graph) {
			defer wg.Done()
			name := branch.Name()
			if name == "" {
				name = fmt.Sprintf("branch-%d", i)
			}
			child := newExecContext(c.open, nil, locked)
			child.parentTargets = snapTargets
			child.parentNodeState = snapNodeState
			runErr := child.run(branch)
			closeErr := child.close()
			err := runErr
			if err == nil {
				err = closeErr
			}
			children[i] = child
			status := "ok"
			if err != nil {
				status = "failed"
			}
			outcomes[i] = core.BranchOutcome{Index: i, Name: name, Status: status, Err: err}
		}(i, branch)
	}
	wg.Wait()

	mergeParallelState(c, children)

	summary := make([]map[string]any, len(outcomes))
	overallStatus := 0
	for i, o := range outcomes {
		entry := map[string]any{"index": i, "name": o.Name, "status": o.Status}
		// Exact sentinel check: a joined cleanup error that merely contains
		// ErrNodeFailed still carries a real error worth reporting.
		if o.Err != nil && o.Err != core.ErrNodeFailed {
			entry["error"] = o.Err.Error()
		}
		summary[i] = entry
		if o.Status != "ok" {
			overallStatus = 1
		}
	}
	if repErr := c.reporter.NodeResult(node, map[string]any{"branches": summary, "status": overallStatus}); repErr != nil {
		return outcomes, repErr
	}

	var nonNodeErrs []error
	failed := false
	allNodeFailures := true
	for _, o := range outcomes {
		if o.Err == nil {
			continue
		}
		failed = true
		if o.Err == core.ErrNodeFailed {
			continue
		}
		allNodeFailures = false
		// Exact-sentinel check above means errors.Is is only reachable for a
		// joined error that already emitted its failing line.
		if errors.Is(o.Err, core.ErrNodeFailed) {
			nonNodeErrs = append(nonNodeErrs, fmt.Errorf("parallel branch %q: %v", o.Name, o.Err))
		} else {
			nonNodeErrs = append(nonNodeErrs, fmt.Errorf("parallel branch %q: %w", o.Name, o.Err))
		}
	}
	if !failed {
		return outcomes, nil
	}
	if allNodeFailures {
		return outcomes, core.ErrNodeFailed
	}
	return outcomes, errors.Join(nonNodeErrs...)
}

// mergeParallelState copies branch-local writes back into the parent context
// after every branch has completed. A node written by more than one branch
// (only possible when the same unnamed graph was passed twice) is skipped, so
// the merge can never nondeterministically clobber one branch's state.
func mergeParallelState(parent *execContext, children []*execContext) {
	targetWriters := make(map[*graph.Node]int)
	stateWriters := make(map[*graph.Node]int)
	for _, child := range children {
		if child == nil {
			continue
		}
		for n := range child.targets {
			targetWriters[n]++
		}
		for n := range child.nodeState {
			stateWriters[n]++
		}
	}
	for _, child := range children {
		if child == nil {
			continue
		}
		for n, t := range child.targets {
			if targetWriters[n] == 1 {
				parent.targets[n] = t
			}
		}
		for n, d := range child.nodeState {
			if stateWriters[n] == 1 {
				parent.nodeState[n] = d
			}
		}
	}
}

// targetSessionFactory opens a Session for one target. It is a seam so tests
// can run (run ...) end-to-end without spawning real ssh.
type targetSessionFactory func(core.Target) (Session, error)

var openTargetSession targetSessionFactory = defaultOpenTargetSession

func defaultOpenTargetSession(target core.Target) (Session, error) {
	return remote.StartWithOptions(remote.SSHOptions{
		Host:                  target.Host,
		Port:                  target.Port,
		User:                  target.User,
		IdentityFile:          target.IdentityFile,
		IgnoreConfig:          true,
		InsecureIgnoreHostKey: true,
		IdentitiesOnly:        true,
		BatchMode:             true,
		ConnectTimeout:        10,
	}, python.Stub())
}

// decode parses one raw JSONL line into a Response.
func decode(line []byte) (protocol.Response, error) {
	var resp protocol.Response
	trimmed := strings.TrimRight(string(line), "\n")
	if err := json.Unmarshal([]byte(trimmed), &resp); err != nil {
		return protocol.Response{}, fmt.Errorf("malformed response from executor: %w (line: %q)", err, trimmed)
	}
	return resp, nil
}

// compile-time assertions keep the interfaces in sync.
var (
	_ core.ExecContext = (*execContext)(nil)
	_ Reporter         = (*lockedReporter)(nil)
	_ Reporter         = jsonlReporter{}
)
