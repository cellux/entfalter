# Implementation diary

## Purpose and rules

This file is an append-only log of completed work.

- Every entry must include a timestamp.
- Earlier entries must never be edited.
- Pending work is tracked in a single `HANDOFF` section at the end of the file,
  updated before every context flush so the implementing agent can pick up where
  it left off.

## 2026-12-22T09:00Z — Generic nodes, ent.scripts namespaces, Reporter

Implemented the milestone; all six phases are complete.

Delivered:

- `internal/engine`: `Reporter` interface, `NewJSONLReporter`,
  `DefaultReporter`, and the `defaultOutput` seam; `Run`/`Execute` take a
  reporter, fall back on nil, report each validated node response, abort on a
  reporter error, and keep the bootstrap ack internal. `main.go` wires
  `engine.DefaultReporter()`.
- `internal/graph`: `Node{ID, Name, Op, Args []vm.Value}` and
  `Add(op, args...)`; the `exec`-specific `Command` types are gone.
- `internal/protocol`: `NodeRequest(requestID, node)` with the explicit
  let-go `vm` type switch, non-finite float and non-string map-key rejection,
  lazy-realization panic recovery, and `[]` for empty collections.
- `internal/load`: `ent.scripts.<NAME>` derivation/validation from the
  filename, fresh-and-removed script namespaces with `rt.CurrentNS`
  save/restore, eager `ent.core` created in `init()` from embedded `core.lg`,
  the private mutex-guarded `add-node*` primitive, and `exec` implemented in
  Lisp. The old Go argument-validation helpers were removed.
- Tests migrated/expanded across graph, protocol, engine, local, python, and
  load.

Verification:

- `go test -count=1 ./...`, `go test -race ./...`, `go vet ./...`, and
  `gofmt -l .` are clean; `make build` succeeds.
- `./ent examples/exec.ent` emits the same two JSONL records (`id 1` unnamed
  `["exec","date"]`, `id 2` named `date2` `["exec",["date","+%Y%m%d-%H%M%S"]]`)
  and exits 0.
- Invalid filename, invalid `exec` argument, duplicate node names, and an
  attempt to call `add-node*` all exit 1 with stderr-only output.

## 2026-12-22T09:05Z — Restored prior `internal/load` audit fixes

Restored four regressions in `internal/load/load.go` and
`internal/load/load_test.go` that had been overwritten during the rewrite
(originally captured in `docs/20261222-let-go/DECISIONS.md` D12–D14):

- Replaced `compiler.ReadAllDataString` with `validateSyntax` (`NewLispReader`
  code semantics) so `#{(exec "x") (exec "x")}` succeeds while unclosed forms,
  dangling discards, and stray delimiters fail with `filename`.
- Restored the outer `defer` ahead of `vm.RecoverPanic(&err)` so recovered
  panics always return a `nil` graph and a filename-bearing error.
- Restored the 10 concurrency, blocking, and global-mutation exclusions in
  `excludedCoreNames` (`go*`, `go-loop`, `future*`, `pmap`, `pmapv`, `send`,
  `send-off`, `sleep`, `with-redefs`, `with-redefs-fn`).
- Restored regression tests in `internal/load/load_test.go`
  (`#{(exec "s") (exec "s")}`, `TestExecAtomicValidationOnCaughtError`,
  `TestCurrentNSRestored`, unbound-symbol check in
  `TestNamespaceIsolationBetweenLoads`, extra EOF/delimiter cases, and full
  excluded-form coverage).

Verification:

- `go test -count=1 ./...`, `go test -race ./...`, isolated
  `go test -count=1 -run TestNamespacesDoNotLeak ./internal/load`,
  `go vet ./...`, `gofmt -l .`, `make build`, and `./ent examples/exec.ent`
  all pass cleanly.

## HANDOFF

- Deferred (out of scope, per `PLAN.md`): multi-level `ent.scripts.DIR.NAME`
  namespaces, relative imports, user-defined node types, additional `Reporter`
  methods/implementations, new operators/facts/DAGs, and hardening against
  qualified registry escapes into `ent.core` or let-go system namespaces.
- Note: `(def exec (exec "date"))` now fails cleanly because the local var
  shadows the `:refer :all` `exec` before its RHS runs (standard Clojure
  semantics); `(let [n (exec "date")] (def exec n))` remains valid and names
  the node `exec`.
- Manual `ent -h <host> examples/exec.ent` against a real SSH target was not
  available in the sandbox.
