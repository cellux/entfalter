package python_test

import (
	"encoding/json"
	"os/exec"
	"strings"
	"testing"

	"github.com/nooga/let-go/pkg/vm"

	"ent/internal/core"
	"ent/internal/graph"
	"ent/internal/protocol"
	"ent/internal/pygen"
	"ent/internal/python"
)

// TestPythonServerRoundTrip starts the stub locally (no ssh) and drives the
// JSONL protocol against it, installing the pygen-transpiled exec operator on
// demand and validating the stub and the wire format together.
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

	execOp := core.Namespace().LookupLocal(vm.Symbol("exec-op"))
	wireOp, err := pygen.OpName(execOp)
	if err != nil {
		t.Fatal(err)
	}
	source, err := pygen.TranspileOp(execOp)
	if err != nil {
		t.Fatal(err)
	}

	// The install eval request must be acknowledged (and return no result).
	if err := enc.Encode(protocol.EvalRequest(1, source)); err != nil {
		t.Fatal(err)
	}
	var resp protocol.Response
	if err := dec.Decode(&resp); err != nil {
		t.Fatalf("install decode: %v", err)
	}
	if resp.RequestID != 1 || resp.Error != nil || resp.Result != nil {
		t.Fatalf("install response = %+v", resp)
	}

	g := graph.New()
	execNode := func(requestID int, args ...vm.Value) protocol.Response {
		t.Helper()
		node := g.Add(core.ExecVar(), args...)
		req, err := protocol.NodeRequest(requestID, node, wireOp, args...)
		if err != nil {
			t.Fatal(err)
		}
		if err := enc.Encode(req); err != nil {
			t.Fatal(err)
		}
		var r protocol.Response
		if err := dec.Decode(&r); err != nil {
			t.Fatalf("decode response %d: %v", requestID, err)
		}
		return r
	}

	stdoutOf := func(r protocol.Response) string {
		s, _ := r.Result["stdout"].(string)
		return s
	}

	t.Run("string command", func(t *testing.T) {
		r := execNode(2, vm.String("printf shell"))
		if r.Error != nil {
			t.Fatalf("error = %+v", r.Error)
		}
		if status, ok := protocol.ResponseStatus(r); !ok || status != 0 || !strings.Contains(stdoutOf(r), "shell") {
			t.Fatalf("result = %+v", r.Result)
		}
	})

	t.Run("list command", func(t *testing.T) {
		r := execNode(3, vm.NewArrayVector([]vm.Value{vm.String("/bin/sh"), vm.String("-c"), vm.String("printf list")}))
		if r.Error != nil {
			t.Fatalf("error = %+v", r.Error)
		}
		if status, ok := protocol.ResponseStatus(r); !ok || status != 0 || !strings.Contains(stdoutOf(r), "list") {
			t.Fatalf("result = %+v", r.Result)
		}
	})

	t.Run("nonzero status is a result", func(t *testing.T) {
		r := execNode(4, vm.String("exit 7"))
		if r.Error != nil {
			t.Fatalf("error = %+v", r.Error)
		}
		if status, ok := protocol.ResponseStatus(r); !ok || status != 7 {
			t.Fatalf("result = %+v", r.Result)
		}
	})

	t.Run("OSError is an error response", func(t *testing.T) {
		r := execNode(5, vm.NewArrayVector([]vm.Value{vm.String("/nonexistent/ent-test-binary")}))
		if r.Result != nil {
			t.Fatalf("result = %+v, want nil", r.Result)
		}
		if r.Error == nil || r.Error.Type != "FileNotFoundError" {
			t.Fatalf("error = %+v", r.Error)
		}
	})
}
