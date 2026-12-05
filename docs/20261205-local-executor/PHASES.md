# Implementation phases

## Purpose

This file turns the milestone specification in `PLAN.md` into an ordered set of
independently testable implementation phases. Each phase describes completed,
testable work and is not rewritten after it is finished.

## Phase 1 — Generic executor/session boundary

Package `internal/engine`.

- `Session` remains the shared send/receive/close contract.
- `SessionFactory` replaces host-specific dialing: the engine opens a session
  with `func() (Session, error)` and no longer knows about hosts.
- `Run` always attempts `Close`; a close/wait failure fails an otherwise
  successful run but does not replace an earlier execution error.
- Engine diagnostics use transport-neutral wording (`executor`, `bootstrap`)
  rather than “remote server”.

Tested by `internal/engine/engine_test.go`, including close-error precedence.

## Phase 2 — Direct local executor

Package `internal/local`.

- `Start(stub)` runs `python3 -c <stub>` through `exec.Command` directly, with no
  intermediate local shell.
- The child inherits Ent’s environment and working directory.
- Stdin, stdout, and stderr are attached to the session; stderr is captured in
  a concurrency-safe buffer and appended to EOF/wait diagnostics.
- `Send`/`Receive` use the same JSONL encoding as the SSH executor.
- `Close` closes protocol input and waits for the child, reporting a nonzero
  exit or other wait failure.
- An internal command factory keeps tests independent of the machine’s actual
  `python3`; production always builds `python3 -c <stub>`.

Tested by `internal/local/local_test.go`.

## Phase 3 — CLI executor selection

Package `internal/cli`.

- `-h` is optional. No `-h` selects local mode; `-h <host>` selects SSH mode.
- `Config` records `Mode` explicitly and keeps `Host` only for SSH mode.
- An explicitly empty or whitespace-only host is rejected when `-h` is given.
- Zero or multiple files, unknown flags, and malformed flag values remain usage
  errors; help text documents both invocation forms.

Tested by `internal/cli/cli_test.go`.

## Phase 4 — Process wiring and manual verification

`main.go`.

- The parsed mode selects either `local.Start` or `remote.Start` and wraps it in
  the host-independent `engine.SessionFactory`.
- Load, startup, protocol, close/wait, and node-failure exit rules are unchanged.
- `ent <file.ent>` and `ent -h <host> <file.ent>` both flow through one engine
  and one protocol implementation.
- Wiring tests observe which constructor is selected and that SSH mode forwards
  the parsed host, without duplicating engine behavior.

Tested by `main_test.go` and verified by the full test suite plus local and
fake-SSH end-to-end runs.

## Phase 5 — SSH compatibility regression

Package `internal/remote`.

- SSH command construction, shell quoting, direct invocation of the system
  `ssh`, and stderr handling are retained.
- The existing SSH session is used through the new generic factory.
- Its close/wait failures are now surfaced by the shared engine rule.

Tested by `internal/remote/remote_test.go` and the engine close-error tests.
