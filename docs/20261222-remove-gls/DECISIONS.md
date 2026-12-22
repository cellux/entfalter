# Decisions

This file records durable design decisions that shape multiple implementation phases. Decisions remain in force until explicitly superseded; superseded decisions are retained and linked to the decision that replaces it.

## D1: Boundary validator lives in `internal/core`

`ErrDeferredBoundaryValue` and `ValidateBoundaryValue` live in `internal/core`, not `internal/graph`. The package DAG is `core -> graph`, so `graph.AppendWithData` cannot import the core sentinel without a cycle. Commit-time validation therefore happens in the core primitives that own the append (`addNode`, `commitNode`, `parallelNode`) immediately before `Graph.Add`/`Graph.AppendWithData`, and `RunNode` re-validates as the defensive Go-API guard. `internal/engine` re-exports the sentinel exactly like `ErrNodeFailed`.

## D2: Traversal is an explicit let-go v1.13.0 type switch

The validator never calls generic `vm.Seq()`/`First()` on arbitrary values. It type-switches on the concrete built-in immutable containers and uses non-realizing accessors:

- Vectors: `vm.ArrayVector`, `vm.PersistentVector`, `*vm.PersistentVector` via `RawCount`/`Nth`.
- Lists/seq views: `*vm.List`, `*vm.Cons`, `*vm.ArrayVectorSeq`, `*vm.PersistentVectorSeq`, `*vm.ChunkedCons`, `*vm.TypedArraySeq` via `First`/`More` (never `Next`).
- Maps: `vm.Map`, `*vm.PersistentMap`, `*vm.SortedMap`, plus already-built `vm.MapEntry`/`*vm.MapSeq`/`*vm.SortedMapSeq`; keys and values are both validated.
- Sets: `vm.Set`, `*vm.PersistentSet`, `*vm.SortedSet`, plus `*vm.SetSeq`/`*vm.SortedSetSeq`.
- Queues: `*vm.PersistentQueue`.

`*vm.LazySeq` and `*vm.Delay` are rejected at any position, realized or not, without consulting `IsRealized`. Ranges, `Repeat`, `Iterate`, and every other seq type that would execute user code or cannot be traversed to a finite end are treated as opaque, matching the milestone's "opaque values remain allowed" rule.

## D3: Path formatting

Positional segments use `[i]`; map segments use the key rendered as a bracket suffix: `["string"]`, `[:keyword]`, `[symbol]`, or `[<type>]` for any other key. Root prefixes are `node.args[i]` and `node.data`. Errors read `deferred value cannot cross node boundary: node.data["k"] is *vm.LazySeq`.

## D4: Escaped callbacks fail deterministically without GLS

`runtime.go` keeps one atomic callback-scope pointer per load/node invocation. The scope points at the active `*vm.ExecContext` only while that invocation is live; cleanup stores nil before returning. `deferredCallback` uses that scoped context and returns an error wrapping `ErrDeferredBoundaryValue` when the scope has expired. All goroutine-local (GLS) fallback lookup is removed.

## D5: `SetNodeData` returns an error

The `ExecContext.SetNodeData` contract becomes error-returning so validation failures surface instead of silently corrupting runtime state. `markingContext.SetNodeData` wraps non-nil errors with `*rpcError` like every other error-returning method, preserving `errors.Is` through the VM. The concrete engine implementation validates before mutating `nodeState`.
