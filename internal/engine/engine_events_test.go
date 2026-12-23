package engine

import (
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

// sinkState is the shared recording state behind recordingSink views.
type sinkState struct {
	mu     sync.Mutex
	events []Event
	calls  []reportCall
}

// recordingSink is a Reporter that also implements EventSink.
type recordingSink struct {
	state  *sinkState
	target *protocol.NodeRef
}

func newRecordingSink() *recordingSink { return &recordingSink{state: &sinkState{}} }

func (s *recordingSink) Emit(ev Event) {
	s.state.mu.Lock()
	defer s.state.mu.Unlock()
	s.state.events = append(s.state.events, ev)
}

func (s *recordingSink) Flush() error { return nil }

func (s *recordingSink) NodeOutcome(node *graph.Node, outcome NodeOutcome) error {
	s.state.mu.Lock()
	defer s.state.mu.Unlock()
	s.state.calls = append(s.state.calls, reportCall{nodeID: node.ID, target: s.target, outcome: outcome})
	return nil
}

func (s *recordingSink) WithTarget(target *protocol.NodeRef) Reporter {
	return &recordingSink{state: s.state, target: target}
}

func (s *recordingSink) snapshot() ([]Event, []reportCall) {
	s.state.mu.Lock()
	defer s.state.mu.Unlock()
	return append([]Event(nil), s.state.events...), append([]reportCall(nil), s.state.calls...)
}

func eventTypes(events []Event) []string {
	out := make([]string, len(events))
	for i, ev := range events {
		out[i] = ev.Type
	}
	return out
}

func TestEventSinkLeafLifecycle(t *testing.T) {
	line := jsonl(`{"request_id":2,"node":{"id":1},"result":{"stdout":"","stderr":"","status":0}}`)
	s := &fakeSession{lines: []string{ack(), line}}
	sink := newRecordingSink()
	if err := Execute(s, stringGraph("a"), sink); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	events, calls := sink.snapshot()
	if got := eventTypes(events); len(got) != 2 || got[0] != protocol.EventNodeStart || got[1] != protocol.EventNodeEnd {
		t.Fatalf("event types = %v, want [node-start node-end]", got)
	}
	if len(calls) != 0 {
		t.Fatalf("leaf received %d NodeOutcome calls, want 0 when a sink is present", len(calls))
	}
	end := events[1]
	if end.Status != statusOK || end.Result == nil {
		t.Fatalf("node-end = %+v, want status ok with a result", end)
	}
	if events[0].ID != 1 || end.ID != 2 {
		t.Fatalf("event ids = %d,%d, want 1,2", events[0].ID, end.ID)
	}
	if events[0].Node == nil || events[0].Node.ID != 1 {
		t.Fatalf("node-start node = %+v, want id 1", events[0].Node)
	}
}

func TestEventSinkForwardsOperationEvents(t *testing.T) {
	s := &fakeSession{lines: []string{
		ack(),
		jsonl(`{"event":"operation-start","version":1,"request_id":2,"template":"Go {x}","values":{"x":1}}`),
		jsonl(`{"event":"operation-progress","version":1,"request_id":2,"template":"Half {x}","values":{"x":1}}`),
		jsonl(`{"event":"operation-end","version":1,"request_id":2,"status":"ok"}`),
		jsonl(`{"request_id":2,"node":{"id":1},"result":{"stdout":"","stderr":"","status":0}}`),
	}}
	sink := newRecordingSink()
	if err := Execute(s, stringGraph("a"), sink); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	events, _ := sink.snapshot()
	got := eventTypes(events)
	want := []string{
		protocol.EventNodeStart,
		protocol.EventOperationStart,
		protocol.EventOperationProgress,
		protocol.EventOperationEnd,
		protocol.EventNodeEnd,
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("event types = %v, want %v", got, want)
	}
	if events[1].Message != "Go 1" {
		t.Errorf("operation-start message = %q, want %q", events[1].Message, "Go 1")
	}
	if events[1].RequestID != 2 || events[1].Node == nil || events[1].Node.ID != 1 {
		t.Errorf("operation-start identity = %+v, want request 2 node 1", events[1])
	}
	// Operation values can never override the engine-owned node name.
	override := &fakeSession{lines: []string{
		ack(),
		jsonl(`{"event":"operation-progress","version":1,"request_id":2,"template":"{node}","values":{"node":"hijack"}}`),
		jsonl(`{"request_id":2,"node":{"id":1},"result":{"stdout":"","stderr":"","status":0}}`),
	}}
	sink2 := newRecordingSink()
	if err := Execute(override, stringGraph("a"), sink2); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	events2, _ := sink2.snapshot()
	if events2[1].Message != "node-1" {
		t.Fatalf("operation message = %q, want the engine node name", events2[1].Message)
	}
}

func TestEventSinkForwardsUnknownEvent(t *testing.T) {
	raw := `{"event":"operation-future","version":1,"request_id":2,"surprise":true}`
	s := &fakeSession{lines: []string{
		ack(),
		jsonl(raw),
		jsonl(`{"request_id":2,"node":{"id":1},"result":{"stdout":"","stderr":"","status":0}}`),
	}}
	sink := newRecordingSink()
	if err := Execute(s, stringGraph("a"), sink); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	events, _ := sink.snapshot()
	if len(events) != 3 || events[1].Type != "operation-future" {
		t.Fatalf("events = %v, want an unknown event forwarded", eventTypes(events))
	}
	if string(events[1].Raw) != raw {
		t.Fatalf("raw = %q, want %q", events[1].Raw, raw)
	}
}

func TestEventSinkStructuralOutcomeStaysOnReporter(t *testing.T) {
	op, cleanup := nativeOp(t, func(core.ExecContext, *graph.Node) (vm.Value, error) {
		return nil, nil
	})
	defer cleanup()
	leaf := func() *graph.Graph {
		g := graph.New()
		g.Add(op)
		return g
	}
	// The parallel node is structural: it must not appear as a leaf event, but
	// its final outcome must still reach the reporter for raw/custom consumers.
	p := parallelGraph(t, leaf(), leaf())
	sink := newRecordingSink()
	if err := Execute(&fakeSession{}, p, sink); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	events, calls := sink.snapshot()
	for _, ev := range events {
		if ev.Node != nil && ev.Node.Op == core.ParallelVar() {
			t.Fatalf("structural parallel node appeared in the lifecycle stream")
		}
	}
	if len(calls) != 1 {
		t.Fatalf("NodeOutcome calls = %+v, want exactly the structural parallel outcome", calls)
	}
	if got := eventTypes(events); len(got) != 4 {
		t.Fatalf("leaf events = %v, want two node-start/node-end pairs", got)
	}
}

func TestNodeReportTemplates(t *testing.T) {
	op, cleanup := nativeOp(t, func(core.ExecContext, *graph.Node) (vm.Value, error) {
		return nil, nil
	})
	defer cleanup()
	g := graph.New()
	n := g.Add(op)
	n.Data = vm.EmptyPersistentMap.Assoc(vm.Keyword("report-templates"),
		vm.NewPersistentMap([]vm.Value{
			vm.Keyword("start"), vm.String("Go {node} {missing}"),
			vm.Keyword("end"), vm.String("Stop {node} [{status}]"),
		})).(*vm.PersistentMap)

	sink := newRecordingSink()
	if err := Execute(&fakeSession{}, g, sink); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	events, _ := sink.snapshot()
	if len(events) != 2 {
		t.Fatalf("events = %v, want node-start and node-end", eventTypes(events))
	}
	if events[0].Message != "Go node-1 {missing}" {
		t.Errorf("start message = %q, want the unknown placeholder left intact", events[0].Message)
	}
	if events[1].Message != "Stop node-1 [ok]" {
		t.Errorf("end message = %q", events[1].Message)
	}
}

func TestPerDomainConcurrencyLimit(t *testing.T) {
	const limit = 2
	var active, maxSeen int32
	release := make(chan struct{})
	started := make(chan struct{}, 8)

	op, cleanup := nativeOp(t, func(core.ExecContext, *graph.Node) (vm.Value, error) {
		n := atomic.AddInt32(&active, 1)
		for {
			m := atomic.LoadInt32(&maxSeen)
			if n <= m || atomic.CompareAndSwapInt32(&maxSeen, m, n) {
				break
			}
		}
		started <- struct{}{}
		<-release
		atomic.AddInt32(&active, -1)
		return nil, nil
	})
	defer cleanup()

	branches := make([]*graph.Graph, 5)
	for i := range branches {
		b := graph.New()
		b.Add(op)
		branches[i] = b
	}

	done := make(chan error, 1)
	go func() {
		done <- ExecuteWithOptions(&fakeSession{}, parallelGraph(t, branches...), newRecordingSink(), RunOptions{MaxConcurrency: limit})
	}()

	for i := 0; i < limit; i++ {
		select {
		case <-started:
		case <-time.After(2 * time.Second):
			t.Fatalf("only %d branches started, want %d", i, limit)
		}
	}
	select {
	case <-started:
		t.Fatalf("more than %d leaves ran concurrently", limit)
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Execute: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("run did not finish; possible limiter deadlock")
	}
	if got := atomic.LoadInt32(&maxSeen); got > limit {
		t.Fatalf("max concurrent leaves = %d, want <= %d", got, limit)
	}
}

func TestNestedParallelDoesNotDeadlock(t *testing.T) {
	op, cleanup := nativeOp(t, func(core.ExecContext, *graph.Node) (vm.Value, error) {
		return nil, nil
	})
	defer cleanup()

	leaf := func() *graph.Graph {
		g := graph.New()
		g.Add(op)
		return g
	}
	inner := parallelGraph(t, leaf(), leaf())
	outer := parallelGraph(t, graph.NewWithNodes(inner.Nodes()...), leaf())

	done := make(chan error, 1)
	go func() {
		done <- ExecuteWithOptions(&fakeSession{}, outer, newRecordingSink(), RunOptions{MaxConcurrency: 1})
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Execute: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("nested parallel deadlocked")
	}
}
