# Implementation diary

## Purpose and rules

This file is an append-only log of completed work.

- Every entry must include a timestamp.
- Earlier entries must never be edited.
- Pending work is tracked in a single `HANDOFF` section at the end of the file,
  updated before every context flush so the implementing agent can pick up where
  it left off.

## 2026-12-22T09:48Z — Var node ops and `run-node` multimethod dispatch

Implemented the milestone; all six phases are complete.

Delivered:

- `internal/graph`: `Node.Op` is now `*vm.Var`; the opaque `ent.node` wrapper
  moved here as `WrapNode`/`UnwrapNode` with unchanged value semantics.
- `internal/core` (new): embeds `core.lg`, initializes `ent.core` eagerly in
  `init()` (saving/restoring `rt.CurrentNS`), and registers the private
  `add-node*`, `node-op*`, `node-args*`, and `rpc*` primitives plus the private
  `run-node` multimethod whose `exec` arm calls `rpc*`. Exposes `Namespace`,
  `ExecVar`, `InitErr`, `WithActiveGraph`, `RPCContext`, `UnwrapContext`,
  `RunNode`, `RegisterMethod`, and `RemoveMethod`. Only `exec` is public.
- `internal/protocol`: `NodeRequest(requestID, node, op, args...)`; the JSONL
  wire format is unchanged.
- `internal/engine`: `Execute` dispatches every node through `core.RunNode`
  via an `execContext` implementing `core.RPCContext`, preserving
  `errors.Is(ErrNodeFailed)` and `Reporter`/transport errors.
- `internal/load`: drops its own core ownership (`core.lg`, `initEntCore`,
  `activeGraph`, `addNode`, `argType`, node value type) and delegates to
  `internal/core` and `internal/graph`.

Verification:

- `go test -count=1 ./...`, `go test -race ./...`, isolated
  `go test -count=1 -run TestNamespacesDoNotLeak ./internal/load`,
  `go vet ./...`, `gofmt -l .`, and `make build` are all clean.
- `./ent examples/exec.ent` emits the same two JSONL records (`id 1` unnamed
  `["exec","date"]`, `id 2` named `date2` `["exec",["date","+%Y%m%d-%H%M%S"]]`)
  and exits 0.

## 2026-12-22T09:55Z — Preserve RPC errors for Go-registered `run-node` methods

Addressed a post-implementation audit finding in `internal/core`:

- Wrapped `ctx` inside `wrapContext` with `markingContext` so Go-defined `vm.Fn`
  methods calling `ctx.RPC(...)` directly after `core.UnwrapContext` also wrap
  errors in `*rpcError` and normalize `(nil, nil)` returns—preserving
  `errors.Is(err, engine.ErrNodeFailed)` and `Reporter` errors across both Lisp
  `rpc*` and Go-native `run-node` arms.
- Deduplicated `runNodeMultiFn` to delegate to `runNodeVar`.
- Added regression tests in `internal/core/core_test.go` and
  `internal/engine/engine_test.go` covering failing RPCs and `(nil, nil)`
  returns from Go-registered `run-node` methods.

Verification:

- `go test -count=1 ./...`, `go test -race ./...`, `go vet ./...`,
  `gofmt -l .`, `make build`, and `./ent examples/exec.ent` all pass cleanly.

## HANDOFF

- Deferred (out of scope, per `PLAN.md`): exposing node-definition APIs to
  `.ent` files, structured execution results, additional operators
  (`read`, `write`, `debug`, `qemu-vm`), multi-level `ent.scripts.DIR.NAME`
  namespaces/imports, and hardening against qualified registry escapes.
- Manual `ent -h <host> examples/exec.ent` against a real SSH target was not
  available in the sandbox.
