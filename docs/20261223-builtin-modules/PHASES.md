# Phases

## Purpose

This file turns the milestone specification in `PLAN.md` into an ordered set of
independently testable implementation phases. Each phase should be completed
and verified as a self-contained unit; completed phases are not rewritten.

## Phase 1 — Builtin source registry and lazy builtin loading

- Add `internal/modules`, which embeds `qemu.ent` and exposes a source registry
  (`Lookup`, `IsBuiltin`, `Names`). It has no dependency on `internal/core` or
  `internal/load` and never compiles source at package initialization.
- Extend the controlled `require` path: the allowlist accepts registered builtin
  modules, and the active load context carries a `BuiltinLoader`.
- Add `requireBuiltinLocked` in `internal/load`: compile on first require, cache
  the namespace, track an in-progress stack for cycle detection, and remove any
  partial namespace on failure so a later require retries cleanly.
- Carry an `embedded` marker through nested load contexts; reject a
  filesystem-relative `require` from embedded source before it can resolve
  against the caller's `baseDir`.
- Share one namespace-preparation path between path modules and builtin modules.
- Tests: lazy initialization (eager builtins do not initialize QEMU), same
  baseline environment, idempotent requires, cycle detection, embedded-relative
  rejection, and `qemu.ent` compiling as an ordinary path module.

## Phase 2 — Move QEMU to `ent.modules.qemu/vm`

- Move `internal/core/qemu_vm.lg` to `internal/modules/qemu.ent`.
- Rename the public constructor to `vm`; keep every helper private and use a
  module-local `vm-` naming convention plus a local `vm-type-name`.
- Replace the internal `active-base-dir*` primitive with the standard `*file*`
  value; normalize it into `base_file` and derive the declaring directory in the
  Python path resolver.
- Stop compiling QEMU into `ent.core` at startup and remove `qemu-vm`.
- Tests: only `vm` is public, the old name is absent, validation/defaults are
  unchanged, and the constructor carries the caller's file into `base_file`.

## Phase 3 — Declarative target data

- Remove `register-target*`, `RegisterTarget`, `LookupTarget`, and the engine's
  target tables.
- Make targetability node data: a running `vm` node returns `{:type :ssh ...}`
  under `:target`; a non-running result `dissoc`s a stale target.
- Validate `:target` structurally (map with keyword `:type`) on every
  node-data write and at commit; validate type-specific fields when `(run ...)`
  consumes the descriptor, converting `:ssh` into the internal `Target`.
- Exclude child-produced `:target` from every upward child-context merge (SSH
  target subcontexts, parallel, and test-suite branches), preserving a parent's
  own controller-side target when one exists.
- Tests: writing/excluding targets, malformed/missing/unsupported failures,
  `run-targets*` extraction, and parallel/test-suite target isolation.

## Phase 4 — Migration and verification

- Migrate `examples/qemu_exec.ent` and every `tests/integration/*.ent` fixture to
  `(require '[ent.modules.qemu :as qemu])` and `qemu/vm`.
- Update repository-owned tests and comments that referred to `qemu-vm` or its
  old namespace.
- Run `gofmt`, `go vet`, `go test ./...`, `go test -race` on the affected
  packages, `make test-ent-fast`, and `make test-ent-integration`.

## Status

- Phase 1: finished
- Phase 2: finished
- Phase 3: finished
- Phase 4: finished
