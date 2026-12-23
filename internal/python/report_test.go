package python_test

import (
	"encoding/json"
	"os/exec"
	"testing"

	"ent/internal/protocol"
	"ent/internal/python"
)

// decodeResponse consumes JSONL lines, skipping intermediate events, until the
// final response arrives.
func decodeResponse(t *testing.T, dec *json.Decoder) protocol.Response {
	t.Helper()
	for {
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		line, err := protocol.DecodeLine(append(raw, '\n'))
		if err != nil {
			t.Fatalf("DecodeLine: %v", err)
		}
		if line.Event != nil {
			continue
		}
		return *line.Response
	}
}

// stubConn drives the embedded Python stub directly over JSONL.
type stubConn struct {
	t     *testing.T
	enc   *json.Encoder
	dec   *json.Decoder
	close func()
}

func startStub(t *testing.T) *stubConn {
	t.Helper()
	bin, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 is not available")
	}
	cmd := exec.Command(bin, "-c", python.Stub())
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	return &stubConn{
		t:   t,
		enc: json.NewEncoder(stdin),
		dec: json.NewDecoder(stdout),
		close: func() {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		},
	}
}

// send writes a raw request map and returns the next decoded line.
func (c *stubConn) send(v any) protocol.DecodedLine {
	c.t.Helper()
	if err := c.enc.Encode(v); err != nil {
		c.t.Fatal(err)
	}
	return c.next()
}

// next decodes one JSONL line, event or response.
func (c *stubConn) next() protocol.DecodedLine {
	c.t.Helper()
	var raw json.RawMessage
	if err := c.dec.Decode(&raw); err != nil {
		c.t.Fatalf("decode line: %v", err)
	}
	decoded, err := protocol.DecodeLine(append(raw, '\n'))
	if err != nil {
		c.t.Fatalf("DecodeLine: %v", err)
	}
	return decoded
}

func (c *stubConn) install(source string) {
	c.t.Helper()
	if err := c.enc.Encode(protocol.EvalRequest(1, source)); err != nil {
		c.t.Fatal(err)
	}
	for {
		line := c.next()
		if line.Event != nil {
			continue
		}
		if line.Response == nil || line.Response.RequestID != 1 || line.Response.Error != nil {
			c.t.Fatalf("install response = %+v", line.Response)
		}
		return
	}
}

func (c *stubConn) request(id int, op string, args ...any) protocol.DecodedLine {
	c.t.Helper()
	form := append([]any{op}, args...)
	return c.send(protocol.Request{RequestID: id, Request: form})
}

func TestStubExplicitReporting(t *testing.T) {
	c := startStub(t)
	defer c.close()
	c.install(`
from ent_runtime import report_start, report_progress, report_end
def explicit_op(x):
    report_start("Go {x}", {"x": x})
    report_progress("Half {x}", {"x": x})
    report_end("Done {x}", {"x": x})
    return {"value": x}
OPERATORS["explicit_op"] = explicit_op
`)

	c.enc.Encode(protocol.Request{RequestID: 2, Request: []any{"explicit_op", 5}})

	wantEvents := []string{"operation-start", "operation-progress", "operation-end"}
	for i, want := range wantEvents {
		line := c.next()
		if line.Event == nil {
			t.Fatalf("line %d = %+v, want an event", i, line.Response)
		}
		if line.Event.Event != want || line.Event.RequestID != 2 {
			t.Fatalf("line %d event = %+v, want %s request 2", i, line.Event, want)
		}
	}
	last := c.next()
	if last.Event != nil {
		t.Fatalf("unexpected extra event %+v after explicit end", last.Event)
	}
	if last.Response == nil || last.Response.RequestID != 2 || last.Response.Error != nil {
		t.Fatalf("final response = %+v", last.Response)
	}
	if got, _ := last.Response.Result["value"].(float64); got != 5 {
		t.Fatalf("result = %+v", last.Response.Result)
	}
}

func TestStubAutomaticEndOnSuccessAndFailure(t *testing.T) {
	c := startStub(t)
	defer c.close()
	c.install(`
from ent_runtime import report_start
def auto_ok(x):
    report_start("Go {x}", {"x": x})
    return {"value": x}
def auto_fail(x):
    report_start("Boom {x}", {"x": x})
    raise RuntimeError("kaboom")
OPERATORS["auto_ok"] = auto_ok
OPERATORS["auto_fail"] = auto_fail
`)

	c.enc.Encode(protocol.Request{RequestID: 2, Request: []any{"auto_ok", 1}})
	c.next() // operation-start
	line := c.next()
	if line.Event == nil || line.Event.Event != "operation-end" || line.Event.Status != "ok" {
		t.Fatalf("automatic end = %+v, want ok", line.Event)
	}
	if c.next().Response == nil {
		t.Fatal("missing final response for auto_ok")
	}

	c.enc.Encode(protocol.Request{RequestID: 3, Request: []any{"auto_fail", 2}})
	c.next() // operation-start
	fail := c.next()
	if fail.Event == nil || fail.Event.Event != "operation-end" || fail.Event.Status != "failed" {
		t.Fatalf("automatic failure end = %+v", fail.Event)
	}
	if fail.Event.Error == nil || fail.Event.Error.Message != "kaboom" {
		t.Fatalf("automatic failure error = %+v", fail.Event.Error)
	}
	final := c.next()
	if final.Response == nil || final.Response.Error == nil {
		t.Fatalf("final failure response = %+v", final.Response)
	}
}

func TestStubReportingAfterEndFails(t *testing.T) {
	c := startStub(t)
	defer c.close()
	c.install(`
from ent_runtime import report_start, report_end
def late_op():
    report_end("Done", {})
    report_start("Too late", {})
    return 1
OPERATORS["late_op"] = late_op
`)

	c.enc.Encode(protocol.Request{RequestID: 2, Request: []any{"late_op"}})
	first := c.next()
	if first.Event == nil || first.Event.Event != "operation-end" {
		t.Fatalf("first line = %+v, want operation-end", first)
	}
	final := c.next()
	if final.Response == nil || final.Response.Error == nil {
		t.Fatalf("late reporting should fail the request, got %+v", final.Response)
	}
}
