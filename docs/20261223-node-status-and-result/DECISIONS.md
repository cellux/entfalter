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

## D1 — Bind `*ctx*` on the per-invocation child `ExecContext`

The binding is pushed onto the same child `vm.ExecContext` that `RunNode`
creates for the call, immediately before `ec.Invoke`, and popped in a `defer`.
It is never pushed on `RootExecContext` or a process-global store, so parallel
branches and concurrent runs keep distinct bindings, and a nested `RunNode`
(which opens its own child of root) cannot disturb the outer binding.

## D2 — A private `node-field*` primitive plus thin `.lg` wrappers

`node-status` and `node-result` are small public `.lg` functions that deref
`*ctx*` and forward to one private Go primitive `node-field*`. Sharing the
primitive keeps the two helpers' validation and lookup semantics from
diverging, and keeps the active-context read out of user-visible code.
`node-field*` stays private and is not referable from `.ent` files.

## D3 — Context validated before the node; missing fields resolve to `nil`

`node-field*` unwraps the active context before the node, so calling a helper
with no active execution context reports the missing context even when the node
argument is also invalid. With a live context, a non-`ent.node` argument reports
the helper name, the received type, and the expected `ent.node`; a field absent
from the effective snapshot yields `nil` rather than an error.

## D4 — Effective-snapshot precedence is shared with `resolve-node`

The lookup reads runtime data from `ctx.LookupNodeData(node)` first and falls
back to the node's load-time `Data`, matching `resolve-node`'s prepared-data
fallback. The primitive never mutates the node or its `Data` map, and
`resolve-node` itself is unchanged.

## D5 — `node-result` path mode is selected by `vector?`

The two- and three-argument `node-result` arities dispatch on the second
argument: a vector selects `get-in` path semantics, and *any* other value
(including lists and other sequential collections) selects direct `get`
semantics. This keeps the convenience arities a thin mirror of `get`/`get-in`
and avoids silently reinterpreting arbitrary sequential data as a path. The
arities reuse the one-argument `node-result`, so `node-field*` and the context
validation stay in one place.
