package engine

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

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

func ack() string { return `{"request_id":1}` + "\n" }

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
	nodeID  int
	target  *protocol.NodeRef
	outcome NodeOutcome
}

type reporterState struct {
	calls []reportCall
	err   error
}

// recordingReporter records Reporter invocations. WithTarget returns a view
// that shares the same state and records the active target.
type recordingReporter struct {
	state  *reporterState
	target *protocol.NodeRef
}

func newRecordingReporter() *recordingReporter {
	return &recordingReporter{state: &reporterState{}}
}

func (r *recordingReporter) NodeOutcome(node *graph.Node, outcome NodeOutcome) error {
	r.state.calls = append(r.state.calls, reportCall{nodeID: node.ID, target: r.target, outcome: outcome})
	return r.state.err
}

func (r *recordingReporter) WithTarget(target *protocol.NodeRef) Reporter {
	return &recordingReporter{state: r.state, target: target}
}

// resultOf returns the reported result body of the single call for nodeID.
func (r *recordingReporter) resultOf(nodeID int) any {
	for _, call := range r.state.calls {
		if call.nodeID == nodeID {
			return call.outcome.Result
		}
	}
	return nil
}

func TestExecuteReportsStructuredOutcomes(t *testing.T) {
	g := graph.New()
	g.Add(core.ExecVar(), vm.String("date"))
	second := g.Add(core.ExecVar(), vm.NewArrayVector([]vm.Value{vm.String("date"), vm.String("+%Y")}))
	second.Name = "date2"

	firstLine := jsonl(`{"request_id":2,"node":{"id":1},"result":{"stdout":"a\n","stderr":"","status":0}}`)
	secondLine := jsonl(`{"request_id":3,"node":{"id":2,"name":"date2"},"result":{"stdout":"b\n","stderr":"","status":0}}`)
	s := &fakeSession{lines: []string{ack(), firstLine, secondLine}}

	var out bytes.Buffer
	if err := Execute(s, g, NewJSONLReporter(&out)); err != nil {
		t.Fatalf("Execute: %v", err)
	}

	// The install ack is internal; only node outcomes are reported, projected
	// to JSON with keyword keys and statuses stringified.
	lines := strings.Split(strings.TrimRight(out.String(), "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("output = %q, want 2 lines", out.String())
	}
	for i, want := range []string{
		`{"node":{"id":1},"status":"ok","result":{"status":0,"stderr":"","stdout":"a\n"}}`,
		`{"node":{"id":2,"name":"date2"},"status":"ok","result":{"status":0,"stderr":"","stdout":"b\n"}}`,
	} {
		if lines[i] != want {
			t.Errorf("line %d = %q, want %q", i, lines[i], want)
		}
	}

	if len(s.sent) != 3 {
		t.Fatalf("sent %d requests, want 3", len(s.sent))
	}
	if s.sent[0].RequestID != 1 {
		t.Errorf("install request_id = %d, want 1", s.sent[0].RequestID)
	}
	if s.sent[0].Request[0] != "eval" || s.sent[0].Node != nil {
		t.Errorf("install request = %+v", s.sent[0])
	}
	if src, _ := s.sent[0].Request[1].(string); src == "" {
		t.Errorf("install source is empty")
	}
	for i, want := range []int{2, 3} {
		req := s.sent[i+1]
		if req.RequestID != want {
			t.Errorf("request %d request_id = %d, want %d", i, req.RequestID, want)
		}
		if req.Node == nil || req.Node.ID != i+1 {
			t.Errorf("request %d node = %+v, want id %d", i, req.Node, i+1)
		}
	}
}

func TestExecuteReporterObservesNodesInOrder(t *testing.T) {
	g := stringGraph("a", "b")
	firstLine := jsonl(`{"request_id":2,"node":{"id":1},"result":{"stdout":"","stderr":"","status":0}}`)
	secondLine := jsonl(`{"request_id":3,"node":{"id":2},"result":{"stdout":"","stderr":"","status":0}}`)
	s := &fakeSession{lines: []string{ack(), firstLine, secondLine}}

	reporter := newRecordingReporter()
	if err := Execute(s, g, reporter); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if len(reporter.state.calls) != 2 {
		t.Fatalf("Reporter called %d times, want 2 (bootstrap must not be reported)", len(reporter.state.calls))
	}
	for i, call := range reporter.state.calls {
		if call.nodeID != i+1 {
			t.Errorf("call %d node id = %d, want %d", i, call.nodeID, i+1)
		}
		if call.outcome.Status != statusOK {
			t.Errorf("call %d status = %q, want ok", i, call.outcome.Status)
		}
		if _, ok := call.outcome.Result.(*vm.PersistentMap); !ok {
			t.Errorf("call %d result = %T, want a persistent map", i, call.outcome.Result)
		}
	}
}

func TestExecuteReporterErrorAborts(t *testing.T) {
	boom := errors.New("reporter boom")
	g := stringGraph("a", "b")
	s := &fakeSession{lines: []string{
		ack(),
		jsonl(`{"request_id":2,"node":{"id":1},"result":{"stdout":"","stderr":"","status":0}}`),
		jsonl(`{"request_id":3,"node":{"id":2},"result":{"stdout":"","stderr":"","status":0}}`),
	}}

	reporter := newRecordingReporter()
	reporter.state.err = boom
	err := Execute(s, g, reporter)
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

func TestExecuteReportsFailingNode(t *testing.T) {
	t.Run("nonzero status is a domain failure", func(t *testing.T) {
		line := jsonl(`{"request_id":2,"node":{"id":1},"result":{"stdout":"","stderr":"bad","status":3}}`)
		s := &fakeSession{lines: []string{ack(), line}}
		reporter := newRecordingReporter()
		err := Execute(s, stringGraph("a"), reporter)
		if !errors.Is(err, ErrNodeFailed) {
			t.Fatalf("err = %v, want ErrNodeFailed", err)
		}
		if len(reporter.state.calls) != 1 || reporter.state.calls[0].outcome.Status != statusFailed {
			t.Fatalf("reporter calls = %+v, want one failed outcome", reporter.state.calls)
		}
	})

	t.Run("operator error is an execution error", func(t *testing.T) {
		line := jsonl(`{"request_id":2,"node":{"id":1},"error":{"type":"FileNotFoundError","message":"boom"}}`)
		s := &fakeSession{lines: []string{ack(), line}}
		reporter := newRecordingReporter()
		err := Execute(s, stringGraph("a"), reporter)
		if err == nil || errors.Is(err, ErrNodeFailed) {
			t.Fatalf("err = %v, want a printed operator error", err)
		}
		if !strings.Contains(err.Error(), "FileNotFoundError") {
			t.Fatalf("err = %v, want the operator type", err)
		}
		if len(reporter.state.calls) != 1 || reporter.state.calls[0].outcome.Error == nil {
			t.Fatalf("reporter calls = %+v, want one failed outcome with an error envelope", reporter.state.calls)
		}
	})
}

func TestExecuteStopsAfterNonzeroStatus(t *testing.T) {
	g := stringGraph("a", "b", "c")
	s := &fakeSession{lines: []string{
		ack(),
		jsonl(`{"request_id":2,"node":{"id":1},"result":{"stdout":"","stderr":"","status":0}}`),
		jsonl(`{"request_id":3,"node":{"id":2},"result":{"stdout":"","stderr":"bad","status":3}}`),
		jsonl(`{"request_id":4,"node":{"id":3},"result":{"stdout":"","stderr":"","status":0}}`),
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
	// A Go-registered op calls ctx.RPC directly, so no operator install is sent
	// before the encoding guard rejects the argument.
	op, cleanup := nativeOp(t, func(ctx core.ExecContext, node *graph.Node) (vm.Value, error) {
		return ctx.RPC(node, "exec", []vm.Value{vm.NewPersistentSet([]vm.Value{vm.String("a")})})
	})
	defer cleanup()
	g := graph.New()
	g.Add(op)
	s := &fakeSession{}

	var out bytes.Buffer
	err := Execute(s, g, NewJSONLReporter(&out))
	if err == nil || errors.Is(err, ErrNodeFailed) {
		t.Fatalf("err = %v, want an encoding error", err)
	}
	// The encoding error must fail before even opening the session.
	if len(s.sent) != 0 {
		t.Fatalf("sent %d requests, want 0 (encoding failed before session open)", len(s.sent))
	}
}

func TestExecuteNilReporterFallsBack(t *testing.T) {
	orig := defaultOutput
	var buf bytes.Buffer
	defaultOutput = &buf
	defer func() { defaultOutput = orig }()

	line := jsonl(`{"request_id":2,"node":{"id":1},"result":{"stdout":"","stderr":"","status":0}}`)
	s := &fakeSession{lines: []string{ack(), line}}
	if err := Execute(s, stringGraph("a"), nil); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if !strings.Contains(buf.String(), `"status":"ok"`) {
		t.Fatalf("fallback output = %q, want a structured ok outcome", buf.String())
	}
}

func TestExecuteEmptyGraph(t *testing.T) {
	s := &fakeSession{lines: []string{ack()}}
	reporter := newRecordingReporter()
	if err := Execute(s, graph.New(), reporter); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if len(reporter.state.calls) != 0 {
		t.Fatalf("Reporter called %d times for an empty graph, want 0", len(reporter.state.calls))
	}
	// Lazy sessions: an empty graph never opens or bootstraps the session.
	if len(s.sent) != 0 {
		t.Fatalf("sent %d requests, want 0 (empty graph must not bootstrap)", len(s.sent))
	}
}

func TestExecuteRejectsMalformedResponse(t *testing.T) {
	s := &fakeSession{lines: []string{ack(), "not json\n"}}
	reporter := newRecordingReporter()
	err := Execute(s, stringGraph("a"), reporter)
	if err == nil || errors.Is(err, ErrNodeFailed) {
		t.Fatalf("err = %v, want a protocol error", err)
	}
	if len(reporter.state.calls) != 1 || reporter.state.calls[0].outcome.Status != statusFailed {
		t.Fatalf("reporter calls = %+v, want one failed outcome", reporter.state.calls)
	}
}

func TestExecuteRejectsMismatchedRequestID(t *testing.T) {
	s := &fakeSession{lines: []string{
		ack(),
		jsonl(`{"request_id":100,"node":{"id":1},"result":{"stdout":"","stderr":"","status":0}}`),
	}}
	reporter := newRecordingReporter()
	err := Execute(s, stringGraph("a"), reporter)
	if err == nil || errors.Is(err, ErrNodeFailed) {
		t.Fatalf("err = %v, want a correlation error", err)
	}
	if len(reporter.state.calls) != 1 || reporter.state.calls[0].outcome.Status != statusFailed {
		t.Fatalf("reporter calls = %+v, want one failed outcome", reporter.state.calls)
	}
}

func TestExecuteInstallError(t *testing.T) {
	s := &fakeSession{lines: []string{
		jsonl(`{"request_id":1,"error":{"type":"SyntaxError","message":"bad syntax","traceback":"Traceback..."}}`),
	}}
	reporter := newRecordingReporter()
	err := Execute(s, stringGraph("a"), reporter)
	if err == nil || !strings.Contains(err.Error(), "SyntaxError") {
		t.Fatalf("err = %v, want an install SyntaxError", err)
	}
	if len(reporter.state.calls) != 1 || reporter.state.calls[0].outcome.Status != statusFailed {
		t.Fatalf("reporter calls = %+v, want one failed outcome", reporter.state.calls)
	}
	if len(s.sent) != 1 {
		t.Fatalf("sent %d requests, want only the install eval", len(s.sent))
	}
}

func TestExecuteRejectsUnexpectedInstallRequestID(t *testing.T) {
	s := &fakeSession{lines: []string{jsonl(`{"request_id":8}`)}}
	if err := Execute(s, stringGraph("a"), newRecordingReporter()); err == nil {
		t.Fatal("expected an install correlation error")
	}
}

func TestExecuteUnregisteredOpSendsNoNodeRequest(t *testing.T) {
	op := vm.NewVar(nil, "ent.test", "custom")
	g := graph.New()
	g.Add(op, vm.String("x"))
	s := &fakeSession{lines: []string{ack()}}
	reporter := newRecordingReporter()

	err := Execute(s, g, reporter)
	if err == nil || errors.Is(err, ErrNodeFailed) {
		t.Fatalf("err = %v, want a dispatch error", err)
	}
	if !strings.Contains(err.Error(), "run-node") {
		t.Fatalf("err = %v, want it to mention run-node", err)
	}
	if len(s.sent) != 0 {
		t.Fatalf("sent %d requests, want 0 (dispatch failed before bootstrap)", len(s.sent))
	}
	if len(reporter.state.calls) != 1 || reporter.state.calls[0].outcome.Status != statusFailed {
		t.Fatalf("reporter calls = %+v, want one failed outcome", reporter.state.calls)
	}
}

// TestExecuteCustomGoOp proves the engine is op-agnostic: a Go-defined native
// registered on ent.core/run-node executes without any engine changes.
func TestExecuteCustomGoOp(t *testing.T) {
	op, cleanup := nativeOp(t, func(ctx core.ExecContext, node *graph.Node) (vm.Value, error) {
		if _, err := ctx.RPC(node, "custom-wire", node.Args); err != nil {
			return vm.NIL, err
		}
		return nil, nil
	})
	defer cleanup()
	g := graph.New()
	g.Add(op, vm.String("x"))
	line := jsonl(`{"request_id":1,"node":{"id":1},"result":{"stdout":"ok","stderr":"","status":0}}`)
	s := &fakeSession{lines: []string{line}}

	var out bytes.Buffer
	if err := Execute(s, g, NewJSONLReporter(&out)); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if len(s.sent) != 1 {
		t.Fatalf("sent %d requests, want one node", len(s.sent))
	}
	if got := s.sent[0].Request[0]; got != "custom-wire" {
		t.Fatalf("wire op = %v, want custom-wire", got)
	}
	if !strings.Contains(out.String(), `"node":{"id":1},"status":"ok"`) {
		t.Fatalf("output = %q, want a structured ok outcome", out.String())
	}

	// A custom op that ignores a nonzero result status succeeds: the status is
	// ordinary operator data, not an engine-level failure.
	statusLine := jsonl(`{"request_id":1,"node":{"id":1},"result":{"stdout":"","stderr":"bad","status":2}}`)
	statusSession := &fakeSession{lines: []string{statusLine}}
	var statusOut bytes.Buffer
	if err := Execute(statusSession, g, NewJSONLReporter(&statusOut)); err != nil {
		t.Fatalf("Execute with nonzero operator status = %v, want success", err)
	}
}

// nativeOp registers a temporary Go method on ent.core/run-node and returns the
// operator var plus a cleanup. The method receives the unwrapped ExecContext.
func nativeOp(t *testing.T, run func(core.ExecContext, *graph.Node) (vm.Value, error)) (*vm.Var, func()) {
	t.Helper()
	op := vm.NewVar(nil, "ent.test", fmt.Sprintf("test-op-%d", testOpSeq))
	testOpSeq++
	fn, err := vm.NativeFnType.Wrap(func(args []vm.Value) (vm.Value, error) {
		ctx, ok := core.UnwrapContext(args[0])
		if !ok {
			return vm.NIL, fmt.Errorf("method: no execution context")
		}
		node, ok := graph.UnwrapNode(args[1])
		if !ok {
			return vm.NIL, fmt.Errorf("method: no node")
		}
		return run(ctx, node)
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := core.RegisterMethod(op, fn.(vm.Fn)); err != nil {
		t.Fatal(err)
	}
	return op, func() {
		if err := core.RemoveMethod(op); err != nil {
			t.Fatalf("RemoveMethod: %v", err)
		}
	}
}

var testOpSeq int

func TestExecuteConcurrent(t *testing.T) {
	const workers = 8
	var wg sync.WaitGroup
	errs := make([]error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			line := jsonl(`{"request_id":2,"node":{"id":1},"result":{"stdout":"","stderr":"","status":0}}`)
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

// TestRunLazySessionLifecycle verifies that Run opens and bootstraps the
// session only when a node needs it, and reuses both for later nodes.
func TestRunLazySessionLifecycle(t *testing.T) {
	t.Run("empty graph never opens", func(t *testing.T) {
		opens := 0
		err := Run(func() (Session, error) {
			opens++
			return &fakeSession{lines: []string{ack()}}, nil
		}, graph.New(), NewJSONLReporter(io.Discard))
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if opens != 0 {
			t.Fatalf("open called %d times for an empty graph, want 0", opens)
		}
	})

	t.Run("first rpc opens and bootstraps once", func(t *testing.T) {
		opens := 0
		var s *fakeSession
		line := jsonl(`{"request_id":2,"node":{"id":1},"result":{"stdout":"","stderr":"","status":0}}`)
		err := Run(func() (Session, error) {
			opens++
			s = &fakeSession{lines: []string{ack(), line}}
			return s, nil
		}, stringGraph("a"), NewJSONLReporter(io.Discard))
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if opens != 1 {
			t.Fatalf("open called %d times, want 1", opens)
		}
		if len(s.sent) != 2 {
			t.Fatalf("sent %d requests, want bootstrap + node", len(s.sent))
		}
		if !s.closed {
			t.Fatal("Run did not close the opened session")
		}
	})
}

func TestRunClosesSession(t *testing.T) {
	s := &fakeSession{lines: []string{
		ack(),
		jsonl(`{"request_id":2,"node":{"id":1},"result":{"stdout":"","stderr":"","status":0}}`),
	}}

	if err := Run(factoryFor(s), stringGraph("a"), NewJSONLReporter(io.Discard)); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !s.closed {
		t.Fatal("session was not closed")
	}
}

func TestRunReportsCloseError(t *testing.T) {
	s := &fakeSession{
		lines: []string{
			ack(),
			jsonl(`{"request_id":2,"node":{"id":1},"result":{"stdout":"","stderr":"","status":0}}`),
		},
		closeErr: errors.New("close boom"),
	}

	err := Run(factoryFor(s), stringGraph("a"), NewJSONLReporter(io.Discard))
	if err == nil || !strings.Contains(err.Error(), "close boom") {
		t.Fatalf("err = %v, want the close error", err)
	}
}

func TestRunKeepsExecutionErrorOverCloseError(t *testing.T) {
	g := stringGraph("a")
	s := &fakeSession{
		lines: []string{
			ack(),
			jsonl(`{"request_id":2,"node":{"id":1},"result":{"stdout":"","stderr":"bad","status":2}}`),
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

// TestEnsurePythonOpInstallsOnce verifies the operator install path: it uses the
// internal eval channel, is never forwarded to the Reporter, and is cached per
// session.
func TestEnsurePythonOpInstallsOnce(t *testing.T) {
	var installs int
	op, cleanup := nativeOp(t, func(ctx core.ExecContext, node *graph.Node) (vm.Value, error) {
		if err := ctx.EnsurePythonOp("qemu_vm", "OPERATORS['qemu_vm'] = lambda x: x"); err != nil {
			return vm.NIL, err
		}
		installs++
		if err := ctx.EnsurePythonOp("qemu_vm", "ignored second source"); err != nil {
			return vm.NIL, err
		}
		return vm.NIL, nil
	})
	defer cleanup()

	g := graph.New()
	g.Add(op)
	g.Add(op) // second node must reuse the cached install

	reporter := newRecordingReporter()
	s := &fakeSession{lines: []string{
		jsonl(`{"request_id":1}`), // eval ack for the first install
	}}
	if err := Execute(s, g, reporter); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if installs != 2 {
		t.Fatalf("method ran %d times, want 2", installs)
	}
	// One eval install only; the second node reuses the cached install.
	if len(s.sent) != 1 {
		t.Fatalf("sent %d requests, want one eval", len(s.sent))
	}
	if got := s.sent[0].Request[0]; got != "eval" {
		t.Fatalf("install request op = %v, want eval", got)
	}
	if s.sent[0].RequestID != 1 {
		t.Fatalf("install request_id = %d, want 1", s.sent[0].RequestID)
	}
	// The install ack is internal; only the two node outcomes are reported.
	if len(reporter.state.calls) != 2 {
		t.Fatalf("Reporter saw %d calls, want 2 node outcomes", len(reporter.state.calls))
	}
	for _, call := range reporter.state.calls {
		if call.outcome.Error != nil {
			t.Fatalf("node %d reported an install error: %+v", call.nodeID, call.outcome.Error)
		}
	}
}

// TestReporterTargetAttribution verifies structured outcome attribution and
// keyword-to-string projection.
func TestReporterTargetAttribution(t *testing.T) {
	target := &protocol.NodeRef{ID: 7, Name: "vm"}

	t.Run("target attributed", func(t *testing.T) {
		var buf bytes.Buffer
		rep := NewJSONLReporter(&buf).WithTarget(target)
		res := vm.NewPersistentMap([]vm.Value{vm.Keyword("stdout"), vm.String("a<b"), vm.Keyword("status"), vm.MakeInt(0)})
		if err := rep.NodeOutcome(&graph.Node{ID: 2}, NodeOutcome{Status: "ok", Result: res}); err != nil {
			t.Fatal(err)
		}
		want := `{"target":{"id":7,"name":"vm"},"node":{"id":2},"status":"ok","result":{"status":0,"stdout":"a<b"}}` + "\n"
		if buf.String() != want {
			t.Fatalf("output = %q, want %q", buf.String(), want)
		}
	})

	t.Run("without target", func(t *testing.T) {
		var buf bytes.Buffer
		res := vm.NewPersistentMap([]vm.Value{vm.Keyword("a"), vm.String("<b>")})
		if err := NewJSONLReporter(&buf).NodeOutcome(&graph.Node{ID: 3}, NodeOutcome{Status: "ok", Result: res}); err != nil {
			t.Fatal(err)
		}
		want := `{"node":{"id":3},"status":"ok","result":{"a":"<b>"}}` + "\n"
		if buf.String() != want {
			t.Fatalf("output = %q, want %q", buf.String(), want)
		}
	})

	t.Run("nested target replaces", func(t *testing.T) {
		var buf bytes.Buffer
		inner := &protocol.NodeRef{ID: 9}
		rep := NewJSONLReporter(&buf).WithTarget(target).WithTarget(inner)
		if err := rep.NodeOutcome(&graph.Node{ID: 2}, NodeOutcome{Status: "ok"}); err != nil {
			t.Fatal(err)
		}
		want := `{"target":{"id":9},"node":{"id":2},"status":"ok"}` + "\n"
		if buf.String() != want {
			t.Fatalf("output = %q, want %q", buf.String(), want)
		}
	})

	t.Run("failure envelope", func(t *testing.T) {
		var buf bytes.Buffer
		err := NewJSONLReporter(&buf).NodeOutcome(&graph.Node{ID: 3, Name: "r"}, NodeOutcome{Status: "failed", Error: &NodeError{Type: "NodeStatusFailed", Message: "boom"}})
		if err != nil {
			t.Fatal(err)
		}
		want := `{"node":{"id":3,"name":"r"},"status":"failed","error":{"type":"NodeStatusFailed","message":"boom"}}`
		if got := strings.TrimSpace(buf.String()); got != want {
			t.Fatalf("result = %q, want %q", got, want)
		}
	})
}

// coreVar returns a public ent.core var by name.
func coreVar(t *testing.T, name string) *vm.Var {
	t.Helper()
	v := core.Namespace().LookupLocal(vm.Symbol(name))
	if v == nil {
		t.Fatalf("ent.core/%s is not defined", name)
	}
	return v
}

func cleanupGraph(t *testing.T, body, cleanup *graph.Graph) *graph.Graph {
	t.Helper()
	g := graph.New()
	g.Add(coreVar(t, "with-cleanup"), graph.WrapGraph(body), graph.WrapGraph(cleanup))
	return g
}

func TestExecuteWithCleanup(t *testing.T) {
	body := stringGraph("body")
	cleanup := stringGraph("cleanup")

	newSession := func(bodyLine, cleanupLine string) *fakeSession {
		return &fakeSession{lines: []string{ack(), bodyLine, cleanupLine}}
	}
	okBody := jsonl(`{"request_id":2,"node":{"id":1},"result":{"stdout":"","stderr":"","status":0}}`)
	okCleanup := jsonl(`{"request_id":3,"node":{"id":1},"result":{"stdout":"","stderr":"","status":0}}`)
	failBody := jsonl(`{"request_id":2,"node":{"id":1},"result":{"stdout":"","stderr":"bad","status":1}}`)

	t.Run("success", func(t *testing.T) {
		s := newSession(okBody, okCleanup)
		var out bytes.Buffer
		if err := Execute(s, cleanupGraph(t, body, cleanup), NewJSONLReporter(&out)); err != nil {
			t.Fatalf("Execute: %v", err)
		}
		if got := strings.Count(out.String(), "\n"); got != 3 {
			t.Fatalf("reported %d lines, want body + cleanup + container", got)
		}
	})

	t.Run("body failure still runs cleanup", func(t *testing.T) {
		s := newSession(failBody, okCleanup)
		var out bytes.Buffer
		err := Execute(s, cleanupGraph(t, body, cleanup), NewJSONLReporter(&out))
		if !errors.Is(err, ErrNodeFailed) {
			t.Fatalf("err = %v, want ErrNodeFailed", err)
		}
		if got := strings.Count(out.String(), "\n"); got != 3 {
			t.Fatalf("reported %d lines, want body + cleanup + container", got)
		}
	})

	t.Run("dual ErrNodeFailed returns body failure", func(t *testing.T) {
		failCleanup := jsonl(`{"request_id":3,"node":{"id":1},"result":{"stdout":"","stderr":"bad","status":3}}`)
		s := newSession(failBody, failCleanup)
		err := Execute(s, cleanupGraph(t, body, cleanup), NewJSONLReporter(io.Discard))
		if !errors.Is(err, ErrNodeFailed) {
			t.Fatalf("err = %v, want ErrNodeFailed", err)
		}
	})

	t.Run("body failure with non-node cleanup failure", func(t *testing.T) {
		boom := errors.New("cleanup exploded")
		op, unregister := nativeOp(t, func(core.ExecContext, *graph.Node) (vm.Value, error) {
			return vm.NIL, boom
		})
		defer unregister()
		badCleanup := graph.New()
		badCleanup.Add(op)

		s := newSession(failBody, "") // cleanup never reaches the wire
		err := Execute(s, cleanupGraph(t, body, badCleanup), NewJSONLReporter(io.Discard))
		if err == nil {
			t.Fatal("expected an error")
		}
		if errors.Is(err, ErrNodeFailed) {
			t.Fatalf("err = %v, must NOT be ErrNodeFailed (it must not hide the cleanup failure)", err)
		}
		if !strings.Contains(err.Error(), "cleanup failed after node failure") {
			t.Fatalf("err = %v, want the cleanup-after-failure message", err)
		}
	})
}

// sshTargetNodeData builds the runtime node data a running target node exposes.
func sshTargetNodeData() *vm.PersistentMap {
	desc := vm.NewPersistentMap([]vm.Value{
		vm.Keyword("type"), vm.Keyword("ssh"),
		vm.Keyword("host"), vm.String("127.0.0.1"),
		vm.Keyword("port"), vm.MakeInt(2222),
		vm.Keyword("user"), vm.String("ent"),
		vm.Keyword("key_path"), vm.String("/k"),
	})
	return vm.NewPersistentMap([]vm.Value{vm.Keyword("target"), desc})
}

func TestExecuteRunTargets(t *testing.T) {
	regOp, unregister := nativeOp(t, func(ctx core.ExecContext, node *graph.Node) (vm.Value, error) {
		if err := ctx.SetNodeData(node, sshTargetNodeData()); err != nil {
			return vm.NIL, err
		}
		return vm.NIL, nil
	})
	defer unregister()

	sub := stringGraph("date")
	innerLine := jsonl(`{"request_id":2,"node":{"id":1},"result":{"stdout":"now\n","stderr":"","status":0}}`)

	buildGraph := func(t *testing.T, targetNodes ...*graph.Node) *graph.Graph {
		t.Helper()
		g := graph.New()
		refs := make([]vm.Value, 0, len(targetNodes))
		for _, n := range targetNodes {
			refs = append(refs, graph.WrapNode(n))
		}
		g.Add(coreVar(t, "run"), vm.NewArrayVector(refs), graph.WrapGraph(sub))
		return g
	}

	t.Run("single target", func(t *testing.T) {
		var targetSession *fakeSession
		var openedTarget core.Target
		orig := openTargetSession
		openTargetSession = func(tg core.Target) (Session, error) {
			openedTarget = tg
			targetSession = &fakeSession{lines: []string{ack(), innerLine}}
			return targetSession, nil
		}
		defer func() { openTargetSession = orig }()

		g := graph.New()
		regNode := g.Add(regOp)
		g.Add(coreVar(t, "run"), vm.NewArrayVector([]vm.Value{graph.WrapNode(regNode)}), graph.WrapGraph(sub))

		main := &fakeSession{}
		var out bytes.Buffer
		if err := Execute(main, g, NewJSONLReporter(&out)); err != nil {
			t.Fatalf("Execute: %v", err)
		}
		if openedTarget.Host != "127.0.0.1" || openedTarget.Port != 2222 || openedTarget.User != "ent" {
			t.Fatalf("opened target = %+v", openedTarget)
		}
		if targetSession == nil {
			t.Fatal("target session was never opened")
		}
		if !targetSession.closed {
			t.Fatal("target session was not closed")
		}
		// The inner outcome is attributed to the target node (id 1).
		attributed := `{"target":{"id":1},"node":{"id":1},"status":"ok","result":{"status":0,"stderr":"","stdout":"now\n"}}`
		if !strings.Contains(out.String(), attributed) {
			t.Fatalf("output = %q, want it to contain %q", out.String(), attributed)
		}
		// The run completion record is controller-side (no target attribution).
		if !strings.Contains(out.String(), `"result":{"status":0,"targets":[{"id":1}]}`) {
			t.Fatalf("output = %q, want a run completion record", out.String())
		}
		// The controller session must never be opened: no RPC happens on it.
		if len(main.sent) != 0 {
			t.Fatalf("controller sent %d requests, want 0", len(main.sent))
		}
	})

	t.Run("multiple targets sequential", func(t *testing.T) {
		var sessions []*fakeSession
		orig := openTargetSession
		openTargetSession = func(core.Target) (Session, error) {
			s := &fakeSession{lines: []string{ack(), innerLine}}
			sessions = append(sessions, s)
			return s, nil
		}
		defer func() { openTargetSession = orig }()

		g := graph.New()
		regA := g.Add(regOp)
		regB := g.Add(regOp)
		g.Add(coreVar(t, "run"), vm.NewArrayVector([]vm.Value{graph.WrapNode(regA), graph.WrapNode(regB)}), graph.WrapGraph(sub))

		var out bytes.Buffer
		if err := Execute(&fakeSession{}, g, NewJSONLReporter(&out)); err != nil {
			t.Fatalf("Execute: %v", err)
		}
		if len(sessions) != 2 {
			t.Fatalf("opened %d target sessions, want 2", len(sessions))
		}
		for i, s := range sessions {
			if !s.closed {
				t.Fatalf("target session %d was not closed", i)
			}
		}
	})

	t.Run("missing target data errors", func(t *testing.T) {
		unreg := &graph.Node{ID: 42}
		g := buildGraph(t, unreg)
		err := Execute(&fakeSession{}, g, NewJSONLReporter(io.Discard))
		if err == nil || !strings.Contains(err.Error(), ":target") {
			t.Fatalf("err = %v, want a missing-target error", err)
		}
	})
}

// TestExecuteWithCleanupSharesNodeState verifies that a body node's runtime data
// is visible to a cleanup node, because both sub-graphs run against the same
// execution context.
func TestExecuteWithCleanupSharesNodeState(t *testing.T) {
	var writerNode *graph.Node
	var got *vm.PersistentMap
	var found bool
	writer, unregisterW := nativeOp(t, func(ctx core.ExecContext, node *graph.Node) (vm.Value, error) {
		ctx.SetNodeData(node, vm.NewPersistentMap([]vm.Value{vm.Keyword("fact"), vm.String("shared")}))
		return nil, nil
	})
	defer unregisterW()
	reader, unregisterR := nativeOp(t, func(ctx core.ExecContext, node *graph.Node) (vm.Value, error) {
		got, found = ctx.LookupNodeData(writerNode)
		return nil, nil
	})
	defer unregisterR()

	body := graph.New()
	writerNode = body.Add(writer)
	cleanup := graph.New()
	cleanup.Add(reader)

	g := cleanupGraph(t, body, cleanup)
	if err := Execute(&fakeSession{}, g, NewJSONLReporter(io.Discard)); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if !found {
		t.Fatal("cleanup could not read the body node's runtime data")
	}
	if got.ValueAt(vm.Keyword("fact")) != vm.Value(vm.String("shared")) {
		t.Fatalf("cleanup read fact = %v, want shared", got.ValueAt(vm.Keyword("fact")))
	}
}

// --- parallel ---

// opBranch returns a one-node graph whose node runs op.
func opBranch(op *vm.Var) *graph.Graph {
	g := graph.New()
	g.Add(op)
	return g
}

// TestRunParallelRunsBranchesConcurrently proves branches genuinely overlap: if
// RunParallel were sequential, the second branch could never start while the
// first is blocked, and the test times out.
func TestRunParallelRunsBranchesConcurrently(t *testing.T) {
	started := make(chan struct{}, 2)
	release := make(chan struct{})
	op, cleanup := nativeOp(t, func(core.ExecContext, *graph.Node) (vm.Value, error) {
		started <- struct{}{}
		<-release
		return nil, nil
	})
	defer cleanup()

	ctx := newExecContext(nil, nil, NewJSONLReporter(io.Discard))
	reportNode := graph.New().Add(op)
	done := make(chan error, 1)
	go func() {
		_, err := ctx.RunParallel(reportNode, []*graph.Graph{opBranch(op), opBranch(op)})
		done <- err
	}()

	for i := 0; i < 2; i++ {
		select {
		case <-started:
		case <-time.After(5 * time.Second):
			close(release)
			t.Fatalf("only %d branch(es) started; RunParallel is not concurrent", i)
		}
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatalf("RunParallel: %v", err)
	}
}

// TestRunParallelWaitsForAllBranches proves a failing branch does not abort a
// still-running sibling (which would skip a sibling VM's cleanup).
func TestRunParallelWaitsForAllBranches(t *testing.T) {
	siblingStarted := make(chan struct{})
	release := make(chan struct{})
	var siblingDone atomic.Bool
	failOp, unregFail := nativeOp(t, func(core.ExecContext, *graph.Node) (vm.Value, error) {
		return nil, errors.New("boom")
	})
	defer unregFail()
	waitOp, unregWait := nativeOp(t, func(core.ExecContext, *graph.Node) (vm.Value, error) {
		close(siblingStarted)
		<-release
		siblingDone.Store(true)
		return nil, nil
	})
	defer unregWait()

	ctx := newExecContext(nil, nil, NewJSONLReporter(io.Discard))
	reportNode := graph.New().Add(failOp)
	done := make(chan error, 1)
	go func() {
		_, err := ctx.RunParallel(reportNode, []*graph.Graph{opBranch(failOp), opBranch(waitOp)})
		done <- err
	}()

	select {
	case <-siblingStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("sibling branch never started")
	}
	// The failing branch has finished, but RunParallel must still be blocked on
	// its sibling rather than returning early.
	select {
	case err := <-done:
		t.Fatalf("RunParallel returned while a sibling was still running: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	err := <-done
	if err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("err = %v, want the branch failure", err)
	}
	if !siblingDone.Load() {
		t.Fatal("sibling branch was aborted before it could finish")
	}
}

// rpcFailOp returns a node op that performs one RPC, which a failing fake
// session turns into core.ErrNodeFailed.
func rpcFailOp(t *testing.T) (*vm.Var, func()) {
	t.Helper()
	return nativeOp(t, func(ctx core.ExecContext, node *graph.Node) (vm.Value, error) {
		_, err := ctx.RPC(node, "wire", nil)
		return vm.NIL, err
	})
}

// failLine is a node response with a nonzero status.
func failLine() string {
	return jsonl(`{"request_id":1,"node":{"id":1},"result":{"stdout":"","stderr":"","status":1}}`)
}

// statusFailOp returns a node op that sets a domain :status :failed outcome.
func statusFailOp(t *testing.T) (*vm.Var, func()) {
	t.Helper()
	return nativeOp(t, func(ctx core.ExecContext, node *graph.Node) (vm.Value, error) {
		data := vm.NewPersistentMap([]vm.Value{
			vm.Keyword("status"), vm.Keyword("failed"),
			vm.Keyword("result"), vm.NewPersistentMap([]vm.Value{vm.Keyword("message"), vm.String("boom")}),
		})
		return nil, ctx.SetNodeData(node, data)
	})
}

func TestRunParallelAllNodeFailuresReturnSentinel(t *testing.T) {
	op, cleanup := statusFailOp(t)
	defer cleanup()
	ctx := newExecContext(nil, nil, NewJSONLReporter(io.Discard))
	reportNode := graph.New().Add(op)
	_, err := ctx.RunParallel(reportNode, []*graph.Graph{opBranch(op), opBranch(op)})
	if err != core.ErrNodeFailed {
		t.Fatalf("err = %v, want the exact ErrNodeFailed sentinel", err)
	}
}

func TestRunParallelMixedFailureJoinsNonNodeErrors(t *testing.T) {
	failOp, unregFail := statusFailOp(t)
	defer unregFail()
	plainOp, unregPlain := nativeOp(t, func(core.ExecContext, *graph.Node) (vm.Value, error) {
		return nil, errors.New("boom")
	})
	defer unregPlain()

	open := func() (Session, error) {
		return &fakeSession{lines: []string{failLine()}}, nil
	}
	ctx := newExecContext(open, nil, NewJSONLReporter(io.Discard))
	reportNode := graph.New().Add(failOp)
	_, err := ctx.RunParallel(reportNode, []*graph.Graph{opBranch(failOp), opBranch(plainOp)})
	if err == nil {
		t.Fatal("expected an error")
	}
	if errors.Is(err, core.ErrNodeFailed) {
		t.Fatalf("err = %v, must not expose ErrNodeFailed in the unwrap chain", err)
	}
	if !strings.Contains(err.Error(), "boom") || !strings.Contains(err.Error(), "parallel branch") {
		t.Fatalf("err = %v, want the plain branch error attributed to its name", err)
	}
}

func TestRunParallelOpensIsolatedSessions(t *testing.T) {
	op, cleanup := rpcFailOp(t)
	defer cleanup()
	var opens int32
	var mu sync.Mutex
	var sessions []*fakeSession
	open := func() (Session, error) {
		atomic.AddInt32(&opens, 1)
		s := &fakeSession{lines: []string{failLine()}}
		mu.Lock()
		sessions = append(sessions, s)
		mu.Unlock()
		return s, nil
	}
	ctx := newExecContext(open, nil, NewJSONLReporter(io.Discard))
	reportNode := graph.New().Add(op)
	_, _ = ctx.RunParallel(reportNode, []*graph.Graph{opBranch(op), opBranch(op)})
	if opens != 2 {
		t.Fatalf("opened %d sessions, want one per branch", opens)
	}
	for i, s := range sessions {
		if len(s.sent) != 1 {
			t.Fatalf("session %d sent %d requests, want 1", i, len(s.sent))
		}
	}
}

func TestRunParallelMergesBranchState(t *testing.T) {
	var nodeA, nodeB *graph.Node
	writer, cleanup := nativeOp(t, func(ctx core.ExecContext, node *graph.Node) (vm.Value, error) {
		data := vm.NewPersistentMap([]vm.Value{
			vm.Keyword("id"), vm.MakeInt(node.ID),
			vm.Keyword("target"), vm.NewPersistentMap([]vm.Value{
				vm.Keyword("type"), vm.Keyword("ssh"),
				vm.Keyword("host"), vm.String(fmt.Sprintf("h%d", node.ID)),
				vm.Keyword("port"), vm.MakeInt(22),
				vm.Keyword("user"), vm.String("ent"),
				vm.Keyword("key_path"), vm.String("/k"),
			}),
		})
		return nil, ctx.SetNodeData(node, data)
	})
	defer cleanup()

	branchA := graph.New()
	nodeA = branchA.Add(writer)
	branchB := graph.New()
	nodeB = branchB.Add(writer)

	ctx := newExecContext(nil, nil, NewJSONLReporter(io.Discard))
	reportNode := graph.New().Add(writer)
	if _, err := ctx.RunParallel(reportNode, []*graph.Graph{branchA, branchB}); err != nil {
		t.Fatalf("RunParallel: %v", err)
	}
	for name, node := range map[string]*graph.Node{"nodeA": nodeA, "nodeB": nodeB} {
		data, ok := ctx.LookupNodeData(node)
		if !ok || data.ValueAt(vm.Keyword("id")) != vm.MakeInt(1) {
			t.Fatalf("%s data = %v (ok=%v), want id 1", name, data, ok)
		}
		if got := data.ValueAt(vm.Keyword("target")); got != nil && got != vm.NIL {
			t.Fatalf("%s leaked a child-produced :target upward: %v", name, got)
		}
	}
}

// TestRunParallelDuplicateGraphStaysIsolated passes the same graph twice and
// proves the branch-local state is discarded (never nondeterministically
// clobbered) because two branches wrote the same canonical node.
func TestRunParallelDuplicateGraphStaysIsolated(t *testing.T) {
	writer, cleanup := nativeOp(t, func(ctx core.ExecContext, node *graph.Node) (vm.Value, error) {
		ctx.SetNodeData(node, vm.NewPersistentMap([]vm.Value{vm.Keyword("x"), vm.MakeInt(1)}))
		return nil, nil
	})
	defer cleanup()

	branch := graph.New()
	node := branch.Add(writer)
	ctx := newExecContext(nil, nil, NewJSONLReporter(io.Discard))
	reportNode := graph.New().Add(writer)
	if _, err := ctx.RunParallel(reportNode, []*graph.Graph{branch, branch}); err != nil {
		t.Fatalf("RunParallel: %v", err)
	}
	if _, ok := ctx.LookupNodeData(node); ok {
		t.Fatal("state written by two branches must not be merged")
	}
}

func TestRunParallelInheritsParentState(t *testing.T) {
	prior := graph.New().Add(coreVar(t, "exec"))
	stored := vm.NewPersistentMap([]vm.Value{
		vm.Keyword("fact"), vm.String("prior"),
		vm.Keyword("target"), vm.NewPersistentMap([]vm.Value{
			vm.Keyword("type"), vm.Keyword("ssh"),
			vm.Keyword("host"), vm.String("prior"),
			vm.Keyword("port"), vm.MakeInt(22),
			vm.Keyword("user"), vm.String("ent"),
			vm.Keyword("key_path"), vm.String("/k"),
		}),
	})

	var gotData *vm.PersistentMap
	reader, cleanup := nativeOp(t, func(ctx core.ExecContext, _ *graph.Node) (vm.Value, error) {
		gotData, _ = ctx.LookupNodeData(prior)
		return nil, nil
	})
	defer cleanup()

	ctx := newExecContext(nil, nil, NewJSONLReporter(io.Discard))
	if err := ctx.SetNodeData(prior, stored); err != nil {
		t.Fatal(err)
	}
	reportNode := graph.New().Add(reader)
	if _, err := ctx.RunParallel(reportNode, []*graph.Graph{opBranch(reader)}); err != nil {
		t.Fatalf("RunParallel: %v", err)
	}
	if gotData != stored {
		t.Fatalf("branch read node data %v, want the pre-parallel snapshot", gotData)
	}
	if got := gotData.ValueAt(vm.Keyword("target")); got == nil || got == vm.NIL {
		t.Fatal("branch could not see the parent :target it inherited")
	}
}

func TestRunParallelNilFactoryFailsCleanly(t *testing.T) {
	op, cleanup := rpcFailOp(t)
	defer cleanup()
	ctx := newExecContext(nil, nil, NewJSONLReporter(io.Discard))
	reportNode := graph.New().Add(op)
	_, err := ctx.RunParallel(reportNode, []*graph.Graph{opBranch(op)})
	if err == nil || !strings.Contains(err.Error(), "no session factory") {
		t.Fatalf("err = %v, want a clean no-session-factory error", err)
	}
	if errors.Is(err, core.ErrNodeFailed) {
		t.Fatalf("err = %v, must not be ErrNodeFailed", err)
	}
}

// TestRunParallelSerializesReporter proves the locking adapter makes a
// stateful, lock-free custom Reporter race-free under -race and records every
// branch.
func TestRunParallelSerializesReporter(t *testing.T) {
	okLine := jsonl(`{"request_id":1,"node":{"id":1},"result":{"stdout":"","stderr":"","status":0}}`)
	op, cleanup := nativeOp(t, func(ctx core.ExecContext, node *graph.Node) (vm.Value, error) {
		_, err := ctx.RPC(node, "wire", nil)
		return vm.NIL, err
	})
	defer cleanup()
	open := func() (Session, error) {
		return &fakeSession{lines: []string{okLine}}, nil
	}
	rep := newRecordingReporter()
	ctx := newExecContext(open, nil, rep)
	reportNode := graph.New().Add(op)
	const branches = 8
	gs := make([]*graph.Graph, branches)
	for i := range gs {
		gs[i] = opBranch(op)
	}
	if _, err := ctx.RunParallel(reportNode, gs); err != nil {
		t.Fatalf("RunParallel: %v", err)
	}
	if got := len(rep.state.calls); got != branches {
		t.Fatalf("reporter saw %d node outcomes, want %d", got, branches)
	}
}

// parallelGraph builds an ent.core/parallel node over the given branch graphs.
// The :nodes data map is only needed at load time, so tests may omit it.
func parallelGraph(t *testing.T, branches ...*graph.Graph) *graph.Graph {
	t.Helper()
	g := graph.New()
	args := make([]vm.Value, len(branches))
	for i, b := range branches {
		args[i] = graph.WrapGraph(b)
	}
	g.Add(coreVar(t, "parallel"), vm.NewArrayVector(args))
	return g
}

// TestExecuteRunParallelOpensTargetSessionsPerBranch runs a parallel node inside
// (run vm (graph (parallel ...))) and proves each branch opens its own target
// session through the shared RunOnTarget session factory.
func TestExecuteRunParallelOpensTargetSessionsPerBranch(t *testing.T) {
	orig := openTargetSession
	defer func() { openTargetSession = orig }()
	var opens int32
	okLine := jsonl(`{"request_id":1,"node":{"id":1},"result":{"stdout":"","stderr":"","status":0}}`)
	openTargetSession = func(core.Target) (Session, error) {
		atomic.AddInt32(&opens, 1)
		return &fakeSession{lines: []string{okLine}}, nil
	}

	rpcOp, cleanupRPC := nativeOp(t, func(ctx core.ExecContext, node *graph.Node) (vm.Value, error) {
		_, err := ctx.RPC(node, "wire", nil)
		return vm.NIL, err
	})
	defer cleanupRPC()
	regOp, cleanupReg := nativeOp(t, func(ctx core.ExecContext, node *graph.Node) (vm.Value, error) {
		return nil, ctx.SetNodeData(node, sshTargetNodeData())
	})
	defer cleanupReg()

	branchA := graph.New()
	branchA.Add(rpcOp)
	branchB := graph.New()
	branchB.Add(rpcOp)

	g := graph.New()
	target := g.Add(regOp)
	g.Add(coreVar(t, "run"), vm.NewArrayVector([]vm.Value{graph.WrapNode(target)}), graph.WrapGraph(parallelGraph(t, branchA, branchB)))

	if err := Execute(&fakeSession{}, g, NewJSONLReporter(io.Discard)); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if got := atomic.LoadInt32(&opens); got != 2 {
		t.Fatalf("opened %d target sessions, want one per branch", got)
	}
}

func TestRunParallelReportsBranchOutcomes(t *testing.T) {
	op, cleanup := statusFailOp(t)
	defer cleanup()
	rep := newRecordingReporter()
	ctx := newExecContext(nil, nil, rep)
	reportNode := graph.New().Add(op)
	outcomes, err := ctx.RunParallel(reportNode, []*graph.Graph{opBranch(op)})
	if err == nil {
		t.Fatal("expected an error")
	}
	if len(outcomes) != 1 || outcomes[0].Status != statusFailed {
		t.Fatalf("outcomes = %+v, want one failed branch", outcomes)
	}
	if len(rep.state.calls) != 1 || rep.state.calls[0].outcome.Status != statusFailed {
		t.Fatalf("reporter calls = %+v, want one failed node outcome", rep.state.calls)
	}
}

// TestExecuteRunTargetsIsolatesNodeState proves that each target run gets its own
// execution context: the same sub-graph node re-executes with fresh runtime
// state per target, and the immutable Graph node is never mutated.
func TestExecuteRunTargetsIsolatesNodeState(t *testing.T) {
	regOp, unregisterReg := nativeOp(t, func(ctx core.ExecContext, node *graph.Node) (vm.Value, error) {
		return nil, ctx.SetNodeData(node, sshTargetNodeData())
	})
	defer unregisterReg()

	counterOp, unregisterCounter := nativeOp(t, func(ctx core.ExecContext, node *graph.Node) (vm.Value, error) {
		n := int64(0)
		if data, ok := ctx.LookupNodeData(node); ok {
			if v, ok := data.ValueAt(vm.Keyword("n")).(vm.Int); ok {
				n = int64(v)
			}
		}
		n++
		data := vm.NewPersistentMap([]vm.Value{
			vm.Keyword("n"), vm.MakeInt(int(n)),
			vm.Keyword("result"), vm.NewPersistentMap([]vm.Value{vm.Keyword("n"), vm.MakeInt(int(n))}),
		})
		return nil, ctx.SetNodeData(node, data)
	})
	defer unregisterCounter()

	sub := graph.New()
	subNode := sub.Add(counterOp)

	g := graph.New()
	regA := g.Add(regOp)
	regB := g.Add(regOp)
	g.Add(coreVar(t, "run"), vm.NewArrayVector([]vm.Value{graph.WrapNode(regA), graph.WrapNode(regB)}), graph.WrapGraph(sub))

	rep := newRecordingReporter()
	if err := Execute(&fakeSession{}, g, rep); err != nil {
		t.Fatalf("Execute: %v", err)
	}

	var perTarget []int64
	for _, call := range rep.state.calls {
		if call.target == nil {
			continue
		}
		if m, ok := call.outcome.Result.(*vm.PersistentMap); ok && m != nil {
			if n, ok := m.ValueAt(vm.Keyword("n")).(vm.Int); ok {
				perTarget = append(perTarget, int64(n))
			}
		}
	}
	if len(perTarget) != 2 {
		t.Fatalf("recorded %d per-target results, want 2 (%v)", len(perTarget), perTarget)
	}
	for i, n := range perTarget {
		if n != 1 {
			t.Fatalf("target %d saw counter n=%d, want 1 (state leaked between runs)", i, n)
		}
	}
	if subNode.Data.RawCount() != 0 {
		t.Fatalf("the immutable Graph node was mutated: %v", subNode.Data)
	}
}
