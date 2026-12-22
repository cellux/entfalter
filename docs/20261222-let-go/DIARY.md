# Implementation diary

## Purpose and rules

This file is an append-only log of completed work.

- Every entry must include a timestamp.
- Earlier entries must never be edited.
- Pending work is tracked in a single `HANDOFF` section at the end of the file,
  updated before every context flush so the implementing agent can pick up where
  it left off.

## 2026-12-22T07:17Z — let-go frontend implemented

Replaced the Starlark frontend with `github.com/nooga/let-go v1.13.0`; all seven
phases are complete.

Delivered:

- `internal/load` rewritten on let-go: fresh restricted namespace per load
  (core + baselines referred, excluded names unmapped), arity-1 native `exec`,
  opaque `*nodeValue`, and naming from final non-private bound vars (D2–D6,
  D9, D11).
- Incomplete-input detection via `compiler.ReadAllDataString`, filename-bearing
  errors, panic recovery, package-mutex serialization, deterministic namespace
  cleanup, and `*out*` redirection to `io.Discard` (D4, D7, D8, D10).
- `internal/load/load_test.go` replaced with the plan's full test matrix:
  command shapes, all supported sequential collections, control-flow creation
  order, node-value identity/truthiness/hashability, naming edge cases,
  invalid-argument tables (including records and mid-sequence lazy failures),
  empty/comment-only files, syntax/runtime errors, hermeticity, stdout capture
  via a child process, namespace isolation/leak checks, concurrency, and the
  example file.
- `examples/exec.ent` migrated to Lisp; `main.go` and `internal/graph/graph.go`
  wording updated; `go.mod`/`go.sum` pivoted to let-go with `go 1.27`.

Verification:

- `go test ./...`, `go test -race ./...`, `go vet ./...`, and `gofmt -l .` are
  clean; `make build` succeeds.
- `./ent examples/exec.ent` emitted two JSONL node records, the second named
  `date2`, and exited 0.
- `./ent` with an unclosed form and with a duplicate-name binding exited 1,
  wrote only to stderr, and emitted nothing on stdout.

## 2026-12-22T08:18Z — Review fixes for `internal/load`

Addressed all findings from the post-implementation audit (`DECISIONS.md`
D12–D14):

- Replaced `compiler.ReadAllDataString` pre-validation with `validateSyntax`
  using `compiler.NewLispReader` (code semantics) so valid code literals like
  `#{(exec "x") (exec "x")}` succeed while unclosed forms and stray delimiters
  fail with `filename` attached (D13).
- Added an outer `defer` ahead of `vm.RecoverPanic(&err)` so recovered panics
  always return a `nil` graph and a filename-bearing error (D14).
- Saved and restored `rt.CurrentNS` around evaluation so deleted temporary
  namespaces and their graphs are not retained globally (D14).
- Expanded `excludedCoreNames` to also unmap `go*`, `go-loop`, `future*`,
  `pmap`, `pmapv`, `send`, `send-off`, `sleep`, `with-redefs`, and
  `with-redefs-fn` (D12).
- Expanded `internal/load/load_test.go` to cover `#{(exec "x") (exec "x")}`,
  caught-error atomic `exec` validation, extra delimiter/EOF cases, all newly
  excluded core forms plus `go`/`read`/`the-ns`, unbound-symbol isolation
  between loads, and `rt.CurrentNS` restoration.

Verification:

- `go test -v ./internal/load`, `go test -race ./...`, `go vet ./...`,
  `gofmt -l .`, `make build`, and `./ent examples/exec.ent` all pass cleanly.

## HANDOFF

- Deferred (out of scope, per `PLAN.md`): qualified registry escapes such as
  `(io/slurp ...)` and `(core/println ...)`; these remain reachable and are
  recorded in `DECISIONS.md` D4.
- Deferred: fact nodes, explicit dependencies/DAGs, parallel execution,
  debug/log nodes, multi-file imports, Docker/QEMU executors, and Python
  bootstrap operators.
- Manual `ent -h <host> examples/exec.ent` against a real SSH target was not
  available in the sandbox.
