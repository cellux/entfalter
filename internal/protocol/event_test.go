package protocol

import (
	"strings"
	"testing"
)

func TestDecodeLineResponse(t *testing.T) {
	line := []byte(`{"request_id":2,"node":{"id":1},"result":{"status":0}}`)
	decoded, err := DecodeLine(line)
	if err != nil {
		t.Fatalf("DecodeLine: %v", err)
	}
	if decoded.Event != nil {
		t.Fatalf("decoded an event for a response line: %+v", decoded.Event)
	}
	if decoded.Response == nil || decoded.Response.RequestID != 2 {
		t.Fatalf("response = %+v, want request 2", decoded.Response)
	}
}

func TestDecodeLineEvent(t *testing.T) {
	raw := `{"event":"operation-progress","version":1,"request_id":3,"template":"Doing {x}","values":{"x":1}}`
	decoded, err := DecodeLine([]byte(raw))
	if err != nil {
		t.Fatalf("DecodeLine: %v", err)
	}
	if decoded.Response != nil {
		t.Fatalf("decoded a response for an event line: %+v", decoded.Response)
	}
	ev := decoded.Event
	if ev == nil || ev.Event != EventOperationProgress || ev.Version != 1 || ev.RequestID != 3 {
		t.Fatalf("event = %+v", ev)
	}
	if ev.Template != "Doing {x}" {
		t.Fatalf("template = %q", ev.Template)
	}
	if string(ev.Raw) != raw {
		t.Fatalf("raw = %q, want %q", ev.Raw, raw)
	}
}

func TestDecodeLineUnknownEventPreservesRaw(t *testing.T) {
	raw := `{"event":"operation-future","version":1,"unexpected":[1,2]}`
	decoded, err := DecodeLine([]byte(raw))
	if err != nil {
		t.Fatalf("DecodeLine: %v", err)
	}
	if decoded.Event == nil || decoded.Event.Event != "operation-future" {
		t.Fatalf("event = %+v", decoded.Event)
	}
	if string(decoded.Event.Raw) != raw {
		t.Fatalf("raw = %q, want the whole line preserved", decoded.Event.Raw)
	}
}

func TestDecodeLineMalformed(t *testing.T) {
	if _, err := DecodeLine([]byte("not json")); err == nil {
		t.Fatal("expected a malformed-line error")
	}
	decoded, err := DecodeLine([]byte(`{"event":"","request_id":5}` + "\n"))
	if err != nil {
		t.Fatalf("blank event discriminator should decode as a response: %v", err)
	}
	if decoded.Response == nil || decoded.Response.RequestID != 5 {
		t.Fatalf("decoded = %+v, want a response with request 5", decoded)
	}
}

func TestEventSchemaVersion(t *testing.T) {
	raw := `{"event":"node-start","version":1}`
	decoded, err := DecodeLine([]byte(raw))
	if err != nil {
		t.Fatalf("DecodeLine: %v", err)
	}
	if decoded.Event.Version != EventSchemaVersion {
		t.Fatalf("version = %d, want %d", decoded.Event.Version, EventSchemaVersion)
	}
	if !strings.HasPrefix(decoded.Event.Event, "node-") {
		t.Fatalf("event = %q", decoded.Event.Event)
	}
}
