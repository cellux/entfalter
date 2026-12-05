# Design decisions

## Purpose

This file records the design decisions that shape the implementation across
phases. Decisions remain in force until explicitly superseded; superseded
decisions are retained and linked to the decision that replaces them.

## D1 — A host-independent session factory in the engine

The engine takes `func() (Session, error)` rather than a host plus dialer. SSH
host capture lives in `main.go` and the SSH executor; a future Docker executor
can provide the same factory without changing protocol sequencing or node
execution.

## D2 — The local executor invokes Python directly

`internal/local` builds `exec.Command("python3", "-c", stub)` with no
intermediate local shell, matching the existing SSH remote command shape. The
child inherits Ent’s environment and working directory, so `python3` is resolved
through the same `PATH` and Python behaves as it does for Ent.

## D3 — Executor selection is explicit in the CLI configuration

`cli.Config` carries a `Mode` (`ModeLocal` or `ModeSSH`) and retains `Host` only
for SSH mode. A custom `-h` flag value records whether `-h` was supplied so an
explicitly empty host can still be rejected; selection never relies on parsing an
empty host string in `main`.

## D4 — Close failures are surfaced without masking execution errors

`engine.Run` always calls `Close` after `Execute`. An otherwise successful run
returns the close/wait error; if node execution already failed, that earlier
error remains primary and the close is still attempted. The local executor
closes stdin and waits for the child, and the SSH executor’s existing wait error
now reaches the shared engine.

## D5 — Local diagnostics mirror SSH diagnostics

Local transport errors are human-readable and nonzero, never JSONL node output.
They identify `python3`/the local server and append captured stderr using the
same category and quality as the SSH executor’s `ssh stderr` suffix.

## D6 — Injectable command factory for local tests

The local package has a small internal command factory. Tests can simulate a
missing interpreter, controlled stderr, truncated protocol output, and nonzero
exit behavior without depending on the machine’s `python3`; production still
uses the fixed `python3 -c <stub>` command.

## D7 — Docker remains a future executor

This milestone adds only the direct local executor. The session boundary is
intentionally shaped so a Docker-backed executor can be added later without
changing JSONL protocol semantics, bootstrap handling, or engine execution
logic.
