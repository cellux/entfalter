package render

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"ent/internal/engine"
	"ent/internal/graph"
	"ent/internal/protocol"
)

var testTime = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

func node(id int, name string) *graph.Node {
	return &graph.Node{ID: id, Name: name}
}

func TestParseMode(t *testing.T) {
	cases := map[string]Mode{
		"":         ModeAuto,
		"auto":     ModeAuto,
		"terminal": ModeTerminal,
		"tty":      ModeTerminal,
		"log":      ModeLogging,
		"logging":  ModeLogging,
		"raw":      ModeRaw,
		"jsonl":    ModeRaw,
	}
	for input, want := range cases {
		got, err := ParseMode(input)
		if err != nil || got != want {
			t.Errorf("ParseMode(%q) = %v, %v; want %v", input, got, err, want)
		}
	}
	if _, err := ParseMode("nope"); err == nil {
		t.Fatal("ParseMode(nope) should fail")
	}
}

func TestAutoSelection(t *testing.T) {
	if got := New(Options{Mode: ModeAuto, TTY: true}).Mode(); got != ModeTerminal {
		t.Errorf("TTY auto mode = %v, want terminal", got)
	}
	if got := New(Options{Mode: ModeAuto, TTY: false}).Mode(); got != ModeLogging {
		t.Errorf("non-TTY auto mode = %v, want logging", got)
	}
}

func TestLoggingRendererEmitsOneFinalLine(t *testing.T) {
	var out bytes.Buffer
	r := New(Options{Mode: ModeLogging, Out: &out})
	r.Emit(engine.Event{Type: protocol.EventNodeStart, Node: node(1, "build"), Timestamp: testTime, Message: "Starting build"})
	r.Emit(engine.Event{Type: protocol.EventOperationProgress, Node: node(1, "build"), Timestamp: testTime, Message: "halfway"})
	r.Emit(engine.Event{Type: protocol.EventNodeEnd, Node: node(1, "build"), Timestamp: testTime, Status: "ok", Message: "Finished build"})

	want := "2026-01-02T03:04:05Z [OK] node=build target=local — Finished build\n"
	if out.String() != want {
		t.Fatalf("output = %q, want %q", out.String(), want)
	}
}

func TestLoggingRendererFailureAndUnnamedNode(t *testing.T) {
	var out bytes.Buffer
	r := New(Options{Mode: ModeLogging, Out: &out})
	r.Emit(engine.Event{
		Type:      protocol.EventNodeEnd,
		Node:      node(7, ""),
		Timestamp: testTime,
		Status:    "failed",
		Message:   "Failed node-7: boom",
	})
	want := "2026-01-02T03:04:05Z [FAILED] node=node-7 target=local — Failed node-7: boom\n"
	if out.String() != want {
		t.Fatalf("output = %q, want %q", out.String(), want)
	}
}

func TestLoggingRendererTargetName(t *testing.T) {
	var out bytes.Buffer
	r := New(Options{Mode: ModeLogging, Out: &out})
	r.Emit(engine.Event{
		Type:      protocol.EventNodeEnd,
		Node:      node(2, "job"),
		Target:    &protocol.NodeRef{ID: 9, Name: "vm1"},
		Timestamp: testTime,
		Status:    "ok",
		Message:   "Finished job",
	})
	if !strings.Contains(out.String(), "node=job target=vm1 —") {
		t.Fatalf("output = %q, want the named target", out.String())
	}
}

func TestRawRendererEventAndUnknownForwarding(t *testing.T) {
	var out bytes.Buffer
	r := New(Options{Mode: ModeRaw, Out: &out})
	r.Emit(engine.Event{
		Type:      protocol.EventNodeStart,
		ID:        1,
		Node:      node(1, "build"),
		Timestamp: testTime,
		Message:   "Starting build",
	})
	var rec map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(out.Bytes()), &rec); err != nil {
		t.Fatalf("raw output is not JSON: %v (%q)", err, out.String())
	}
	if rec["event"] != protocol.EventNodeStart || rec["event_id"] != float64(1) {
		t.Fatalf("raw record = %v", rec)
	}

	raw := `{"event":"operation-future","surprise":true}`
	out.Reset()
	r.Emit(engine.Event{Type: "operation-future", Raw: json.RawMessage(raw)})
	if got := strings.TrimSpace(out.String()); got != raw {
		t.Fatalf("unknown event forwarding = %q, want %q", got, raw)
	}
}

func boolPtr(b bool) *bool { return &b }

func TestColorizedSummary(t *testing.T) {
	var out bytes.Buffer
	r := New(Options{Mode: ModeLogging, Out: &out, Color: boolPtr(true)})
	r.Emit(engine.Event{Type: protocol.EventNodeEnd, Node: node(1, "build"), Timestamp: testTime, Status: "ok", Message: "Finished build"})
	r.Emit(engine.Event{Type: protocol.EventNodeEnd, Node: node(2, "job"), Target: &protocol.NodeRef{ID: 9, Name: "vm1"}, Timestamp: testTime, Status: "failed", Message: "boom"})
	s := out.String()
	for _, want := range []string{
		"\x1b[2m2026-01-02T03:04:05Z\x1b[0m",
		"\x1b[32m[OK]\x1b[0m",
		"\x1b[31m[FAILED]\x1b[0m",
		"\x1b[2mnode=\x1b[0m\x1b[36mbuild\x1b[0m",
		"\x1b[2mtarget=\x1b[0m\x1b[35mvm1\x1b[0m",
		"\x1b[31mboom\x1b[0m",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("output = %q, want it to contain %q", s, want)
		}
	}
}

func TestColorDisabledExplicitly(t *testing.T) {
	var out bytes.Buffer
	r := New(Options{Mode: ModeLogging, Out: &out, TTY: true, Color: boolPtr(false)})
	r.Emit(engine.Event{Type: protocol.EventNodeEnd, Node: node(1, "build"), Timestamp: testTime, Status: "ok", Message: "Finished build"})
	if strings.Contains(out.String(), "\x1b[") {
		t.Fatalf("output = %q, want no ANSI escapes", out.String())
	}
}

func TestColorAutoOnTTY(t *testing.T) {
	t.Setenv("NO_COLOR", "")
	t.Setenv("TERM", "xterm-256color")
	var out bytes.Buffer
	r := New(Options{Mode: ModeLogging, Out: &out, TTY: true})
	r.Emit(engine.Event{Type: protocol.EventNodeEnd, Node: node(1, "build"), Timestamp: testTime, Status: "ok", Message: "Finished build"})
	if !strings.Contains(out.String(), "\x1b[") {
		t.Fatalf("output = %q, want ANSI escapes on a TTY", out.String())
	}
}

func TestColorRespectsNoColor(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	t.Setenv("TERM", "xterm-256color")
	var out bytes.Buffer
	r := New(Options{Mode: ModeLogging, Out: &out, TTY: true})
	r.Emit(engine.Event{Type: protocol.EventNodeEnd, Node: node(1, "build"), Timestamp: testTime, Status: "ok", Message: "Finished build"})
	if strings.Contains(out.String(), "\x1b[") {
		t.Fatalf("output = %q, want no ANSI escapes with NO_COLOR set", out.String())
	}
}

func TestTerminalActiveLineUsesPrefix(t *testing.T) {
	var out bytes.Buffer
	r := New(Options{Mode: ModeTerminal, Out: &out})
	r.Emit(engine.Event{
		Type:      protocol.EventNodeStart,
		Node:      node(1, "build"),
		Target:    &protocol.NodeRef{ID: 9, Name: "vm1"},
		Timestamp: testTime,
		Message:   "Starting build",
	})
	want := "2026-01-02T03:04:05Z [..] node=build target=vm1 — Starting build"
	if !strings.Contains(out.String(), want) {
		t.Fatalf("active line = %q, want it to contain %q", out.String(), want)
	}
}

func TestTerminalCompletedSummaryMatchesLoggingFormat(t *testing.T) {
	ev := engine.Event{
		Type:      protocol.EventNodeEnd,
		Node:      node(1, "build"),
		Timestamp: testTime,
		Status:    "failed",
		Message:   "Failed build: boom",
	}
	var out bytes.Buffer
	New(Options{Mode: ModeTerminal, Out: &out}).Emit(ev)
	want := "2026-01-02T03:04:05Z [FAILED] node=build target=local — Failed build: boom"
	if !strings.Contains(out.String(), want) {
		t.Fatalf("terminal summary = %q, want it to contain %q", out.String(), want)
	}
}

func TestTerminalRendererLiveRegionAndOverflow(t *testing.T) {
	var out bytes.Buffer
	r := New(Options{Mode: ModeTerminal, LiveLines: 1, Out: &out})
	a := node(1, "a")
	b := node(2, "b")
	r.Emit(engine.Event{Type: protocol.EventNodeStart, Node: a, Timestamp: testTime, Message: "Starting a"})
	r.Emit(engine.Event{Type: protocol.EventNodeStart, Node: b, Timestamp: testTime, Message: "Starting b"})
	if !strings.Contains(out.String(), "... and 1 more active") {
		t.Fatalf("output = %q, want the overflow aggregate", out.String())
	}
	out.Reset()
	r.Emit(engine.Event{Type: protocol.EventNodeEnd, Node: a, Timestamp: testTime, Status: "ok", Message: "Finished a"})
	// a finishes and commits; b is promoted into the single visible slot. Both
	// the completed line and the promoted active line use the shared prefix.
	if !strings.Contains(out.String(), "2026-01-02T03:04:05Z [OK] node=a target=local — Finished a") {
		t.Fatalf("output = %q, want the fixed completed summary", out.String())
	}
	if !strings.Contains(out.String(), "[..] node=b target=local — Starting b") {
		t.Fatalf("output = %q, want the prefixed promoted hidden node", out.String())
	}
	if strings.Contains(out.String(), "more active") {
		t.Fatalf("output = %q, overflow should be gone after promotion", out.String())
	}
}

func TestTerminalRendererFlushClearsLiveRegion(t *testing.T) {
	var out bytes.Buffer
	r := New(Options{Mode: ModeTerminal, Out: &out})
	r.Emit(engine.Event{Type: protocol.EventNodeStart, Node: node(1, "a"), Timestamp: testTime, Message: "Starting a"})
	out.Reset()
	if err := r.Flush(); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	if got := out.String(); got != "\x1b[1A\x1b[J" {
		t.Fatalf("flush = %q, want the erase sequence", got)
	}
}
