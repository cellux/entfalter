# Diary

## Purpose

This file is an append-only log of completed implementation work. Every entry
will include a timestamp. Pending work will be tracked in a single `HANDOFF`
section at the end of the file, which is updated before each context flush.

## 2026-12-23T13:52Z — Milestone implemented

Completed all four phases of `PLAN.md`.

- Added `internal/modules` (source-only registry, embedded
  `internal/modules/qemu.ent`) and removed QEMU compilation from `ent.core`
  startup.
- Extended the controlled `require` path with a `BuiltinLoader` on the active
  load state, lazy cached initialization, a separate in-progress stack for cycle
  detection, atomic cleanup on failure, and an `embedded` marker that rejects
  filesystem-relative requires from builtin source.
- Moved the QEMU source to `internal/modules/qemu.ent`: public `vm`, private
  `vm-`-prefixed helpers, a local `vm-type-name`, and `*file*`-based path
  resolution normalized into `base_file`.
- Removed `register-target*`/`RegisterTarget`/`LookupTarget` and the engine
  target tables. Targetability is now declarative `:target` node data, with
  structural validation at write time and type validation in `run-targets*`.
  Child-produced `:target` is stripped from every upward child-context merge.
- Migrated `examples/qemu_exec.ent` and all `tests/integration/*.ent` fixtures to
  `(require '[ent.modules.qemu :as qemu])` and `qemu/vm`.

Verification:

- `gofmt`, `go vet ./...`, `go test ./...` all green.
- `go test -race ./internal/load ./internal/engine ./internal/core` green.
- `./ent tests/fast/main.ent` green.
- `./ent tests/integration/main.ent` green: all four QEMU suites pass end to end
  on KVM with the cached cloud image, including target runs, idempotency,
  parallel targets, and a user Python node on a target.

New/updated tests cover lazy initialization, idempotent requires, builtin cycle
detection, embedded-relative-require rejection, `qemu.ent` as a path module,
`vm` as the only public constructor, declarative target write/extract/validate
behavior, stale-target removal, and target exclusion from child merges.

## HANDOFF

None. The milestone is complete.
