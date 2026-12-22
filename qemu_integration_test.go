//go:build qemu

// Live QEMU integration tests. They are excluded from the default test run by
// the `qemu` build tag and are opted into with `make test-qemu`. They need
// qemu-system-x86_64, qemu-img, ssh, ssh-keygen, and either network access or a
// cached image. The seed ISO is written by a standard-library-only ISO 9660 +
// Joliet writer in internal/core/qemu_vm.lg; an external tool (xorriso,
// genisoimage, or mkisofs) is used only when one happens to be installed. KVM is
// used when /dev/kvm is available, otherwise the VM falls back to TCG.
//
// The cloud image is cached in .cache/images and VM state in .cache/vms under
// the repository root. ENT_QEMU_IMAGE overrides the image URL.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"ent/internal/engine"
	"ent/internal/graph"
	"ent/internal/load"
	"ent/internal/local"
	"ent/internal/python"
)

// qemuDriverTemplate is an equivalent of examples/qemu_exec.ent with the image
// URL substituted.
const qemuDriverTemplate = `(let [cfg {:name "test-exec"
           :image %q
           :cache-dir "../.cache/images"
           :state-dir "../.cache/vms"}]
  (with-cleanup
    (let [vm (qemu-vm cfg)]
      (run vm (import "exec.ent")))
    (qemu-vm (assoc cfg :state :absent))))
`

// idempotentDriverTemplate proves two things at once: a second :running call on
// an already-running VM is a no-op (changed:false, same port), and
// with-cleanup tears the VM down even when the inner exec fails.
const idempotentDriverTemplate = `(let [cfg {:name "test-exec-idem"
           :image %q
           :cache-dir "../.cache/images"
           :state-dir "../.cache/vms"}]
  (let [vm1 (qemu-vm cfg)
        vm2 (qemu-vm cfg)]
    (with-cleanup
      (run vm2 (graph (exec "exit 7")))
      (qemu-vm (assoc cfg :state :absent)))))
`

func qemuImageSource(t *testing.T) (filename, src string) {
	t.Helper()
	if image := os.Getenv("ENT_QEMU_IMAGE"); image != "" {
		return "examples/qemu_exec_test.ent", fmt.Sprintf(qemuDriverTemplate, image)
	}
	data, err := os.ReadFile("examples/qemu_exec.ent")
	if err != nil {
		t.Fatalf("reading examples/qemu_exec.ent: %v", err)
	}
	return "examples/qemu_exec.ent", string(data)
}

func qemuImage(t *testing.T, fallbackSrc string) string {
	t.Helper()
	if image := os.Getenv("ENT_QEMU_IMAGE"); image != "" {
		return image
	}
	// Extract the :image URL from the checked-in driver so both tests share it.
	for _, line := range strings.Split(fallbackSrc, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, ":image ") {
			return strings.Trim(strings.TrimPrefix(line, ":image "), `"`)
		}
	}
	t.Fatal("could not determine the QEMU image URL")
	return ""
}

func runGraph(t *testing.T, g *graph.Graph) (string, error) {
	t.Helper()
	var out bytes.Buffer
	factory := func() (engine.Session, error) { return local.Start(python.Stub()) }
	err := engine.Run(factory, g, engine.NewJSONLReporter(&out))
	return out.String(), err
}

func parseRecords(t *testing.T, out string) []map[string]any {
	t.Helper()
	var records []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("invalid JSONL record %q: %v", line, err)
		}
		records = append(records, rec)
	}
	return records
}

func resultMap(t *testing.T, rec map[string]any) map[string]any {
	t.Helper()
	result, ok := rec["result"].(map[string]any)
	if !ok {
		t.Fatalf("record has no result object: %v", rec)
	}
	return result
}

func TestQemuExecEndToEnd(t *testing.T) {
	filename, src := qemuImageSource(t)
	g, err := load.Source(filename, src)
	if err != nil {
		t.Fatalf("load: %v", err)
	}

	out, runErr := runGraph(t, g)
	if runErr != nil {
		t.Fatalf("run failed: %v\noutput:\n%s", runErr, out)
	}
	records := parseRecords(t, out)

	if !hasState(records, "running", true) {
		t.Fatalf("no changed:true running record in:\n%s", out)
	}
	if !hasState(records, "absent", true) {
		t.Fatalf("no changed:true absent record in:\n%s", out)
	}

	// The inner exec.ent nodes are reported with target attribution and
	// status 0; there must be at least the date and date2 nodes.
	var targeted int
	for _, rec := range records {
		if _, ok := rec["target"]; !ok {
			continue
		}
		result := resultMap(t, rec)
		if status, _ := result["status"].(float64); status != 0 {
			continue
		}
		targeted++
	}
	if targeted < 2 {
		t.Fatalf("found %d target-attributed successful exec records, want >= 2:\n%s", targeted, out)
	}

	// The run node reports a controller-side completion record.
	var completion bool
	for _, rec := range records {
		if _, ok := rec["target"]; ok {
			continue
		}
		result := resultMap(t, rec)
		if _, ok := result["targets"]; ok {
			completion = true
		}
	}
	if !completion {
		t.Fatalf("no run completion record in:\n%s", out)
	}

	assertNoQemuProcess(t, "test-exec")
	if _, err := os.Stat(filepath.Join(".cache", "vms", "test-exec")); !os.IsNotExist(err) {
		t.Fatalf("VM directory was not removed: %v", err)
	}
}

func TestQemuIdempotentAndFailureCleanup(t *testing.T) {
	_, src := qemuImageSource(t)
	image := qemuImage(t, src)
	driver := fmt.Sprintf(idempotentDriverTemplate, image)

	g, err := load.Source("examples/qemu_exec_idem_test.ent", driver)
	if err != nil {
		t.Fatalf("load: %v", err)
	}

	out, runErr := runGraph(t, g)
	if !errors.Is(runErr, engine.ErrNodeFailed) {
		t.Fatalf("run error = %v, want ErrNodeFailed\noutput:\n%s", runErr, out)
	}
	records := parseRecords(t, out)

	first := firstState(records, "running", true)
	if first == nil {
		t.Fatalf("no changed:true running record in:\n%s", out)
	}
	second := firstState(records, "running", false)
	if second == nil {
		t.Fatalf("no changed:false running record in:\n%s", out)
	}
	if second["port"] != first["port"] {
		t.Fatalf("second running port = %v, want %v", second["port"], first["port"])
	}
	if !hasState(records, "absent", true) {
		t.Fatalf("cleanup did not run (no changed:true absent record) in:\n%s", out)
	}

	var failed int
	for _, rec := range records {
		if _, ok := rec["target"]; !ok {
			continue
		}
		if status, _ := resultMap(t, rec)["status"].(float64); status == 7 {
			failed++
		}
	}
	if failed == 0 {
		t.Fatalf("no target-attributed status:7 record in:\n%s", out)
	}

	assertNoQemuProcess(t, "test-exec-idem")
	if _, err := os.Stat(filepath.Join(".cache", "vms", "test-exec-idem")); !os.IsNotExist(err) {
		t.Fatalf("VM directory was not removed: %v", err)
	}
}

func countState(records []map[string]any, state string, changed bool) int {
	n := 0
	for _, rec := range records {
		result, ok := rec["result"].(map[string]any)
		if !ok {
			continue
		}
		if result["state"] == state && result["changed"] == changed {
			n++
		}
	}
	return n
}

func hasState(records []map[string]any, state string, changed bool) bool {
	return firstState(records, state, changed) != nil
}

func firstState(records []map[string]any, state string, changed bool) map[string]any {
	for _, rec := range records {
		result, ok := rec["result"].(map[string]any)
		if !ok {
			continue
		}
		if result["state"] == state && result["changed"] == changed {
			return result
		}
	}
	return nil
}

// assertNoQemuProcess scans /proc for a QEMU process holding the VM's disk.
func assertNoQemuProcess(t *testing.T, name string) {
	t.Helper()
	needle := filepath.Join(".cache", "vms", name, "disk.qcow2")
	matches, _ := filepath.Glob("/proc/[0-9]*/cmdline")
	for _, path := range matches {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		cmdline := strings.ReplaceAll(string(data), "\x00", " ")
		if strings.Contains(cmdline, needle) {
			t.Fatalf("QEMU process still running for %s: %s", name, cmdline)
		}
	}
}

// parallelVmsDriverTemplate boots two QEMU VMs concurrently with (parallel
// (named ...) (named ...)), runs a shared playbook against both targets, and
// tears both down concurrently in the with-cleanup cleanup graph.
const parallelVmsDriverTemplate = `(let [base {:image %q
                  :cache-dir "../.cache/images"
                  :state-dir "../.cache/vms"}
      cfg1 (assoc base :name "test-par-vm1")
      cfg2 (assoc base :name "test-par-vm2")]
  (with-cleanup
    (let [vms (parallel
                (named :vm1 (qemu-vm cfg1))
                (named :vm2 (qemu-vm cfg2)))]
      (run [(:vm1 (:nodes vms)) (:vm2 (:nodes vms))]
           (graph (exec "hostname"))))
    (parallel
      (named :c1 (qemu-vm (assoc cfg1 :state :absent)))
      (named :c2 (qemu-vm (assoc cfg2 :state :absent))))))
`

func TestQemuParallelVmsEndToEnd(t *testing.T) {
	_, src := qemuImageSource(t)
	image := qemuImage(t, src)

	g, err := load.Source("examples/qemu_parallel_test.ent", fmt.Sprintf(parallelVmsDriverTemplate, image))
	if err != nil {
		t.Fatalf("load: %v", err)
	}

	out, runErr := runGraph(t, g)
	if runErr != nil {
		t.Fatalf("run failed: %v\noutput:\n%s", runErr, out)
	}
	records := parseRecords(t, out)

	if got := countState(records, "running", true); got < 2 {
		t.Fatalf("found %d changed:true running records, want >= 2:\n%s", got, out)
	}
	if got := countState(records, "absent", true); got < 2 {
		t.Fatalf("found %d changed:true absent records, want >= 2:\n%s", got, out)
	}

	// Each target must reach its own guest, even though both branch-local
	// nodes have ID 1. Cloud-init sets each hostname to its VM name.
	wantHosts := map[string]string{"vm1": "test-par-vm1", "vm2": "test-par-vm2"}
	var completed []string
	for _, rec := range records {
		result := resultMap(t, rec)
		if target, ok := rec["target"].(map[string]any); ok {
			name, _ := target["name"].(string)
			host, _ := result["stdout"].(string)
			want, expected := wantHosts[name]
			if !expected || result["status"] != float64(0) || strings.TrimSpace(host) != want {
				t.Fatalf("unexpected hostname response for %q: %v\n%s", name, rec, out)
			}
			delete(wantHosts, name)
			continue
		}
		if targets, ok := result["targets"].([]any); ok {
			if result["status"] != float64(0) {
				t.Fatalf("unsuccessful run completion: %v", rec)
			}
			for _, target := range targets {
				ref, _ := target.(map[string]any)
				name, _ := ref["name"].(string)
				completed = append(completed, name)
			}
		}
	}
	if len(wantHosts) > 0 {
		t.Fatalf("missing hostname results for %v:\n%s", wantHosts, out)
	}
	if len(completed) != 2 || completed[0] != "vm1" || completed[1] != "vm2" {
		t.Fatalf("completed targets = %v, want [vm1 vm2]:\n%s", completed, out)
	}

	// Clean teardown: neither VM process nor state directory survives.
	for _, name := range []string{"test-par-vm1", "test-par-vm2"} {
		assertNoQemuProcess(t, name)
		if _, err := os.Stat(filepath.Join(".cache", "vms", name)); !os.IsNotExist(err) {
			t.Fatalf("VM %s directory was not removed: %v", name, err)
		}
	}
}

// pyNodeDriverTemplate runs a user-defined pygen operator + defnode node
// against a real QEMU VM over SSH: the doubler node's run clause transpiles and
// installs main-op (and its ::double-op dependency) into the target session on
// demand, then invokes it.
const pyNodeDriverTemplate = `(py/define (double-op x)
  (return (* x 2)))

(py/define (main-op x)
  {:imports [os]}
  (return {"value" (::double-op x) "host" (. (os.uname) nodename)}))

(py/define (tag-op value)
  (return {"forwarded" value}))

(defnode doubler [x]
  (prepare [node]
    (assoc node :x x))
  (run [ctx node]
    (let [res (py-rpc ctx node #'main-op (get node :x x))]
      (assoc node :result res :value (get res "value")))))

(defnode forwarder [prev]
  (run [ctx node]
    (let [res (py-rpc ctx node #'tag-op (:value (resolve-node ctx prev)))]
      (assoc node :result res))))

(let [cfg {:name "test-py-node"
           :image %q
           :cache-dir "../.cache/images"
           :state-dir "../.cache/vms"}]
  (with-cleanup
    (let [vm (qemu-vm cfg)]
      (run vm (graph
                (let [d (doubler 21)]
                  (forwarder d)))))
    (qemu-vm (assoc cfg :state :absent))))
`

func TestQemuUserPyNodeEndToEnd(t *testing.T) {
	_, src := qemuImageSource(t)
	image := qemuImage(t, src)

	g, err := load.Source("examples/qemu_py_node_test.ent", fmt.Sprintf(pyNodeDriverTemplate, image))
	if err != nil {
		t.Fatalf("load: %v", err)
	}

	out, runErr := runGraph(t, g)
	if runErr != nil {
		t.Fatalf("run failed: %v\noutput:\n%s", runErr, out)
	}
	records := parseRecords(t, out)

	if !hasState(records, "running", true) {
		t.Fatalf("no changed:true running record in:\n%s", out)
	}
	if !hasState(records, "absent", true) {
		t.Fatalf("no changed:true absent record in:\n%s", out)
	}

	var gotValue, gotForwarded bool
	for _, rec := range records {
		if _, ok := rec["target"]; !ok {
			continue
		}
		result := resultMap(t, rec)
		if result["value"] == float64(42) {
			gotValue = true
		}
		if result["forwarded"] == float64(42) {
			gotForwarded = true
		}
	}
	if !gotValue {
		t.Fatalf("no target-attributed value:42 record in:\n%s", out)
	}
	if !gotForwarded {
		t.Fatalf("forwarder did not read the doubler result via resolve-node in:\n%s", out)
	}

	assertNoQemuProcess(t, "test-py-node")
	if _, err := os.Stat(filepath.Join(".cache", "vms", "test-py-node")); !os.IsNotExist(err) {
		t.Fatalf("VM directory was not removed: %v", err)
	}
}
