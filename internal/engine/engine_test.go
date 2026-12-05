package engine

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"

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

func line(s string) string { return s + "\n" }

func commandGraph(cmds ...string) *graph.Graph {
	g := graph.New()
	for _, c := range cmds {
		g.Add(graph.StringCommand(c))
	}
	return g
}

func TestExecuteSuccessForwardsRawJSONL(t *testing.T) {
	g := graph.New()
	g.Add(graph.StringCommand("date"))
	second := g.Add(graph.ListCommand([]string{"date", "+%Y"}))
	second.Name = "date2"

	firstLine := line(`{"request_id":1,"node":{"id":1},"result":{"stdout":"a\n","stderr":"","status":0}}`)
	secondLine := line(`{"request_id":2,"node":{"id":2,"name":"date2"},"result":{"stdout":"b\n","stderr":"","status":0}}`)
	s := &fakeSession{lines: []string{ack(), firstLine, secondLine}}

	var out bytes.Buffer
	if err := Execute(s, g, &out); err != nil {
		t.Fatalf("Execute: %v", err)
	}

	// The bootstrap acknowledgment is internal; only node responses are forwarded.
	if got, want := out.String(), firstLine+secondLine; got != want {
		t.Fatalf("stdout = %q, want %q", got, want)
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

func TestExecuteStopsAfterNonzeroStatus(t *testing.T) {
	g := commandGraph("a", "b", "c")
	s := &fakeSession{lines: []string{
		ack(),
		line(`{"request_id":1,"node":{"id":1},"result":{"stdout":"","stderr":"","status":0}}`),
		line(`{"request_id":2,"node":{"id":2},"result":{"stdout":"","stderr":"bad","status":3}}`),
		line(`{"request_id":3,"node":{"id":3},"result":{"stdout":"","stderr":"","status":0}}`),
	}}

	var out bytes.Buffer
	err := Execute(s, g, &out)
	if !errors.Is(err, ErrNodeFailed) {
		t.Fatalf("err = %v, want ErrNodeFailed", err)
	}
	if got := strings.Count(out.String(), "\n"); got != 2 {
		t.Fatalf("forwarded %d lines, want 2", got)
	}
	if len(s.sent) != 3 { // bootstrap + node1 + node2
		t.Fatalf("sent %d requests, want 3", len(s.sent))
	}
}

func TestExecuteStopsAfterNodeError(t *testing.T) {
	g := commandGraph("a", "b")
	s := &fakeSession{lines: []string{
		ack(),
		line(`{"request_id":1,"node":{"id":1},"error":{"type":"FileNotFoundError","message":"boom"}}`),
		line(`{"request_id":2,"node":{"id":2},"result":{"stdout":"","stderr":"","status":0}}`),
	}}

	var out bytes.Buffer
	if err := Execute(s, g, &out); !errors.Is(err, ErrNodeFailed) {
		t.Fatalf("err = %v, want ErrNodeFailed", err)
	}
	// The error response is forwarded unchanged.
	if !strings.Contains(out.String(), "FileNotFoundError") {
		t.Fatalf("error response not forwarded: %q", out.String())
	}
	if len(s.sent) != 2 {
		t.Fatalf("sent %d requests, want 2", len(s.sent))
	}
}

func TestExecuteEmptyGraph(t *testing.T) {
	s := &fakeSession{lines: []string{ack()}}
	var out bytes.Buffer
	if err := Execute(s, graph.New(), &out); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if out.Len() != 0 {
		t.Fatalf("stdout = %q, want empty", out.String())
	}
	if len(s.sent) != 1 {
		t.Fatalf("sent %d requests, want only the bootstrap", len(s.sent))
	}
}

func TestExecuteRejectsMalformedResponse(t *testing.T) {
	s := &fakeSession{lines: []string{ack(), "not json\n"}}
	var out bytes.Buffer
	err := Execute(s, commandGraph("a"), &out)
	if err == nil || errors.Is(err, ErrNodeFailed) {
		t.Fatalf("err = %v, want a protocol error", err)
	}
	if out.Len() != 0 {
		t.Fatalf("malformed response was forwarded: %q", out.String())
	}
}

func TestExecuteRejectsMismatchedRequestID(t *testing.T) {
	s := &fakeSession{lines: []string{
		ack(),
		line(`{"request_id":99,"node":{"id":1},"result":{"stdout":"","stderr":"","status":0}}`),
	}}
	var out bytes.Buffer
	err := Execute(s, commandGraph("a"), &out)
	if err == nil || errors.Is(err, ErrNodeFailed) {
		t.Fatalf("err = %v, want a correlation error", err)
	}
	if out.Len() != 0 {
		t.Fatalf("mismatched response was forwarded: %q", out.String())
	}
}

func TestExecuteBootstrapError(t *testing.T) {
	s := &fakeSession{lines: []string{
		line(`{"request_id":0,"error":{"type":"SyntaxError","message":"bad syntax","traceback":"Traceback..."}}`),
	}}
	var out bytes.Buffer
	err := Execute(s, commandGraph("a"), &out)
	if err == nil || !strings.Contains(err.Error(), "SyntaxError") {
		t.Fatalf("err = %v, want a bootstrap SyntaxError", err)
	}
	if out.Len() != 0 {
		t.Fatalf("bootstrap error was forwarded: %q", out.String())
	}
	if len(s.sent) != 1 {
		t.Fatalf("sent %d requests, want only the bootstrap", len(s.sent))
	}
}

func TestExecuteRejectsUnexpectedBootstrapRequestID(t *testing.T) {
	s := &fakeSession{lines: []string{line(`{"request_id":7}`)}}
	var out bytes.Buffer
	if err := Execute(s, commandGraph("a"), &out); err == nil {
		t.Fatal("expected a bootstrap correlation error")
	}
}

// factoryFor returns a session factory that always opens s.
func factoryFor(s Session) SessionFactory {
	return func() (Session, error) { return s, nil }
}

func TestRunClosesSession(t *testing.T) {
	s := &fakeSession{lines: []string{ack()}}

	if err := Run(factoryFor(s), graph.New(), io.Discard); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !s.closed {
		t.Fatal("session was not closed")
	}
}

func TestRunReportsCloseError(t *testing.T) {
	s := &fakeSession{lines: []string{ack()}, closeErr: errors.New("close boom")}

	err := Run(factoryFor(s), graph.New(), io.Discard)
	if err == nil || !strings.Contains(err.Error(), "close boom") {
		t.Fatalf("err = %v, want the close error", err)
	}
}

func TestRunKeepsExecutionErrorOverCloseError(t *testing.T) {
	g := commandGraph("a")
	s := &fakeSession{
		lines: []string{
			ack(),
			line(`{"request_id":1,"node":{"id":1},"result":{"stdout":"","stderr":"bad","status":2}}`),
		},
		closeErr: errors.New("close boom"),
	}

	err := Run(factoryFor(s), g, io.Discard)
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
