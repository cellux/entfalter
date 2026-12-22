# Implementation diary

## Purpose and rules

This file is an append-only log of completed work.

- Every entry must include a timestamp.
- Earlier entries must never be edited.
- Pending work is tracked in a single `HANDOFF` section at the end of the file,
  updated before every context flush so the implementing agent can pick up where
  it left off.

## 2026-12-22 — Vertical slice implemented

Implemented the whole PLAN.md slice in one pass:

- `internal/graph`: opaque `ent.graph` value (`WrapGraph`/`UnwrapGraph`), symmetric
  with `ent.node`.
- `internal/protocol`: generic `Response.Result map[string]any`, `ResponseStatus`,
  `DecodeValue`, `EvalRequest` (with `BootstrapRequest` layered on it).
- `internal/core`: `Target`, `ExecContext`, `RunNode(ctx ExecContext, …)`, a
  `markingContext` that marks every error-returning method, load context
  (`WithLoadContext`/`WithNestedLoadContext`/`FileLoader`), the new private
  primitives (`active-base-dir*`, `with-graph*`, `import-file*`, `with-cleanup*`,
  `ensure-python-op*`, `register-target*`, `run-targets*`, `run-with-cleanup*`,
  `graph?*`, `node?*`), `ErrNodeFailed`, and the `qemu_vm.lg`/`qemu_vm.py`
  embedded node (compiled into `ent.core`).
- `internal/engine`: lazy open+bootstrap, `EnsurePythonOp`, `RunSubGraph`,
  target registry, `RunOnTarget` with the `openTargetSession` seam, and the
  `Reporter.NodeResult`/`Reporter.WithTarget` target attribution.
- `internal/load`: `File`/`Source` with import stack, cycle detection, active
  namespace-collision detection; `import` removed from `excludedCoreNames`;
  `(graph …)`, `(import …)`, `(with-cleanup …)`, `(run …)` available via `core.lg`.
- `internal/remote`: `SSHOptions` + `StartWithOptions` (plain `Start` unchanged).
- `examples/qemu_exec.ent`, `make test-qemu`, `/.cache/` in `.gitignore`,
  `qemu_integration_test.go` gated behind `//go:build qemu`.

Verification run in this environment (no qemu/xorriso/KVM installed):

- `gofmt -l .`, `go vet ./...`, `go vet -tags=qemu ./...`, `make build` clean.
- `go test -count=1 ./...` and `go test -race -count=1 ./...` pass, including the
  Python unit tests for `qemu_vm.py` (download/cache/error cleanup, local path,
  seed ISO + `#cloud-config`, QEMU argv, boot-failure rollback, idempotent
  running/stopped/absent via mock command shims).
- `./ent examples/exec.ent` still emits exactly the two JSONL lines and exits 0.

## 2026-12-22 — Seed ISO without external tools (D1)

The sandbox gained `qemu-system-x86_64`, `qemu-img`, and a working `/dev/kvm`,
but still had no `xorriso`/`genisoimage`/`mkisofs` and no way to install one.
Rather than require an external ISO tool, `qemu_vm.py` now prefers an installed
tool when present and otherwise falls back to a small standard-library
ISO 9660 + Joliet writer that produces the same `cidata` seed volume. See D1 in
`DECISIONS.md`.

- `_find_iso_tool` now returns `None` instead of raising.
- Added `_build_seed_iso` (+ helpers) and wired the fallback into `_ensure_seed`.
- Added `TestQemuVMBuiltinSeedISO`, `TestQemuVMExternalISOToolArgs`, and an
  independent ISO parser that checks the label, Joliet names, and file contents;
  the boot-failure test now validates the generated seed ISO too.
- Verified locally: `file(1)` reports `ISO 9660 CD-ROM filesystem data
  'cidata'`, and the independent parser reads `user-data`/`meta-data` back
  exactly. Full `go test`/`-race` still pass.

## 2026-12-22 — Live QEMU/KVM integration tests pass

The sandbox now has `qemu-system-x86_64` 10.0.13 and a working `/dev/kvm`, so
the `//go:build qemu` tests were actually executed:

- `TestQemuExecEndToEnd` PASS (12.7s) and
  `TestQemuIdempotentAndFailureCleanup` PASS (13.0s); full
  `go test -count=1 -tags=qemu ./...` exits 0.
- This is the first real exercise of the built-in ISO writer under cloud-init:
  the Debian 13 genericcloud image booted, cloud-init accepted the `cidata`
  seed, the `ent` user came up with the generated key, and
  `examples/qemu_exec.ent` ran `exec.ent` over SSH with target-attributed JSONL
  before tearing the VM down.
- No leftover QEMU processes; `.cache/vms` is empty; the 327 MiB image is cached
  in `.cache/images` (gitignored).

## 2026-12-22T12:17Z — Post-implementation audit fixes

Addressed four findings from the verification pass:

- Fixed `waitProcessGone` in `internal/core/qemu_vm_test.go` to check
  `/proc/<pid>/stat` and treat Linux zombie (`Z`) state as exited, fixing
  `TestQemuVMIdempotentRunningAndAbsent` in PID-namespace sandboxes where PID 1
  does not immediately reap orphaned children.
- Passed `-F /dev/null` in `internal/core/qemu_vm.py` (`_ssh_args`) and added
  `IgnoreConfig bool` (`-F /dev/null`) to `remote.SSHOptions` (enabled in
  `engine.defaultOpenTargetSession`, leaving `ent -h <host>`'s `remote.Start`
  unchanged), preventing host `/etc/ssh/ssh_config.d/*` permissions or user
  `~/.ssh/config` rules from breaking managed VM SSH connections.
- Updated `_wait_ssh` in `internal/core/qemu_vm.py` to record and surface the
  last SSH error alongside `qemu.log` on timeout.
- Added `TestQemuVMStoppedAndRestart` in `internal/core/qemu_vm_test.go`
  covering `:stopped`, idempotent second `:stopped`, and `:running` restart
  reusing disk/key/port.

Verification:

- `go test -count=1 ./...`, `go test -race ./...`, isolated
  `TestNamespacesDoNotLeak`, `go vet ./...`, `go vet -tags=qemu ./...`,
  `gofmt -l .`, `make build`, and `./ent examples/exec.ent` all pass cleanly.
- Live QEMU/KVM integration tests pass inside this sandbox:
  `TestQemuExecEndToEnd` PASS (12.84s),
  `TestQemuIdempotentAndFailureCleanup` PASS (13.23s).

## HANDOFF

- No pending work. The milestone's acceptance criteria are met, including
  `make test-qemu` on this host.
