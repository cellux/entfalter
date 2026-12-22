// Package engine drives a node graph over an executor session.
package engine

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"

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
}

// NewJSONLReporter returns a Reporter that writes raw JSONL response lines to w
// unchanged. A nil w falls back to defaultOutput.
func NewJSONLReporter(w io.Writer) Reporter {
	if w == nil {
		w = defaultOutput
	}
	return jsonlReporter{w: w}
}

// DefaultReporter returns the standard JSONL reporter writing to defaultOutput
// (os.Stdout in normal operation).
func DefaultReporter() Reporter { return NewJSONLReporter(defaultOutput) }

func (r jsonlReporter) WithTarget(target *protocol.NodeRef) Reporter {
	return jsonlReporter{w: r.w, target: target}
}

func (r jsonlReporter) NodeResponse(_ *graph.Node, _ protocol.Response, raw []byte) error {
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

// LookupTarget returns the SSH target registered for node.
func (c *execContext) LookupTarget(node *graph.Node) (core.Target, bool) {
	target, ok := c.targets[node]
	return target, ok
}

// SetNodeData records node's latest runtime data snapshot on this run's
// context. A nil map becomes an empty override so it never falls back to the
// node's load-time Data.
func (c *execContext) SetNodeData(node *graph.Node, data *vm.PersistentMap) {
	if node == nil {
		return
	}
	if data == nil {
		data = vm.EmptyPersistentMap
	}
	c.nodeState[node] = data
}

// LookupNodeData returns node's runtime data snapshot, if one is recorded.
func (c *execContext) LookupNodeData(node *graph.Node) (*vm.PersistentMap, bool) {
	if node == nil {
		return nil, false
	}
	data, ok := c.nodeState[node]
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
	_ Reporter         = jsonlReporter{}
)
