# Decisions

## Purpose

This file records the design decisions that shape the implementation across
phases. Decisions remain in force until explicitly superseded; superseded
decisions are retained and linked to their replacements.

## D1 — Components coerce to component graphs

Every graph-taking position coerces each value to a *component graph*:

- an `ent.node` becomes a single-node graph;
- an `ent.graph` is used as-is;
- a sequential vector concatenates the coerced elements;
- a string loads the `.ent` file relative to the current load's base directory
  and yields a single-node graph containing a synthetic file-composition node;
- an empty graph is a no-op.

`graph` composes component graphs sequentially and swallows a single-child
component; `parallel` composes them concurrently. A composition node stores its
child component graphs as args and its flattened child nodes as `:children`
(ordered) and `:nodes` (named). This keeps the engine's existing
sub-graph execution surface (`RunSubGraph`, `RunParallel`) and avoids re-parenting
nodes.

## D2 — File composition is a node, not a bare graph

A `.ent` path becomes a synthetic file-composition node whose name defaults to
the basename without `.ent` and whose `:children`/`:nodes` expose the loaded
file's nodes. `named` may override the name. Two file nodes with the same
effective name in one parent are rejected. This gives `test-suite` a stable
per-case identity.

## D3 — `import` is removed

The public `import` function is deleted from `ent.core`. Path strings in
graph-taking positions replace it. Recursive loading keeps the existing import
stack (cycle + namespace-collision detection).

## D4 — Node status is separate from result

Every node's runtime snapshot carries a reserved `:status` (`:ok`/`:failed`,
defaulting to `:ok`) and a `:result` body. Ordinary execution promotes a
domain `:status :failed` to a `NodeStatusFailed` error wrapped with
`ErrNodeFailed`; permissive execution (`test-suite`) reports it without
aborting. Transport/protocol/operator errors are reported with a
`NodeExecutionError` envelope and returned unwrapped so `main` prints them.

## D5 — Reporter is a structured, post-execution contract

`Reporter` has a single `NodeOutcome(node, NodeOutcome)` event and `WithTarget`.
`NodeOutcome` is `{Status, Result, Error}` with `NodeError{Type, Message,
Details}`. Raw executor responses never cross the reporter boundary. The JSONL
reporter projects Ent values to JSON (keyword keys and statuses become strings).

## D6 — Decoded results use keyword keys

`protocol.DecodeValue` decodes JSON objects to persistent maps with keyword
keys, so results read uniformly as `(get result :stdout)`.

## D7 — Errors and statuses

`ErrNodeFailed` means "a node outcome was already reported; exit nonzero
quietly". Promoted domain failures wrap both `ErrNodeFailed` and
`*core.NodeStatusFailed`. Execution errors are returned unwrapped. `ErrTestFailed`
means "suite summary already reported; exit nonzero quietly".
