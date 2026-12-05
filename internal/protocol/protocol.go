// Package protocol defines the JSONL request and response types exchanged with
// the Python server.
package protocol

import (
	"strings"

	"ent/internal/graph"
)

// BootstrapRequestID is the request ID reserved for the bootstrap eval request.
const BootstrapRequestID = 0

// NodeRef identifies a node in a request or response. Name is omitted when the
// node is anonymous.
type NodeRef struct {
	ID   int    `json:"id"`
	Name string `json:"name,omitempty"`
}

// Request is one JSONL request sent to the Python server.
//
// Request is a form whose first element is the operator name; operator
// arguments follow. Using any lets operators of different shapes share the
// envelope, for example ["exec", string] or ["exec", []string].
type Request struct {
	RequestID int      `json:"request_id"`
	Node      *NodeRef `json:"node,omitempty"`
	Request   []any    `json:"request"`
}

// Result is a successful node result.
type Result struct {
	Stdout string `json:"stdout"`
	Stderr string `json:"stderr"`
	Status int    `json:"status"`
}

// Error is a server-side operator or bootstrap error.
type Error struct {
	Type      string `json:"type"`
	Message   string `json:"message"`
	Traceback string `json:"traceback,omitempty"`
}

// Error renders the error for human consumption on stderr.
func (e *Error) Error() string {
	s := e.Type + ": " + e.Message
	if e.Traceback != "" {
		s += "\n" + strings.TrimRight(e.Traceback, "\n")
	}
	return s
}

// Response is one JSONL response received from the Python server.
type Response struct {
	RequestID int      `json:"request_id"`
	Node      *NodeRef `json:"node,omitempty"`
	Result    *Result  `json:"result,omitempty"`
	Error     *Error   `json:"error,omitempty"`
}

// ExecRequest builds the exec request for a node.
func ExecRequest(requestID int, node *graph.Node) Request {
	var arg any
	if node.Command.Shell {
		arg = node.Command.Argv[0]
	} else {
		arg = node.Command.Argv
	}
	return Request{
		RequestID: requestID,
		Node:      &NodeRef{ID: node.ID, Name: node.Name},
		Request:   []any{"exec", arg},
	}
}

// BootstrapRequest builds the initial eval request carrying the Python
// bootstrap source. It always uses BootstrapRequestID.
func BootstrapRequest(source string) Request {
	return Request{
		RequestID: BootstrapRequestID,
		Request:   []any{"eval", source},
	}
}
