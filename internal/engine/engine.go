// Package engine drives a node graph over an executor session.
package engine

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"ent/internal/graph"
	"ent/internal/protocol"
	"ent/internal/python"
)

// ErrNodeFailed signals that a failing node response was forwarded to stdout
// and the run must stop with a nonzero exit status. The caller must not print
// another error for it.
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

// Run opens a session via open and executes the graph in order. The session is
// always closed; a close/wait failure fails an otherwise successful run but
// never replaces an earlier execution error.
func Run(open SessionFactory, g *graph.Graph, out io.Writer) error {
	session, err := open()
	if err != nil {
		return err
	}
	runErr := Execute(session, g, out)
	closeErr := session.Close()
	if runErr != nil {
		return runErr
	}
	return closeErr
}

// Execute runs the graph using an already-connected session. It sends the
// bootstrap request first, then each node request strictly one at a time,
// forwarding raw response lines to out.
func Execute(s Session, g *graph.Graph, out io.Writer) error {
	if err := bootstrap(s); err != nil {
		return err
	}

	requestID := protocol.BootstrapRequestID
	for _, node := range g.Nodes() {
		requestID++
		if err := s.Send(protocol.ExecRequest(requestID, node)); err != nil {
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
		if resp.RequestID != requestID {
			return fmt.Errorf("response request_id %d does not match request %d", resp.RequestID, requestID)
		}
		if resp.Error == nil && resp.Result == nil {
			return fmt.Errorf("node %d response has neither result nor error", node.ID)
		}
		// Forward the complete response line unchanged.
		if _, err := out.Write(line); err != nil {
			return fmt.Errorf("writing response: %w", err)
		}
		if resp.Error != nil {
			return ErrNodeFailed
		}
		if resp.Result.Status != 0 {
			return ErrNodeFailed
		}
	}
	return nil
}

// bootstrap sends the bootstrap program and verifies its acknowledgment. The
// successful acknowledgment is internal and is never forwarded to stdout.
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
