// Package protocol defines the JSONL request and response types exchanged with
// the Python server.
package protocol

import (
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"

	"github.com/nooga/let-go/pkg/vm"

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
//
// Result is deliberately generic JSON: any operator (exec, qemu_vm, future
// read/write/fact operators) can return a structured object over the same
// wire protocol. Use ResponseStatus to inspect an integer "status" field and
// DecodeValue to convert the object into native let-go values.
type Response struct {
	RequestID int            `json:"request_id"`
	Node      *NodeRef       `json:"node,omitempty"`
	Result    map[string]any `json:"result,omitempty"`
	Error     *Error         `json:"error,omitempty"`
}

// ResponseStatus returns the integer "status" field of a response result and
// whether one was present. JSON numbers decode as float64 (or json.Number
// when a decoder uses UseNumber); non-integer, non-numeric, or absent values
// report (0, false). Operators that omit "status" are considered successful as
// long as they return no top-level error.
func ResponseStatus(resp Response) (int, bool) {
	raw, ok := resp.Result["status"]
	if !ok {
		return 0, false
	}
	switch n := raw.(type) {
	case float64:
		if n != math.Trunc(n) || n < math.MinInt64 || n > math.MaxInt64 {
			return 0, false
		}
		return int(n), true
	case json.Number:
		i, err := n.Int64()
		if err != nil {
			return 0, false
		}
		return int(i), true
	case int:
		return n, true
	case int64:
		return int(n), true
	default:
		return 0, false
	}
}

// NodeRequest builds the JSONL request for a node. The caller supplies the
// wire operator string and its arguments; node supplies the NodeRef (ID and
// Name). The request form is [op, arg0, arg1, ...] with each let-go argument
// converted to its JSON shape. An unencodable request (nil node, empty
// operator, non-finite float, non-string map key, or unsupported value type)
// returns an error instead of a partial request.
func NodeRequest(requestID int, node *graph.Node, op string, args ...vm.Value) (req Request, err error) {
	if node == nil {
		return Request{}, fmt.Errorf("node is nil")
	}
	if op == "" {
		return Request{}, fmt.Errorf("node %d has an empty operator", node.ID)
	}

	// Realizing a lazy argument can throw; surface it as a Go error.
	defer vm.RecoverPanic(&err)

	form := make([]any, 0, len(args)+1)
	form = append(form, op)
	for i, arg := range args {
		encoded, encErr := encodeValue(arg)
		if encErr != nil {
			return Request{}, fmt.Errorf("node %d argument %d: %w", node.ID, i, encErr)
		}
		form = append(form, encoded)
	}

	return Request{
		RequestID: requestID,
		Node:      &NodeRef{ID: node.ID, Name: node.Name},
		Request:   form,
	}, nil
}

// encodeValue converts one let-go value into a JSON-encodable Go value. The
// type switch is explicit and closes over every supported let-go v1.13.0 type
// on purpose: falling back to vm.Seq or vm.Sequable would wrongly accept sets
// and records, which also satisfy those interfaces.
func encodeValue(v vm.Value) (any, error) {
	if v == nil || v == vm.NIL {
		return nil, nil
	}

	switch x := v.(type) {
	case vm.Boolean:
		return bool(x), nil
	case vm.Int:
		return int64(x), nil
	case vm.Float:
		return finiteFloat(float64(x))
	case vm.Float32:
		return finiteFloat(float64(x))
	case vm.String:
		return string(x), nil

	// Ordered sequential collections.
	case vm.ArrayVector:
		return encodeSeq(x)
	case vm.PersistentVector:
		return encodeSeq(x.Seq())
	case *vm.PersistentVector:
		return encodeSeq(x.Seq())
	case *vm.List:
		return encodeSeq(x)
	case *vm.Cons:
		return encodeSeq(x)
	case *vm.LazySeq:
		return encodeSeq(x.Resolve())
	case *vm.Range:
		return encodeSeq(x)

	// Plain maps become JSON objects; keys must be strings.
	case vm.Map:
		out := make(map[string]any, len(x))
		for k, val := range x {
			if err := encodeMapEntry(out, k, val); err != nil {
				return nil, err
			}
		}
		return out, nil
	case *vm.PersistentMap:
		return encodeMapSeq(x.Seq())
	case *vm.SortedMap:
		return encodeMapSeq(x.Seq())

	default:
		return nil, fmt.Errorf("unsupported value type %s", typeName(v))
	}
}

func finiteFloat(f float64) (any, error) {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return nil, fmt.Errorf("unsupported non-finite float %v", f)
	}
	return f, nil
}

// encodeSeq materializes an ordered seq into a JSON array. The result is always
// a non-nil slice so empty collections marshal as [] rather than null.
func encodeSeq(seq vm.Seq) (any, error) {
	out := make([]any, 0)
	for s := seq; s != nil; {
		if s == vm.EmptyList {
			break
		}
		if c, ok := s.(vm.Counted); ok && c.RawCount() == 0 {
			break
		}
		// A lazy tail may resolve to nothing; unwrap it before reading First,
		// which would otherwise report NIL for an empty lazy seq.
		if ls, ok := s.(*vm.LazySeq); ok {
			s = ls.Resolve()
			continue
		}
		encoded, err := encodeValue(s.First())
		if err != nil {
			return nil, err
		}
		out = append(out, encoded)
		s = s.Next()
	}
	return out, nil
}

// encodeMapSeq encodes a map iteration (a seq of vm.MapEntry values).
func encodeMapSeq(seq vm.Seq) (any, error) {
	out := make(map[string]any)
	for s := seq; s != nil; s = s.Next() {
		if s == vm.EmptyList {
			break
		}
		entry, ok := s.First().(vm.MapEntry)
		if !ok {
			return nil, fmt.Errorf("expected a map entry, got %s", typeName(s.First()))
		}
		if err := encodeMapEntry(out, entry.Key, entry.Value); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func encodeMapEntry(out map[string]any, key, val vm.Value) error {
	k, ok := key.(vm.String)
	if !ok {
		return fmt.Errorf("map key %s is not a string", typeName(key))
	}
	encoded, err := encodeValue(val)
	if err != nil {
		return err
	}
	out[string(k)] = encoded
	return nil
}

// typeName renders a value's type for error messages, tolerating nil types.
func typeName(v vm.Value) string {
	if v == nil {
		return "nil"
	}
	t := v.Type()
	if t == nil {
		return fmt.Sprintf("%T", v)
	}
	return t.Name()
}

// EvalRequest builds an eval request carrying Python source. It is used for
// both the bootstrap program and per-session operator installation; it carries
// no node field because it is not attributed to any graph node.
func EvalRequest(requestID int, source string) Request {
	return Request{
		RequestID: requestID,
		Request:   []any{"eval", source},
	}
}

// BootstrapRequest builds the initial eval request carrying the Python
// bootstrap source. It always uses BootstrapRequestID.
func BootstrapRequest(source string) Request {
	return EvalRequest(BootstrapRequestID, source)
}

// DecodeValue converts a JSON-decoded value (as produced by encoding/json with
// default settings) into a native let-go value. Whole numbers within int64
// range become vm.Int, fractional numbers become vm.Float, arrays become
// vectors, and objects become persistent maps with string keys. Nil becomes
// vm.NIL.
func DecodeValue(v any) (vm.Value, error) {
	switch x := v.(type) {
	case nil:
		return vm.NIL, nil
	case bool:
		if x {
			return vm.TRUE, nil
		}
		return vm.FALSE, nil
	case float64:
		if x == math.Trunc(x) && x >= math.MinInt64 && x <= math.MaxInt64 {
			return vm.MakeInt64(int64(x)), nil
		}
		return vm.Float(x), nil
	case json.Number:
		if i, err := x.Int64(); err == nil {
			return vm.MakeInt64(i), nil
		}
		f, err := x.Float64()
		if err != nil {
			return vm.NIL, fmt.Errorf("decoding number %q: %w", x, err)
		}
		return vm.Float(f), nil
	case string:
		return vm.String(x), nil
	case []any:
		items := make([]vm.Value, 0, len(x))
		for _, item := range x {
			decoded, err := DecodeValue(item)
			if err != nil {
				return vm.NIL, err
			}
			items = append(items, decoded)
		}
		return vm.NewArrayVector(items), nil
	case map[string]any:
		kvs := make([]vm.Value, 0, len(x)*2)
		// Sort keys so the resulting persistent map iteration order is
		// deterministic for a given JSON object.
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			decoded, err := DecodeValue(x[k])
			if err != nil {
				return vm.NIL, err
			}
			kvs = append(kvs, vm.String(k), decoded)
		}
		return vm.NewPersistentMap(kvs), nil
	default:
		return vm.NIL, fmt.Errorf("cannot decode JSON value of type %T", v)
	}
}
