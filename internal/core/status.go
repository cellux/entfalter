package core

import (
	"errors"
	"fmt"
)

// NodeStatusFailed reports that a node's handler completed normally but set its
// reserved runtime :status to :failed. It is distinct from transport, protocol,
// and operator execution errors so callers can tell a domain failure from an
// infrastructure failure. internal/engine promotes and reports it under
// ordinary execution.
type NodeStatusFailed struct {
	// NodeID is the failing node's graph identity, when known.
	NodeID int
	// Message is the human-readable summary from the node's :result.
	Message string
	// Details is optional node-defined diagnostic data.
	Details any
}

func (e *NodeStatusFailed) Error() string {
	if e == nil {
		return "node status failed"
	}
	if e.NodeID != 0 {
		return fmt.Sprintf("node %d status failed: %s", e.NodeID, e.Message)
	}
	return fmt.Sprintf("node status failed: %s", e.Message)
}

// ErrTestFailed signals that a test suite completed with at least one failure.
// The suite summary has already been reported through the reporter, so main
// must exit nonzero without printing a second generic error.
var ErrTestFailed = errors.New("test suite failed")
