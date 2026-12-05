package protocol

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"ent/internal/graph"
)

func TestExecRequestString(t *testing.T) {
	g := graph.New()
	node := g.Add(graph.StringCommand("date"))
	node.Name = "date2"

	got, err := json.Marshal(ExecRequest(1, node))
	if err != nil {
		t.Fatal(err)
	}
	want := `{"request_id":1,"node":{"id":1,"name":"date2"},"request":["exec","date"]}`
	if string(got) != want {
		t.Fatalf("marshal = %s, want %s", got, want)
	}
}

func TestExecRequestAnonymousNode(t *testing.T) {
	g := graph.New()
	node := g.Add(graph.StringCommand("date"))

	got, err := json.Marshal(ExecRequest(1, node))
	if err != nil {
		t.Fatal(err)
	}
	want := `{"request_id":1,"node":{"id":1},"request":["exec","date"]}`
	if string(got) != want {
		t.Fatalf("marshal = %s, want %s", got, want)
	}
}

func TestExecRequestList(t *testing.T) {
	g := graph.New()
	node := g.Add(graph.ListCommand([]string{"date", "+%Y%m%d-%H%M%S"}))
	node.Name = "date2"

	got, err := json.Marshal(ExecRequest(4, node))
	if err != nil {
		t.Fatal(err)
	}
	want := `{"request_id":4,"node":{"id":1,"name":"date2"},"request":["exec",["date","+%Y%m%d-%H%M%S"]]}`
	if string(got) != want {
		t.Fatalf("marshal = %s, want %s", got, want)
	}
}

func TestBootstrapRequest(t *testing.T) {
	const source = "print('hi')\n"
	req := BootstrapRequest(source)

	if req.RequestID != BootstrapRequestID {
		t.Errorf("RequestID = %d, want %d", req.RequestID, BootstrapRequestID)
	}
	if BootstrapRequestID != 0 {
		t.Errorf("BootstrapRequestID = %d, want 0", BootstrapRequestID)
	}
	if req.Node != nil {
		t.Errorf("bootstrap request has a node: %+v", req.Node)
	}
	want := []any{"eval", source}
	if !reflect.DeepEqual(req.Request, want) {
		t.Errorf("Request = %#v, want %#v", req.Request, want)
	}

	raw, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"node"`) {
		t.Errorf("bootstrap JSON contains a node field: %s", raw)
	}
}

func TestUnmarshalSuccessResponse(t *testing.T) {
	raw := `{"request_id":1,"node":{"id":1,"name":"date2"},` +
		`"result":{"stdout":"20261205\n","stderr":"","status":0}}`

	var resp Response
	if err := json.Unmarshal([]byte(raw), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.RequestID != 1 {
		t.Errorf("RequestID = %d, want 1", resp.RequestID)
	}
	if resp.Node == nil || resp.Node.ID != 1 || resp.Node.Name != "date2" {
		t.Errorf("Node = %+v", resp.Node)
	}
	if resp.Error != nil {
		t.Errorf("Error = %+v, want nil", resp.Error)
	}
	if resp.Result == nil || resp.Result.Stdout != "20261205\n" || resp.Result.Status != 0 {
		t.Errorf("Result = %+v", resp.Result)
	}
}

func TestUnmarshalErrorResponse(t *testing.T) {
	raw := `{"request_id":1,"node":{"id":1},` +
		`"error":{"type":"FileNotFoundError","message":"boom","traceback":"tb\n"}}`

	var resp Response
	if err := json.Unmarshal([]byte(raw), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Result != nil {
		t.Errorf("Result = %+v, want nil", resp.Result)
	}
	if resp.Error == nil || resp.Error.Type != "FileNotFoundError" || resp.Error.Message != "boom" {
		t.Fatalf("Error = %+v", resp.Error)
	}
	if got := resp.Error.Error(); !strings.Contains(got, "FileNotFoundError: boom") {
		t.Errorf("Error() = %q", got)
	}
}
