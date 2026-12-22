package local

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/nooga/let-go/pkg/vm"

	"ent/internal/core"
	"ent/internal/engine"
	"ent/internal/graph"
	"ent/internal/load"
	"ent/internal/protocol"
	"ent/internal/pygen"
	"ent/internal/python"
)

func TestCommandShape(t *testing.T) {
	stub := "print('hi')"
	cmd := command(stub)
	want := []string{"python3", "-c", stub}
	if !reflect.DeepEqual(cmd.Args, want) {
		t.Fatalf("Args = %q, want %q", cmd.Args, want)
	}
}

func TestStartMissingExecutable(t *testing.T) {
	_, err := start(func() *exec.Cmd {
		return exec.Command("ent-missing-python3-for-test", "-c", "")
	})
	if err == nil || !strings.Contains(err.Error(), "starting python3") {
		t.Fatalf("err = %v, want an interpreter startup error", err)
	}
}

func TestReceiveEOFAndCloseIncludeStderr(t *testing.T) {
	r, err := start(func() *exec.Cmd {
		return exec.Command("/bin/sh", "-c", "printf boom >&2; exit 2")
	})
	if err != nil {
		t.Fatal(err)
	}

	_, err = r.Receive()
	if err == nil || !strings.Contains(err.Error(), "local server closed the connection") {
		t.Fatalf("err = %v, want an unexpected EOF", err)
	}

	err = r.Close()
	if err == nil || !strings.Contains(err.Error(), "exit status 2") {
		t.Fatalf("Close err = %v, want the nonzero process exit", err)
	}
	if !strings.Contains(err.Error(), "boom") {
		t.Fatalf("Close err = %v, want captured stderr", err)
	}
}

func TestReceivePartialLine(t *testing.T) {
	r, err := start(func() *exec.Cmd {
		return exec.Command("/bin/sh", "-c", "printf partial")
	})
	if err != nil {
		t.Fatal(err)
	}

	_, err = r.Receive()
	if err == nil || !strings.Contains(err.Error(), "unexpected end of local output") {
		t.Fatalf("err = %v, want a truncated-line error", err)
	}
	if !strings.Contains(err.Error(), "partial") {
		t.Fatalf("err = %v, want the partial line", err)
	}
	if err := r.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

func TestCloseReportsNonzeroExit(t *testing.T) {
	r, err := start(func() *exec.Cmd {
		return exec.Command("/bin/sh", "-c", "exit 3")
	})
	if err != nil {
		t.Fatal(err)
	}

	err = r.Close()
	if err == nil || !strings.Contains(err.Error(), "python3 exited") || !strings.Contains(err.Error(), "exit status 3") {
		t.Fatalf("Close err = %v, want a wait error", err)
	}
}

func TestStartRoundTripAndInheritedEnvironment(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 is not available")
	}
	t.Setenv("ENT_LOCAL_EXECUTOR_TEST", "inherited")

	r, err := Start(python.Stub())
	if err != nil {
		t.Fatal(err)
	}
	closed := false
	defer func() {
		if !closed {
			_ = r.Close()
		}
	}()

	execOp := core.Namespace().LookupLocal(vm.Symbol("exec-op"))
	wireOp, err := pygen.OpName(execOp)
	if err != nil {
		t.Fatal(err)
	}
	source, err := pygen.TranspileOp(execOp)
	if err != nil {
		t.Fatal(err)
	}

	if err := r.Send(protocol.EvalRequest(1, source)); err != nil {
		t.Fatal(err)
	}
	line, err := r.Receive()
	if err != nil {
		t.Fatalf("install receive: %v", err)
	}
	var ack protocol.Response
	if err := json.Unmarshal(bytes.TrimSpace(line), &ack); err != nil {
		t.Fatalf("install decode: %v", err)
	}
	if ack.RequestID != 1 || ack.Error != nil || ack.Result != nil {
		t.Fatalf("install response = %+v", ack)
	}

	g := graph.New()
	node := g.Add(core.ExecVar(), vm.String(`printf '%s' "$ENT_LOCAL_EXECUTOR_TEST"`))
	req, err := protocol.NodeRequest(2, node, wireOp, node.Args...)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Send(req); err != nil {
		t.Fatal(err)
	}
	line, err = r.Receive()
	if err != nil {
		t.Fatalf("node receive: %v", err)
	}
	var resp protocol.Response
	if err := json.Unmarshal(bytes.TrimSpace(line), &resp); err != nil {
		t.Fatalf("node decode: %v", err)
	}
	if resp.Error != nil {
		t.Fatalf("node error = %+v", resp.Error)
	}
	if resp.Result == nil || resp.Result["stdout"] != "inherited" {
		t.Fatalf("node result = %+v", resp.Result)
	}
	if status, ok := protocol.ResponseStatus(resp); !ok || status != 0 {
		t.Fatalf("node status = (%d, %v), want (0, true)", status, ok)
	}

	if err := r.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	closed = true
}

func TestEngineRunOverLocalSession(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 is not available")
	}

	g := graph.New()
	g.Add(core.ExecVar(), vm.String("printf local"))
	var out bytes.Buffer
	err := engine.Run(func() (engine.Session, error) {
		return Start(python.Stub())
	}, g, engine.NewJSONLReporter(&out))
	if err != nil {
		t.Fatalf("engine.Run: %v", err)
	}
	if !strings.Contains(out.String(), `"stdout":"local"`) {
		t.Fatalf("stdout = %q, want the forwarded node response", out.String())
	}
}

// TestUserEntPyNodeOverLocalSession loads a user .ent file that defines a
// target-side operator with py/define (plus a ::helper dependency) and wraps it
// with defnode + py-rpc, then executes it against a real python3 process.
func TestUserEntPyNodeOverLocalSession(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 is not available")
	}
	g, err := load.Source("py_user.ent", `
(py/define (double-op x)
  {:imports [os]}
  (return (* x 2)))

(py/define (main-op x)
  (return {"value" (::double-op x) "cwd" (os.getcwd)}))

(defnode doubler [x]
  (prepare [node] (assoc node :x x))
  (run [ctx node]
    (let [res (py-rpc ctx node #'main-op (get node :x x))]
      (assoc node :result res))))

(doubler 21)
`)
	if err != nil {
		t.Fatalf("load.Source: %v", err)
	}
	var out bytes.Buffer
	err = engine.Run(func() (engine.Session, error) {
		return Start(python.Stub())
	}, g, engine.NewJSONLReporter(&out))
	if err != nil {
		t.Fatalf("engine.Run: %v", err)
	}
	if !strings.Contains(out.String(), `"value":42`) {
		t.Fatalf("output = %q, want the op result", out.String())
	}
	if !strings.Contains(out.String(), `"cwd":`) {
		t.Fatalf("output = %q, want the hoisted os import to have worked", out.String())
	}
}

// TestParallelOverLocalSession runs two real python3-backed branches in
// parallel, then resolves each branch's named child through the post-parallel
// runtime merge.
func TestParallelOverLocalSession(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 is not available")
	}
	g, err := load.Source("parallel_user.ent", `
(py/define (join-op a b)
  (return {"a" a "b" b}))

(def p
  (parallel
    (named :a (exec ["printf" "a"]))
    (named :b (exec ["printf" "b"]))))

(defnode joiner [a b]
  (run [ctx node]
    (let [ra (get (:result (resolve-node ctx a)) "stdout")
          rb (get (:result (resolve-node ctx b)) "stdout")
          res (py-rpc ctx node #'join-op ra rb)]
      (assoc node :result res))))

(joiner (:a (:nodes p)) (:b (:nodes p)))
`)
	if err != nil {
		t.Fatalf("load.Source: %v", err)
	}
	var out bytes.Buffer
	err = engine.Run(func() (engine.Session, error) {
		return Start(python.Stub())
	}, g, engine.NewJSONLReporter(&out))
	if err != nil {
		t.Fatalf("engine.Run: %v\noutput:\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), `"a":"a"`) || !strings.Contains(out.String(), `"b":"b"`) {
		t.Fatalf("output = %q, want both branch results joined downstream", out.String())
	}
}

// TestParallelImportedGraphsOverLocalSession executes two sibling .ent files in
// parallel against real python3 processes.
func TestParallelImportedGraphsOverLocalSession(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 is not available")
	}
	dir := t.TempDir()
	files := map[string]string{
		"a.ent":    `(named :a (exec "printf A"))`,
		"b.ent":    `(named :b (exec "printf B"))`,
		"main.ent": `(parallel (import "a.ent") (import "b.ent"))`,
	}
	for name, src := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	g, err := load.File(filepath.Join(dir, "main.ent"))
	if err != nil {
		t.Fatalf("load.File: %v", err)
	}
	var out bytes.Buffer
	if err := engine.Run(func() (engine.Session, error) {
		return Start(python.Stub())
	}, g, engine.NewJSONLReporter(&out)); err != nil {
		t.Fatalf("engine.Run: %v\noutput:\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), `"stdout":"A"`) || !strings.Contains(out.String(), `"stdout":"B"`) {
		t.Fatalf("output = %q, want both imported branches", out.String())
	}
}

// TestResolveNodeOverLocalSession executes a two-node graph over a real python3
// session where the second node reads the first node's runtime fact through
// ent.core/resolve-node and passes it to a target-side operator.
func TestResolveNodeOverLocalSession(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 is not available")
	}
	g, err := load.Source("resolve_node_user.ent", `
(py/define (consume-op v)
  (return {"seen" v}))

(defnode producer [x]
  (run [ctx node]
    (assoc node :fact (str "fact-" x))))

(defnode consumer [prev]
  (run [ctx node]
    (let [res (py-rpc ctx node #'consume-op (:fact (resolve-node ctx prev)))]
      (assoc node :result res))))

(consumer (producer 7))
`)
	if err != nil {
		t.Fatalf("load.Source: %v", err)
	}
	var out bytes.Buffer
	err = engine.Run(func() (engine.Session, error) {
		return Start(python.Stub())
	}, g, engine.NewJSONLReporter(&out))
	if err != nil {
		t.Fatalf("engine.Run: %v\noutput:\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), `"seen":"fact-7"`) {
		t.Fatalf("output = %q, want the consumer to have received the producer's runtime fact", out.String())
	}
}
