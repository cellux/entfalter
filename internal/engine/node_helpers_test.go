package engine

import (
	"errors"
	"os/exec"
	"testing"

	"ent/internal/load"
	"ent/internal/local"
	"ent/internal/python"
)

// runEntSource loads src as a .ent script and executes it against a real local
// python session, mirroring `ent <file>`.
func runEntSource(t *testing.T, src string) error {
	t.Helper()
	g, err := load.Source("helpers.ent", src)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	return Run(func() (Session, error) { return local.Start(python.Stub()) }, g, newRecordingReporter())
}

// TestNodeHelpersEndToEnd proves node-status and node-result work through real
// local execution: a check reads a predecessor's runtime :result and :status
// without a ctx argument, across a permissive suite, sequential nodes, and
// concurrently-running branches. Re-running several times exercises per-run
// isolation of the implicit context binding.
func TestNodeHelpersEndToEnd(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 is not available")
	}
	src := `
(defnode nested []
  (run [ctx node]
    (assoc node :result {:outer {:inner 7}})))

(test-suite
  (graph
    (def p1 (exec "printf 'one'"))
    (check "branch one reads its own result" (= "one" (node-result p1 :stdout))))
  (graph
    (def p2 (exec "printf 'two'"))
    (check "branch two reads its own result" (= "two" (node-result p2 :stdout))))
  (graph
    (def nested-node (nested))
    (check "vector path reads nested result" (= 7 (node-result nested-node [:outer :inner])))
    (check "vector path default" (= :fallback (node-result nested-node [:outer :absent] :fallback)))
    (check "direct key default" (= :fallback (node-result nested-node :absent :fallback))))
  (graph
    (def producer (exec ["sh" "-c" "printf 'hello'; exit 3"]))
    (check "result was stored" (= "hello" (node-result producer :stdout)))
    (check "status is failed" (= :failed (node-status producer)))))
`
	for i := 0; i < 3; i++ {
		if err := runEntSource(t, src); err != nil {
			t.Fatalf("run %d: %v", i, err)
		}
	}
}

// TestNodeHelpersFailureIsObserved proves the end-to-end check really consults
// the helper: asserting the wrong status fails the suite.
func TestNodeHelpersFailureIsObserved(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 is not available")
	}
	src := `
(test-suite
  (graph
    (def failing (exec ["sh" "-c" "exit 3"]))
    (check "wrong status" (= :ok (node-status failing)))))
`
	err := runEntSource(t, src)
	if err == nil {
		t.Fatal("asserting the wrong status did not fail the suite")
	}
	if !errors.Is(err, ErrTestFailed) && !errors.Is(err, ErrNodeFailed) {
		t.Fatalf("err = %v, want a suite/domain failure", err)
	}
}
