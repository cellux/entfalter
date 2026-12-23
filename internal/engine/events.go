package engine

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"sync"
	"time"

	"github.com/nooga/let-go/pkg/vm"

	"ent/internal/graph"
	"ent/internal/protocol"
)

// DefaultMaxConcurrency is the default number of active leaf executions per
// execution domain. It is independent from the terminal's visible-line count.
const DefaultMaxConcurrency = 10

// Event is a normalized engine lifecycle or operation event delivered to an
// EventSink. Node and Target carry the controller's authoritative identities;
// a Python operation event, for example, can never override them.
type Event struct {
	// ID is the run-scoped monotonic event identifier assigned when the event
	// enters the common sink. Events from separate sessions share one sequence.
	ID int64
	// Type is one of the protocol.Event* constants (or a future unknown type).
	Type string
	// Node is the graph node the event belongs to.
	Node *graph.Node
	// Target is the controller-assigned target identity, or nil for local work.
	Target *protocol.NodeRef
	// Timestamp is the controller UTC time at which the engine observed it.
	Timestamp time.Time
	// RequestID is the Python request identity for operation events.
	RequestID int
	// Status is the operation outcome ("ok"/"failed") when applicable.
	Status string
	// Template and Values are the raw template/values as supplied by the node
	// or the Python operation. They are retained for raw consumers.
	Template string
	Values   map[string]any
	// Message is the engine-rendered human-readable text. Renderers display it.
	Message string
	// Result and Error carry a leaf node's final outcome for raw mode.
	Result any
	Error  *NodeError
	// Raw preserves the exact wire line of an unknown operation event so raw
	// mode can forward it unchanged.
	Raw json.RawMessage
	// Duration is the controller-measured node duration (node-end only).
	Duration time.Duration
}

// EventSink receives normalized structured events. Implementations are called
// from concurrent parallel branches, so they must serialize their own state.
type EventSink interface {
	Emit(Event)
	// Flush releases any renderer state (for example a terminal live region).
	Flush() error
}

// domainLimiter bounds the number of concurrently active leaves per execution
// domain. A domain is one local execution space or one remote endpoint
// identity; excess leaves wait here instead of opening a session.
type domainLimiter struct {
	max     int
	mu      sync.Mutex
	domains map[string]chan struct{}
}

func newDomainLimiter(max int) *domainLimiter {
	if max <= 0 {
		max = DefaultMaxConcurrency
	}
	return &domainLimiter{max: max, domains: make(map[string]chan struct{})}
}

// acquire blocks until a permit for domain is available and returns the
// function that releases it.
func (l *domainLimiter) acquire(domain string) func() {
	if domain == "" {
		domain = "local"
	}
	l.mu.Lock()
	ch, ok := l.domains[domain]
	if !ok {
		ch = make(chan struct{}, l.max)
		l.domains[domain] = ch
	}
	l.mu.Unlock()
	ch <- struct{}{}
	return func() { <-ch }
}

// placeholderRE matches a {name} placeholder. Unknown placeholders are left
// intact rather than erroring.
var placeholderRE = regexp.MustCompile(`\{([A-Za-z0-9_.-]+)\}`)

// substitute renders a template with named values. A placeholder with no value
// is left as written, which is a safe visible fallback.
func substitute(tmpl string, values map[string]string) string {
	return placeholderRE.ReplaceAllStringFunc(tmpl, func(match string) string {
		name := match[1 : len(match)-1]
		if v, ok := values[name]; ok {
			return v
		}
		return match
	})
}

// defaultTemplate is the generic renderer default for an event with no
// author-supplied template.
func defaultTemplate(eventType, status string) string {
	switch eventType {
	case protocol.EventNodeStart, protocol.EventOperationStart:
		return "Starting {node}"
	case protocol.EventOperationProgress:
		return "Working on {node}"
	case protocol.EventNodeEnd, protocol.EventOperationEnd:
		if status == statusFailed {
			return "Failed {node}: {error}"
		}
		return "Finished {node}"
	default:
		return "{node}"
	}
}

// nodeReportTemplate reads a node-level :report-templates entry (key is
// "start" or "end") from the node's effective data. Missing or non-string
// entries render as the empty template, which falls back to the default.
func (c *execContext) nodeReportTemplate(node *graph.Node, key string) string {
	data := c.effectiveData(node)
	if data == nil {
		return ""
	}
	val := data.ValueAt(vm.Keyword("report-templates"))
	m, ok := val.(*vm.PersistentMap)
	if !ok || m == nil {
		return ""
	}
	s, ok := m.ValueAt(vm.Keyword(key)).(vm.String)
	if !ok {
		return ""
	}
	return string(s)
}

// effectiveData returns a node's runtime snapshot, falling back to its
// load-time prepare data.
func (c *execContext) effectiveData(node *graph.Node) *vm.PersistentMap {
	if node == nil {
		return nil
	}
	if data, ok := c.LookupNodeData(node); ok {
		return data
	}
	return node.Data
}

// NodeDisplayName is the human identity of a node: its name, or node-<id>.
func NodeDisplayName(node *graph.Node) string {
	if node == nil {
		return "node-?"
	}
	if node.Name != "" {
		return node.Name
	}
	return "node-" + strconv.Itoa(node.ID)
}

// TargetDisplayName is the human identity of the execution target: local, a
// named target node, or node-<id>.
func TargetDisplayName(target *protocol.NodeRef) string {
	if target == nil {
		return "local"
	}
	if target.Name != "" {
		return target.Name
	}
	return "node-" + strconv.Itoa(target.ID)
}

// baseValues returns the non-overridable node identity values used by both
// node-level and operation templates.
func (c *execContext) baseValues(node *graph.Node) map[string]string {
	return map[string]string{
		"node":    NodeDisplayName(node),
		"node_id": strconv.Itoa(nodeID(node)),
		"target":  TargetDisplayName(c.target),
	}
}

func nodeID(node *graph.Node) int {
	if node == nil {
		return 0
	}
	return node.ID
}

// renderNodeMessage renders a node-level start/end message. An author template
// from :report-templates wins; otherwise the generic default is used.
func (c *execContext) renderNodeMessage(node *graph.Node, eventType string, extra map[string]string) string {
	key := ""
	switch eventType {
	case protocol.EventNodeStart:
		key = "start"
	case protocol.EventNodeEnd:
		key = "end"
	}
	values := c.baseValues(node)
	for k, v := range extra {
		values[k] = v
	}
	tmpl := ""
	if key != "" {
		tmpl = c.nodeReportTemplate(node, key)
	}
	if tmpl == "" {
		tmpl = defaultTemplate(eventType, values["status"])
		if eventType == protocol.EventNodeEnd && values["status"] == statusFailed && values["error"] == "" {
			// A permissive domain failure has no error envelope; avoid a
			// dangling {error} placeholder.
			tmpl = "Failed {node}"
		}
	}
	return substitute(tmpl, values)
}

// renderOperationMessage renders a Python operation event's message. Operation
// values are merged beneath the engine-owned node identity fields, so an
// operation can never override node, node_id, or target.
func (c *execContext) renderOperationMessage(node *graph.Node, eventType, status, tmpl string, values map[string]any, errMsg string) string {
	rendered := make(map[string]string, len(values)+4)
	for k, v := range values {
		rendered[k] = stringifyValue(v)
	}
	for k, v := range c.baseValues(node) {
		rendered[k] = v
	}
	if status != "" {
		rendered["status"] = status
	}
	if errMsg != "" {
		rendered["error"] = errMsg
	}
	if tmpl == "" {
		tmpl = defaultTemplate(eventType, status)
	}
	return substitute(tmpl, rendered)
}

// stringifyValue renders a JSON-decoded operation value as plain text.
func stringifyValue(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case bool:
		if x {
			return "true"
		}
		return "false"
	case float64:
		if x == float64(int64(x)) {
			return strconv.FormatInt(int64(x), 10)
		}
		return strconv.FormatFloat(x, 'g', -1, 64)
	default:
		data, err := json.Marshal(x)
		if err != nil {
			return fmt.Sprint(x)
		}
		return string(data)
	}
}

// protocolError converts a Python error envelope into the Ent-facing NodeError.
func protocolError(e *protocol.Error) *NodeError {
	if e == nil {
		return nil
	}
	return &NodeError{Type: e.Type, Message: e.Message}
}

// forwardOperationEvent maps one Python operation event onto a normalized
// engine event and delivers it. Node identity and target are always taken from
// the controller; the Python payload can only supply template, values, status,
// and error metadata.
func (c *execContext) forwardOperationEvent(node *graph.Node, ev protocol.Event) {
	status := ev.Status
	errMsg := ""
	if ev.Error != nil {
		errMsg = ev.Error.Message
	}
	msg := c.renderOperationMessage(node, ev.Event, status, ev.Template, ev.Values, errMsg)
	c.emit(Event{
		Type:      ev.Event,
		Node:      node,
		RequestID: ev.RequestID,
		Timestamp: c.now(),
		Status:    status,
		Template:  ev.Template,
		Values:    ev.Values,
		Message:   msg,
		Error:     protocolError(ev.Error),
		Raw:       ev.Raw,
	})
}
