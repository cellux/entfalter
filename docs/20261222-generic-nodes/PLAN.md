# Generic nodes, `ent.scripts.NAME` namespaces, and `Reporter` interface

## Purpose

This document is the implementation plan for three tightly related architectural cleanups in Entfalter:

1. Decoupling node reporting from `os.Stdout` behind a `Reporter` interface in `internal/engine`.
2. Naming loaded `.ent` file namespaces deterministically as `ent.scripts.<NAME>` from the filename, keeping `ent.core` (and future `ent.*` system namespaces) cleanly separated from user files.
3. Making `internal/graph` and `internal/protocol` generic over `let-go` `vm.Value` node payloads (`Op` + `Args`), removing `exec`-specific Go command types and implementing `exec` in embedded `let-go` code.

`PHASES.md`, `DECISIONS.md`, and `DIARY.md` will be created only after this plan has been reviewed and is ready for implementation.

## Goal

Clean up Entfalter's core boundaries so that:

- `internal/graph` has no `exec`-specific types (`Command`, `StringCommand`, `ListCommand`) and represents nodes generically as `(ID, Name, Op, Args []vm.Value)`.
- `exec` is implemented as embedded `let-go` code built into the executable on top of an internal Go node-registration primitive (not exposed to `.ent` files), passing plain `let-go` strings and vectors as node arguments.
- `internal/protocol` and `internal/engine` encode generic `graph.Node` values to JSONL without special-casing `exec`.
- `engine.Run` and `engine.Execute` report node execution events through a `Reporter` interface whose default implementation writes raw JSONL to `os.Stdout`.
- Every loaded `.ent` file evaluates in a strictly validated namespace named `ent.scripts.<NAME>` derived from the file's basename without the `.ent` suffix.

All externally observable CLI, JSONL wire format, exit code, and local/SSH execution behaviors remain unchanged.

## Existing behavior to preserve

- CLI forms remain unchanged: `ent <file.ent>` (local executor) and `ent -h <host> <file.ent>` (SSH executor).
- Running `./ent examples/exec.ent` emits the exact same two JSONL lines on `stdout` (`id: 1` unnamed `["exec","date"]`; `id: 2` named `date2` `["exec",["date","+%Y%m%d-%H%M%S"]]`) and exits `0`.
- `internal/cli`, `internal/local`, `internal/remote`, and `internal/python` (`stub.py`, `bootstrap.py`) require no functional changes.
- Fail-fast behavior on nonzero command status or node-level `error` (report the failing node response, stop immediately without running later nodes, close session, exit `1`) remains unchanged.
- Pre-execution errors (CLI usage, missing file, invalid namespace filename, syntax/runtime errors, invalid `exec` arguments, duplicate node names) and infrastructure errors (bootstrap, transport, protocol, close/wait) remain human-readable on `stderr` and are never emitted as JSONL on `stdout`.
- Hermeticity-by-default in `.ent` namespaces, stdout protection (`*out*` bound to `io.Discard`), panic recovery with `nil` graph and filename-bearing errors, `rt.CurrentNS` restoration, namespace cleanup, and concurrency safety under `go test -race` remain preserved.

## 1. `Reporter` interface (`internal/engine` and `main.go`)

Replace the `out io.Writer` parameter of `engine.Run` and `engine.Execute` with a `Reporter` interface focused strictly on what a node reports about itself during execution.

### Contract

In `internal/engine`:

```go
type Reporter interface {
	NodeResponse(node *graph.Node, resp protocol.Response, raw []byte) error
}
```

- `Reporter` is concerned only with node execution reporting (starting with each node's validated response in this milestone, and naturally extensible later with methods for node logs, progress, facts, etc. without exposing reporting implementation details to future node authors).
- CLI usage errors, file-loading errors, session startup errors, bootstrap errors, protocol/framing errors, and session close/wait errors are **not** routed through `Reporter`; they remain Go `error` returns printed to `stderr` by `main.go`.
- The internal bootstrap acknowledgment (`request_id: 0`) is never passed to `Reporter`.
- On a valid node response (whether `status == 0`, nonzero `status`, or node-level `error`), `engine.Execute` calls `reporter.NodeResponse(node, resp, line)` before checking whether to fail fast with `ErrNodeFailed`.
- If `reporter.NodeResponse` returns an error (for example, a broken stdout pipe), `engine.Execute` returns a wrapped error immediately (not `ErrNodeFailed`).

### Default implementation and wiring

- Provide a default JSONL reporter in `internal/engine`:
  - Keep an unexported `var defaultOutput io.Writer = os.Stdout` seam used by `DefaultReporter()` so unit tests can exercise the `nil` `Reporter` fallback on a non-empty graph without writing to real test `os.Stdout`.
  - `NewJSONLReporter(w io.Writer) Reporter` writes `raw` unchanged to `w` (defaulting `w` to `defaultOutput` if `w == nil`).
  - `DefaultReporter() Reporter` returns `NewJSONLReporter(defaultOutput)`.
- Update signatures:
  - `engine.Run(open SessionFactory, g *graph.Graph, reporter Reporter) error`
  - `engine.Execute(s Session, g *graph.Graph, reporter Reporter) error`
- If `reporter == nil` is passed to `Run` or `Execute`, fall back to `DefaultReporter()` so callers never hit a nil-pointer panic.
- Update `main.go` to pass `engine.DefaultReporter()` to `engine.Run`.

## 2. File-derived `ent.scripts.<NAME>` namespaces (`internal/load`)

Replace synthetic `ent.ent-<N>` namespace names with deterministic `ent.scripts.<NAME>` names derived from `filename`. Placing user scripts under `ent.scripts.` keeps them completely separated from `ent.core` and any future `ent.*` system namespaces (so even a file named `core.ent` loads cleanly as `ent.scripts.core` without collision).

### Derivation and strict validation rules

Given `filename` passed to `load.Source(filename, src)` (or `load.File(path)`):

1. Reject empty `filename` or paths ending in a path separator (`/` or `os.PathSeparator`).
2. Take `base := filepath.Base(filename)`. Reject `"."` and `".."`.
3. Strip the `.ent` suffix if present: `name := strings.TrimSuffix(base, ".ent")`.
4. Validate `name` strictly against `^[A-Za-z][A-Za-z0-9_-]*$`:
   - Must be non-empty and start with an ASCII letter.
   - May contain only ASCII letters, ASCII digits, `-`, and `_`.
   - Rejects dots (`.`)—reserving `.` as the namespace hierarchy separator for future multi-level `ent.scripts.DIR1.DIR2.NAME` namespaces—as well as whitespace, leading digits, and other punctuation.
   - As a consequence, non-`.ent` dotted filenames (e.g. `foo.lg` or `foo.bar.ent`) are rejected, while `examples/exec.ent` → `ent.scripts.exec`, `../../examples/exec.ent` → `ent.scripts.exec`, `core.ent` → `ent.scripts.core`, and `my-host_1.ent` → `ent.scripts.my-host_1` succeed.
5. Construct `nsName := "ent.scripts." + name`.

All validation errors must return a clear Go error including `filename` before creating any namespace.

### Lifecycle and isolation

- `ent.scripts.<NAME>` is created fresh for each `load.Source` call and removed via `defer rt.RemoveNS(nsName)` when `load.Source` returns (on both success and error), while `rt.CurrentNS` is saved and restored.
- Because `loadMu` serializes `load.Source` calls, sequential or concurrent loads using the same filename (for example `"test.ent"` in tests) each get a clean `ent.scripts.test` namespace without leaking bindings or colliding.
- During evaluation, the file's namespace name is observable via `let-go` (for example `*ns*` is named `ent.scripts.<NAME>`).

## 3. Generic `graph.Node`, embedded `let-go` `exec`, and generic `protocol.NodeRequest`

### `internal/graph`

Remove `Command`, `StringCommand`, and `ListCommand` from `internal/graph`. Import `github.com/nooga/let-go/pkg/vm` directly so `graph` represents node payloads natively with `let-go` values:

```go
type Node struct {
	ID   int
	Name string
	Op   string
	Args []vm.Value
}
```

- `Graph.Add(op string, args ...vm.Value) *Node` assigns sequential IDs starting at `1` and copies the `args` slice (`append([]vm.Value(nil), args...)`) so later caller slice mutations cannot alter the stored node.
- `Graph.Nodes()`, `Graph.Len()`, and `Graph.AssignNames(bindings map[string]*Node) error` keep their existing behavior.

### Embedded `let-go` `exec` and internal node primitive (`internal/load`)

Move `exec` argument validation and normalization out of Go and into embedded `let-go` code:

- Add an embedded `.lg` source file in `internal/load` (e.g., `core.lg` loaded via `//go:embed core.lg`) compiled eagerly in `init()` into Ent's internal namespace `ent.core`.
  - Initialization must save and restore `rt.CurrentNS` around compiling `core.lg` so package initialization does not leave `rt.CurrentNS` pointing at `ent.core`.
  - Initializing `ent.core` eagerly in `init()` ensures `ent.core` is already present before any test measures `rt.AllNSes()` (including `go test -run TestNamespacesDoNotLeak ./internal/load` run in isolation).
- Keep the Go-to-graph bridge minimal and internal:
  - Go registers a single private primitive (`^:private`) in `ent.core` (e.g., `add-node*`, bound via `vm.NativeFnType.Wrap` or `Box` and marked private via `v.SetPrivate()` / `rt.ApplyVarMeta`, not `SetMeta` alone) taking `(op string, args ...vm.Value)`.
  - `add-node*` validates that `op` is a non-empty `vm.String` and that a load is currently active, appends `g.Add(op, args...)` to the active load's `*graph.Graph`, and returns `&nodeValue{node: n}`.
  - The active `*graph.Graph` reference is set only for the duration of an active `source(...)` call (guarded by `loadMu`) and cleared via `defer`; calling the primitive outside an active load returns an error.
  - Because `add-node*` is marked `^:private` in `ent.core`, referring `ent.core` into `ent.scripts.<NAME>` does not expose `add-node*` unqualified to `.ent` files.
- Implement `exec` in the embedded `core.lg` inside `ent.core`:
  - Exact arity 1 (`(defn exec [cmd] ...)`).
  - Format value types with a small helper that maps `nil` explicitly to `"nil"` (e.g., `(if (nil? x) "nil" (str (type x)))`), because `(type nil)` returns `nil` and `(str nil)` is `""` in `let-go v1.13.0`.
  - If `(string? cmd)` is true: call `(add-node* "exec" cmd)`—storing a plain `vm.String` as `Args[0]` (accepting `""` verbatim, matching current behavior).
  - Else if `(sequential? cmd)` is true:
    - Eagerly materialize into a plain `let-go` vector via `(vec cmd)`.
    - Reject empty vectors with a clear error.
    - Validate every element with `(string? elem)`, throwing a clear error naming the invalid element index and formatted type (including `"nil"`) if any element is not a string (accepting empty string elements like `["echo" ""]` verbatim).
    - Only after full validation succeeds, call `(add-node* "exec" argv)`—storing a plain `let-go` vector (`vm.ArrayVector` or `vm.PersistentVector` of `vm.String`) as `Args[0]`.
  - Else throw a clear error naming the formatted type (including `"nil"`), rejecting `nil`, numbers, booleans, keywords, symbols, functions, node values, maps, sets, and records.
- Refer `ent.core`'s public vars into each file namespace `ent.scripts.<NAME>` via standard Clojure `:refer :all` (`ns.Refer(entCoreNS, "", true)`):
  - All public vars of `ent.core` (currently `exec`, and any future built-in node functions) are automatically available unqualified in `.ent` files, while `^:private add-node*` stays hidden.
  - `ns.AllVars()` in `ent.scripts.<NAME>` contains only vars defined by the `.ent` file itself.
  - Standard Clojure var-shadowing semantics apply: self-referential `(def exec (exec "date"))` fails because `let-go` interns the local var `exec` as unbound before evaluating the RHS, whereas non-self-referential shadowing such as `(let [n (exec "date")] (def exec n))` names the node `"exec"` in `ent.scripts.<NAME>` without mutating `ent.core/exec` for subsequent loads.
- Remove the Go-side `command`, `materialize`, `isSequential`, `sequentialPredicate`, `toSeq`, and `valueType` helpers that are replaced by `core.lg`.
- Preserve `ent.core` across loads (do **not** remove `ent.core` when removing `ent.scripts.<NAME>`).

### Generic `protocol.NodeRequest` (`internal/protocol` and `internal/engine`)

Replace `protocol.ExecRequest(requestID int, node *graph.Node) Request` with a generic request builder in `internal/protocol`:

```go
func NodeRequest(requestID int, node *graph.Node) (Request, error)
```

- Validates `node != nil` and `node.Op != ""`.
- Guards lazy-sequence realization with `defer vm.RecoverPanic(&err)` so a failing `*vm.LazySeq` returns a Go error instead of panicking.
- Builds `Request.Request` as `[]any{node.Op, encodedArg0, ...}`, converting each `vm.Value` in `node.Args` recursively using an **explicit type switch** tailored to `let-go v1.13.0` (never falling back blindly to `vm.Seq` or `vm.Sequable`, since `let-go` sets and records also implement those interfaces):
  - `nil` / `vm.NIL` → `nil` (JSON `null`)
  - `vm.Boolean` → `bool`
  - `vm.Int` → `int64`
  - `vm.Float` and `vm.Float32` → `float64` (rejecting `NaN` and `±Inf` with a clear error)
  - `vm.String` → `string`
  - Ordered sequential collections — explicitly handling `vm.ArrayVector` (value type), `vm.PersistentVector` (vectors >32 elements or with metadata), `*vm.List` (including `vm.EmptyList`), `*vm.Cons`, `*vm.LazySeq` (resolved via `Resolve()` before reading `First()`, so an empty lazy seq encodes as `[]`, never `[null]`), and `*vm.Range` → `[]any`, always initialized as a non-nil slice (`make([]any, 0, ...)`) so empty collections marshal as `[]`, never `null`.
  - Plain maps — explicitly handling `vm.Map`, `*vm.PersistentMap`, and `*vm.SortedMap` → `map[string]any` (string keys only; rejecting non-string map keys with a clear error).
  - Any unsupported / non-JSON-serializable value — explicitly including sets (`vm.Set`, `*vm.SetWithMeta`, `*vm.PersistentSet`, `*vm.SortedSet`), `*vm.Record`, transient collections, functions, opaque `*nodeValue`, symbols, keywords, etc. → return a clear error identifying the unsupported type.
- Wire compatibility for `exec`:
  - `Op: "exec"`, `Args: [vm.String("date")]` marshals identically to `{"request_id":1,"node":{"id":1},"request":["exec","date"]}`.
  - `Op: "exec"`, `Args: [vm.ArrayVector{vm.String("date"), vm.String("+%Y%m%d-%H%M%S")}]` marshals identically to `{"request_id":2,"node":{"id":2,"name":"date2"},"request":["exec",["date","+%Y%m%d-%H%M%S"]]}`.
- Update `engine.Execute` to call `protocol.NodeRequest(requestID, node)` and return any encoding error before calling `s.Send`.

## Testing and verification

Update existing tests and add new unit tests across the affected packages:

1. **`internal/graph/graph_test.go`**:
   - Sequential node IDs starting at `1` with generic `Add(op, args...)`.
   - Stored `Op` and `Args` preserve plain `vm.String` / `vm.ArrayVector` values.
   - `Add` copies the `args` slice so mutating the caller's slice does not alter the node.
   - `AssignNames` and deterministic multiple-names error unchanged.
2. **`internal/protocol/protocol_test.go`**:
   - `NodeRequest` for shell `exec` (`vm.String`), argv `exec` (`vm.ArrayVector` of `vm.String`), anonymous vs. named nodes.
   - Generic `NodeRequest` encoding for additional JSON-compatible `let-go` types: `nil`, `bool`, `int`, finite `vm.Float` and `vm.Float32`, `vm.PersistentVector` (>32 elements), `*vm.List`, empty vector `[]`, empty `*vm.LazySeq` (`[]`, not `[null]`), and plain maps (`vm.Map`, `*vm.PersistentMap`, `*vm.SortedMap`) with string keys.
   - Rejection of invalid/unsupported values: `node == nil`, empty `Op`, `NaN`/`Inf` floats (`vm.Float` and `vm.Float32`), non-string map keys, sets (`vm.Set` / `*vm.PersistentSet`), `*vm.Record`, failing `*vm.LazySeq` (returns error without panicking), functions, keywords, and unsupported values.
   - Existing `BootstrapRequest` and response unmarshaling tests preserved.
3. **`internal/engine/engine_test.go`, `internal/local/local_test.go`, and `internal/python/python_test.go`**:
   - Adapt `engine_test.go` to `Reporter` (both `NewJSONLReporter(&buf)` and a custom stub `Reporter` observing `(node, resp, raw)` calls) and generic `graph.Add` + `protocol.NodeRequest`.
   - Verify `Reporter.NodeResponse` receives the node, decoded response, and raw line in order; bootstrap ack is never passed to `Reporter`.
   - Verify a `Reporter` error aborts execution immediately (returning that error, not `ErrNodeFailed`) without running later nodes.
   - Verify a failing node (nonzero status or node-level `error`) is reported via `Reporter` before returning `ErrNodeFailed`.
   - Verify `protocol.NodeRequest` encoding errors stop execution before `s.Send`.
   - Verify `nil` `Reporter` falls back cleanly on a non-empty graph by overriding `defaultOutput` to a `bytes.Buffer` (never polluting real test `os.Stdout`).
   - Update `internal/local/local_test.go` for both `graph.Add`/`protocol.NodeRequest` call sites and `engine.Run` `Reporter` wiring.
   - Update `internal/python/python_test.go` to construct nodes with `graph.Add` + `vm.String`/`vm.ArrayVector` and `protocol.NodeRequest`.
4. **`internal/load/load_test.go`**:
   - Retain all existing `let-go` loader tests, adapting node assertions from `Command.Shell`/`Command.Argv` to `node.Op == "exec"` and plain `let-go` `vm.String` / `vm.ArrayVector` (or `vm.PersistentVector`) in `node.Args`.
   - Verify `exec` normalizes lists and lazy seqs (`'(...)`, `(list ...)`, `concat`, `cons`, `map`, `rest`) into a plain `let-go` vector stored in `node.Args[0]`.
   - Verify invalid-argument errors include both `filename` and the expected formatted type name (including `"nil"` for `(exec nil)` and `(exec ["a" nil])`) and element index for bad sequence elements.
   - Verify internal `add-node*` primitive is NOT accessible unqualified from `.ent` files.
   - Update shadowing tests for standard Clojure `:refer :all` semantics: verify `(let [n (exec "date")] (def exec n))` names the node `"exec"` and a subsequent load can still call `(exec "uptime")` cleanly, while `(def exec (exec "date"))` fails cleanly without panicking or breaking subsequent loads.
   - Verify `ent.scripts.<NAME>` namespace naming:
     - `examples/exec.ent` and `../../examples/exec.ent` evaluate in `ent.scripts.exec` (verified via `*ns*` inside `.ent` source);
     - `core.ent` evaluates cleanly in `ent.scripts.core` without colliding with `ent.core`;
     - `my-host_1.ent` → `ent.scripts.my-host_1`;
     - `script` (no extension, valid identifier) → `ent.scripts.script`;
     - invalid filenames return clear filename-bearing errors: `""`, `"."`, `".."`, `"dir/"`, `".ent"`, `"123.ent"`, `"foo.bar.ent"`, `"foo.lg"`, `"my file.ent"`.
   - Verify `ent.core` remains intact across loads and `ent.scripts.<NAME>` is cleaned up so the namespace registry does not grow across repeated loads (including running `go test -run TestNamespacesDoNotLeak ./internal/load` in isolation).
   - Verify concurrent loads with the same filename (`"test.ent"`) and distinct filenames pass `go test -race ./...`.
5. **Full verification**:
   - `go test -count=1 ./...`
   - `go test -race ./...`
   - `go vet ./...`
   - `gofmt -l .` (no unformatted files)
   - `make build`
   - `./ent examples/exec.ent` (verifying identical JSONL output on `stdout` and exit code `0`)
   - Verify pre-execution error (e.g., invalid filename or invalid `exec` arg) exits `1`, prints to `stderr`, and emits nothing on `stdout`.

## Explicit non-goals for this milestone

- Multi-level namespaces (`ent.scripts.DIR1.DIR2.NAME`), relative `.ent` imports, or project-root discovery.
- Exposing node-definition primitives or letting users define custom node types in `.ent` files.
- Additional `Reporter` implementations (human-readable terminal formatter, TUI, structured logger) or additional `Reporter` methods beyond node responses.
- New node operators (`read`, `write`, `fact`, `debug`, `qemu-vm`), DAG dependencies, or dynamic graph reshaping.
- Hardening against qualified registry escapes into `ent.core` or `let-go` system namespaces (remains deferred).

## Acceptance criteria

This milestone is complete when:

1. `engine.Run` and `engine.Execute` accept a `Reporter` interface instead of `io.Writer`, `main.go` wires `DefaultReporter()` (writing JSONL to `os.Stdout`), and all engine node output flows through `Reporter`.
2. Loaded `.ent` files execute in strictly validated `ent.scripts.<NAME>` namespaces derived from basename minus `.ent` (keeping user scripts cleanly separated from `ent.core`), invalid names fail with clear load errors, and temporary `ent.scripts.<NAME>` namespaces are cleaned up after each load.
3. `internal/graph` contains no `exec`-specific types (`Command`, `StringCommand`, `ListCommand`); `graph.Node` stores `Op string` and `Args []vm.Value`.
4. `exec` is implemented in embedded `let-go` code (`core.lg`) on top of an internal Go node-registration primitive (not exposed unqualified to `.ent` files), storing plain `let-go` strings or vectors of strings in `node.Args`.
5. `internal/protocol` encodes generic `graph.Node` values via `NodeRequest`, preserving the exact JSONL wire format for `exec`.
6. All unit tests, race tests, `go vet`, formatting checks, `make build`, and `./ent examples/exec.ent` pass cleanly.
