// Package engine drives a node graph over an executor session.
package engine

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
	"sync/atomic"
	"time"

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

// ErrTestFailed signals that a test suite completed with failures. The suite
// summary was already reported, so main exits nonzero without printing a
// second generic error.
var ErrTestFailed = core.ErrTestFailed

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

// NodeError is the Ent-facing error envelope reported for a failed node. It
// is projected to the keys :type, :message, and optional :details at the Ent
// boundary.
type NodeError struct {
	Type    string `json:"type"`
	Message string `json:"message"`
	Details any    `json:"details,omitempty"`
}

// NodeOutcome is the structured post-execution outcome of one node. Status is
// the framework status "ok" or "failed"; Result is the node's :result body;
// Error is set for execution errors and for promoted domain failures.
type NodeOutcome struct {
	Status string
	Result any
	Error  *NodeError
}

// Reporter receives one structured post-execution outcome per executed node.
// It is deliberately narrower than the transport: CLI, load, bootstrap, and
// close failures stay Go errors printed by main, while everything a node
// reports about itself flows through here. Raw executor responses are internal
// protocol details and are never exposed.
type Reporter interface {
	// NodeOutcome is called once per node after its handler completes, before
	// the engine decides whether to fail fast. Returning an error aborts
	// execution immediately.
	NodeOutcome(node *graph.Node, outcome NodeOutcome) error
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

// outcomeRecord is the stable field order for a structured outcome line.
type outcomeRecord struct {
	Target *protocol.NodeRef `json:"target,omitempty"`
	Node   *protocol.NodeRef `json:"node"`
	Status string            `json:"status"`
	Result any               `json:"result,omitempty"`
	Error  *NodeError        `json:"error,omitempty"`
}

func (r jsonlReporter) NodeOutcome(node *graph.Node, outcome NodeOutcome) error {
	if r.mu != nil {
		r.mu.Lock()
		defer r.mu.Unlock()
	}
	rec := outcomeRecord{
		Node:   &protocol.NodeRef{ID: node.ID, Name: node.Name},
		Status: outcome.Status,
		Error:  outcome.Error,
	}
	if outcome.Result != nil {
		projected, err := ProjectValue(outcome.Result)
		if err != nil {
			return fmt.Errorf("projecting node %d result: %w", node.ID, err)
		}
		rec.Result = projected
	}
	if r.target != nil {
		rec.Target = r.target
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(rec); err != nil {
		return fmt.Errorf("encoding node outcome: %w", err)
	}
	if _, err := r.w.Write(buf.Bytes()); err != nil {
		return fmt.Errorf("writing outcome: %w", err)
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

func (r *lockedReporter) NodeOutcome(node *graph.Node, outcome NodeOutcome) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.inner.NodeOutcome(node, outcome)
}

func (r *lockedReporter) WithTarget(target *protocol.NodeRef) Reporter {
	r.mu.Lock()
	defer r.mu.Unlock()
	return &lockedReporter{inner: r.inner.WithTarget(target), mu: r.mu}
}

// RunOptions configures one engine run. The zero value selects the local
// execution domain, the default per-domain concurrency limit, and the real
// controller clock.
type RunOptions struct {
	// Domain is the execution domain of the root session (for example an SSH
	// endpoint identity). Empty selects the shared local domain.
	Domain string
	// MaxConcurrency is the number of active leaves allowed per execution
	// domain. Zero or negative selects DefaultMaxConcurrency.
	MaxConcurrency int
	// Target optionally attributes the root execution to a target identity.
	Target *protocol.NodeRef
	// Clock overrides the controller clock; nil uses time.Now.
	Clock func() time.Time
}

// Run lazily opens a session via open and executes the graph in order. The
// session is only opened when a node actually performs an RPC or installs an
// operator. If it was opened, it is always closed; a close failure fails an
// otherwise successful run but never replaces an earlier execution error.
func Run(open SessionFactory, g *graph.Graph, reporter Reporter) error {
	return RunWithOptions(open, g, reporter, RunOptions{})
}

// RunWithOptions is Run with an explicit execution domain and limits.
func RunWithOptions(open SessionFactory, g *graph.Graph, reporter Reporter, opts RunOptions) error {
	ctx := newExecContext(open, nil, reporter)
	ctx.applyOptions(opts)
	runErr := ctx.run(g)
	flushErr := ctx.flush()
	closeErr := ctx.close()
	if runErr != nil {
		return runErr
	}
	if flushErr != nil {
		return flushErr
	}
	return closeErr
}

// Execute runs the graph using an already-connected session. The session is
// bootstrapped lazily on the first RPC or operator installation and is never
// closed here; the caller owns it.
func Execute(s Session, g *graph.Graph, reporter Reporter) error {
	return ExecuteWithOptions(s, g, reporter, RunOptions{})
}

// ExecuteWithOptions is Execute with an explicit execution domain.
func ExecuteWithOptions(s Session, g *graph.Graph, reporter Reporter, opts RunOptions) error {
	if s == nil {
		return fmt.Errorf("engine: session is nil")
	}
	ctx := newExecContext(nil, s, reporter)
	ctx.applyOptions(opts)
	runErr := ctx.run(g)
	flushErr := ctx.flush()
	if runErr != nil {
		return runErr
	}
	return flushErr
}

func newExecContext(open SessionFactory, s Session, reporter Reporter) *execContext {
	if reporter == nil {
		reporter = DefaultReporter()
	}
	ctx := &execContext{
		open:      open,
		session:   s,
		reporter:  reporter,
		loadedOps: make(map[string]bool),
		nodeState: make(map[*graph.Node]*vm.PersistentMap),
		domain:    "local",
		limiter:   newDomainLimiter(DefaultMaxConcurrency),
		eventSeq:  new(int64),
		emitMu:    new(sync.Mutex),
		now:       time.Now,
	}
	if sink, ok := reporter.(EventSink); ok {
		ctx.sink = sink
	}
	return ctx
}

// applyOptions installs the root run options, replacing the freshly created
// defaults where supplied.
func (c *execContext) applyOptions(opts RunOptions) {
	if opts.Domain != "" {
		c.domain = opts.Domain
	}
	if opts.MaxConcurrency > 0 {
		c.limiter = newDomainLimiter(opts.MaxConcurrency)
	}
	if opts.Target != nil {
		c.target = opts.Target
	}
	if opts.Clock != nil {
		c.now = opts.Clock
	}
}

// execContext carries one run's transport, reporter, request counter, installed
// operators, and runtime node data. It implements core.ExecContext, so node
// operators drive all execution through the opaque context handed to
// ent.core/run-node methods. Target descriptors are ordinary node data
// (:target), so there is no separate target table here.
type execContext struct {
	open      SessionFactory
	session   Session
	reporter  Reporter
	requestID int
	loadedOps map[string]bool
	// nodeState holds each node's latest runtime snapshot, keyed by the
	// canonical *graph.Node pointer. It lives on the context (never on the
	// immutable Graph), so repeated runs of the same sub-graph stay isolated.
	nodeState map[*graph.Node]*vm.PersistentMap
	// parentNodeState is a read-only snapshot inherited by a parallel/test
	// branch context so it can see node data recorded before the branch. Writes
	// always go to the branch-local map.
	parentNodeState map[*graph.Node]*vm.PersistentMap
	// permissive disables promotion of a domain :status :failed to an execution
	// error. test-suite enables it for its cases (and everything they nest), so
	// failed checks and intentional nonzero commands stay inspectable.
	permissive bool
	// sink receives normalized lifecycle/operation events. It is nil when the
	// reporter does not implement EventSink, in which case every node keeps the
	// legacy one-NodeOutcome-per-node behavior.
	sink EventSink
	// target attributes this context's execution to a target node, if any.
	target *protocol.NodeRef
	// domain is the execution domain used to acquire leaf permits.
	domain string
	// limiter bounds concurrently active leaves per domain; shared by every
	// child context of one run.
	limiter *domainLimiter
	// eventSeq assigns run-scoped monotonic event IDs; shared by children.
	eventSeq *int64
	// emitMu serializes event ID assignment with sink delivery so the raw
	// stream's IDs are in emission order even across concurrent branches.
	emitMu *sync.Mutex
	// now is the controller clock. Tests replace it with a deterministic clock.
	now func() time.Time
}

// run dispatches each node through ent.core/run-node strictly one at a time and
// reports each node's structured outcome.
func (c *execContext) run(g *graph.Graph) error {
	if g == nil {
		return fmt.Errorf("engine: graph is nil")
	}
	for _, node := range g.Nodes() {
		if err := c.execNode(node); err != nil {
			return err
		}
	}
	return nil
}

// execNode runs one node, captures its framework status and result body, and
// reports one structured outcome. A domain :status :failed is promoted to a
// NodeStatusFailed error (wrapped with ErrNodeFailed) under ordinary execution
// but only reported under permissive execution. An execution error is reported
// with a NodeExecutionError envelope. Either way, the outcome is reported once
// after the handler completes.
//
// Leaf nodes acquire a per-domain execution permit before they run and emit
// node-start/node-end events when the reporter implements EventSink. Structural
// nodes neither consume a permit nor appear in the lifecycle UI; they still
// report an ordinary outcome so raw/custom reporters retain it.
func (c *execContext) execNode(node *graph.Node) error {
	structural := core.IsStructuralNode(node)
	if !structural && c.limiter != nil {
		release := c.limiter.acquire(c.domain)
		defer release()
	}

	start := c.now()
	if c.sink != nil && !structural {
		c.emit(Event{
			Type:      protocol.EventNodeStart,
			Node:      node,
			Timestamp: start,
			Message:   c.renderNodeMessage(node, protocol.EventNodeStart, nil),
		})
	}

	runErr := core.RunNode(c, node)
	data, _ := c.LookupNodeData(node)
	result := nodeResult(data)
	duration := c.now().Sub(start)

	if runErr != nil {
		outcome := NodeOutcome{Status: statusFailed, Error: classifyError(runErr)}
		if repErr := c.reportOutcome(node, structural, outcome, duration); repErr != nil {
			return repErr
		}
		// Preserve the original error. A promoted domain failure already wraps
		// ErrNodeFailed (so main stays quiet); a transport/protocol/operator
		// error does not (so main prints a concise diagnostic).
		return runErr
	}

	if nodeStatus(data) == statusFailed {
		nodeErr := &NodeError{Type: "NodeStatusFailed", Message: statusMessage(result), Details: statusDetails(result)}
		if c.permissive {
			// A permissive domain failure is data, not an execution error: keep
			// the status and result inspectable without an error envelope.
			return c.reportOutcome(node, structural, NodeOutcome{Status: statusFailed, Result: result}, duration)
		}
		outcome := NodeOutcome{Status: statusFailed, Result: result, Error: nodeErr}
		if repErr := c.reportOutcome(node, structural, outcome, duration); repErr != nil {
			return repErr
		}
		if core.IsTestSuiteNode(node) {
			// The suite summary is already reported; return the dedicated
			// sentinel so main exits nonzero without a second error.
			return ErrTestFailed
		}
		promoted := &core.NodeStatusFailed{NodeID: node.ID, Message: nodeErr.Message, Details: nodeErr.Details}
		return fmt.Errorf("%w: %w", ErrNodeFailed, promoted)
	}

	outcome := NodeOutcome{Status: statusOK, Result: result}
	return c.reportOutcome(node, structural, outcome, duration)
}

// reportOutcome delivers one node outcome. When an event sink is present, leaf
// nodes receive an authoritative node-end event and structural nodes keep the
// legacy NodeOutcome (raw/custom reporters need their final record). Without a
// sink every node keeps the legacy NodeOutcome, preserving custom reporters.
func (c *execContext) reportOutcome(node *graph.Node, structural bool, outcome NodeOutcome, duration time.Duration) error {
	if c.sink != nil && !structural {
		extra := map[string]string{"status": outcome.Status}
		if outcome.Error != nil {
			extra["error"] = outcome.Error.Message
		}
		c.emit(Event{
			Type:      protocol.EventNodeEnd,
			Node:      node,
			Timestamp: c.now(),
			Status:    outcome.Status,
			Result:    outcome.Result,
			Error:     outcome.Error,
			Duration:  duration,
			Message:   c.renderNodeMessage(node, protocol.EventNodeEnd, extra),
		})
		return nil
	}
	return c.reporter.NodeOutcome(node, outcome)
}

// childContext constructs a sibling execution context sharing this context's
// open factory and reporter but with fresh per-run state, inheriting this
// context's read-only node-data snapshot, permissive mode, limiter, event
// sequence, clock, domain, target attribution, and event sink.
func (c *execContext) childContext(open SessionFactory, reporter Reporter) *execContext {
	child := newExecContext(open, nil, reporter)
	child.permissive = c.permissive
	child.limiter = c.limiter
	child.eventSeq = c.eventSeq
	child.emitMu = c.emitMu
	child.now = c.now
	child.domain = c.domain
	child.target = c.target
	if c.sink != nil {
		child.sink = c.sink
	}
	return child
}

const (
	statusOK     = "ok"
	statusFailed = "failed"
)

// nodeStatus reads the reserved :status field of a node's runtime snapshot,
// defaulting to "ok" when absent.
func nodeStatus(data *vm.PersistentMap) string {
	if data == nil {
		return statusOK
	}
	if kw, ok := data.ValueAt(vm.Keyword("status")).(vm.Keyword); ok && kw == vm.Keyword(statusFailed) {
		return statusFailed
	}
	return statusOK
}

// nodeResult reads the node's :result body, if present.
func nodeResult(data *vm.PersistentMap) any {
	if data == nil {
		return nil
	}
	val := data.ValueAt(vm.Keyword("result"))
	if val == nil || val == vm.NIL {
		return nil
	}
	return val
}

// statusMessage extracts a human-readable message from a failed node's result
// body, preferring a string :message field.
func statusMessage(result any) string {
	if data, ok := result.(*vm.PersistentMap); ok && data != nil {
		if msg, ok := data.ValueAt(vm.Keyword("message")).(vm.String); ok {
			return string(msg)
		}
	}
	return "node reported :status :failed"
}

// statusDetails extracts an optional :details field from a failed node's result
// body.
func statusDetails(result any) any {
	if data, ok := result.(*vm.PersistentMap); ok && data != nil {
		if details := data.ValueAt(vm.Keyword("details")); details != nil && details != vm.NIL {
			return details
		}
	}
	return nil
}

// classifyError renders a Go execution error as its Ent-facing envelope. The
// reporter projects it to :type/:message/:details.
func classifyError(err error) *NodeError {
	if err == nil {
		return nil
	}
	var statusErr *core.NodeStatusFailed
	if errors.As(err, &statusErr) {
		return &NodeError{Type: "NodeStatusFailed", Message: statusErr.Message, Details: statusErr.Details}
	}
	var execErr *NodeExecutionError
	if errors.As(err, &execErr) {
		return &NodeError{Type: execErr.Type, Message: execErr.Message}
	}
	return &NodeError{Type: "NodeExecutionError", Message: err.Error()}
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
	resp, err := c.receiveFor(next, node)
	if err != nil {
		return vm.NIL, err
	}
	if resp.Error == nil && resp.Result == nil {
		return vm.NIL, fmt.Errorf("node %d response has neither result nor error", node.ID)
	}
	// Operator-specific result statuses (for example a nonzero process exit)
	// are ordinary data; the node's own handler decides whether they are a
	// domain failure. Only a top-level server error is an execution error.
	if resp.Error != nil {
		return vm.NIL, &NodeExecutionError{Type: resp.Error.Type, Message: resp.Error.Message}
	}
	val, err := protocol.DecodeValue(resp.Result)
	if err != nil {
		return vm.NIL, fmt.Errorf("decoding node %d result: %w", node.ID, err)
	}
	return val, nil
}

// NodeExecutionError is the Go error returned when a transport, protocol, or
// operator execution fails. It carries the error type and message that the
// reporter projects into the Ent-facing :type/:message envelope.
type NodeExecutionError struct {
	Type    string
	Message string

	Err error
}

func (e *NodeExecutionError) Error() string {
	if e.Type != "" {
		return e.Type + ": " + e.Message
	}
	if e.Err != nil {
		return e.Err.Error()
	}
	return e.Message
}

func (e *NodeExecutionError) Unwrap() error { return e.Err }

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
	resp, err := c.receiveFor(id, nil)
	if err != nil {
		return fmt.Errorf("installing python operator %q: %w", name, err)
	}
	if resp.Error != nil {
		return fmt.Errorf("installing python operator %q: %s", name, resp.Error)
	}
	c.loadedOps[name] = true
	return nil
}

// receiveFor consumes JSONL lines until the response matching want arrives.
// Intermediate operation events are forwarded to the event sink for node; an
// internal exchange (node nil) drops them. There is only ever one in-flight
// request per session.
func (c *execContext) receiveFor(want int, node *graph.Node) (protocol.Response, error) {
	for {
		line, err := c.session.Receive()
		if err != nil {
			return protocol.Response{}, err
		}
		decoded, err := protocol.DecodeLine(line)
		if err != nil {
			return protocol.Response{}, err
		}
		if decoded.Event != nil {
			if node != nil && c.sink != nil {
				c.forwardOperationEvent(node, *decoded.Event)
			}
			continue
		}
		resp := *decoded.Response
		if resp.RequestID != want {
			return protocol.Response{}, fmt.Errorf("response request_id %d does not match request %d", resp.RequestID, want)
		}
		return resp, nil
	}
}

// emit assigns a run-scoped event ID and delivers ev to the sink, stamping the
// controller target identity.
func (c *execContext) emit(ev Event) {
	if c.sink == nil {
		return
	}
	if c.emitMu != nil {
		c.emitMu.Lock()
		defer c.emitMu.Unlock()
	}
	ev.Target = c.target
	if c.eventSeq != nil {
		ev.ID = atomic.AddInt64(c.eventSeq, 1)
	}
	c.sink.Emit(ev)
}

// flush releases any renderer state held by the sink.
func (c *execContext) flush() error {
	if c.sink == nil {
		return nil
	}
	return c.sink.Flush()
}

// RunSubGraph executes each node of subGraph against this same context,
// reusing its session, installed operators, request counter, node state, and
// reporter.
func (c *execContext) RunSubGraph(subGraph *graph.Graph) error {
	if subGraph == nil {
		return fmt.Errorf("engine: sub-graph is nil")
	}
	return c.run(subGraph)
}

// SetNodeData records node's latest runtime data snapshot on this run's
// context. A nil map becomes an empty override so it never falls back to the
// node's load-time Data. The data is validated structurally (including the
// reserved :target shape) before nodeState changes, so a rejected update leaves
// the previous snapshot intact.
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
	if err := core.ValidateTargetData(data); err != nil {
		return err
	}
	c.nodeState[node] = data
	return nil
}

// nodeStateSnapshot flattens the inherited parent snapshot and this context's
// own node data into a read-only map for a child context. A child sees every
// ancestor's ordinary state (and :target descriptors) while it runs, but its
// own writes never leak a :target upward.
func (c *execContext) nodeStateSnapshot() map[*graph.Node]*vm.PersistentMap {
	out := make(map[*graph.Node]*vm.PersistentMap, len(c.parentNodeState)+len(c.nodeState))
	for n, d := range c.parentNodeState {
		out[n] = d
	}
	for n, d := range c.nodeState {
		out[n] = d
	}
	return out
}

// targetKey is the reserved node-data key carrying a typed target descriptor.
var targetKey = vm.Keyword("target")

// stripTarget returns data without the reserved :target key, leaving an
// already-targetless map untouched.
func stripTarget(data *vm.PersistentMap) *vm.PersistentMap {
	if data == nil {
		return nil
	}
	if data.ValueAt(targetKey) == nil {
		return data
	}
	return data.Dissoc(targetKey).(*vm.PersistentMap)
}

// mergeChildNodeState copies child-produced ordinary node data back into the
// parent after a child context completes. Child-produced :target descriptors
// are always excluded: a node's target is authoritative only on the controller
// that produced it, so a target like 127.0.0.1 seen inside an SSH session is
// never reinterpreted from the controller's network perspective. When the
// parent already has a snapshot for the node, the parent's own :target is
// preserved while the child's non-target fields are merged. A node written by
// more than one child is skipped so the merge is deterministic.
func mergeChildNodeState(parent map[*graph.Node]*vm.PersistentMap, children []*execContext) {
	writers := make(map[*graph.Node]int)
	for _, child := range children {
		if child == nil {
			continue
		}
		for n := range child.nodeState {
			writers[n]++
		}
	}
	for _, child := range children {
		if child == nil {
			continue
		}
		for n, d := range child.nodeState {
			if writers[n] != 1 {
				continue
			}
			merged := stripTarget(d)
			if prev, ok := parent[n]; ok {
				if pt := prev.ValueAt(targetKey); pt != nil && pt != vm.NIL {
					merged = merged.Assoc(targetKey, pt).(*vm.PersistentMap)
				}
			}
			parent[n] = merged
		}
	}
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
// inner outcome to the target node. The session is opened lazily on the first
// inner RPC and closed afterwards. The child context is fresh (the same
// sub-graph node re-executes with no state from a previous target run) and
// inherits the current permissive mode. Child-produced :target descriptors are
// stripped from the upward merge; the last target run wins for ordinary fields
// when the same node runs against several targets.
func (c *execContext) RunOnTarget(targetNode *graph.Node, target core.Target, subGraph *graph.Graph) error {
	targetRef := &protocol.NodeRef{ID: targetNode.ID, Name: targetNode.Name}
	targetReporter := c.reporter.WithTarget(targetRef)
	child := c.childContext(func() (Session, error) { return openTargetSession(target) }, targetReporter)
	child.target = targetRef
	child.domain = targetDomain(target)
	runErr := child.run(subGraph)
	closeErr := child.close()
	mergeChildNodeState(c.nodeState, []*execContext{child})
	if runErr != nil {
		return runErr
	}
	return closeErr
}

// RunParallel executes every branch graph concurrently in an isolated child
// context, waits for all branches to finish (so a sibling's with-cleanup always
// runs), merges branch-local target and node-data writes back, and applies the
// parallel error-precedence rule.
func (c *execContext) RunParallel(node *graph.Node, branches []*graph.Graph) ([]core.BranchOutcome, error) {
	return c.runBranchesParallel(node, branches, false)
}

// RunTestSuite runs every branch concurrently in permissive mode so domain
// failures stay inspectable and never abort a sibling. It always waits for all
// branches and cleanup, and returns the branch outcomes without the parallel
// error-precedence rule.
func (c *execContext) RunTestSuite(node *graph.Node, branches []*graph.Graph) ([]core.BranchOutcome, error) {
	return c.runBranchesParallel(node, branches, true)
}

func (c *execContext) runBranchesParallel(node *graph.Node, branches []*graph.Graph, testSuite bool) ([]core.BranchOutcome, error) {
	if len(branches) == 0 {
		return nil, fmt.Errorf("engine: parallel requires at least one branch")
	}
	for i, b := range branches {
		if b == nil {
			return nil, fmt.Errorf("engine: parallel branch %d is nil", i)
		}
	}

	locked := newLockedReporter(c.reporter)

	// Flattened read-only node-data snapshot: inherited ancestors plus this
	// context's own state, so a nested parallel sees every ancestor too.
	snapNodeState := c.nodeStateSnapshot()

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
			child := c.childContext(c.open, locked)
			if testSuite {
				child.permissive = true
			}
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

	mergeChildNodeState(c.nodeState, children)

	if testSuite {
		return outcomes, nil
	}

	// Node failures were already reported one outcome at a time. Surface the
	// shared sentinel when every failure was an already-reported node outcome
	// so main stays quiet; if any branch failed for a real infrastructure
	// reason, return only those errors so main prints them.
	var realErrs []error
	failed := false
	for _, o := range outcomes {
		if o.Err == nil {
			continue
		}
		failed = true
		if errors.Is(o.Err, ErrNodeFailed) {
			continue
		}
		realErrs = append(realErrs, fmt.Errorf("parallel branch %q: %w", o.Name, o.Err))
	}
	if len(realErrs) > 0 {
		return outcomes, errors.Join(realErrs...)
	}
	if failed {
		return outcomes, ErrNodeFailed
	}
	return outcomes, nil
}

// targetSessionFactory opens a Session for one target. It is a seam so tests
// can run (run ...) end-to-end without spawning real ssh.
type targetSessionFactory func(core.Target) (Session, error)

var openTargetSession targetSessionFactory = defaultOpenTargetSession

// targetDomain derives the execution-domain key of a remote target from its
// endpoint identity. The identity-file path is deliberately excluded so target
// nodes that address the same host/port/user share one limiter.
func targetDomain(target core.Target) string {
	return fmt.Sprintf("%s:%d:%s", target.Host, target.Port, target.User)
}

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

// compile-time assertions keep the interfaces in sync.
var (
	_ core.ExecContext = (*execContext)(nil)
	_ Reporter         = (*lockedReporter)(nil)
	_ Reporter         = jsonlReporter{}
)
