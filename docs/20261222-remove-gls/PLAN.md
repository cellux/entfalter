# Remove GLS by enforcing execution-boundary values

## Objective

Remove the `github.com/jtolds/gls` dependency without preserving an implicit goroutine-local fallback for let-go execution contexts. The project will make the execution-boundary rule explicit: `LazySeq` and `Delay` values may not cross from graph construction or one node execution context into another.

## Background

`internal/core/runtime.go` currently uses GLS to recover the consuming node's `*vm.ExecContext` when a lazy let-go callback outlives the call that created it. This supports values such as a load-time `(map ...)` being realized later under a node-local `binding`, but it makes context propagation implicit and dependent on goroutine-local lookup.

The runtime already creates an isolated child `vm.ExecContext` for every `RunNode`. Lazy callbacks created and consumed within one node can therefore use the active execution context. The problematic case is a deferred value crossing a node boundary. Rather than retain an implicit goroutine-local fallback for that case, the project will reject it explicitly. A second runtime guard will expire callback scopes when their load/node invocation ends, so an escaped callback fails instead of retaining and reusing a stale execution context.

## Goals

- Remove `github.com/jtolds/gls` from `go.mod`, `go.sum`, and the implementation.
- Reject every `*vm.LazySeq` and `*vm.Delay` that would cross a node boundary, regardless of whether it is already realized.
- Use one shared recursive validator at all relevant boundaries.
- Preserve lazy behavior when a lazy value is created and consumed within the same `RunNode` invocation.
- Make failures identifiable with a dedicated sentinel and a path to the offending value.
- Ensure failed validation does not partially mutate graph or runtime state.
- Keep defensive validation for nodes and state created through Go APIs, not only Lisp graph construction.
- Fail escaped runtime callbacks deterministically if structural validation was bypassed through an allowed opaque holder.

## Non-goals

- Do not reject promises, futures, atoms, volatiles, channels, or other mutable/async holders in this milestone.
- Do not inspect or recurse through arbitrary boxed Go values.
- Do not inspect metadata attached to values.
- Do not realize values during validation.
- Do not redesign let-go's lazy-sequence API or fork let-go.

## Boundary invariant

A value containing `*vm.LazySeq` or `*vm.Delay` is invalid at a node boundary. The validator must recurse through known built-in immutable let-go collections, including both map keys and map values. Mutable holders and opaque values remain allowed for now.

The validator must be applied:

1. During node commit, before the node is appended to its graph.
2. At `core.RunNode` entry, to protect direct Go-created or otherwise bypassed nodes, including the effective runtime data returned by `LookupNodeData`.
3. Before runtime node data is stored through `SetNodeData`.

Validation must occur before mutation. A failed node commit must not append a node, and a failed runtime-data update must not replace existing state.

The validator is the primary, early structural check. It is complemented by an expiring callback scope: callbacks wrapped during loading or node execution may use their active context only while that scope is live. Once cleanup clears the scope, an invocation must return an error wrapping `ErrDeferredBoundaryValue` rather than falling back to another context or retaining the old one. This is specifically a defense against deferred values hidden in currently allowed opaque holders.

## Error contract

Define a canonical exported sentinel in `internal/core`:

```go
var ErrDeferredBoundaryValue = errors.New("deferred value cannot cross node boundary")
```

Errors should wrap this sentinel and include:

- the location/path of the offending value, such as `node.args[1]["config"][0]`;
- the concrete type (`*vm.LazySeq` or `*vm.Delay`).

Re-export the same sentinel from `internal/engine` so callers can use `errors.Is` consistently, following the existing `ErrNodeFailed` pattern.

## Shared validator

Implement one core validator, conceptually:

```go
func ValidateBoundaryValue(v vm.Value, path string) error
```

The implementation should:

- reject `*vm.LazySeq` and `*vm.Delay` immediately, without consulting `IsRealized()`;
- recurse through let-go's known built-in immutable vectors, lists/sequences, sets, maps, sorted collections, and other supported immutable containers;
- inspect both map keys and values;
- use path segments that identify collection positions or keys;
- use non-realizing accessors for cons/list tails; never call an operation that may realize a lazy tail;
- avoid calling generic `Seq()` on arbitrary values, since that could execute code or realize laziness;
- treat metadata as opaque;
- treat mutable holders and boxed/opaque Go values as opaque;
- avoid mutation and avoid realization.

The implementation must enumerate and test the concrete let-go v1.13.0 immutable container types that are part of node values. If a built-in representation cannot be traversed without realization through the public API, it must be handled explicitly rather than traversed generically.

If the collection representation requires a type switch, use the public let-go concrete collection types rather than broad interfaces whose methods may execute arbitrary behavior. Add focused tests for direct, nested, map-key, and allowed opaque cases.

## API changes

Change `core.ExecContext.SetNodeData` from:

```go
SetNodeData(node *graph.Node, data *vm.PersistentMap)
```

to:

```go
SetNodeData(node *graph.Node, data *vm.PersistentMap) error
```

Update:

- the concrete engine execution context;
- `markingContext` and any other wrappers;
- core and engine test fakes;
- all callers to propagate or assert the error.

`markingContext.SetNodeData` must wrap a non-nil returned error with the existing VM-crossing error marker, just like the other error-returning context methods, so Go errors remain recoverable through let-go when called by a Go-registered VM function.

The concrete implementation must validate the data before changing `nodeState`. `recordNodeReturn` must propagate a `SetNodeData` failure. `RunNode` must validate the effective data snapshot it is about to expose to the VM, including data supplied by a custom `ExecContext` implementation. Existing VM error-unwrapping behavior must preserve `errors.Is(err, ErrDeferredBoundaryValue)` when an expired callback or `SetNodeData` failure reports the sentinel through let-go's error wrappers.

## Runtime refactor

Update `internal/core/runtime.go` as follows:

- remove the GLS import, context manager, and generated key;
- retain `sync/atomic` only for the per-load/per-node callback scope pointer;
- keep per-node child `vm.ExecContext` creation;
- keep the callback adapters for `map*`, `lazy-seq*`, `delay*`, and `transformer-seq*`, because they are still needed to bind callbacks created within the current node;
- retain an atomic callback scope that points to the active `*vm.ExecContext` only while the surrounding load/node call is active;
- clear the scope before cleanup returns, so deferred callbacks do not retain a stale execution context;
- change `deferredCallback` to use the active scoped context and return an error wrapping `ErrDeferredBoundaryValue` when the scope has expired;
- retain call-time dereferencing of `*vm.Var` callbacks through `ec.Deref`;
- retain wrapping of transformer-produced reducing functions with the same expiring scope;
- remove all fallback lookup through goroutine-local storage;
- simplify `invokeNode` to invoke directly under the child context.

With the boundary validator as the primary guard and the expiring scope as defense-in-depth, no GLS fallback is required.

## Test changes

Add tests for:

- direct `LazySeq` and `Delay` rejection;
- nested rejection in vectors, maps, sets, and map keys;
- path-rich errors and `errors.Is(err, core.ErrDeferredBoundaryValue)`;
- metadata and mutable/opaque holders remaining allowed;
- escaped callbacks from an opaque holder fail with `ErrDeferredBoundaryValue` after their scope expires;
- atomic graph commit: invalid nodes are not appended;
- atomic runtime-state update: invalid data leaves prior state unchanged;
- defensive `RunNode` validation for Go-created nodes;
- `SetNodeData` error propagation through engine wrappers and Go-registered operations.

Update existing lazy-binding tests:

- retain coverage for lazy values created and realized within a single node;
- change load-time lazy arguments and other cross-node lazy-value cases to expect `ErrDeferredBoundaryValue` at the earliest applicable boundary;
- retain concurrent dynamic-binding tests for valid in-node lazy work;
- remove expectations that GLS makes a load-time lazy value observe the later consumer context;
- add a regression test proving an escaped callback does not retain a completed node execution context and instead returns `ErrDeferredBoundaryValue`.

## Dependency and verification

After implementation:

- remove the direct GLS requirement and checksums from `go.mod`/`go.sum`;
- run `gofmt`/`cljfmt` as applicable and `go vet` or project-equivalent checks;
- run the complete Go test suite, including race-sensitive core/engine tests;
- grep the repository to verify no GLS imports or symbols remain;
- verify that all changed public/internal error and `SetNodeData` contracts are covered by tests.

## Review questions to resolve before implementation

- Confirm the exact set of let-go concrete immutable collection types that the validator must traverse in v1.13.0.
- Confirm the desired path formatting for map keys and collection indexes.
- Confirm whether all direct `RunNode` validation errors should use the same `node.args`/`node.data` path prefixes as commit-time validation.
