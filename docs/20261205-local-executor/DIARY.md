# Implementation diary

## Purpose

This file will be an append-only record of completed implementation work. Each
entry will include a timestamp, earlier entries will not be edited, and pending
work will be maintained in a single `HANDOFF` section at the end.

## 2026-12-05T22:20Z — Local executor milestone

Implemented the local direct executor specified in `PLAN.md` while preserving
SSH execution.

Delivered:

- `engine.SessionFactory` (`func() (Session, error)`) replaces the host-specific
dialer; `engine.Run` always closes the session and lets an earlier execution
error win over a close/wait error (`DECISIONS.md` D1, D4).
- `internal/local` starts `python3 -c <stub>` directly with `exec.Command`, no
local shell, inheriting the process environment and working directory, and
exchanges the existing JSONL protocol (D2).
- Local transport diagnostics identify the local Python process and append
captured stderr; missing interpreters, EOF, truncated output, and nonzero exits
are never emitted as JSONL node output (D5).
- `internal/cli` makes `-h` optional, records `ModeLocal`/`ModeSSH` explicitly,
still rejects an explicitly empty host, and documents both invocation forms
(D3).
- `main.go` selects the local or SSH session factory and passes it to the shared
engine.
- Unit tests for direct command construction, missing startup, controlled
stderr, truncated output, wait errors, an actual local protocol round trip,
inherited environment, engine-over-local execution, CLI selection/help,
executor-wiring selection, and close-error precedence.

Verification:

- `gofmt -l .` is clean; `go vet ./...` passes.
- `go test -race ./...` passes.
- `ent examples/exec.ent` executed both example nodes locally, forwarding two
JSONL records and exiting 0.
- A local fake `ssh` shim confirmed `ent -h dummy examples/exec.ent` retains the
SSH path and produced the same two JSONL records.
- A `PATH` without `python3` produced a human-readable startup error on stderr
and exit 1.

## HANDOFF

- Verify `ent -h <real-host> examples/exec.ent` against an actual SSH target when
one is available; this sandbox still has no reachable SSH host.
- Add a Docker-backed executor behind the same `engine.SessionFactory` boundary
when that milestone is scheduled.
- Multiple hosts, concurrent execution, timeouts, and remote file operations
remain out of scope per `PLAN.md`.
