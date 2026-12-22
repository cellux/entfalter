// Package engine drives a node graph over an executor session.
package engine

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/nooga/let-go/pkg/vm"

	"ent/internal/core"
	"ent/internal/graph"
	"ent/internal/protocol"
	"ent/internal/python"
)

// ErrNodeFailed signals that a failing node response was reported and the run
// must stop with a nonzero exit status. The caller must not print another error
// for it.
var ErrNodeFailed = errors.New("node failed")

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
// about itself flows through here. Future milestones can grow this interface
// (node logs, progress, facts) without exposing new transport details.
type Reporter interface {
	// NodeResponse is called once per node response before the engine decides
	// whether to fail fast. Returning an error aborts execution immediately.
	NodeResponse(node *graph.Node, resp protocol.Response, raw []byte) error
}

// defaultOutput is the destination DefaultReporter writes to. It is a variable
// so tests can redirect the nil-Reporter fallback away from real os.Stdout.
var defaultOutput io.Writer = os.Stdout

// jsonlReporter writes each node response line unchanged to w.
type jsonlReporter struct {
	w io.Writer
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

func (r jsonlReporter) NodeResponse(_ *graph.Node, _ protocol.Response, raw []byte) error {
	if _, err := r.w.Write(raw); err != nil {
		return fmt.Errorf("writing response: %w", err)
	}
	return nil
}

// Run opens a session via open and executes the graph in order. The session is
// always closed; a close/wait failure fails an otherwise successful run but
// never replaces an earlier execution error.
func Run(open SessionFactory, g *graph.Graph, reporter Reporter) error {
	session, err := open()
	if err != nil {
		return err
	}
	runErr := Execute(session, g, reporter)
	closeErr := session.Close()
	if runErr != nil {
		return runErr
	}
	return closeErr
}

// Execute runs the graph using an already-connected session. It sends the
// bootstrap request first, then dispatches each node through
// ent.core/run-node strictly one at a time, reporting each raw response line
// through reporter.
func Execute(s Session, g *graph.Graph, reporter Reporter) error {
	if reporter == nil {
		reporter = DefaultReporter()
	}
	if err := bootstrap(s); err != nil {
		return err
	}

	ctx := &execContext{session: s, reporter: reporter, requestID: protocol.BootstrapRequestID}
	for _, node := range g.Nodes() {
		if err := core.RunNode(ctx, node); err != nil {
			return err
		}
	}
	return nil
}

// execContext carries one run's transport, reporter, and request counter. It
// implements core.RPCContext, so node operators drive the wire protocol through
// the opaque context handed to ent.core/run-node methods.
type execContext struct {
	session   Session
	reporter  Reporter
	requestID int
}

// RPC performs one node exchange: build the request, send it, validate the
// response, report it, and fail fast on a node-level error or nonzero status.
func (c *execContext) RPC(node *graph.Node, op string, args []vm.Value) (vm.Value, error) {
	c.requestID++
	req, err := protocol.NodeRequest(c.requestID, node, op, args...)
	if err != nil {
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
	if resp.RequestID != c.requestID {
		return vm.NIL, fmt.Errorf("response request_id %d does not match request %d", resp.RequestID, c.requestID)
	}
	if resp.Error == nil && resp.Result == nil {
		return vm.NIL, fmt.Errorf("node %d response has neither result nor error", node.ID)
	}
	if err := c.reporter.NodeResponse(node, resp, line); err != nil {
		return vm.NIL, fmt.Errorf("reporting node %d response: %w", node.ID, err)
	}
	if resp.Error != nil || resp.Result.Status != 0 {
		return vm.NIL, ErrNodeFailed
	}
	return vm.NIL, nil
}

// bootstrap sends the bootstrap program and verifies its acknowledgment. The
// successful acknowledgment is internal and is never passed to the Reporter.
func bootstrap(s Session) error {
	if err := s.Send(protocol.BootstrapRequest(python.Bootstrap())); err != nil {
		return err
	}
	line, err := s.Receive()
	if err != nil {
		return err
	}
	resp, err := decode(line)
	if err != nil {
		return err
	}
	if resp.RequestID != protocol.BootstrapRequestID {
		return fmt.Errorf("bootstrap response request_id %d, want %d", resp.RequestID, protocol.BootstrapRequestID)
	}
	if resp.Error != nil {
		return fmt.Errorf("bootstrap failed: %s", resp.Error)
	}
	return nil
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
