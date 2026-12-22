# Design decisions

## Purpose and rules

This file records the design decisions that shape the implementation of this
milestone.

- It is deliberately separate from `PHASES.md` (ordered work) and `DIARY.md`
  (append-only progress log):
  - A **phase** is finished and then never changes.
  - A **decision** stays in force and is referenced by several phases until it
    is explicitly superseded.
  - `DIARY.md` records *that* a decision was resolved, not the decision itself.
- Decisions are never deleted. When a decision changes, mark the old one
  `superseded by Dn` and add a new decision entry.

## D1 — `graph.Node.Op` is a namespace-qualified `*vm.Var`

`graph.Node` is `{ID, Name, Op *vm.Var, Args []vm.Value}` and
`Graph.Add(op *vm.Var, args ...vm.Value)` still copies the args slice. A node's
operator is first-class var identity (for `exec`, `#'ent.core/exec`) rather than
a string, so operators can never collide across namespaces and carry their
metadata with them. gofmt/tests construct test vars with
`vm.NewVar(nil, "ent.core", "exec")`.

## D2 — The opaque `ent.node` wrapper lives in `internal/graph`

The wrapper that `exec` returns is `graph.WrapNode(n)` / `graph.UnwrapNode(v)`,
shared by both `internal/load` and `internal/engine`/`internal/core` so the
exact same `vm.Value` type crosses the boundary. `WrapNode(nil)` is `vm.NIL`;
`UnwrapNode` rejects nil, `vm.NIL`, non-node values, and a wrapper with a nil
node. It keeps its `String()` (`<ent.node N>`), `Type().Name()` (`ent.node`),
self-returning `Unbox()`, ID-based `Hash()`, pointer-identity `Equals()`,
truthiness, and a `Box` that always errors.

## D3 — `ent.core` is owned by a new `internal/core` package

`internal/load/core.lg` moves to `internal/core/core.lg`, embedded with
`//go:embed` and compiled eagerly in `internal/core`'s `init()` (saving and
restoring `rt.CurrentNS`, storing any error in `initErr`). This gives an acyclic
graph — `load` and `engine` both depend on `core`, and `core` depends only on
`graph` and let-go packages — so standalone `go test ./internal/engine`
initializes `ent.core` automatically.

## D4 — Node dispatch is an open `ent.core/run-node` multimethod

All Go primitives (`add-node*`, `node-op*`, `node-args*`, `rpc*`) and the
`run-node` multimethod are `^:private`; only `exec` is public and reaches
`.ent` files through `:refer :all`. `run-node` is keyed on `node.Op`
(`*vm.Var`): the `exec` arm lives in `core.lg` as
`(defmethod run-node #'exec [ctx node] ...)` calling `rpc*`. It is declared with
the `attr-map` form `(defmulti run-node {:private true} ...)` rather than
`^:private run-node`, because let-go v1.13.0's `defmulti` macro calls
`(str name)` before unwrapping `with-meta`, which would corrupt
`MultiFn.name`. `RegisterMethod`/`RemoveMethod` add/remove Go `vm.Fn` arms under
a package mutex, so `internal/engine` stays op-agnostic.

## D5 — `RunNode` recovers Go errors from the let-go error chain

`rpc*` wraps a Go error from `RPCContext.RPC` in an unexported `*rpcError`
marker. `RunNode` traverses both `lgerrors.Error.GetCause()` and
`errors.Unwrap()` across mixed let-go (`vm.ExecutionError`) and Go
(`fmt.Errorf("%w", ...)`) chains; when the marker is found it returns the
original Go error directly, preserving `errors.Is`/`errors.As` for
`ErrNodeFailed`, `Reporter` errors, and transport/protocol errors. A missing
`defmethod` or Lisp `throw` is returned intact so its `run-node` diagnostics
survive. A `(nil, nil)` return from `RPC` is normalized to `vm.NIL`.

## D6 — The execution context crosses the VM boundary as an opaque `ent.ctx`

`RPCContext` is a Go interface; `core.wrapContext` boxes it as an opaque
`ent.ctx` value and `core.UnwrapContext` extracts it, symmetric with
`graph.UnwrapNode`, so Go-defined `vm.Fn` arms can call `ctx.RPC(...)`. The
wrapper's `Equals` is pointer identity on the wrapper (never comparing the
possibly non-comparable interface payloads), its `ValueType` cannot be boxed,
and `String()` reads `<ent.ctx>`.

## D7 — `WithActiveGraph` serializes loads, `add-node*` reads atomically

`activeGraph` is an `atomic.Pointer[graph.Graph]`; `WithActiveGraph` holds an
internal mutex for the duration of the callback, stores the graph, and clears it
with `defer`. `add-node*` only does an atomic load, so it never re-enters the
lock. `internal/load` keeps `loadMu` to serialize let-go's process-global
`rt.CurrentNS`/`*out*` state.

## D8 — `protocol.NodeRequest` takes the wire op and args explicitly

`NodeRequest(requestID, node, op, args...)` has the caller (the `defmethod` via
`ctx.RPC`) supply the wire operator and arguments while `node` supplies only the
`NodeRef` (`ID` and `Name`). The explicit let-go `vm` encoding switch is
unchanged, including non-finite-float and non-string-key rejection and lazy
realization recovery; opaque `ent.node`/`ent.ctx` values remain unsupported. The
`exec` JSONL wire format is byte-for-byte unchanged.

## D9 — `engine.Execute` dispatches every node through `core.RunNode`

`Execute` sends and validates `bootstrap` first (internal ack never reported),
then creates one `execContext` implementing `core.RPCContext` (session,
reporter, request counter) and calls `core.RunNode` per node, stopping
immediately on any error. `execContext.RPC` builds the request before `Send`,
validates the request ID and result/error presence, reports before failing fast,
and returns `ErrNodeFailed` for a node error or nonzero status. `Run`'s
open/execute/close and close-error-precedence behavior is unchanged.
