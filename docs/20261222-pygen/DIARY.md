# Implementation diary

## Purpose and rules

This file is an append-only log of completed work.

- Every entry must include a timestamp.
- Earlier entries must never be edited.
- Pending work is tracked in a single `HANDOFF` section at the end of the file,
  updated before every context flush so the implementing agent can pick up where
  it left off.

## 2026-12-22T13:09Z — pygen integration, defnode, and pure-Lisp target operators

Implemented the milestone; all six phases are complete.

Delivered:

- `internal/pygen`: a let-go port of `omkamra.pygen` (`ast.lg`, `parser.lg`,
  `emit.lg`, `linker.lg`, `core.lg`) with `InitErr`, `Namespace`, `OpName`,
  `TranspileOp`, and `TranspileForms`. Includes the five extensions
  (`//`/`update! //`, `py-bytes`, tuple unpacking targets, `[:from ...]`
  imports, bare `(return)`), metadata-aware `py/define`, and the three Go
  natives. The SHA-1 wire names match JVM `omkamra.pygen` exactly (verified
  against `sha1sum`).
- `internal/graph`: `Node.Data` plus `NewNode`/`Append`, and the
  `Lookup`/`KeywordLookup`/`Keyed`/`Associative` interfaces on `nodeValue`
  (immutable copy-on-write, `(map? node)` still false).
- `internal/core`: `make-node*`, `commit-node*`, `attach-node-run*`,
  `lookup-node-run*`, `has-python-op?*`; the `defnode` macro; `py-rpc`; the
  `run-node :default` method; and the `py` alias.
- `internal/core/exec.lg`: `exec` is now `(py/define ^:private (exec-op ...))`
  + `defnode` + `py-rpc`.
- `internal/core/qemu_vm.lg`: the entire 770-line `qemu_vm.py` is now pygen
  forms; `qemu_vm.py` is deleted.
- `internal/python/bootstrap.py` deleted; `stub.py` carries only the `eval`
  kernel; the engine has no bootstrap round-trip and starts request ids at 1.
- `internal/load`: `.ent` scripts get the `py` alias and `rt.CurrentNS` is set
  before `validateSyntax`.

Verification:

- `go test -count=1 ./...`, `go test -race ./...`, `go vet ./...`,
  `go vet -tags=qemu ./...`, and `gofmt -l .` are clean.
- `./ent examples/exec.ent` emits the same two JSONL records as before, with
  request ids `1` (install), `2`, `3`.
- A user `.ent` file with `py/define` + `::helper` + `defnode` + `py-rpc`
  executes correctly both in `internal/load`/`internal/local` tests and by hand
  via `./ent`.
- All QEMU operator unit tests pass against the transpiled `qemu-vm-op`.

Adaptations forced by the `let-go` reader and the pygen surface are recorded in
`DECISIONS.md` D5 (set literals via `hash-set`, `:floor-div`, `!=`, vectors for
multi-statement `if`, `if-else` cannot return a literal `nil`, no adjacent
string concatenation).

## 2026-12-22T13:20Z — Post-audit verification and fixes

Ran the full verification suite including live KVM QEMU tests
(`go test -v -count=1 -tags=qemu -run TestQemu .`: `TestQemuExecEndToEnd`,
`TestQemuIdempotentAndFailureCleanup`, and `TestQemuUserPyNodeEndToEnd` all
passed) and fixed three audit findings:

- `internal/graph/graph.go`: delegated `nodeValue.ValueAtOr` and
  `ValueAtKeywordOr` directly to `PersistentMap.ValueAtOr` /
  `ValueAtKeywordOr` so keys explicitly associated with `nil` return `nil`
  instead of falling back to the default (with regression coverage in
  `internal/graph/graph_test.go`).
- `internal/pygen/linker.lg`: added `py-function-from-var` so `op-name` and
  `link-op-var` reject `:pygen/kind :value` vars rather than installing a
  non-callable value into `OPERATORS` (with regression coverage in
  `internal/pygen/link_test.go`).
- `internal/pygen/pygen_test.go` & `link_test.go`: fixed the `"nul string"`
  test case to exercise `"\u0000"` and added `t.Cleanup(rt.RemoveNS)` to
  `compileNS`.

## HANDOFF

No pending work. All unit, race, vet, build, CLI, and live KVM QEMU
integration suites pass.
