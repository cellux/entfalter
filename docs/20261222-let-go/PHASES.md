# Implementation phases

## Purpose and rules

This file turns `PLAN.md` (the milestone specification) into an ordered set of
implementable, independently testable phases.

- Each phase should represent a cohesive, independently testable unit of work.
- Once a phase is finished, it does not change.
- Progress is recorded separately in the append-only `DIARY.md`.
- Design decisions that stay in force across phases live in `DECISIONS.md`.

## Phase 1 — Module pivot to `let-go`

- Remove `go.starlark.net`; add `github.com/nooga/let-go v1.13.0` (D1).
- Move the `go` directive to `1.27`; regenerate `go.mod`/`go.sum` with
  `go mod tidy`.
- Migrate `examples/exec.ent` to Lisp syntax two-node form.
- Update the Starlark wordings in `main.go` and `internal/graph/graph.go`.

Verified by `go build ./...` and `load.File("../../examples/exec.ent")`.

## Phase 2 — Restricted `.ent` namespace and the `exec` builtin

Package `internal/load`.

- Fresh uniquely named namespace per load; unmap the excluded core names (D2,
  D3).
- Install the arity-1 native `exec` (D5); materialize ordered sequential
  collections via `sequential?` (D6) before `graph.Add`, so a failing lazy seq
  adds no node.
- Opaque `*nodeValue` with identity equality, node-ID hash, `ent.node` type,
  and self-returning `Unbox`.

Verified by command-shape, collection, and invalid-argument tests.

## Phase 3 — Node naming from final vars

- After evaluation, name nodes from the file namespace's final non-private,
  bound vars; skip lexical bindings and non-node roots (D11).
- Cover final-binding-wins (node→node, node→non-node), `^:private`, unbound
  `def`, shadowed `exec`, Lisp symbol characters, and the deterministic
  multiple-names error.

Verified by the naming test group.

## Phase 4 — Error handling and input validation

- Serialize loads behind a mutex and recover escaping panics (D8).
- Detect incomplete input before evaluation (D10).
- Ensure reader, compiler, runtime, `exec`, and `AssignNames` errors carry the
  filename (D9).

Verified by syntax/runtime error tests and the CLI end-to-end checks.

## Phase 5 — Hermeticity and stdout protection

- Exclude unqualified host I/O, dynamic eval/read, namespace manipulation,
  exit/concurrency, and compile-time printing (D3).
- Keep pure formatters available.
- Redirect `*out*` to `io.Discard` for the duration of the load (D7).

Verified by excluded-form tests and a child-process stdout capture test.

## Phase 6 — Namespace lifecycle and concurrency

- Remove the temporary namespace on every return path (including errors).
- Prove isolation between sequential loads, that the registry does not grow,
  and that concurrent `Source` calls are race-clean.

Verified by `go test -race ./...`.

## Phase 7 — Full verification and end-to-end run

- `go test ./...`, `go test -race ./...`, `go vet ./...`, `gofmt -l .`,
  `make build`.
- `./ent examples/exec.ent` produces the two JSONL node records with the
  second node named `date2` and exits 0.
- Pre-execution failures exit 1, print to stderr, and emit nothing on stdout.
