# Implementation phases

## Purpose and rules

This file turns `PLAN.md` (the milestone specification) into an ordered set of
implementable, independently testable phases.

- Each phase should represent a cohesive, independently testable unit of work.
- Once a phase is finished, it does not change.
- Progress is recorded separately in the append-only `DIARY.md`.
- Design decisions that stay in force across phases live in `DECISIONS.md`.

## Phase 1 — Bind `*ctx*` for every node run

Make the active execution context implicitly available to node `run` code.

- Add the private `(def ^:private ^:dynamic *ctx* nil)` to `core.lg`.
- Add `ctxVar()` and push the wrapped context onto the per-invocation child
  `vm.ExecContext` in `invokeNode`, popping it on return.
- Fail node invocation loudly when the var is missing rather than running
  without a binding.
- Tests: concurrent invocations see their own context; nested execution restores
  the outer binding.

## Phase 2 — `node-status` / `node-result` over a shared primitive

Expose the convenience surface with the documented validation semantics.

- Add the private `node-field*` primitive (helper name, ctx, node, keyword) as
  the single lookup and validation path.
- Add public `.lg` wrappers `node-status` and `node-result` that pass `*ctx*`.
- Context is validated before the node; an inactive context wins. Missing
  fields return `nil`; runtime data wins over prepared data.
- Leave `resolve-node` and the immutable graph model unchanged.
- Tests: active-context reads, inactive-context errors, invalid-argument errors,
  missing-field `nil`, prepared-data fallback, visibility rules.

## Phase 3 — Fixtures, end-to-end coverage, and verification

- Rewrite `resolve-node` status/result conveniences in `tests/fast` and
  `tests/integration` to use the helpers, retaining general `resolve-node`
  coverage where a whole snapshot is wanted.
- Add engine end-to-end tests running real local sessions.
- Run `gofmt -l .`, `go vet ./...`, `go test -count=1 ./...`, `go test -race
  ./...`, `make build`, and the fast Ent suite.

## Phase 4 — `node-result` convenience arities

Extend `node-result` beyond the whole-`:result` accessor, per the reviewed plan
update.

- Add the two- and three-argument arities: a vector second argument selects
  `get-in` path semantics, any other second argument selects direct `get`, and
  the third argument supplies the not-found value.
- Keep `node-status` and the one-argument `node-result` unchanged.
- Tests: direct-key, vector-path, key default, path default, missing value, and
  the list/non-vector direct-`get` rule, plus end-to-end coverage through real
  local execution.
- Rewrite the fast and integration fixtures to the direct-key form where it
  improves the expression.

## Status

- Phase 1: finished
- Phase 2: finished
- Phase 3: finished
- Phase 4: finished
