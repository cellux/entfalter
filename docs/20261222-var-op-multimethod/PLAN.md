# `*vm.Var` node ops and `ent.core/run-node` multimethod dispatch

## Purpose

This document is the implementation plan for replacing `graph.Node`'s string operator (`Op string`) with a first-class `let-go` `*vm.Var` (`Op *vm.Var`) and introducing an open Clojure-style multimethod (`ent.core/run-node`) for node execution dispatch.

`PHASES.md`, `DECISIONS.md`, and `DIARY.md` will be created only after this plan has been reviewed and is ready for implementation.

## Goal

Decouple node identity and execution from string operator names and hardcoded Go engine logic so that:

- Every node's `Op` is a namespace-qualified `*vm.Var` (for `exec`, `#'ent.core/exec`), preventing cross-namespace collisions and carrying full var identity and metadata.
- Node execution dispatches through a `let-go` multimethod `ent.core/run-node` keyed on `node.Op` (`*vm.Var`).
- `exec`'s execution is implemented in embedded `core.lg` as `(defmethod run-node #'exec [ctx node] ...)` invoking a private Go `rpc*` primitive on an opaque execution context `ctx`.
- Pure Go node types can also register native `vm.Fn` arms directly on `ent.core/run-node`, laying the open extension foundation for Go-defined, built-in `let-go`, and future user-defined `.ent` node types without `internal/engine` knowing about specific ops.

All externally observable CLI behavior, JSONL wire format, `Reporter` output, exit codes, and local/SSH execution behavior remain unchanged.

## Existing behavior to preserve

- CLI forms remain unchanged: `ent <file.ent>` (local executor) and `ent -h <host> <file.ent>` (SSH executor).
- Running `./ent examples/exec.ent` emits the exact same two JSONL lines on `stdout` (`id: 1` unnamed `["exec","date"]`; `id: 2` named `date2` `["exec",["date","+%Y%m%d-%H%M%S"]]`) and exits `0`.
- `internal/cli`, `internal/local` (production code), `internal/remote`, `internal/python` (production code: `stub.py`, `bootstrap.py`), and `main.go` require no functional changes.
- `Reporter` contract, bootstrap handling (internal ack never reported), fail-fast on nonzero status or node-level `error`, `ErrNodeFailed` sentinel handling in `main.go`, `Reporter` error propagation, and close/wait error precedence remain unchanged.
- `.ent` files continue to evaluate in `ent.scripts.<NAME>` with `:refer :all` from `ent.core`, seeing only `exec` unqualified (all internal primitives and `run-node` stay `^:private` in `ent.core` for now).
- Hermeticity-by-default (`excludedCoreNames`, `*out*` → `io.Discard`), `validateSyntax` code-reader validation, outer-`defer` panic recovery returning `(nil, filename-wrapped err)`, `rt.CurrentNS` save/restore, namespace cleanup (`TestNamespacesDoNotLeak`), and race safety under `go test -race ./...` remain preserved.

## Package architecture

Extract `ent.core` ownership into a new shared package `internal/core` so both `internal/load` and `internal/engine` depend on it with an acyclic dependency graph and standalone package tests (such as `go test ./internal/engine`) initialize `ent.core` automatically:

- `internal/graph` → `pkg/vm`
- `internal/protocol` → `internal/graph`, `pkg/vm`
- `internal/core` → `internal/graph`, `pkg/compiler`, `pkg/errors`, `pkg/rt`, `pkg/vm`
- `internal/load` → `internal/core`, `internal/graph`, `pkg/compiler`, `pkg/errors`, `pkg/rt`, `pkg/vm`
- `internal/engine` → `internal/core`, `internal/graph`, `internal/protocol`, `internal/python`, `pkg/vm`
- `main` → `internal/cli`, `internal/engine`, `internal/load`, `internal/local`, `internal/python`, `internal/remote`

## 1. `graph.Node.Op *vm.Var` and shared `ent.node` wrapper (`internal/graph`)

Update `internal/graph`:

```go
type Node struct {
	ID   int
	Name string
	Op   *vm.Var
	Args []vm.Value
}
```

- Update `Graph.Add(op *vm.Var, args ...vm.Value) *Node` to accept `*vm.Var` and keep copying `args` (`append([]vm.Value(nil), args...)`).
- Move the opaque `ent.node` `vm.Value` wrapper from `internal/load` into `internal/graph` so both `internal/load` and `internal/engine`/`internal/core` share the exact same `vm.Value` type:
  - `WrapNode(n *Node) vm.Value` returns `vm.NIL` when `n == nil`, and otherwise returns the opaque `ent.node` `vm.Value` wrapping `n`.
  - `UnwrapNode(v vm.Value) (*Node, bool)` extracts `*Node` from a wrapped node value (returning `(nil, false)` for `nil`, `vm.NIL`, non-node values, or a wrapper with `node == nil`).
  - Preserve all existing `ent.node` semantics: `String()` → `<ent.node N>`, `Type().Name()` → `"ent.node"`, `Unbox()` returns the wrapper itself, `Hash()` → `uint32(n.ID)`, `Equals()` → pointer identity on `*Node`, truthy in `let-go`, and `entNodeType.Box(...)` returns an error.

## 2. `internal/core` (`ent.core`, embedded `core.lg`, and `run-node` multimethod)

Move `internal/load/core.lg` to `internal/core/core.lg` (embedded via `//go:embed core.lg`) and initialize `ent.core` eagerly in `internal/core`'s `init()` (saving and restoring `rt.CurrentNS`, storing any initialization error in `initErr` exposed via `InitErr() error`).

### Private primitives registered in `ent.core`

All internal primitives and `run-node` are marked private (`(*vm.Var).SetPrivate()` for Go-registered vars; `{:private true}` / `defn-` in `core.lg` for Lisp-defined vars) so `:refer :all` into `ent.scripts.<NAME>` continues to expose **only** `exec` unqualified:

1. **`add-node*` (`^:private`, Go `NativeFn`)**:
   - Expects at least 1 argument: `vs[0]` must be a non-nil `*vm.Var` (rejecting strings, `nil`, typed-nil `(*vm.Var)(nil)` without calling `.Type()` on it, or any non-`*vm.Var` with a clear error).
   - Requires an active load `*graph.Graph` (loaded atomically from `activeGraph`, set via `WithActiveGraph(g, fn)` and cleared via `defer`); returns an error if called outside an active load.
   - Calls `g.Add(opVar, vs[1:]...)` and returns `graph.WrapNode(node)`.
2. **`node-op*` (`^:private`, Go `NativeFn`)**:
   - Arity 1: unwraps `*graph.Node` via `graph.UnwrapNode` (erroring on non-node values or a node with `Op == nil`) and returns `node.Op` (`*vm.Var`).
3. **`node-args*` (`^:private`, Go `NativeFn`)**:
   - Arity 1: unwraps `*graph.Node` via `graph.UnwrapNode` (erroring on non-node values) and returns `vm.NewArrayVector(node.Args)`.
4. **`rpc*` (`^:private`, Go `NativeFn`)**:
   - Expects at least 3 arguments: `(rpc* ctx node wire-op & args)`.
   - `vs[0]` must unwrap via `UnwrapContext` to a non-nil `core.RPCContext`; `vs[1]` must unwrap via `graph.UnwrapNode` to a `*graph.Node`; `vs[2]` must be a non-empty `vm.String`.
   - Calls `val, err := ctx.RPC(node, string(wireOp), vs[3:])`.
   - If `err != nil`, wraps it in an unexported marker error (`&rpcError{err: err}`) so `RunNode` can reliably recover the exact Go error after it traverses `let-go`'s VM.
   - Normalizes a `(nil, nil)` return from `ctx.RPC` to `(vm.NIL, nil)` so a Go `nil` interface value never enters the VM stack.

### Embedded `internal/core/core.lg`

Inside `ent.core`:

- Retain `ent-type-name` (mapping `nil` → `"nil"`) and `ent-validate-argv` as private helpers (`defn-`).
- Public `exec`:
  - Same arity-1 validation and `(vec cmd)` normalization, now calling `(add-node* #'exec cmd)` for strings and `(add-node* #'exec argv)` for non-empty string vectors.
- Private `run-node` multimethod (using `defmulti`'s `attr-map` form `{:private true}` rather than `^:private run-node`, because `let-go v1.13.0`'s `defmulti` macro calls `(str name)` before unwrapping `with-meta` and would otherwise corrupt `MultiFn.name`):
  ```clojure
  (defmulti run-node {:private true} (fn [ctx node] (node-op* node)))

  (defmethod run-node #'exec [ctx node]
    (let [args (node-args* node)]
      (when-not (= 1 (count args))
        (throw (ex-info (str "exec: expected 1 argument, got " (count args)) {})))
      (rpc* ctx node "exec" (first args))))
  ```

### Exported Go API of `internal/core`

- `const NamespaceName = "ent.core"`
- `InitErr() error` — returns any `init()` compilation error.
- `Namespace() *vm.Namespace` — returns `rt.LookupNS(NamespaceName)`.
- `ExecVar() *vm.Var` — returns `#'ent.core/exec` (convenience accessor for Go tests and callers).
- `WithActiveGraph(g *graph.Graph, fn func() error) error`:
  - Validates `g != nil` and `fn != nil`.
  - Owns synchronization of `activeGraph` inside `internal/core`: serializes concurrent `WithActiveGraph` calls with an internal mutex while storing/loading `activeGraph` via `atomic.Pointer[graph.Graph]` (avoiding lock re-entrancy when `add-node*` runs inside `fn`), and clears `activeGraph` via `defer`. (`internal/load` keeps `loadMu` to serialize `let-go`'s process-global `rt.CurrentNS`/`*out*` state.)
- `RPCContext` interface:
  ```go
  type RPCContext interface {
      RPC(node *graph.Node, op string, args []vm.Value) (vm.Value, error)
  }
  ```
- Opaque `ent.ctx` `vm.Value` wrapper:
  - Unexported `wrapContext(ctx RPCContext) vm.Value` and exported `UnwrapContext(v vm.Value) (RPCContext, bool)` (symmetric with `graph.UnwrapNode`, so Go-defined `vm.Fn` ops registered from outside `internal/core` can unwrap `args[0]` to call `ctx.RPC(...)`).
  - Non-boxable `ValueType` (`ent.ctx`), readable `String()`, self-returning `Unbox()`, and wrapper pointer-identity `Equals` (`o, ok := other.(*ctxValue); return ok && o == v`, never comparing `o.ctx == v.ctx` which would panic on non-comparable `RPCContext` implementations).
- `RunNode(ctx RPCContext, node *graph.Node) (err error)`:
  - Validates `InitErr() == nil`, `ctx != nil`, `node != nil`, and `node.Op != nil`.
  - Looks up `ent.core/run-node` (`*vm.MultiFn`).
  - Invokes `mm.Invoke([]vm.Value{wrapContext(ctx), graph.WrapNode(node)})` guarded by `defer vm.RecoverPanic(&err)`.
  - **Error unwrapping**: Traverses **both** `lgerrors.Error.GetCause()` and `errors.Unwrap()` across mixed `let-go` (`vm.ExecutionError`) and Go (`fmt.Errorf("%w", ...)`) error chains. If an unexported `*rpcError` marker is found, returns its wrapped Go `err` directly (preserving `errors.Is`/`errors.As` for `engine.ErrNodeFailed`, `Reporter` errors, and transport/protocol errors without altering existing CLI stderr formatting); otherwise returns the `let-go` error intact (preserving clear Lisp/dispatch diagnostics such as missing `defmethod` or `MultiFn.name == "run-node"`).
- Extensibility helpers for Go-defined ops on `run-node`:
  - `RegisterMethod(op *vm.Var, fn vm.Fn) error` — rejects `InitErr() != nil`, `op == nil`, or `fn == nil` (preventing `let-go` hash panics on typed-nil `*vm.Var`), updates `ent.core/run-node`'s root `*vm.MultiFn` via `AddMethod` under a package mutex.
  - `RemoveMethod(op *vm.Var) error` — rejects `InitErr() != nil` or `op == nil`, updates `ent.core/run-node`'s root `*vm.MultiFn` via `RemoveMethod` under the same mutex so unit tests cleanly unregister custom ops.

## 3. Generic `protocol.NodeRequest` (`internal/protocol`)

Update `protocol.NodeRequest` so the caller (the `defmethod` via `ctx.RPC`) supplies the wire operator string and arguments explicitly while `node` supplies the `NodeRef` (`ID` and `Name`):

```go
func NodeRequest(requestID int, node *graph.Node, op string, args ...vm.Value) (Request, error)
```

- Validates `node != nil` and `op != ""`.
- Keeps `defer vm.RecoverPanic(&err)` and the exact same explicit `let-go v1.13.0` `vm.Value` encoding switch (`nil`/`vm.NIL`, `vm.Boolean`, `vm.Int`, `vm.Float`/`vm.Float32` rejecting `NaN`/`±Inf`, `vm.String`, `vm.ArrayVector`, `vm.PersistentVector`, `*vm.PersistentVector`, `*vm.List`, `*vm.Cons`, `*vm.LazySeq`, `*vm.Range`, `vm.Map`, `*vm.PersistentMap`, `*vm.SortedMap`, rejecting sets, `*vm.Record`, transients, functions, symbols, keywords, opaque `ent.node` / `ent.ctx` values).
- Produces the exact same JSONL wire format for `exec`:
  - `{"request_id":1,"node":{"id":1},"request":["exec","date"]}`
  - `{"request_id":2,"node":{"id":2,"name":"date2"},"request":["exec",["date","+%Y%m%d-%H%M%S"]]}`

## 4. Engine dispatch through `ent.core/run-node` (`internal/engine`)

Update `engine.Execute(s Session, g *graph.Graph, reporter Reporter) error`:

- Default `nil` `reporter` to `DefaultReporter()`.
- Send and validate `bootstrap(s)` first (unchanged; internal ack is never passed to `Reporter`).
- Create an `execContext` implementing `core.RPCContext` holding `session: s`, `reporter: reporter`, and `requestID: protocol.BootstrapRequestID`.
- For each `node` in `g.Nodes()`:
  - Call `core.RunNode(execCtx, node)`.
  - If `RunNode` returns an error (including `ErrNodeFailed`, a `Reporter` error, a protocol/encoding error, a transport error, or a missing `defmethod` error), stop immediately and return it.
- Inside `execContext.RPC(node *graph.Node, op string, args []vm.Value) (vm.Value, error)`:
  - Increment `c.requestID`.
  - Call `req, err := protocol.NodeRequest(c.requestID, node, op, args...)`; return `vm.NIL, err` on failure (before `s.Send`).
  - Call `c.session.Send(req)` and `line, err := c.session.Receive()`.
  - Decode and validate `resp.RequestID == c.requestID` and `resp.Error != nil || resp.Result != nil`.
  - Call `c.reporter.NodeResponse(node, resp, line)`; if it fails, return `vm.NIL, fmt.Errorf("reporting node %d response: %w", node.ID, err)` (never `ErrNodeFailed`).
  - If `resp.Error != nil || resp.Result.Status != 0`, return `vm.NIL, ErrNodeFailed`.
  - Otherwise return `vm.NIL, nil`.
- `engine.Run` keeps its exact session open/execute/close and close-error-precedence behavior.

## 5. Loader cleanup (`internal/load`)

Simplify `internal/load/load.go` now that `ent.core` and `ent.node` live in `internal/core` and `internal/graph`:

- Remove `core.lg` (moved to `internal/core`), `initEntCore`, `activeGraph`, `addNode`, `argType`, and `nodeValue`/`theEntNodeType`.
- Check `core.InitErr()` at the start of `source`.
- Refer `core.Namespace()` into `ent.scripts.<NAME>` via `ns.Refer(coreNS, "", true)`.
- Run `ctx.CompileMultiple` inside `core.WithActiveGraph(g, func() error { ... })`.
- Inspect `ns.AllVars()` using `graph.UnwrapNode(v.Root())` to collect final non-private node bindings.
- Preserve all existing loader behaviors unchanged: `validateSyntax`, outer `defer` panic recovery returning `(nil, withFile(filename, err))`, `rt.CurrentNS` save/restore, `rt.RemoveNS(nsName)`, `*out*` → `io.Discard`, `excludedCoreNames`, `scriptNamespace`, and `loadMu`.

## Testing and verification

Update existing tests and add new tests across all affected packages:

1. **`internal/graph/graph_test.go`**:
   - Construct test `*vm.Var`s (e.g., `vm.NewVar(nil, "ent.core", "exec")`) and verify `Add(opVar, args...)`, sequential IDs, `Op` pointer identity, `Args` slice copying, `AssignNames`, and `WrapNode`/`UnwrapNode` semantics (`WrapNode(nil) == vm.NIL`, identity equality, hash, formatting, `Unbox`, rejection of `nil`/`vm.NIL`/non-node values).
2. **`internal/core/core_test.go`** (new):
   - Verify `ent.core` initializes eagerly with `InitErr() == nil` and does not leave `rt.CurrentNS` pointing at `ent.core`.
   - Verify `ExecVar()` is `#'ent.core/exec` (`NS() == "ent.core"`, `VarName() == "exec"`).
   - Verify `add-node*`, `node-op*`, `node-args*`, `rpc*`, and `run-node` are all `^:private` in `ent.core` (and only `exec` is in `Namespace().PublicVars()`), and verify `run-node`'s `MultiFn` name is `"run-node"` (not `"(with-meta ...)"`).
   - Verify `add-node*` rejects non-`*vm.Var` ops (strings, `nil`, typed-nil `(*vm.Var)(nil)`) and errors when no graph is active; verify `WithActiveGraph` rejects `g == nil` and `fn == nil`.
   - Verify `RunNode` dispatches `#'ent.core/exec` to `RPCContext.RPC` with wire op `"exec"` and the stored argument, and rejects Go-constructed `exec` nodes with 0 or 2+ arguments cleanly.
   - Verify `RunNode` returns a clear error mentioning `"run-node"` when no `defmethod` exists for a `*vm.Var`, and rejects `node == nil`, `node.Op == nil`, or `ctx == nil`.
   - Verify `RegisterMethod`/`RemoveMethod` reject `op == nil` / `fn == nil`, and verify a Go-defined native `vm.Fn` registered via `RegisterMethod` (cleaned up via `defer RemoveMethod`) can unwrap both `args[0]` via `UnwrapContext` (to invoke `ctx.RPC` or skip RPC) and `args[1]` via `graph.UnwrapNode`.
   - Verify Go sentinel/wrapped errors returned from `RPCContext.RPC` remain matchable via `errors.Is` after passing through `let-go` `MultiFn.Invoke`, and verify `(nil, nil)` from `ctx.RPC` is normalized cleanly without panicking.
3. **`internal/protocol/protocol_test.go`**:
   - Update `NodeRequest` calls to pass `(requestID, node, op, args...)` with `*vm.Var` on `graph.Node`.
   - Verify opaque `graph.WrapNode(...)` passed as an arg is rejected as an unsupported type.
   - Retain all scalar, collection, rejection, bootstrap, and response-unmarshaling tests.
4. **`internal/engine/engine_test.go`**:
   - Construct test nodes using `core.ExecVar()` (`#'ent.core/exec`) instead of `"exec"`.
   - Retain all existing tests (raw JSONL forwarding, `Reporter` observation, `Reporter` error aborting with `errors.Is(err, boom)` preserved through `RunNode`, failing node reported before `ErrNodeFailed`, stop-on-nonzero-status, encoding error before `Send`, `nil` `Reporter` fallback via `defaultOutput`, empty graph, malformed/mismatched responses, bootstrap error, `Run` close-error precedence).
   - Add tests for:
     - Unregistered op `*vm.Var` (a node whose `Op` has no `defmethod` on `run-node` returns an error without sending any node request).
     - Custom Go-defined op registered via `core.RegisterMethod` executing through `engine.Execute` (proving `engine` is genuinely op-agnostic).
     - Concurrent `engine.Execute` calls passing `go test -race ./...`.
5. **`internal/load/load_test.go`**:
   - Update `checkNodes` to assert `n.Op == core.ExecVar()` (pointer identity to `#'ent.core/exec`) instead of `n.Op == "exec"`, and update `TestEntCoreSurvivesLoads` to use `core.NamespaceName` instead of `entCoreNS`.
   - Verify `add-node*`, `node-op*`, `node-args*`, `rpc*`, and `run-node` are all inaccessible unqualified from `.ent` files.
   - Retain all existing tests (command shapes, vector normalization, control flow, opaque node value + `#{(exec "s") (exec "s")}`, naming semantics, atomic caught-error validation, invalid arguments with type names including `"nil"` and index, syntax/EOF/stray-delimiter errors, hermeticity, stdout capture, `ent.scripts.<NAME>` naming & invalid filenames, `ent.core` survival, `TestCurrentNSRestored`, `TestNamespacesDoNotLeak` in isolation, concurrent loads, and `examples/exec.ent`).
6. **`internal/local/local_test.go` and `internal/python/python_test.go`**:
   - Update node construction to pass `core.ExecVar()` (or a test `*vm.Var`) and updated `protocol.NodeRequest(id, node, "exec", ...)`.
7. **Full verification**:
   - `go test -count=1 ./...`
   - `go test -race ./...`
   - `go test -count=1 -run TestNamespacesDoNotLeak ./internal/load`
   - `go vet ./...`
   - `gofmt -l .`
   - `make build`
   - `./ent examples/exec.ent` (verifying identical JSONL output on `stdout` and exit code `0`)

## Explicit non-goals for this milestone

- Exposing `run-node`, `add-node*`, `rpc*`, or custom node-definition APIs publicly to user `.ent` files.
- Returning structured execution results from `rpc*` to Lisp or introducing fact nodes, conditionals, or graph reshaping.
- Additional node operators (`read`, `write`, `debug`, `qemu-vm`) or new Python bootstrap operators.
- Multi-level `ent.scripts.DIR.NAME` namespaces or relative `.ent` imports.
- Hardening against qualified registry escapes into `ent.core` or `let-go` system namespaces.

## Acceptance criteria

This milestone is complete when:

1. `graph.Node.Op` is `*vm.Var` (no string `Op` remains in `internal/graph`), and `internal/graph` provides the shared opaque `ent.node` `vm.Value` wrapper (`WrapNode`/`UnwrapNode`).
2. `internal/core` owns `ent.core` and embedded `core.lg`, keeping `add-node*`, `node-op*`, `node-args*`, `rpc*`, and `run-node` private (`^:private`) while exposing `exec` publicly via `:refer :all`.
3. `exec` constructs nodes with `Op == #'ent.core/exec` and executes via `(defmethod run-node #'exec [ctx node] ...)` calling `rpc*`.
4. `engine.Execute` dispatches every node through `core.RunNode` (and preserves `errors.Is` for `ErrNodeFailed` and `Reporter`/transport errors), with unit tests proving both `#'ent.core/exec` and a Go-registered `NativeFn` op execute cleanly through `engine.Execute`.
5. `protocol.NodeRequest` takes `(requestID, node, op, args...)` and preserves the exact JSONL wire format for `exec`.
6. All unit tests, race tests, isolated `TestNamespacesDoNotLeak`, `go vet`, `gofmt`, `make build`, and `./ent examples/exec.ent` pass cleanly.
