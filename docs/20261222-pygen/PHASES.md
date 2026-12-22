# Implementation phases

## Purpose and rules

This file turns `PLAN.md` (the milestone specification) into an ordered set of
implementable, independently testable phases.

- Each phase should represent a cohesive, independently testable unit of work.
- Once a phase is finished, it does not change.
- Progress is recorded separately in the append-only `DIARY.md`.
- Design decisions that stay in force across phases live in `DECISIONS.md`.

## Phase 1 — `internal/pygen`: full `let-go` port + extensions + tests

- Create `internal/pygen/{pygen.go,ast.lg,parser.lg,emit.lg,linker.lg,core.lg}`
  with `const NamespaceName = "ent.pygen"`, `InitErr()`, `Namespace()`,
  `OpName(*vm.Var)`, `TranspileOp(*vm.Var)`, and `TranspileForms(vm.Value)`.
- Port `omkamra.pygen` (`ast`, `parser`, `emit`, `linker`, `core`) faithfully,
  replacing JVM SHA-1 with `hash/sha1`, `clojure.string` with `string`, and var
  metadata lookup with the Go natives `var-ns*`, `var-name*`, `resolve-dep-var*`
  (D2).
- Support `^:private` metadata on `py/define` heads in all three positions.
- Add the five extensions: `//`/`update! //`, `py-bytes`, tuple unpacking
  targets, `[:from ...]` imports, and 0-arg `(return)`.
- Add `op-name`/`transpile-op` (pure per-call state, race-free).

Verified by `internal/pygen/pygen_test.go` and `internal/pygen/link_test.go`,
including real `python3` execution and `-race`.

## Phase 2 — `internal/graph`: node data & draft/append lifecycle

- Add `Data *vm.PersistentMap` to `graph.Node`, `graph.NewNode`, and
  `(*Graph).Append`.
- Implement `vm.Lookup`, `vm.KeywordLookup`, `vm.Keyed`, and `vm.Associative`
  on `nodeValue` (immutable copy-on-write, `(map? node) == false`).

Verified by `internal/graph/graph_test.go`.

## Phase 3 — `internal/core` & `internal/engine`: `defnode`, `py-rpc`, dispatch

- Add `HasPythonOp(name string) bool` to `core.ExecContext`,
  `markingContext`, `engine.execContext`, and `core_test.go`'s `fakeContext`.
- Add private primitives `make-node*`, `commit-node*`, `attach-node-run*`,
  `lookup-node-run*`, `has-python-op?*`.
- Add `defnode`, `py-rpc`, and `run-node :default` to `core.lg`; wire the `py`
  alias to `pygen.Namespace()` in `initCore`.

Verified by `internal/core/defnode_test.go` and the updated public/private var
tests.

## Phase 4 — Migrate `exec` to `internal/core/exec.lg` & retire `bootstrap.py`

- Express `exec` as `(py/define ^:private (exec-op command) ...)` + `defnode`
  + `py-rpc` in `internal/core/exec.lg`.
- Delete `internal/python/bootstrap.py`; remove `python.Bootstrap()`,
  `protocol.BootstrapRequest`/`BootstrapRequestID`, and the engine bootstrap
  round-trip.

Verified by the updated engine/local/python/protocol/core/load tests and the
`examples/exec.ent` end-to-end run.

## Phase 5 — Rewrite `qemu-vm` into `pygen` & delete `qemu_vm.py`

- Port every constant and function from `internal/core/qemu_vm.py` into
  `(py/define ^:private ...)` forms in `internal/core/qemu_vm.lg`.
- Rewrite `qemu-vm` with `defnode` + `py-rpc`; delete `qemu_vm.py` and its
  embed.

Verified by the adapted `internal/core/qemu_vm_test.go` (all QEMU operator unit
tests still pass against the transpiled Python).

## Phase 6 — `internal/load` user `.ent` support & end-to-end tests

- Pre-alias `py` → `pygen.Namespace()` and set `rt.CurrentNS` before
  `validateSyntax`.
- Add load tests for `py/define`/`::helper`/`defnode`/`py-rpc` and a leak test
  with `defnode` + `py/define`.
- Add end-to-end local execution of a user `.ent` file against real `python3`.
- Add a live QEMU test running a user `pygen` + `defnode` node over SSH.

Verified by `internal/load/load_test.go`, `internal/local/local_test.go`, and
the `qemu`-tagged `TestQemuUserPyNodeEndToEnd`.
