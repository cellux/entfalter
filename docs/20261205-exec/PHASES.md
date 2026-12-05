# Implementation phases

## Purpose

This file turns the milestone specification in `PLAN.md` into an ordered set of
independently testable implementation phases. Each phase describes completed,
testable work and is not rewritten after it is finished.

## Phase 1 — Node model and ordered graph

Package `internal/graph`.

- `Command` distinguishes shell-semantics string commands from list commands
  (argument vector, no shell).
- `Graph.Add` appends nodes in call order and assigns IDs starting at `1`.
- `Graph.AssignNames` assigns final global names to nodes and rejects a single
  node bound to multiple names with a deterministic error.

Tested by `internal/graph/graph_test.go`.

## Phase 2 — Starlark loading and the `exec` built-in

Package `internal/load`.

- `Source`/`File` evaluate one `.ent` file with `go.starlark.net`.
- A native `exec` built-in accepts a string or a list of strings, appends one
  node per call, and returns an opaque node value.
- After evaluation, final module globals are inspected to name nodes.
- `syntax.FileOptions{TopLevelControl: true, GlobalReassign: true}` enables the
  control flow and rebinding behavior the plan relies on.
- Invalid `exec` arguments are reported before any remote execution.

Tested by `internal/load/load_test.go`.

## Phase 3 — JSONL protocol types

Package `internal/protocol`.

- Request, response, node reference, result, and error types.
- `ExecRequest` renders string and list commands into the documented forms.
- `BootstrapRequest` uses request ID `0`.
- Requests and responses marshal/unmarshal as single JSONL objects.

Tested by `internal/protocol/protocol_test.go`.

## Phase 4 — Embedded Python server and bootstrap

Package `internal/python`, with `stub.py` and `bootstrap.py` embedded via
`embed.FS`.

- `stub.py` is the inline `python3 -c` program: JSONL loop, dispatcher, and
  `eval` operator.
- `bootstrap.py` installs the `exec` operator via an `eval` request.
- The server emits JSONL only and closes the channel on unusable input.

Tested locally (no SSH) by `internal/python/python_test.go`, which drives the
JSONL protocol against `python3 -c "$(stub)"`.

## Phase 5 — SSH session and sequential execution

Packages `internal/remote` and `internal/engine`.

- `remote.Start` runs the system `ssh` executable directly (no local shell) with
  a properly quoted `python3 -c <stub>` remote command and inherits the user's
  SSH configuration.
- `engine.Execute` sends the bootstrap request first, then node requests one at
  a time, validates `request_id`, forwards raw response lines unchanged, and
  stops after a node error or nonzero status.

Tested by `internal/engine/engine_test.go` and `internal/remote/remote_test.go`.

## Phase 6 — CLI and process wiring

Package `internal/cli` and `main.go`.

- `ent -h <host> <file.ent>` parsing, usage errors, and exit codes.
- Load errors and transport errors are human-readable on stderr; node results
  and node errors are forwarded as JSONL on stdout.

Tested by `internal/cli/cli_test.go` plus manual end-to-end runs.
