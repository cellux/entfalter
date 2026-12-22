package engine

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"

	"github.com/nooga/let-go/pkg/vm"

	"ent/internal/core"
	"ent/internal/graph"
	"ent/internal/protocol"
)

// fakeSession is an in-memory Session that returns canned JSONL lines.
type fakeSession struct {
	sent     []protocol.Request
	lines    []string
	next     int
	closed   bool
	closeErr error
}

func (f *fakeSession) Send(req protocol.Request) error {
	f.sent = append(f.sent, req)
	return nil
}

func (f *fakeSession) Receive() ([]byte, error) {
	if f.next >= len(f.lines) {
		return nil, io.EOF
	}
	line := []byte(f.lines[f.next])
	f.next++
	return line, nil
}

func (f *fakeSession) Close() error {
	f.closed = true
	return f.closeErr
}

func ack() string { return `{"request_id":0}` + "\n" }

func jsonl(s string) string { return s + "\n" }

// stringGraph builds a graph of shell-semantics exec nodes.
func stringGraph(cmds ...string) *graph.Graph {
	g := graph.New()
	for _, c := range cmds {
		g.Add(core.ExecVar(), vm.String(c))
	}
	return g
}

// reportCall records one Reporter invocation.
type reportCall struct {
	nodeID int
	resp   protocol.Response
	raw    string
}

type recordingReporter struct {
	calls []reportCall
	err   error
}

func (r *recordingReporter) NodeResponse(node *graph.Node, resp protocol.Response, raw []byte) error {
	r.calls = append(r.calls, reportCall{nodeID: node.ID, resp: resp, raw: string(raw)})
	return r.err
}

func TestExecuteReportsRawJSONL(t *testing.T) {
	g := graph.New()
	g.Add(core.ExecVar(), vm.String("date"))
	second := g.Add(core.ExecVar(), vm.NewArrayVector([]vm.Value{vm.String("date"), vm.String("+%Y")}))
	second.Name = "date2"

	firstLine := jsonl(`{"request_id":1,"node":{"id":1},"result":{"stdout":"a\n","stderr":"","status":0}}`)
	secondLine := jsonl(`{"request_id":2,"node":{"id":2,"name":"date2"},"result":{"stdout":"b\n","stderr":"","status":0}}`)
	s := &fakeSession{lines: []string{ack(), firstLine, secondLine}}

	var out bytes.Buffer
	if err := Execute(s, g, NewJSONLReporter(&out)); err != nil {
		t.Fatalf("Execute: %v", err)
	}

	// The bootstrap acknowledgment is internal; only node responses are reported.
	if got, want := out.String(), firstLine+secondLine; got != want {
		t.Fatalf("output = %q, want %q", got, want)
	}

	if len(s.sent) != 3 {
		t.Fatalf("sent %d requests, want 3", len(s.sent))
	}
	if s.sent[0].RequestID != protocol.BootstrapRequestID {
		t.Errorf("bootstrap request_id = %d, want 0", s.sent[0].RequestID)
	}
	if s.sent[0].Request[0] != "eval" || s.sent[0].Node != nil {
		t.Errorf("bootstrap request = %+v", s.sent[0])
	}
	if src, _ := s.sent[0].Request[1].(string); src == "" {
		t.Errorf("bootstrap source is empty")
	}
	for i, want := range []int{1, 2} {
		req := s.sent[i+1]
		if req.RequestID != want {
			t.Errorf("request %d request_id = %d, want %d", i, req.RequestID, want)
		}
		if req.Node == nil || req.Node.ID != want {
			t.Errorf("request %d node = %+v, want id %d", i, req.Node, want)
		}
	}
}

func TestExecuteReporterObservesNodesInOrder(t *testing.T) {
	g := stringGraph("a", "b")
	firstLine := jsonl(`{"request_id":1,"node":{"id":1},"result":{"stdout":"","stderr":"","status":0}}`)
	secondLine := jsonl(`{"request_id":2,"node":{"id":2},"result":{"stdout":"","stderr":"","status":0}}`)
	s := &fakeSession{lines: []string{ack(), firstLine, secondLine}}

	reporter := &recordingReporter{}
	if err := Execute(s, g, reporter); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if len(reporter.calls) != 2 {
		t.Fatalf("Reporter called %d times, want 2 (bootstrap must not be reported)", len(reporter.calls))
	}
	for i, call := range reporter.calls {
		if call.nodeID != i+1 {
			t.Errorf("call %d node id = %d, want %d", i, call.nodeID, i+1)
		}
		if call.resp.RequestID != i+1 || call.resp.Result == nil || call.resp.Result.Status != 0 {
			t.Errorf("call %d response = %+v", i, call.resp)
		}
		if call.raw != []string{firstLine, secondLine}[i] {
			t.Errorf("call %d raw = %q, want line %d", i, call.raw, i+1)
		}
	}
}

func TestExecuteReporterErrorAborts(t *testing.T) {
	boom := errors.New("reporter boom")
	g := stringGraph("a", "b")
	s := &fakeSession{lines: []string{
		ack(),
		jsonl(`{"request_id":1,"node":{"id":1},"result":{"stdout":"","stderr":"","status":0}}`),
		jsonl(`{"request_id":2,"node":{"id":2},"result":{"stdout":"","stderr":"","status":0}}`),
	}}

	err := Execute(s, g, &recordingReporter{err: boom})
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want it to wrap the reporter error", err)
	}
	if errors.Is(err, ErrNodeFailed) {
		t.Fatalf("err = %v, must not be ErrNodeFailed", err)
	}
	if len(s.sent) != 2 { // bootstrap + node1 only
		t.Fatalf("sent %d requests, want 2 (later nodes must not run)", len(s.sent))
	}
}

func TestExecuteReportsFailingNodeBeforeErrNodeFailed(t *testing.T) {
	for name, line := range map[string]string{
		"nonzero status": jsonl(`{"request_id":1,"node":{"id":1},"result":{"stdout":"","stderr":"bad","status":3}}`),
		"node error":     jsonl(`{"request_id":1,"node":{"id":1},"error":{"type":"FileNotFoundError","message":"boom"}}`),
	} {
		t.Run(name, func(t *testing.T) {
			s := &fakeSession{lines: []string{ack(), line}}
			reporter := &recordingReporter{}
			err := Execute(s, stringGraph("a"), reporter)
			if !errors.Is(err, ErrNodeFailed) {
				t.Fatalf("err = %v, want ErrNodeFailed", err)
			}
			if len(reporter.calls) != 1 {
				t.Fatalf("Reporter called %d times, want 1 before failing", len(reporter.calls))
			}
			if reporter.calls[0].raw != line {
				t.Fatalf("reported raw = %q, want the failing line", reporter.calls[0].raw)
			}
		})
	}
}

func TestExecuteStopsAfterNonzeroStatus(t *testing.T) {
	g := stringGraph("a", "b", "c")
	s := &fakeSession{lines: []string{
		ack(),
		jsonl(`{"request_id":1,"node":{"id":1},"result":{"stdout":"","stderr":"","status":0}}`),
		jsonl(`{"request_id":2,"node":{"id":2},"result":{"stdout":"","stderr":"bad","status":3}}`),
		jsonl(`{"request_id":3,"node":{"id":3},"result":{"stdout":"","stderr":"","status":0}}`),
	}}

	var out bytes.Buffer
	err := Execute(s, g, NewJSONLReporter(&out))
	if !errors.Is(err, ErrNodeFailed) {
		t.Fatalf("err = %v, want ErrNodeFailed", err)
	}
	if got := strings.Count(out.String(), "\n"); got != 2 {
		t.Fatalf("reported %d lines, want 2", got)
	}
	if len(s.sent) != 3 { // bootstrap + node1 + node2
		t.Fatalf("sent %d requests, want 3", len(s.sent))
	}
}

func TestExecuteEncodingErrorStopsBeforeSend(t *testing.T) {
	g := graph.New()
	g.Add(core.ExecVar(), vm.NewPersistentSet([]vm.Value{vm.String("a")})) // unsupported argument
	s := &fakeSession{lines: []string{ack()}}

	var out bytes.Buffer
	err := Execute(s, g, NewJSONLReporter(&out))
	if err == nil || errors.Is(err, ErrNodeFailed) {
		t.Fatalf("err = %v, want an encoding error", err)
	}
	if len(s.sent) != 1 {
		t.Fatalf("sent %d requests, want only the bootstrap (encoding failed before Send)", len(s.sent))
	}
}

func TestExecuteNilReporterFallsBack(t *testing.T) {
	orig := defaultOutput
	var buf bytes.Buffer
	defaultOutput = &buf
	defer func() { defaultOutput = orig }()

	line := jsonl(`{"request_id":1,"node":{"id":1},"result":{"stdout":"","stderr":"","status":0}}`)
	s := &fakeSession{lines: []string{ack(), line}}
	if err := Execute(s, stringGraph("a"), nil); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if buf.String() != line {
		t.Fatalf("fallback output = %q, want %q", buf.String(), line)
	}
}

func TestExecuteEmptyGraph(t *testing.T) {
	s := &fakeSession{lines: []string{ack()}}
	reporter := &recordingReporter{}
	if err := Execute(s, graph.New(), reporter); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if len(reporter.calls) != 0 {
		t.Fatalf("Reporter called %d times for an empty graph, want 0", len(reporter.calls))
	}
	if len(s.sent) != 1 {
		t.Fatalf("sent %d requests, want only the bootstrap", len(s.sent))
	}
}

func TestExecuteRejectsMalformedResponse(t *testing.T) {
	s := &fakeSession{lines: []string{ack(), "not json\n"}}
	reporter := &recordingReporter{}
	err := Execute(s, stringGraph("a"), reporter)
	if err == nil || errors.Is(err, ErrNodeFailed) {
		t.Fatalf("err = %v, want a protocol error", err)
	}
	if len(reporter.calls) != 0 {
		t.Fatalf("Reporter called for a malformed response")
	}
}

func TestExecuteRejectsMismatchedRequestID(t *testing.T) {
	s := &fakeSession{lines: []string{
		ack(),
		jsonl(`{"request_id":99,"node":{"id":1},"result":{"stdout":"","stderr":"","status":0}}`),
	}}
	reporter := &recordingReporter{}
	err := Execute(s, stringGraph("a"), reporter)
	if err == nil || errors.Is(err, ErrNodeFailed) {
		t.Fatalf("err = %v, want a correlation error", err)
	}
	if len(reporter.calls) != 0 {
		t.Fatalf("Reporter called for a mismatched response")
	}
}

func TestExecuteBootstrapError(t *testing.T) {
	s := &fakeSession{lines: []string{
		jsonl(`{"request_id":0,"error":{"type":"SyntaxError","message":"bad syntax","traceback":"Traceback..."}}`),
	}}
	reporter := &recordingReporter{}
	err := Execute(s, stringGraph("a"), reporter)
	if err == nil || !strings.Contains(err.Error(), "SyntaxError") {
		t.Fatalf("err = %v, want a bootstrap SyntaxError", err)
	}
	if len(reporter.calls) != 0 {
		t.Fatalf("Reporter called for a bootstrap error")
	}
	if len(s.sent) != 1 {
		t.Fatalf("sent %d requests, want only the bootstrap", len(s.sent))
	}
}

func TestExecuteRejectsUnexpectedBootstrapRequestID(t *testing.T) {
	s := &fakeSession{lines: []string{jsonl(`{"request_id":7}`)}}
	if err := Execute(s, stringGraph("a"), &recordingReporter{}); err == nil {
		t.Fatal("expected a bootstrap correlation error")
	}
}

func TestExecuteUnregisteredOpSendsNoNodeRequest(t *testing.T) {
	op := vm.NewVar(nil, "ent.test", "custom")
	g := graph.New()
	g.Add(op, vm.String("x"))
	s := &fakeSession{lines: []string{ack()}}
	reporter := &recordingReporter{}

	err := Execute(s, g, reporter)
	if err == nil || errors.Is(err, ErrNodeFailed) {
		t.Fatalf("err = %v, want a dispatch error", err)
	}
	if !strings.Contains(err.Error(), "run-node") {
		t.Fatalf("err = %v, want it to mention run-node", err)
	}
	if len(s.sent) != 1 {
		t.Fatalf("sent %d requests, want only the bootstrap", len(s.sent))
	}
	if len(reporter.calls) != 0 {
		t.Fatalf("Reporter called for an unregistered op")
	}
}

// TestExecuteCustomGoOp proves the engine is op-agnostic: a Go-defined native
// registered on ent.core/run-node executes without any engine changes.
func TestExecuteCustomGoOp(t *testing.T) {
	op := vm.NewVar(nil, "ent.test", "custom")
	fn, err := vm.NativeFnType.Wrap(func(args []vm.Value) (vm.Value, error) {
		ctx, ok := core.UnwrapContext(args[0])
		if !ok {
			return vm.NIL, fmt.Errorf("method: no execution context")
		}
		node, ok := graph.UnwrapNode(args[1])
		if !ok {
			return vm.NIL, fmt.Errorf("method: no node")
		}
		return ctx.RPC(node, "custom-wire", node.Args)
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := core.RegisterMethod(op, fn.(vm.Fn)); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := core.RemoveMethod(op); err != nil {
			t.Fatalf("RemoveMethod: %v", err)
		}
	}()

	g := graph.New()
	g.Add(op, vm.String("x"))
	line := jsonl(`{"request_id":1,"node":{"id":1},"result":{"stdout":"ok","stderr":"","status":0}}`)
	s := &fakeSession{lines: []string{ack(), line}}

	var out bytes.Buffer
	if err := Execute(s, g, NewJSONLReporter(&out)); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if len(s.sent) != 2 {
		t.Fatalf("sent %d requests, want bootstrap + one node", len(s.sent))
	}
	if got := s.sent[1].Request[0]; got != "custom-wire" {
		t.Fatalf("wire op = %v, want custom-wire", got)
	}
	if out.String() != line {
		t.Fatalf("output = %q, want the custom node line", out.String())
	}

	// A failing RPC from a Go-registered op must still surface ErrNodeFailed.
	failLine := jsonl(`{"request_id":1,"node":{"id":1},"result":{"stdout":"","stderr":"bad","status":2}}`)
	failSession := &fakeSession{lines: []string{ack(), failLine}}
	var failOut bytes.Buffer
	err = Execute(failSession, g, NewJSONLReporter(&failOut))
	if !errors.Is(err, ErrNodeFailed) {
		t.Fatalf("Execute on failing custom Go op = %v, want ErrNodeFailed", err)
	}
	if failOut.String() != failLine {
		t.Fatalf("failing custom output = %q, want %q", failOut.String(), failLine)
	}
}

func TestExecuteConcurrent(t *testing.T) {
	const workers = 8
	var wg sync.WaitGroup
	errs := make([]error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			line := jsonl(`{"request_id":1,"node":{"id":1},"result":{"stdout":"","stderr":"","status":0}}`)
			s := &fakeSession{lines: []string{ack(), line}}
			errs[i] = Execute(s, stringGraph("a"), NewJSONLReporter(io.Discard))
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("worker %d: %v", i, err)
		}
	}
}

// factoryFor returns a session factory that always opens s.
func factoryFor(s Session) SessionFactory {
	return func() (Session, error) { return s, nil }
}

func TestRunClosesSession(t *testing.T) {
	s := &fakeSession{lines: []string{ack()}}

	if err := Run(factoryFor(s), graph.New(), NewJSONLReporter(io.Discard)); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !s.closed {
		t.Fatal("session was not closed")
	}
}

func TestRunReportsCloseError(t *testing.T) {
	s := &fakeSession{lines: []string{ack()}, closeErr: errors.New("close boom")}

	err := Run(factoryFor(s), graph.New(), NewJSONLReporter(io.Discard))
	if err == nil || !strings.Contains(err.Error(), "close boom") {
		t.Fatalf("err = %v, want the close error", err)
	}
}

func TestRunKeepsExecutionErrorOverCloseError(t *testing.T) {
	g := stringGraph("a")
	s := &fakeSession{
		lines: []string{
			ack(),
			jsonl(`{"request_id":1,"node":{"id":1},"result":{"stdout":"","stderr":"bad","status":2}}`),
		},
		closeErr: errors.New("close boom"),
	}

	err := Run(factoryFor(s), g, NewJSONLReporter(io.Discard))
	if !errors.Is(err, ErrNodeFailed) {
		t.Fatalf("err = %v, want ErrNodeFailed", err)
	}
	if strings.Contains(err.Error(), "close boom") {
		t.Fatalf("close error replaced the execution error: %v", err)
	}
	if !s.closed {
		t.Fatal("session was not closed after a failed run")
	}
}
