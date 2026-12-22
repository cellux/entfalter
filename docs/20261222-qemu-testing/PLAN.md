# Persistent idempotent `qemu-vm` nodes (via Python `eval`), graph composition, `with-cleanup`, and `run`

## Purpose

This document is the implementation plan for a vertical slice that enables testing real Linux provisioning scenarios on QEMU VMs from within Entfalter, using general-purpose, composable primitives structured so that node types like `qemu-vm` are self-contained and could later be written directly by users in `.ent` files without touching Entfalter's Go core:

1. **Dynamic per-session Python operator installation (`ensure-python-op*`)** over the existing JSONL `eval` channel, plus generic JSON `Response.Result` decoding returned to `let-go` from `rpc*`.
2. **Self-contained, persistent, idempotent `qemu-vm` node** (`internal/core/qemu_vm.lg` + `internal/core/qemu_vm.py`) managing `:state :running | :stopped | :absent` VMs through the target's Python server—working on both local and remote Linux KVM hosts.
3. **Graph composition**: inline `(graph ...)` sub-graphs and relative-path `(import "path.ent")` file graphs.
4. **Guaranteed cleanup**: a general-purpose `(with-cleanup body cleanup)` macro usable in any graph (controller-side or target-side).
5. **Target execution**: `(run target-or-targets sub-graph)` applying a graph sequentially over SSH to one or more locally-hosted VM targets, with target-attributed JSONL reporting through `Reporter`.
6. **Lazy controller sessions**: opening and bootstrapping a session only on first `RPC` or `EnsurePythonOp`.

`PHASES.md`, `DECISIONS.md`, and `DIARY.md` will be created only after this plan has been reviewed and is ready for implementation.

## Goal

Allow a locally-executed driver `.ent` file such as:

```clojure
(let [cfg {:name "test-exec"
           :image "https://cloud.debian.org/images/cloud/trixie/latest/debian-13-genericcloud-amd64.qcow2"
           :cache-dir "../.cache/images"
           :state-dir "../.cache/vms"}]
  (with-cleanup
    (let [vm (qemu-vm cfg)]
      (run vm (import "exec.ent")))
    (qemu-vm (assoc cfg :state :absent))))
```

to download and cache a Linux cloud image once, boot a KVM-accelerated QEMU VM through the Python operator channel, execute an unmodified target-agnostic `.ent` file (`examples/exec.ent`) against that VM over SSH, stream target-attributed JSONL results on `stdout`, and tear down the VM cleanly even if provisioning fails—while keeping `qemu-vm` a general, persistent, idempotent node that also works against remote Linux KVM hosts via `ent -h <kvm-host> ...`.

## Existing behavior to preserve

- Standalone CLI invocations remain unchanged: `ent <file.ent>` (local executor) and `ent -h <host> <file.ent>` (SSH executor).
- Running `./ent examples/exec.ent` emits the exact same two JSONL lines on `stdout` (`request_id` 1 and 2, no `"target"` field on top-level runs, `qemu_vm.py` never sent) and exits `0`.
- `ent -h <host> <file.ent>` continues to use the system `ssh` executable inheriting the user's normal SSH config, keys, agent, and host-key checking.
- `internal/cli`, `internal/local`, `internal/python` (`stub.py`, `bootstrap.py`), and `main.go` require no functional changes.
- Fail-fast semantics on nonzero command status or node-level `error`, `ErrNodeFailed` handling, `ent.scripts.<NAME>` validation, hermeticity-by-default (`excludedCoreNames` minus `import`, `*out*` → `io.Discard`), `validateSyntax`, panic recovery, `rt.CurrentNS` save/restore, namespace cleanup, and `-race` safety remain preserved.

## Package architecture

No new Go packages are required; everything specific to `qemu-vm` lives in its own embedded `qemu_vm.lg` + `qemu_vm.py` files inside `internal/core` (zero `qemu-vm`-specific code in `graph`, `protocol`, `engine`, `load`, `remote`, or `python/bootstrap.py`). The package DAG remains strictly acyclic:

- `internal/graph` → `pkg/vm`
- `internal/protocol` → `internal/graph`, `pkg/vm`
- `internal/remote` → `internal/protocol`
- `internal/core` → `internal/graph`, `pkg/compiler`, `pkg/errors`, `pkg/rt`, `pkg/vm`
- `internal/load` → `internal/core`, `internal/graph`, `pkg/compiler`, `pkg/errors`, `pkg/rt`, `pkg/vm`
- `internal/engine` → `internal/core`, `internal/graph`, `internal/protocol`, `internal/python`, `internal/remote`, `pkg/vm`
- `main` → `internal/cli`, `internal/engine`, `internal/load`, `internal/local`, `internal/python`, `internal/remote`

## 1. Opaque `ent.graph` value (`internal/graph`)

Extend `internal/graph` with a shared `vm.Value` wrapper for `*graph.Graph` (symmetric with `WrapNode`/`UnwrapNode`):

- `WrapGraph(g *Graph) vm.Value`: returns `vm.NIL` when `g == nil`, otherwise returns an opaque `ent.graph` value (`*graphValue`).
- `UnwrapGraph(v vm.Value) (*Graph, bool)`: returns `(nil, false)` for `nil`, `vm.NIL`, non-graph values, or a wrapper with `graph == nil`.
- Semantics: `String()` → `<ent.graph N>` (where `N = g.Len()`), `Type().Name()` → `"ent.graph"`, `Unbox()` returns the wrapper itself, `Equals()` is pointer identity on `*Graph`, truthy in `let-go`, and `Box(...)` always returns an error.
- `internal/protocol.NodeRequest` continues to reject `ent.graph` values as non-JSON-serializable.

## 2. Generic `protocol.Response.Result` and JSON↔`vm.Value` conversion (`internal/protocol`)

Generalize `protocol.Response.Result` so any Python operator (`exec`, `qemu_vm`, future `read`/`write`/`fact`) can return structured JSON objects through the same JSONL wire protocol:

- Change `protocol.Response.Result` from `*Result` (`{Stdout, Stderr, Status}`) to `map[string]any` (`json:"result,omitempty"`), keeping `Error *Error`, `RequestID int`, and `Node *NodeRef` unchanged (and remove the `exec`-only `protocol.Result` struct or keep helper accessors for status checking).
- Provide a helper `ResponseStatus(resp Response) (int, bool)` (or `ResultStatus()`): inspects `resp.Result["status"]` (JSON-decoded `float64` or `json.Number`) and returns `(status, true)` when an integer `"status"` field is present, `(0, false)` when absent.
  - Existing `exec` responses (`{"stdout":"...","stderr":"","status":0}` or nonzero `"status"`) continue to fail fast whenever `resp.Error != nil` or `status != 0`.
  - Operators that omit `"status"` (or set `"status": 0`) succeed unless they return a top-level `"error"`.
- Provide `DecodeValue(v any) (vm.Value, error)` in `internal/protocol` converting decoded JSON values (`nil`, `bool`, `float64` (whole integers within `int64` range → `vm.Int`, fractional → `vm.Float`), `string`, `[]any` → `vm.ArrayVector`, `map[string]any` → `*vm.PersistentMap` with `vm.String` keys) into native `let-go` `vm.Value`s so `execContext.RPC` can return `resp.Result` to `core.lg` `defmethod`s.
- Keep `protocol.NodeRequest(requestID, node, op, args...)` and `BootstrapRequest` unchanged; add `EvalRequest(requestID int, source string) Request` (producing `{"request_id": requestID, "request": ["eval", source]}` with no `node` field, generalizing `BootstrapRequest` which calls `EvalRequest(BootstrapRequestID, source)`).

## 3. Core interfaces, error preservation, and nested load context (`internal/core`)

### Execution interfaces and `markingContext`

Define explicit target and execution context types in `internal/core`:

```go
type Target struct {
	Host         string
	Port         int
	User         string
	IdentityFile string
}

type ExecContext interface {
	RPCContext
	EnsurePythonOp(name, source string) error
	ReportNode(node *graph.Node, result any) error
	RunSubGraph(g *graph.Graph) error
	RegisterTarget(node *graph.Node, target Target)
	LookupTarget(node *graph.Node) (Target, bool)
	RunOnTarget(targetNode *graph.Node, target Target, subGraph *graph.Graph) error
}
```

- `RunNode(ctx ExecContext, node *graph.Node) error` (updating the parameter from `RPCContext` to `ExecContext`; `UnwrapContext(v vm.Value) (ExecContext, bool)` returns the `ExecContext`).
- Extend `markingContext` so it implements the full `ExecContext` interface and wraps non-nil errors returned by **every** error-returning method (`RPC`, `EnsurePythonOp`, `ReportNode`, `RunSubGraph`, `RunOnTarget`) in `*rpcError` (avoiding double-wrapping), normalizing `(nil, nil)` from `RPC` to `(vm.NIL, nil)`.
- Consequently, Go errors such as `engine.ErrNodeFailed`, `Reporter` errors, and transport/protocol errors returned through `with-cleanup`, `run`, `qemu-vm`, or custom Go-registered `vm.Fn` ops are all faithfully recovered by `RunNode`'s `findRPCError` traversal across mixed `lgerrors.Error.GetCause()` and `errors.Unwrap()` chains.

### Nested load context (deadlock-free for `(graph ...)` and `(import ...)`)

- Define `type FileLoader func(baseDir, relPath string) (*graph.Graph, error)`.
- Store the active load state (`graph`, `baseDir`, `loader`) guarded by `graphMu` for top-level entry via `WithLoadContext(g *graph.Graph, baseDir string, loader FileLoader, fn func() error) error` (keeping `WithActiveGraph(g, fn)` as a convenience wrapper calling `WithLoadContext(g, "", nil, fn)`).
- Add `WithNestedLoadContext(g *graph.Graph, baseDir string, fn func() error) error`:
  - Requires an active load context (returns a clear error if none is active, preventing unsynchronized mutation under `-race`).
  - Swaps the active `graph` and `baseDir` (keeping `loader`) and restores the previous values via `defer` **without** re-locking `graphMu`, preventing deadlock during recursive `(import ...)` and nested `(graph ...)` calls.
- Private primitives in `ent.core` (all registered via `SetPrivate()`):
  - `add-node*`, `node-op*`, `node-args*`, `rpc*` (existing; `rpc*` now returns the `vm.Value` decoded from `resp.Result`).
  - `active-base-dir*`: returns the current load's `baseDir` as a `vm.String` (errors if no load context is active).
  - `with-graph*`: arity-1 fn taking a 0-arg thunk `f`; requires an active load context, creates a fresh `*graph.Graph`, runs `f` inside `WithNestedLoadContext(sub, currentBaseDir, ...)`, and if `sub.Len() == 0` and `f` returned an `ent.graph` returns that `ent.graph` directly, else returns `graph.WrapGraph(sub)`.
  - `import-file*`: arity-1 fn taking a non-empty `vm.String` path; requires an active load context and non-nil `FileLoader`, calls `loader(baseDir, path)`, and returns `graph.WrapGraph(imported)`.
  - `ensure-python-op*`: arity-3 `(ensure-python-op* ctx name source)`; validates `ctx` (`UnwrapContext`), non-empty string `name`, non-empty string `source`, and calls `ctx.EnsurePythonOp(name, source)`.
  - `register-target*`: arity-3 `(register-target* ctx node target-map)`; validates `ctx`, `node` (`graph.UnwrapNode`), and extracts `"host"` (non-empty string), `"port"` (positive int), `"user"` (non-empty string), `"key_path"` (non-empty string) from `target-map`, then calls `ctx.RegisterTarget(node, target)`.
  - `run-targets*`: arity-4 `(run-targets* ctx node targets-vec sub-graph)`; runs `sub-graph` sequentially against each target node in `targets-vec` (fail-fast) via `ctx.LookupTarget` + `ctx.RunOnTarget`, then calls `ctx.ReportNode(node, map[string]any{"targets": targetRefs, "status": 0})` where each element of `targetRefs` is a map `{"id": n.ID}` (plus `"name": n.Name` when non-empty).
  - `run-with-cleanup*`: arity-3 `(run-with-cleanup* ctx body-graph cleanup-graph)`; executes `ctx.RunSubGraph(bodyGraph)`, **always** executes `ctx.RunSubGraph(cleanupGraph)` regardless of error, and applies the dual-failure rule below.
  - `graph?*` / `node?*`: predicates checking `graph.UnwrapGraph` / `graph.UnwrapNode` cleanly from `core.lg`.

### Macro expansion in `ent.core` (`let-go v1.13.0` constraint)

In `let-go v1.13.0`, syntax-quoting a private var in `ent.core` produces a qualified symbol (`ent.core/with-graph*`) that fails `Namespace.Lookup` when expanded inside `ent.scripts.<NAME>` (because `let-go` only exempts `core/*` from cross-namespace private lookup). Therefore, macros in `core.lg` **must** invoke private `ent.core` helpers through var references `(#'with-graph* ...)` / `((var ent.core/with-graph*) ...)` (which `varCompiler` resolves via `LookupIncludingPrivate`, and `*vm.Var` implements `vm.Fn`):

```clojure
(defmacro graph [& body]
  `((var ent.core/with-graph*) (fn [] ~@body)))

(defmacro with-cleanup [body cleanup]
  `((var ent.core/with-cleanup*) (graph ~body) (graph ~cleanup)))
```

Verify in `internal/load/load_test.go` that both `(graph ...)` and `(with-cleanup ...)` expand and execute cleanly when invoked from `ent.scripts.<NAME>`.

## 4. Graph composition, `with-cleanup`, and `run` semantics

### `(import path)` (`internal/load` + `internal/core`)

- Public `(defn import [path] ...)` in `core.lg` validates `path` is a non-empty string and calls `(import-file* path)`.
- Remove `"import"` from `excludedCoreNames` in `internal/load/load.go`.
- In `internal/load`:
  - `load.File(path)` resolves `absPath` (`filepath.Abs(path)` if available) and calls `loadFileLocked` under `loadMu` with an import stack tracking canonical paths and active `ent.scripts.<NAME>` namespace names.
  - `load.Source(filename, src)` computes `baseDir := filepath.Dir(filename)` (using `filepath.Abs` when `filename` is relative to CWD or keeping `filepath.Dir` cleanly) and supplies the same recursive `FileLoader` closure bound to the active import stack.
  - On `(import relPath)`:
    - Resolve `targetPath`: if `filepath.IsAbs(relPath)`, `filepath.Clean(relPath)`; else `filepath.Clean(filepath.Join(baseDir, relPath))`. Canonicalize with `filepath.Abs` when possible.
    - **Cycle detection**: if `targetPath` is already on the active import stack, return a clear error showing the cycle (e.g., `import cycle: a.ent -> b.ent -> a.ent`).
    - **Active namespace collision**: derive `nsName` via `scriptNamespace(targetPath)`. If `nsName` is already active on the import stack (e.g., `a/foo.ent` importing `b/foo.ent` before multi-level namespaces exist), return a clear error explaining the active basename collision rather than corrupting or deleting the outer namespace.
    - Read and evaluate `targetPath` via `loadFileLocked` (never re-locking `loadMu`, using `core.WithNestedLoadContext` so `graphMu` is not re-locked!), assign node names from the imported file's own `ns.AllVars()`, clean up its temporary namespace, restore the caller's `rt.CurrentNS` and `*out*`, and return the imported `*graph.Graph`.

### `(with-cleanup body cleanup)`

- `with-cleanup` macro captures `body` and `cleanup` via `(graph ...)` (so single nodes, `let`/`do` blocks, and `(import ...)` graphs all work without extra `(graph ...)` wrappers).
- `with-cleanup*` validates both arguments are `ent.graph` values and appends `(add-node* #'with-cleanup bodyGraph cleanupGraph)`.
- `run-node` for `#'with-cleanup` runs `bodyGraph` via `ctx.RunSubGraph(bodyGraph)`, then **always** runs `cleanupGraph` via `ctx.RunSubGraph(cleanupGraph)` (both sharing the **same** `execContext`: same lazy session, monotonic `requestID`, targets map, and `Reporter`).
- **Error precedence (including dual failure)**:
  - `bodyErr == nil && cleanupErr == nil` → `nil`.
  - `bodyErr != nil && cleanupErr == nil` → `bodyErr`.
  - `bodyErr == nil && cleanupErr != nil` → `cleanupErr`.
  - `bodyErr != nil && cleanupErr != nil`:
    - If both are `engine.ErrNodeFailed` (both already emitted their failing JSONL lines to `stdout`) → return `bodyErr` (`ErrNodeFailed`).
    - If `bodyErr` is `engine.ErrNodeFailed` and `cleanupErr` is **not** `engine.ErrNodeFailed` (for example, failing to stop QEMU or delete the VM directory) → return `fmt.Errorf("cleanup failed after node failure: %w", cleanupErr)` (NOT wrapping `ErrNodeFailed`, so `main.go` prints the cleanup error to `stderr` and exits `1`, never silently hiding a leaked resource!).
    - Otherwise (both are non-`ErrNodeFailed` errors) → return `errors.Join(bodyErr, fmt.Errorf("cleanup failed: %w", cleanupErr))`.
  - Note: Because `internal/core` does not import `internal/engine`, `core` can check a small predicate or `IsNodeFailed` callback on `ExecContext` (or define `ErrNodeFailed` in `internal/core` and re-export `var ErrNodeFailed = core.ErrNodeFailed` in `internal/engine`—re-exporting `ErrNodeFailed` from `internal/core` is zero-overhead and keeps `errors.Is(err, engine.ErrNodeFailed)` 100% compatible!).

### `(run targets sub-graph)` and `internal/remote`

- Public `(defn run [targets sub-graph] ...)` in `core.lg`:
  - Exact arity 2.
  - Validates `targets` is either a single `ent.node` (normalized to `[targets]`) or a non-empty ordered sequential collection (materialized via `(vec targets)`) where every element is an `ent.node` (rejecting empty seqs, maps, sets, records, and non-node elements with index and formatted type).
  - Validates `sub-graph` is an `ent.graph`.
  - Calls `(add-node* #'run targetsVec subGraph)` atomically after validation.
- `(defmethod run-node #'run [ctx node] ...)` validates `(count args) == 2` and invokes `(run-targets* ctx node (nth args 0) (nth args 1))`.
- `internal/remote`:
  - Keep existing `Start(host, stub string)` 100% unchanged for `ent -h <host>`.
  - Add `SSHOptions` and `StartWithOptions(opts SSHOptions, stub string) (*Runner, error)` building `exec.Command("ssh", args...)` directly (no local shell):
    - Optional `-p <port>` (when `Port > 0`)
    - Optional `-l <user>` (when `User != ""`)
    - Optional `-i <identityFile>` (when `IdentityFile != ""`)
    - When `InsecureIgnoreHostKey`: `-o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null`
    - When `IdentitiesOnly`: `-o IdentitiesOnly=yes`
    - When `BatchMode`: `-o BatchMode=yes`
    - When `ConnectTimeout > 0`: `-o ConnectTimeout=<n>`
    - Followed by `--`, `opts.Host`, and `remoteCommand(stub)`.
  - In `engine.execContext.RunOnTarget(targetNode, target, subGraph)`:
    - Uses an unexported injectable seam `var openTargetSession = defaultOpenTargetSession` (defaulting to `remote.StartWithOptions` with `Host`, `Port`, `User`, `IdentityFile`, `InsecureIgnoreHostKey: true`, `IdentitiesOnly: true`, `BatchMode: true`, `ConnectTimeout: 10`, and `python.Stub()`) so `engine_test.go` can test `(run ...)` end-to-end with mock `fakeSession`s without spawning real `ssh`.
    - Creates child reporter `c.reporter.WithTarget(&protocol.NodeRef{ID: targetNode.ID, Name: targetNode.Name})`.
    - Executes `Run(targetSessionFactory, subGraph, childReporter)` (lazy SSH open+bootstrap on first inner RPC, guaranteed `Close()` with close-error precedence).

## 5. Self-contained `qemu-vm` node (`internal/core/qemu_vm.lg` + `internal/core/qemu_vm.py`)

Keep everything specific to `qemu-vm` cleanly self-contained in two embedded files inside `internal/core`, compiled right after `core.lg` into `ent.core`:

- `internal/core/qemu_vm.py` (embedded via `//go:embed qemu_vm.py`, exposed as private var `qemu-vm-py*` in `ent.core`, **never** bundled into `internal/python/bootstrap.py`).
- `internal/core/qemu_vm.lg` (embedded via `//go:embed qemu_vm.lg`, defining public `qemu-vm` and `(defmethod run-node #'qemu-vm ...)`).

### `.ent` surface (`qemu_vm.lg`)

`(defn qemu-vm [cfg] ...)` (1-arity):

- Validates `(and (map? cfg) (not (record? cfg)))` (rejecting non-maps and `defrecord` instances with formatted type).
- Rejects any unknown keys (allowed keys: `:name`, `:state`, `:image`, `:memory`, `:cpus`, `:user`, `:boot-timeout`, `:cache-dir`, `:state-dir`).
- Field validation & defaults:
  - `:name` (required): string matching `^[A-Za-z0-9][A-Za-z0-9_-]*$`.
  - `:state` (optional, default `:running`): one of `:running`, `:stopped`, `:absent` (converted to string `"running"`, `"stopped"`, `"absent"` in the JSON payload map).
  - `:image` (required when `:state` is `:running`; optional for `:stopped`/`:absent`): non-empty string (local path or `http://`/`https://` URL).
  - `:memory` (optional, default `"1024M"`): non-empty string.
  - `:cpus` (optional, default `2`): positive integer.
  - `:user` (optional, default `"ent"`): string matching `^[a-z_][a-z0-9_-]*$`.
  - `:boot-timeout` (optional, default `120`): positive integer (seconds).
  - `:cache-dir` (optional): non-empty string.
  - `:state-dir` (optional): non-empty string.
- Captures `(active-base-dir*)` as `"base_dir"` inside the normalized string-keyed config map sent to the Python operator (`{"name" ..., "state" ..., "image" ..., "memory" ..., "cpus" ..., "user" ..., "boot_timeout" ..., "cache_dir" ..., "state_dir" ..., "base_dir" ...}`), so relative `:image`, `:cache-dir`, and `:state-dir` paths resolve relative to the declaring `.ent` file.
- Calls `(add-node* #'qemu-vm normalizedCfg)`.
- `defmethod`:
  ```clojure
  (defmethod run-node #'qemu-vm [ctx node]
    (let [args (node-args* node)]
      (when-not (= 1 (count args))
        (throw (ex-info (str "qemu-vm: expected 1 argument, got " (count args)) {})))
      (ensure-python-op* ctx "qemu_vm" qemu-vm-py*)
      (let [res (rpc* ctx node "qemu_vm" (first args))]
        (when (= "running" (get res "state"))
          (register-target* ctx node res))
        res)))
  ```

### Python operator (`internal/core/qemu_vm.py`)

Dependency-free Python 3 stdlib module registering `OPERATORS["qemu_vm"]`:

1. **Image resolution and caching**:
   - **HTTP/HTTPS URL**:
     - Cache dir precedence: `cfg["cache_dir"]` (resolved relative to `base_dir` if relative) → `os.environ.get("ENT_CACHE_DIR")` → `os.path.join(os.environ.get("XDG_CACHE_HOME") or os.path.expanduser("~/.cache"), "ent", "images")`.
     - Parse URL with `urllib.parse.urlparse(url)` and extract basename from `u.path` (ignoring query strings/fragments); build deterministic filename `<sha256(url)[:16]>-<sanitized-basename>`.
     - Fast path: if cached file exists, return its absolute path without network access.
     - Download path: `os.makedirs(cache_dir, exist_ok=True)`, download with `urllib.request.urlopen` requiring HTTP 200, stream to a temporary file in `cache_dir`, `flush()` + `os.fsync()`, and atomic `os.replace()` to the final path (unlinking the temp file on any error so corrupt partial files are never cached).
   - **Local path**:
     - Resolve relative paths against `base_dir` (or `os.getcwd()` if empty), verify it exists and is a regular file, return `os.path.abspath(...)`.
   - Note: CoW overlay assumes a qcow2 base image (`qemu-img create -f qcow2 -F qcow2 -b <abs-base> <disk.qcow2>`).

2. **Persistent VM state directory**:
   - State dir precedence: `cfg["state_dir"]` (resolved relative to `base_dir` if relative) → `os.environ.get("ENT_STATE_DIR")` → `os.path.join(os.environ.get("XDG_DATA_HOME") or os.path.expanduser("~/.local/share"), "ent", "vms")`.
   - VM dir: `<state_dir>/<name>/` containing:
     - `disk.qcow2` (CoW overlay via `qemu-img`),
     - `id_ed25519` & `id_ed25519.pub` (`ssh-keygen -t ed25519 -N "" -f <key> -C ent-<name>`, mode `0600`),
     - `seed.iso` (cloud-init NoCloud ISO labeled `cidata`, with `meta-data` and `user-data` starting with mandatory `#cloud-config` header creating `user` with passwordless sudo, `/bin/bash`, `ssh_authorized_keys`, `package_update: false`; built via `xorriso -as mkisofs -volid cidata -joliet -rock -output <seed.iso> <seed-dir>`, falling back to `genisoimage` / `mkisofs`, raising a clear error if none are installed),
     - `qemu.log` (QEMU stdout/stderr),
     - `state.json` (atomically written JSON: `name`, `pid`, `host`, `port`, `user`, `key_path`, `image_path`).

3. **Process lifecycle, zombie handling, slirp SSH probe, and idempotent transitions**:
   - **Process liveness & identity**: On Linux, verify `pid > 0`, `/proc/<pid>/stat` state is **not** `'Z'` (zombie), and `/proc/<pid>/cmdline` contains the VM's absolute `disk.qcow2` path (preventing recycled-PID misidentification or killing an unrelated process).
   - **Reaping within the same session**: Keep a module-level `_SPAWNED_PROCS` dict mapping `pid -> subprocess.Popen` for VMs launched by this Python server process. Calling `proc.poll()` / `proc.wait()` when checking liveness or stopping ensures exited/killed QEMU children are reaped immediately and never linger as zombies during the same `ent` run, while `start_new_session=True` + file-backed stdio lets persistent VMs survive when the Python server exits cleanly! Close the parent Python process's `qemu.log` file descriptor immediately after `subprocess.Popen(...)`.
   - **QEMU invocation**:
     - `qemu-system-x86_64`, `-name ent-vm-<name>`, `-display none`, `-m <memory>`, `-smp <cpus>`,
     - KVM auto-detection: `-enable-kvm -cpu host` if `/dev/kvm` is openable `os.O_RDWR`, else `-machine accel=tcg`,
     - `-drive file=<disk.qcow2>,format=qcow2,if=virtio`,
     - `-drive file=<seed.iso>,format=raw,media=cdrom,readonly=on`,
     - `-nic user,model=virtio-net-pci,hostfwd=tcp:127.0.0.1:<port>-:22` (allocating a free localhost TCP port via temporary `socket.bind(("127.0.0.1", 0))`, reusing the recorded port on restart if available).
   - **Slirp-safe SSH readiness wait**:
     - Because QEMU user-mode networking accepts localhost TCP connections before Linux boots, OpenSSH's `ConnectTimeout` alone does not bound banner waits. Each SSH readiness probe (`ssh ... -- python3 --version`) must use `subprocess.run(..., timeout=min(5, remaining))` capped at the remaining `boot_timeout` deadline, checking QEMU liveness on every iteration so a premature QEMU exit fails immediately.
   - **Idempotent state transitions & JSON result schemas**:
     - **`state == "running"`**:
       - If `state.json` exists and QEMU is alive (verified via `/proc/<pid>/stat` + `cmdline`):
         - Probe SSH readiness (bounded by `boot_timeout`); if reachable → return `{"name": name, "state": "running", "changed": False, "host": "127.0.0.1", "port": port, "user": user, "key_path": key_path}` (`changed: false`).
         - If QEMU is alive but never becomes SSH-ready → raise a clear `RuntimeError` (never spawn a second QEMU against the locked `disk.qcow2`!).
       - Otherwise (VM absent or stopped on disk):
         - Ensure `<vm_dir>` exists; regenerate any missing artifacts consistently (`disk.qcow2`, `id_ed25519` + `id_ed25519.pub` — always regenerating `seed.iso` whenever keys are created or `seed.iso` is missing so keys and ISO never drift).
         - Launch QEMU detached, persist `state.json` with `pid`, wait for SSH readiness.
         - **Rollback on failed boot**: if SSH wait times out or QEMU exits prematurely, stop the newly spawned QEMU process (if still alive), clear `pid` in `state.json`, and raise `RuntimeError` including the tail of `qemu.log`.
         - On success → return `{"name": name, "state": "running", "changed": True, "host": "127.0.0.1", "port": port, "user": user, "key_path": key_path}`.
     - **`state == "stopped"`**:
       - If QEMU is alive (verified via `/proc`) → send `SIGTERM`, poll up to 5s (reaping via `Popen.poll()` if in `_SPAWNED_PROCS` and checking `/proc/<pid>/stat` + `cmdline`), send `SIGKILL` fallback if still alive, clear `pid` in `state.json` → return `{"name": name, "state": "stopped", "changed": True}`.
       - Otherwise → return `{"name": name, "state": "stopped", "changed": False}`.
     - **`state == "absent"`**:
       - If QEMU is alive (verified via `/proc`) → stop via `SIGTERM` → `SIGKILL` fallback (with reaping).
       - If `<vm_dir>` exists → `shutil.rmtree(vm_dir)` → return `{"name": name, "state": "absent", "changed": True}`.
       - Otherwise → return `{"name": name, "state": "absent", "changed": False}`.

## 6. Lazy sessions, `EnsurePythonOp`, and uniform `Reporter` (`internal/engine`)

### Lazy session lifecycle and `EnsurePythonOp`

- `engine.Run(open SessionFactory, g *graph.Graph, reporter Reporter) error`:
  - Does **not** call `open()` or `bootstrap()` eagerly before running nodes.
  - Inside `execContext`:
    - `ensureSession()` opens the session via `open()` (at most once) and runs `bootstrap(session)` (at most once).
    - `RPC(node, op, args)`: **first** encodes `protocol.NodeRequest` (using tentative `c.requestID + 1`, committing `c.requestID++` once encoding succeeds) **before** calling `ensureSession()`, so an encoding error fails without even spawning `python3` or calling `Send`! Then sends the request, receives the raw line, decodes & validates `resp.RequestID` and `Result`/`Error`, calls `reporter.NodeResponse(node, resp, line)`, returns `ErrNodeFailed` if `resp.Error != nil` or `ResponseStatus(resp)` is nonzero, and otherwise converts `resp.Result` via `protocol.DecodeValue` and returns it to Lisp!
    - `EnsurePythonOp(name, source)`: checks `c.loadedOps[name]`; if already true, returns `nil`. Otherwise calls `ensureSession()`, increments `c.requestID`, sends `protocol.EvalRequest(c.requestID, source)`, receives and validates the internal ack (request ID match, `resp.Error == nil`—never forwarded to `Reporter`), and sets `c.loadedOps[name] = true`.
  - On `Run` return: if a session was opened, always calls `session.Close()` preserving existing close-error precedence (close error fails an otherwise successful run without replacing an earlier execution error).
  - `engine.Execute(s Session, g *graph.Graph, reporter Reporter) error`: wraps the already-open `s` with lazy `bootstrap(s)` on first `RPC`/`EnsurePythonOp`.
- `execContext.RunSubGraph(subGraph)`: executes each node in `subGraph.Nodes()` through `core.RunNode(c, node)` against the **same** `execContext` `c` (reusing its lazy session, `loadedOps`, monotonic `requestID`, `targets` map, and `reporter`).
- Re-export `var ErrNodeFailed = core.ErrNodeFailed` in `internal/engine` so `core` and `engine` share the exact sentinel without circular imports.

### Uniform `Reporter` with target attribution

Extend `engine.Reporter`:

```go
type Reporter interface {
	NodeResponse(node *graph.Node, resp protocol.Response, raw []byte) error
	NodeResult(node *graph.Node, result any) error
	WithTarget(target *protocol.NodeRef) Reporter
}
```

- **`jsonlReporter` (default implementation)**:
  - When `target == nil`:
    - `NodeResponse`: writes `raw` unchanged to `w` (exact backward compatibility).
    - `NodeResult`: encodes `{"node":...,"result":...}\n` (with `json.NewEncoder` + `SetEscapeHTML(false)`).
  - When `target != nil` (returned by `WithTarget(target)`; nested `WithTarget` replaces the current target with the inner target):
    - `NodeResponse`: splices `"target":<marshaled target>,` immediately after the leading `{` of the validated JSONL object `raw`, preserving every original field and byte verbatim without re-marshaling or HTML-escaping.
    - `NodeResult`: encodes `{"target":...,"node":...,"result":...}\n` (with `SetEscapeHTML(false)`).

## 7. Workspace cache, example driver, and testing

- Add `/.cache/` to `.gitignore`.
- Add `examples/qemu_exec.ent` using `:cache-dir "../.cache/images"` and `:state-dir "../.cache/vms"` (resolving relative to `examples/` → repo-root `.cache/`), Debian 13 genericcloud amd64 qcow2 URL, `with-cleanup`, and `(run vm (import "exec.ent"))`.
- Add `test-qemu` target to `Makefile` running `go test -v -tags=qemu ./...`.

### Default unit tests (`go test -count=1 ./...` — offline and fast)

1. **`internal/graph/graph_test.go`**: `WrapGraph`/`UnwrapGraph` (`WrapGraph(nil) == vm.NIL`, formatting, identity equality, `Unbox`, non-boxable type, rejections).
2. **`internal/protocol/protocol_test.go`**:
   - Generic `Response.Result` (`map[string]any`) unmarshaling for both `exec` and `qemu_vm` responses, `ResponseStatus`, `DecodeValue` (nil, bool, int, float, string, vector, nested map), `EvalRequest`, and rejection of `graph.WrapGraph(...)` in `NodeRequest`.
3. **`internal/remote/remote_test.go`**:
   - `StartWithOptions` SSH argv flags (`-p`, `-l`, `-i`, `-o StrictHostKeyChecking=no`, `-o UserKnownHostsFile=/dev/null`, `-o IdentitiesOnly=yes`, `-o BatchMode=yes`, `-o ConnectTimeout=...`, `-- <host> <remoteCommand>`) and unchanged `Start(host, stub)`.
4. **`internal/core/core_test.go`**:
   - Public `ent.core` vars check updated to `exec`, `graph`, `import`, `with-cleanup`, `run`, `qemu-vm`; all private `*` primitives, `qemu-vm-py*`, and `run-node` remain `^:private`.
   - `WithNestedLoadContext` (nested swap/restore, error when no load context active).
   - `(graph ...)` captures inner nodes and passes through `(graph (import ...))`; `(with-cleanup ...)` runs cleanup on both success and failure, and enforces the 3-case dual-failure rule (including `ErrNodeFailed` + non-`ErrNodeFailed` cleanup error!).
   - `(run ...)` validation (single node, vector/list/seq of nodes, rejections for empty/map/set/non-node/non-graph).
   - `(qemu-vm {...})` validation (required `:name`, `:image` required only for `:running`, unknown keys rejected, `defrecord` rejected, invalid `:state`/`:cpus`/`:user`/`:boot-timeout` rejected, defaults applied, `base_dir` captured).
   - `EnsurePythonOp` called by `qemu-vm`'s `defmethod`, `register-target*` called on `"running"` result and skipped on `"stopped"`/`"absent"`, and `markingContext` error preservation across all `ExecContext` methods.
   - Python unit tests for `internal/core/qemu_vm.py` (invoking `python3` against `httptest.Server` and mock command shims on `PATH`, similar to `internal/python/python_test.go`): URL download + cache hit + error cleanup, local path resolution, URL query-string basename sanitization, `#cloud-config` + `seed.iso` generation, QEMU argv construction (KVM vs TCG, `-display none`, `-drive`), `/proc` cmdline + zombie check, idempotent `running`/`stopped`/`absent`, alive-but-unreachable error, and boot-failure rollback.
5. **`internal/load/load_test.go`**:
   - Update `TestHermeticExcludedUnqualifiedForms` (remove `(import 'foo)` since `import` is now a public `ent.core` builtin) and `TestInternalPrimitivesAreNotAccessible` (cover `with-graph*`, `import-file*`, `with-cleanup*`, `ensure-python-op*`, `register-target*`, `run-targets*`, `run-with-cleanup*`, `active-base-dir*`, `qemu-vm-py*`, `run-node`).
   - Test `(graph ...)` and `(with-cleanup ...)` macro expansion inside `ent.scripts.<NAME>` (proving private `ent.core` helpers resolve cleanly through `(var ...)`).
   - Test `(import "...")` relative file loading with node naming, nested imports, direct/indirect cycle detection, active basename collision error, and invalid path errors.
6. **`internal/engine/engine_test.go`**:
   - Update `recordingReporter` to implement `NodeResult` and `WithTarget`; update existing lazy-session tests (`TestExecuteEmptyGraph`, `TestExecuteUnregisteredOpSendsNoNodeRequest`, `TestRunClosesSession`, `TestRunReportsCloseError`, `TestExecuteEncodingErrorStopsBeforeSend`) to verify lazy open+bootstrap behavior (empty/controller-only graphs never call `open()` or `bootstrap()`; encoding error fails before `open()`/`Send`; first valid `RPC` opens & bootstraps once and reuses session; `Run` closes opened session with close-error precedence).
   - Test `EnsurePythonOp` sends internal `["eval", source]` once per session (not forwarded to `Reporter`) and caches per session.
   - Test `Reporter.NodeResult` and `Reporter.WithTarget` (raw JSONL splicing preserving fields without HTML escaping, nested `WithTarget` replacement, top-level runs unchanged).
   - Test `with-cleanup` through `engine.Execute` (cleanup runs on body success and body `ErrNodeFailed`; shared session/requestID/targets; dual-failure error rules).
   - Test `run` through `engine.Execute` using the `openTargetSession` seam against one and multiple mock targets (sequential fail-fast, target-attributed JSONL output, error on unregistered target).

### Live QEMU integration test (`//go:build qemu`, opt-in via `make test-qemu`)

- Excluded from default `go test ./...` via `//go:build qemu`.
- Stores cached images in `.cache/images` and VM state in `.cache/vms` under repo root.
- Supports `ENT_QEMU_IMAGE` env var override:
  - Test 1: when `ENT_QEMU_IMAGE` is unset, runs `examples/qemu_exec.ent` directly via `load.File`; when `ENT_QEMU_IMAGE` is set, runs an equivalent driver via `load.Source("examples/qemu_exec_test.ent", ...)` substituting `:image` while still importing `"exec.ent"`. Asserts exit 0, valid JSONL records (`qemu-vm` `"running"`, inner `exec.ent` `date` and `date2` with `"target"` attribution and `status: 0`, `run` completion, cleanup `qemu-vm` `"absent"` with `changed: true`), and verifies VM directory and QEMU process are gone afterwards.
  - Test 2: idempotency + failure cleanup test—verifies a second `:running` call on an already-running VM returns `changed: false` with the same port, and verifies `with-cleanup` tears down the VM even when an inner `exec` fails with nonzero status.

## Explicit non-goals for this milestone

- SSH ProxyJump / key-forwarding into a VM hosted on a *remote* KVM hypervisor from `(run vm ...)` (provisioning the VM on a remote KVM host via `ent -h <kvm-host>` works; `(run vm ...)` targets locally-reachable VMs in this slice).
- Parallel multi-target execution in `(run [vm1 vm2] ...)` (sequential fail-fast for now).
- Multi-level `ent.scripts.DIR.NAME` namespaces or Clojure `require` for `.ent` code libraries.
- Exposing internal node-definition primitives (`add-node*`, `ensure-python-op*`, `rpc*`, `run-node`) publicly to `.ent` files.
- Config-drift detection/recreation for already-running `qemu-vm` instances.
- Static inventory forms (`defhost`/`deftarget`) for non-VM SSH hosts.

## Acceptance criteria

This milestone is complete when:

1. `qemu-vm` is implemented self-contained in embedded `internal/core/qemu_vm.lg` + `internal/core/qemu_vm.py` and loaded lazily per session via the JSONL `eval` channel (`ensure-python-op*`), with zero `qemu-vm`-specific code in `internal/python/bootstrap.py`, `internal/engine`, `internal/protocol`, `internal/graph`, or `internal/load`.
2. `protocol.Response.Result` is generic JSON (`map[string]any`), `rpc*` returns decoded `let-go` values, and `qemu-vm` implements persistent, idempotent `:running` / `:stopped` / `:absent` VM management with local/URL image caching, detached QEMU processes, `/proc` PID+cmdline+zombie checks, `Popen` reaping, slirp-safe SSH probes, `SIGTERM`/`SIGKILL` stop, and rollback on failed boot.
3. `.ent` files support `(graph ...)`, `(import "path.ent")` (with cycle and active-namespace collision detection), `(with-cleanup body cleanup)` (usable in any graph with the 3-case dual-failure rule), `(run target-or-targets sub-graph)`, and `(qemu-vm {...})`.
4. `engine.Run` and `engine.Execute` open and bootstrap sessions lazily on first `RPC`/`EnsurePythonOp`, and `Reporter` uniformly reports target-side and controller-side nodes with `"target"` attribution inside `(run ...)` while keeping standalone `./ent examples/exec.ent` output byte-for-byte unchanged.
5. `/.cache/` is ignored in `.gitignore`, `examples/qemu_exec.ent` exists, and live QEMU integration tests are gated behind `//go:build qemu` (`make test-qemu`) outside default `go test ./...`.
6. All default unit tests (`go test -count=1 ./...`), race tests (`go test -race ./...`), isolated `TestNamespacesDoNotLeak`, `go vet ./...`, `gofmt -l .`, `make build`, and `./ent examples/exec.ent` pass cleanly (and `make test-qemu` passes when run in an environment with network/image access and QEMU).
