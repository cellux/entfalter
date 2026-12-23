package load

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nooga/let-go/pkg/rt"
	"github.com/nooga/let-go/pkg/vm"

	"ent/internal/pygen"
)

// qemuModuleNS returns the lazily initialized ent.modules.qemu namespace,
// loading the builtin module on first use through the ordinary controlled
// require path.
func qemuModuleNS(t *testing.T) *vm.Namespace {
	t.Helper()
	if ns := rt.LookupNS("ent.modules.qemu"); ns != nil {
		return ns
	}
	if _, err := Source("builtin_loader.ent", `(require '[ent.modules.qemu])`); err != nil {
		t.Fatalf("loading ent.modules.qemu: %v", err)
	}
	ns := rt.LookupNS("ent.modules.qemu")
	if ns == nil {
		t.Fatal("ent.modules.qemu is not registered after require")
	}
	return ns
}

// qemuHarness loads the pygen-transpiled qemu operators into a namespace that
// has OPERATORS available (exactly as internal/python/stub.py does) and calls
// one mangled function with JSON-decoded arguments, printing the JSON result.
const qemuHarness = `import sys, json
OPERATORS = {}
g = {"OPERATORS": OPERATORS}
exec(compile(open(sys.argv[1]).read(), "qemu_vm.py", "exec"), g)
spec = json.loads(sys.argv[2])
fn = g.get(spec["fn"])
if fn is None:
    raise SystemExit("no such function: %s" % spec["fn"])
result = fn(*spec.get("args", []))
print(json.dumps(result))
`

const shimQemuImg = `#!/bin/sh
last=""
for a in "$@"; do last="$a"; done
[ -n "$last" ] && : > "$last"
exit 0
`

const shimSSHKeygen = `#!/bin/sh
key=""
prev=""
for a in "$@"; do
  if [ "$prev" = "-f" ]; then key="$a"; fi
  prev="$a"
done
if [ -n "$key" ]; then
  printf 'PRIVATE' > "$key"
  printf 'ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAA ent-test\n' > "$key.pub"
fi
exit 0
`

// shimXorrisoRecord records its argv and creates the -output file. It is added
// only by the external-tool test; the default environment is tool-less so the
// operator exercises the built-in ISO writer.
const shimXorrisoRecord = `#!/bin/sh
if [ -n "$ENT_TEST_XORRISO_ARGV" ]; then printf '%s\n' "$*" > "$ENT_TEST_XORRISO_ARGV"; fi
out=""
prev=""
for a in "$@"; do
  if [ "$prev" = "-output" ]; then out="$a"; fi
  prev="$a"
done
[ -n "$out" ] && : > "$out"
exit 0
`

const shimSSH = `#!/bin/sh
if [ "$ENT_TEST_SSH_FAIL" = "1" ]; then exit 255; fi
exit 0
`

const shimQemu = `#!/bin/sh
if [ -n "$ENT_TEST_QEMU_ARGV" ]; then printf '%s\n' "$*" > "$ENT_TEST_QEMU_ARGV"; fi
if [ "$ENT_TEST_QEMU_MODE" = "exit" ]; then exit 3; fi
trap 'exit 0' TERM INT
while true; do sleep 1; done
`

type qemuEnv struct {
	t        *testing.T
	harness  string
	pyPath   string
	fnNames  map[string]string
	binDir   string
	baseDir  string
	cacheDir string
	stateDir string
	argvFile string
	extraEnv []string
}

func newQemuEnv(t *testing.T) *qemuEnv {
	t.Helper()
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 is not available")
	}
	dir := t.TempDir()
	binDir := filepath.Join(dir, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeShim(t, binDir, "qemu-img", shimQemuImg)
	writeShim(t, binDir, "ssh-keygen", shimSSHKeygen)
	writeShim(t, binDir, "ssh", shimSSH)
	writeShim(t, binDir, "qemu-system-x86_64", shimQemu)

	modNS := qemuModuleNS(t)
	opVar := modNS.LookupLocal(vm.Symbol("vm-op"))
	if opVar == nil {
		t.Fatal("ent.modules.qemu/vm-op is not defined")
	}
	source, err := pygen.TranspileOp(opVar)
	if err != nil {
		t.Fatalf("transpiling qemu-vm-op: %v", err)
	}
	pyPath := filepath.Join(dir, "qemu_vm.py")
	if err := os.WriteFile(pyPath, []byte(source), 0o644); err != nil {
		t.Fatal(err)
	}
	fnNames := map[string]string{}
	for pyName, lispName := range map[string]string{
		"_ensure_seed":      "ensure-seed",
		"_build_seed_iso":   "build-seed-iso",
		"_resolve_image":    "resolve-image",
		"_qemu_vm_operator": "vm-op",
	} {
		v := modNS.LookupLocal(vm.Symbol(lispName))
		if v == nil {
			t.Fatalf("ent.modules.qemu/%s is not defined", lispName)
		}
		name, err := pygen.OpName(v)
		if err != nil {
			t.Fatal(err)
		}
		fnNames[pyName] = name
	}
	harness := filepath.Join(dir, "harness.py")
	if err := os.WriteFile(harness, []byte(qemuHarness), 0o644); err != nil {
		t.Fatal(err)
	}
	env := &qemuEnv{
		t:        t,
		harness:  harness,
		pyPath:   pyPath,
		fnNames:  fnNames,
		binDir:   binDir,
		baseDir:  filepath.Join(dir, "base"),
		cacheDir: filepath.Join(dir, "cache"),
		stateDir: filepath.Join(dir, "state"),
		argvFile: filepath.Join(dir, "qemu-argv.txt"),
	}
	for _, d := range []string{env.baseDir, env.cacheDir, env.stateDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		env.killLeftoverVMs()
	})
	return env
}

func writeShim(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
}

func (e *qemuEnv) cmdEnv() []string {
	path := e.binDir + string(os.PathListSeparator) + os.Getenv("PATH")
	env := append(os.Environ(), "PATH="+path, "ENT_TEST_QEMU_ARGV="+e.argvFile)
	return append(env, e.extraEnv...)
}

// call runs one harness invocation and returns stdout, stderr, and the exit
// error.
func (e *qemuEnv) call(fn string, args ...any) (string, string, error) {
	e.t.Helper()
	if mangled, ok := e.fnNames[fn]; ok {
		fn = mangled
	}
	spec, err := json.Marshal(map[string]any{"fn": fn, "args": args})
	if err != nil {
		e.t.Fatal(err)
	}
	cmd := exec.Command("python3", e.harness, e.pyPath, string(spec))
	cmd.Env = e.cmdEnv()
	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err = cmd.Run()
	return stdout.String(), stderr.String(), err
}

func (e *qemuEnv) mustCallJSON(fn string, args ...any) any {
	e.t.Helper()
	out, stderr, err := e.call(fn, args...)
	if err != nil {
		e.t.Fatalf("%s failed: %v\nstderr:\n%s", fn, err, stderr)
	}
	var v any
	if err := json.Unmarshal([]byte(out), &v); err != nil {
		e.t.Fatalf("%s output %q is not JSON: %v", fn, out, err)
	}
	return v
}

// killLeftoverVMs kills any mock QEMU processes recorded in state files.
func (e *qemuEnv) killLeftoverVMs() {
	entries, err := os.ReadDir(e.stateDir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		state := readStateFile(e.t, filepath.Join(e.stateDir, entry.Name(), "state.json"))
		if pid, ok := state["pid"].(float64); ok && pid > 0 {
			_ = killPID(int(pid))
		}
	}
}

// isoReaderScript independently parses a Joliet ISO 9660 image and prints its
// label and file contents as JSON. It deliberately shares no code with the Go
// or Python writer under test.
const isoReaderScript = `import json, struct, sys
data = open(sys.argv[1], "rb").read()
bs = 2048
def sector(n): return data[n*bs:(n+1)*bs]
pvd = sector(16)
assert pvd[0] == 1 and pvd[1:6] == b"CD001", "bad PVD"
label = pvd[40:72].decode("ascii").rstrip()
svd = sector(17)
assert svd[0] == 2 and svd[1:6] == b"CD001", "bad SVD"
assert svd[88:91] == b"%/E", "SVD is not Joliet level 3"
assert sector(18)[0] == 255, "no volume descriptor set terminator"
def rec(r):
    ln = r[0]
    if ln == 0: return None
    extent = struct.unpack("<I", r[2:6])[0]
    size = struct.unpack("<I", r[10:14])[0]
    flags = r[25]
    nlen = r[32]
    return extent, size, flags, r[33:33+nlen]
extent, size, _, _ = rec(svd[156:190])
d = data[extent*bs: extent*bs+size]
out, off = {}, 0
while off < len(d):
    ln = d[off]
    if ln == 0:
        off = (off // bs + 1) * bs
        continue
    e, sz, fl, nameb = rec(d[off:off+256])
    off += ln
    if nameb in (b"\x00", b"\x01"): continue
    out[nameb.decode("utf-16-be")] = data[e*bs:e*bs+sz].decode("utf-8")
print(json.dumps({"label": label, "names": sorted(out), "files": out}))
`

// readJolietISO parses an ISO with the independent reader above.
func readJolietISO(t *testing.T, isoPath string) map[string]any {
	t.Helper()
	script := filepath.Join(t.TempDir(), "iso_read.py")
	if err := os.WriteFile(script, []byte(isoReaderScript), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("python3", script, isoPath).CombinedOutput()
	if err != nil {
		t.Fatalf("reading ISO: %v\n%s", err, out)
	}
	var m map[string]any
	if err := json.Unmarshal(out, &m); err != nil {
		t.Fatalf("ISO reader output %q: %v", out, err)
	}
	return m
}

// assertValidSeedISO checks the image is an ISO 9660 volume labelled cidata
// whose Joliet tree carries user-data and meta-data.
func assertValidSeedISO(t *testing.T, isoPath, wantUserData string) {
	t.Helper()
	if _, err := os.Stat(isoPath); err != nil {
		t.Fatalf("seed ISO missing: %v", err)
	}
	if fileBin, err := exec.LookPath("file"); err == nil {
		out, _ := exec.Command(fileBin, isoPath).CombinedOutput()
		if !strings.Contains(string(out), "ISO 9660") || !strings.Contains(string(out), "cidata") {
			t.Errorf("file(1) = %q, want an ISO 9660 image labelled cidata", out)
		}
	}
	parsed := readJolietISO(t, isoPath)
	if parsed["label"] != "cidata" {
		t.Errorf("label = %v, want cidata", parsed["label"])
	}
	files, _ := parsed["files"].(map[string]any)
	if files == nil {
		t.Fatalf("no files in ISO: %v", parsed)
	}
	gotUser, _ := files["user-data"].(string)
	if !strings.Contains(gotUser, wantUserData) {
		t.Errorf("user-data = %q, want it to contain %q", gotUser, wantUserData)
	}
	if _, ok := files["meta-data"]; !ok {
		t.Errorf("meta-data missing from ISO: %v", files)
	}
}

// TestQemuVMBuiltinSeedISO exercises the standard-library ISO writer directly,
// independent of whether an external ISO tool is installed.
// TestQemuVMExternalISOToolArgs checks that when an ISO tool is available it is
// preferred, with the expected cidata/Joliet/Rock-Ridge arguments.
func TestQemuVMExternalISOToolArgs(t *testing.T) {
	env := newQemuEnv(t)
	argvFile := filepath.Join(t.TempDir(), "xorriso-argv.txt")
	writeShim(t, env.binDir, "xorriso", shimXorrisoRecord)
	env.extraEnv = []string{"ENT_TEST_XORRISO_ARGV=" + argvFile}

	vmDir := filepath.Join(env.stateDir, "vm")
	if err := os.MkdirAll(vmDir, 0o755); err != nil {
		t.Fatal(err)
	}
	keyFile := filepath.Join(vmDir, "id_ed25519.pub")
	if err := os.WriteFile(keyFile, []byte("ssh-ed25519 AAAA x\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	env.mustCallJSON("_ensure_seed", vmDir, "vm", "ent", keyFile, true)
	argv, err := os.ReadFile(argvFile)
	if err != nil {
		t.Fatalf("xorriso was not invoked: %v", err)
	}
	got := strings.TrimSpace(string(argv))
	for _, want := range []string{
		"-as mkisofs",
		"-volid cidata",
		"-joliet",
		"-rock",
		"-output " + filepath.Join(vmDir, "seed.iso.tmp"),
		filepath.Join(vmDir, "seed"),
	} {
		if !strings.Contains(got, want) {
			t.Errorf("xorriso argv missing %q:\n%s", want, got)
		}
	}
}

func TestQemuVMBuiltinSeedISO(t *testing.T) {
	env := newQemuEnv(t)
	out := filepath.Join(t.TempDir(), "seed.iso")
	env.mustCallJSON("_build_seed_iso",
		map[string]any{
			"meta-data": "instance-id: ent-x\nlocal-hostname: x\n",
			"user-data": "#cloud-config\nhostname: x\n",
		},
		"cidata", out)
	assertValidSeedISO(t, out, "#cloud-config")
}

func readStateFile(t *testing.T, path string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		return nil
	}
	return m
}

func TestQemuVMImageDownloadAndCache(t *testing.T) {
	env := newQemuEnv(t)
	var hits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		_, _ = w.Write([]byte("IMAGE-CONTENT"))
	}))
	url := srv.URL + "/images/debian-13.qcow2?version=1"

	cfg := map[string]any{"image": url, "base_file": filepath.Join(env.baseDir, "main.ent"), "cache_dir": env.cacheDir}
	got := env.mustCallJSON("_resolve_image", cfg).(string)
	data, err := os.ReadFile(got)
	if err != nil {
		t.Fatalf("cached image: %v", err)
	}
	if string(data) != "IMAGE-CONTENT" {
		t.Fatalf("cached content = %q", data)
	}
	if hits != 1 {
		t.Fatalf("server hits = %d, want 1", hits)
	}
	// The cached filename must be deterministic and sanitize the URL basename.
	base := filepath.Base(got)
	if !strings.HasSuffix(base, "-debian-13.qcow2") {
		t.Fatalf("cached basename = %q", base)
	}

	// Cache hit: stopping the server must not matter.
	srv.Close()
	again := env.mustCallJSON("_resolve_image", cfg).(string)
	if again != got {
		t.Fatalf("cache hit = %q, want %q", again, got)
	}
	if hits != 1 {
		t.Fatalf("server hits after cache hit = %d, want 1", hits)
	}
}

func TestQemuVMImageDownloadFailureCleansTemp(t *testing.T) {
	env := newQemuEnv(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "nope", http.StatusInternalServerError)
	}))
	defer srv.Close()

	cfg := map[string]any{"image": srv.URL + "/x.qcow2", "base_file": filepath.Join(env.baseDir, "main.ent"), "cache_dir": env.cacheDir}
	if _, _, err := env.call("_resolve_image", cfg); err == nil {
		t.Fatal("expected a download error")
	}
	entries, err := os.ReadDir(env.cacheDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		t.Errorf("cache dir contains %q after a failed download, want it empty", e.Name())
	}
}

func TestQemuVMImageLocalPath(t *testing.T) {
	env := newQemuEnv(t)
	image := filepath.Join(env.baseDir, "local.qcow2")
	if err := os.WriteFile(image, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	got := env.mustCallJSON("_resolve_image", map[string]any{
		"image": "local.qcow2", "base_file": filepath.Join(env.baseDir, "main.ent"),
	}).(string)
	if got != image {
		t.Fatalf("resolved = %q, want %q", got, image)
	}
	if _, _, err := env.call("_resolve_image", map[string]any{
		"image": "missing.qcow2", "base_file": filepath.Join(env.baseDir, "main.ent"),
	}); err == nil {
		t.Fatal("expected a missing-image error")
	}
}

func qemuRunningConfig(env *qemuEnv, name string, extra map[string]any) map[string]any {
	cfg := map[string]any{
		"name":         name,
		"state":        "running",
		"image":        "image.qcow2",
		"memory":       "1024M",
		"cpus":         2,
		"user":         "ent",
		"boot_timeout": 20,
		"cache_dir":    env.cacheDir,
		"state_dir":    env.stateDir,
		"base_file":    filepath.Join(env.baseDir, "main.ent"),
	}
	for k, v := range extra {
		cfg[k] = v
	}
	return cfg
}

func TestQemuVMSeedArgvAndBootFailureRollback(t *testing.T) {
	env := newQemuEnv(t)
	if err := os.WriteFile(filepath.Join(env.baseDir, "image.qcow2"), []byte("base"), 0o644); err != nil {
		t.Fatal(err)
	}
	env.extraEnv = []string{"ENT_TEST_QEMU_MODE=exit", "ENT_TEST_SSH_FAIL=1"}
	cfg := qemuRunningConfig(env, "vm1", map[string]any{"boot_timeout": 2})

	if _, stderr, err := env.call("_qemu_vm_operator", cfg); err == nil {
		t.Fatalf("expected a boot failure, stderr: %s", stderr)
	}

	vmDir := filepath.Join(env.stateDir, "vm1")
	for _, f := range []string{"disk.qcow2", "id_ed25519", "id_ed25519.pub", "seed.iso", "qemu.log", "state.json"} {
		if _, err := os.Stat(filepath.Join(vmDir, f)); err != nil {
			t.Errorf("missing %s: %v", f, err)
		}
	}

	userData, err := os.ReadFile(filepath.Join(vmDir, "seed", "user-data"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(userData), "#cloud-config\n") {
		t.Fatalf("user-data does not start with #cloud-config:\n%s", userData)
	}
	if !strings.Contains(string(userData), "ssh_authorized_keys") {
		t.Fatalf("user-data has no ssh_authorized_keys:\n%s", userData)
	}
	assertValidSeedISO(t, filepath.Join(vmDir, "seed.iso"), "ssh_authorized_keys")

	state := readStateFile(t, filepath.Join(vmDir, "state.json"))
	if pid, _ := state["pid"].(float64); pid != 0 {
		t.Fatalf("state.json pid = %v, want 0 after rollback", state["pid"])
	}

	argv, err := os.ReadFile(env.argvFile)
	if err != nil {
		t.Fatal(err)
	}
	got := string(argv)
	for _, want := range []string{
		"-display none",
		"-m 1024M",
		"-smp 2",
		"-drive file=" + filepath.Join(vmDir, "disk.qcow2") + ",format=qcow2,if=virtio",
		"-drive file=" + filepath.Join(vmDir, "seed.iso") + ",format=raw,media=cdrom,readonly=on",
		"-nic user,model=virtio-net-pci,hostfwd=tcp:127.0.0.1:",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("argv missing %q:\n%s", want, got)
		}
	}
	if _, err := os.Stat("/dev/kvm"); err != nil {
		if !strings.Contains(got, "-machine accel=tcg") {
			t.Errorf("argv missing TCG fallback:\n%s", got)
		}
	}
}

func TestQemuVMIdempotentRunningAndAbsent(t *testing.T) {
	env := newQemuEnv(t)
	if err := os.WriteFile(filepath.Join(env.baseDir, "image.qcow2"), []byte("base"), 0o644); err != nil {
		t.Fatal(err)
	}
	env.extraEnv = []string{"ENT_TEST_QEMU_MODE=live"}
	cfg := qemuRunningConfig(env, "vm2", nil)

	first := env.mustCallJSON("_qemu_vm_operator", cfg).(map[string]any)
	if first["state"] != "running" || first["changed"] != true {
		t.Fatalf("first run = %v", first)
	}
	port, _ := first["port"].(float64)
	if port <= 0 {
		t.Fatalf("first run port = %v", first["port"])
	}

	// A live VM survives the server process exiting: a second, independent
	// invocation sees it via /proc and reports changed:false with the same port.
	second := env.mustCallJSON("_qemu_vm_operator", cfg).(map[string]any)
	if second["changed"] != false {
		t.Fatalf("second run = %v, want changed:false", second)
	}
	if second["port"] != first["port"] {
		t.Fatalf("second run port = %v, want %v", second["port"], first["port"])
	}

	vmDir := filepath.Join(env.stateDir, "vm2")
	state := readStateFile(t, filepath.Join(vmDir, "state.json"))
	pidFloat, _ := state["pid"].(float64)
	pid := int(pidFloat)
	if pid <= 0 {
		t.Fatalf("state.json pid = %v", state["pid"])
	}

	// Alive but unreachable: must fail clearly and must never spawn a second
	// QEMU (the recorded pid stays the same).
	env.extraEnv = []string{"ENT_TEST_QEMU_MODE=live", "ENT_TEST_SSH_FAIL=1"}
	unreachable := qemuRunningConfig(env, "vm2", map[string]any{"boot_timeout": 2})
	if _, stderr, err := env.call("_qemu_vm_operator", unreachable); err == nil {
		t.Fatalf("expected an unreachable error, stderr: %s", stderr)
	}
	state = readStateFile(t, filepath.Join(vmDir, "state.json"))
	if got, _ := state["pid"].(float64); int(got) != pid {
		t.Fatalf("pid changed to %v after an unreachable probe, want %d", state["pid"], pid)
	}

	env.extraEnv = []string{"ENT_TEST_QEMU_MODE=live"}
	absent := env.mustCallJSON("_qemu_vm_operator", map[string]any{
		"name": "vm2", "state": "absent", "state_dir": env.stateDir, "cache_dir": env.cacheDir,
	}).(map[string]any)
	if absent["state"] != "absent" || absent["changed"] != true {
		t.Fatalf("absent = %v", absent)
	}
	if _, err := os.Stat(vmDir); !os.IsNotExist(err) {
		t.Fatalf("vm dir still exists after absent: %v", err)
	}
	waitProcessGone(t, pid)
}

func TestQemuVMStoppedAndRestart(t *testing.T) {
	env := newQemuEnv(t)
	if err := os.WriteFile(filepath.Join(env.baseDir, "image.qcow2"), []byte("base"), 0o644); err != nil {
		t.Fatal(err)
	}
	env.extraEnv = []string{"ENT_TEST_QEMU_MODE=live"}
	cfg := qemuRunningConfig(env, "vm-stop", nil)

	started := env.mustCallJSON("_qemu_vm_operator", cfg).(map[string]any)
	if started["state"] != "running" || started["changed"] != true {
		t.Fatalf("start = %v", started)
	}
	vmDir := filepath.Join(env.stateDir, "vm-stop")
	firstState := readStateFile(t, filepath.Join(vmDir, "state.json"))
	firstPID := int(firstState["pid"].(float64))
	firstKey, err := os.ReadFile(filepath.Join(vmDir, "id_ed25519"))
	if err != nil {
		t.Fatal(err)
	}

	stopCfg := map[string]any{
		"name": "vm-stop", "state": "stopped", "state_dir": env.stateDir, "cache_dir": env.cacheDir,
	}
	stopped := env.mustCallJSON("_qemu_vm_operator", stopCfg).(map[string]any)
	if stopped["state"] != "stopped" || stopped["changed"] != true {
		t.Fatalf("stop = %v, want stopped changed:true", stopped)
	}
	waitProcessGone(t, firstPID)
	if _, err := os.Stat(filepath.Join(vmDir, "disk.qcow2")); err != nil {
		t.Fatalf("disk.qcow2 removed by stopped: %v", err)
	}
	stoppedState := readStateFile(t, filepath.Join(vmDir, "state.json"))
	if pid, _ := stoppedState["pid"].(float64); pid != 0 {
		t.Fatalf("state.json pid = %v after stop, want 0", stoppedState["pid"])
	}

	// Second stop is an idempotent no-op.
	stoppedAgain := env.mustCallJSON("_qemu_vm_operator", stopCfg).(map[string]any)
	if stoppedAgain["state"] != "stopped" || stoppedAgain["changed"] != false {
		t.Fatalf("second stop = %v, want stopped changed:false", stoppedAgain)
	}

	// Restarting reuses the existing disk, key, and port.
	restarted := env.mustCallJSON("_qemu_vm_operator", cfg).(map[string]any)
	if restarted["state"] != "running" || restarted["changed"] != true {
		t.Fatalf("restart = %v, want running changed:true", restarted)
	}
	if restarted["port"] != started["port"] {
		t.Fatalf("restarted port = %v, want reused %v", restarted["port"], started["port"])
	}
	restartedKey, err := os.ReadFile(filepath.Join(vmDir, "id_ed25519"))
	if err != nil {
		t.Fatal(err)
	}
	if string(restartedKey) != string(firstKey) {
		t.Fatal("restart regenerated SSH key instead of reusing existing artifacts")
	}

	// Clean up.
	absent := env.mustCallJSON("_qemu_vm_operator", map[string]any{
		"name": "vm-stop", "state": "absent", "state_dir": env.stateDir, "cache_dir": env.cacheDir,
	}).(map[string]any)
	if absent["state"] != "absent" || absent["changed"] != true {
		t.Fatalf("absent = %v", absent)
	}
}

func waitProcessGone(t *testing.T, pid int) {
	t.Helper()
	for i := 0; i < 100; i++ {
		if !procRunning(pid) {
			return
		}
		_ = killPID(pid)
		sleepShort()
	}
	t.Fatalf("process %d is still alive", pid)
}

// procRunning reports whether pid exists in /proc and is not a zombie ('Z').
// Orphaned child processes inside a container PID namespace may stay in 'Z'
// state until PID 1 reaps them; they are already dead.
func procRunning(pid int) bool {
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return false
	}
	s := string(data)
	closeIdx := strings.LastIndexByte(s, ')')
	if closeIdx < 0 || closeIdx+2 >= len(s) {
		return false
	}
	return s[closeIdx+2] != 'Z'
}

func killPID(pid int) error {
	if pid <= 0 {
		return nil
	}
	proc, err := os.FindProcess(pid)
	if err != nil {
		return err
	}
	return proc.Kill()
}

func sleepShort() { time.Sleep(20 * time.Millisecond) }
