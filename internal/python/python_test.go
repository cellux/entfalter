package python_test

import (
	"encoding/json"
	"os/exec"
	"strings"
	"testing"

	"ent/internal/graph"
	"ent/internal/protocol"
	"ent/internal/python"
)

// TestPythonServerRoundTrip starts the stub locally (no ssh) and drives the
// JSONL protocol against it, validating the stub, the bootstrap program, and
// the wire format together.
func TestPythonServerRoundTrip(t *testing.T) {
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
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()

	enc := json.NewEncoder(stdin)
	dec := json.NewDecoder(stdout)

	// The bootstrap request must be acknowledged (and return no result).
	if err := enc.Encode(protocol.BootstrapRequest(python.Bootstrap())); err != nil {
		t.Fatal(err)
	}
	var resp protocol.Response
	if err := dec.Decode(&resp); err != nil {
		t.Fatalf("bootstrap decode: %v", err)
	}
	if resp.RequestID != protocol.BootstrapRequestID || resp.Error != nil || resp.Result != nil {
		t.Fatalf("bootstrap response = %+v", resp)
	}

	g := graph.New()
	execNode := func(requestID int, cmd graph.Command) protocol.Response {
		t.Helper()
		node := g.Add(cmd)
		if err := enc.Encode(protocol.ExecRequest(requestID, node)); err != nil {
			t.Fatal(err)
		}
		var r protocol.Response
		if err := dec.Decode(&r); err != nil {
			t.Fatalf("decode response %d: %v", requestID, err)
		}
		return r
	}

	t.Run("string command", func(t *testing.T) {
		r := execNode(1, graph.StringCommand("printf shell"))
		if r.Error != nil {
			t.Fatalf("error = %+v", r.Error)
		}
		if r.Result == nil || r.Result.Status != 0 || !strings.Contains(r.Result.Stdout, "shell") {
			t.Fatalf("result = %+v", r.Result)
		}
	})

	t.Run("list command", func(t *testing.T) {
		r := execNode(2, graph.ListCommand([]string{"/bin/sh", "-c", "printf list"}))
		if r.Error != nil {
			t.Fatalf("error = %+v", r.Error)
		}
		if r.Result == nil || r.Result.Status != 0 || !strings.Contains(r.Result.Stdout, "list") {
			t.Fatalf("result = %+v", r.Result)
		}
	})

	t.Run("nonzero status is a result", func(t *testing.T) {
		r := execNode(3, graph.StringCommand("exit 7"))
		if r.Error != nil {
			t.Fatalf("error = %+v", r.Error)
		}
		if r.Result == nil || r.Result.Status != 7 {
			t.Fatalf("result = %+v", r.Result)
		}
	})

	t.Run("OSError is an error response", func(t *testing.T) {
		r := execNode(4, graph.ListCommand([]string{"/nonexistent/ent-test-binary"}))
		if r.Result != nil {
			t.Fatalf("result = %+v, want nil", r.Result)
		}
		if r.Error == nil || r.Error.Type != "FileNotFoundError" {
			t.Fatalf("error = %+v", r.Error)
		}
	})
}
