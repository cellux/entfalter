# Diary

## Purpose

This file is an append-only, timestamped log of completed implementation work.
Earlier entries must never be edited. Pending work is tracked in a single
`HANDOFF` section at the end.

## 2026-12-23 — Phase 1: node framework status and result body

- Added `core.NodeStatusFailed` and `core.ErrTestFailed`.
- Replaced the engine `Reporter` interface: one post-execution `NodeOutcome`
  event (`NodeOutcome{Status, Result, Error}`, `NodeError{Type, Message,
  Details}`) plus `WithTarget`. Removed the raw-response `NodeResponse` and the
  `NodeResult` controller record.
- Added `engine.execNode`: runs a node, reads its reserved `:status`/`:result`,
  reports exactly one outcome, promotes a domain failure to `NodeStatusFailed`
  wrapped with `ErrNodeFailed`, and returns execution errors unwrapped.
- Added `engine.ProjectValue`: keyword keys/values become strings for JSONL.
- `protocol.DecodeValue` now decodes JSON objects with keyword keys.
- `exec` sets `:status :failed` on a nonzero process status; `qemu-vm` reads
  `:state` with a keyword; `run` stores its result on `:result`; `register-target*`
  accepts keyword or string keys.
- `main` stays quiet for `ErrNodeFailed` and `ErrTestFailed`.
- All packages green: `go test ./...`.

## 2026-12-23 — Phase 2: uniform graph composition

- Removed the public `import` surface and the `with-graph*`/`import-file*`/
  `parallel-branch*`/`parallel-node*` primitives.
- Added `internal/core/composition.go`: component coercion (node/graph/vector/
  path/empty), synthetic `graph`/`parallel`/`file-node` composition nodes with
  `:nodes`/`:children`, `compose-graph*`/`compose-parallel*`/
  `compose-test-suite*`, `coerce-component*`/`coerce-node*`, and the branch/
  parallel/suite run primitives.
- `graph` composes sequentially (single child collapses, empty is a no-op,
  `{:continue-on-error true}` aggregates); `parallel` composes concurrently and
  is appended like a node constructor; a path becomes a synthetic file node
  named by its basename; `with-cleanup`/`run`/`named` share the coercion.
- Added `graph.NewWithNodes`/`AppendNodes` for component graphs.
- Updated examples and the loader tests to path-valued components; added
  `import` to `excludedCoreNames`.

## 2026-12-23 — Phase 3: check and test-suite

- `check-node` + `check` macro evaluate the captured expression at run time and
  set `:status`/`:result` without aborting under a suite.
- `test-suite` runs cases concurrently in permissive mode via
  `engine.RunTestSuite`, which reuses the parallel isolation/ordering/cleanup
  machinery; every case is collected for checks, a vacuous case is a failure,
  and the aggregate is deterministic.
- `RunOnTarget` now merges target-run node snapshots so a downstream check can
  resolve a node executed on the VM.
- `engine.execNode` returns `ErrTestFailed` for a failed suite node after
  reporting the summary; `main` exits nonzero without duplicate stderr.

## 2026-12-23 — Phase 4: suites, Makefile, migration

- Added `tests/fast/{main,exec,python-node}.ent` and
  `tests/integration/{main,qemu-exec,qemu-python-node,qemu-idempotent,qemu-parallel}.ent`.
- Makefile: `make test-ent-fast`, `make test-ent-integration`, and a plain
  `make test`; removed the now-redundant `test-qemu` Go target.
- Removed `qemu_integration_test.go` and the five duplicated local black-box
  tests; documented migrated/retained Go tests in `MIGRATION.md`.

## Verification

- `go test ./...` green.
- `make test-ent-fast` exits 0.
- `make test-ent-integration` ran all four QEMU cases against real KVM VMs and
  exited 0 (target exec, target Python node, idempotent reuse + nonzero
  command + cleanup, and parallel two-VM).

## HANDOFF

- All four phases of `PLAN.md` are implemented and verified. No pending work.
- Deferred by the plan and untouched: automatic retry policy, map-based naming
  shorthand, custom CLI reporter selection, dynamic test discovery, and richer
  assertion syntax.
