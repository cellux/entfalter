package protocol

import (
	"encoding/json"
	"fmt"
	"strings"
)

// EventSchemaVersion is the version stamped into every engine event envelope.
const EventSchemaVersion = 1

// Wire event type names. They are the value of the "event" discriminator on the
// wire and the type of a normalized engine event.
const (
	EventNodeStart         = "node-start"
	EventNodeEnd           = "node-end"
	EventOperationStart    = "operation-start"
	EventOperationProgress = "operation-progress"
	EventOperationEnd      = "operation-end"
)

// Event is one structured lifecycle or Python operation event on the JSONL
// channel. It is distinguished from a final Response by a non-empty Event
// discriminator.
//
// EventID is assigned by the engine event sink when the event enters the
// common sink; on the wire from Python it is zero. Node and Target are
// controller-owned identities: a Node may only report operation events for
// itself and can never set Target.
type Event struct {
	Event     string         `json:"event"`
	Version   int            `json:"version"`
	EventID   int64          `json:"event_id,omitempty"`
	RequestID int            `json:"request_id,omitempty"`
	Node      *NodeRef       `json:"node,omitempty"`
	Target    *NodeRef       `json:"target,omitempty"`
	Timestamp string         `json:"timestamp,omitempty"`
	Status    string         `json:"status,omitempty"`
	Template  string         `json:"template,omitempty"`
	Values    map[string]any `json:"values,omitempty"`
	Error     *Error         `json:"error,omitempty"`

	// Raw preserves the exact wire line. It is used to forward unknown future
	// event types in raw mode without dropping fields this version cannot name.
	Raw json.RawMessage `json:"-"`
}

// DecodedLine is the result of decoding one JSONL line: exactly one of Response
// and Event is set.
type DecodedLine struct {
	Response *Response
	Event    *Event
}

// DecodeLine decodes one JSONL line, distinguishing an event from a final
// response by the presence of a non-empty "event" discriminator. Unknown event
// types are decoded as events so raw mode can forward them. A line that is not
// a JSON object, or that is a JSON object with no usable discriminator and no
// response fields, is a malformed line.
func DecodeLine(line []byte) (DecodedLine, error) {
	trimmed := strings.TrimRight(string(line), "\n")

	var probe struct {
		Event string `json:"event"`
	}
	if err := json.Unmarshal([]byte(trimmed), &probe); err != nil {
		return DecodedLine{}, fmt.Errorf("malformed line from executor: %w (line: %q)", err, trimmed)
	}
	if probe.Event == "" {
		var resp Response
		if err := json.Unmarshal([]byte(trimmed), &resp); err != nil {
			return DecodedLine{}, fmt.Errorf("malformed response from executor: %w (line: %q)", err, trimmed)
		}
		return DecodedLine{Response: &resp}, nil
	}

	var ev Event
	if err := json.Unmarshal([]byte(trimmed), &ev); err != nil {
		return DecodedLine{}, fmt.Errorf("malformed event from executor: %w (line: %q)", err, trimmed)
	}
	ev.Raw = append(json.RawMessage(nil), []byte(trimmed)...)
	return DecodedLine{Event: &ev}, nil
}
