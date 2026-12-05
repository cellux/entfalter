# Design decisions

## Purpose

This file records the design decisions that shape the implementation across
phases. Decisions remain in force until explicitly superseded; superseded
decisions are retained and linked to the decision that replaces them.

## D1 — Pin `go.starlark.net` to a Go 1.24-compatible revision

The newest `go.starlark.net` requires Go 1.25. The module is pinned to
`v0.0.0-20260324133313-ffb3f39dd27a`, the last revision whose `go.mod` declares
`go 1.19`, so the project builds with the sandbox toolchain (`go 1.24.4`) and
needs no toolchain download.

## D2 — Python sources are embedded as files, not assembled from strings

`internal/python/stub.py` and `internal/python/bootstrap.py` are the actual
programs. They are embedded with `//go:embed *.py` over an `embed.FS` and read
whole; Go never concatenates the Python source from fragments.

## D3 — Minimal inline stub plus a bootstrap sent over the protocol

The `python3 -c` program is a small JSONL loop that registers only `eval`. The
bootstrap program arrives as the first `eval` request and installs `exec` in the
server's global context, so new operators can be added as separate assets
without changing the inline stub or the transport.

## D4 — `ssh` invoked directly, remote command shell-quoted as one argument

Ent uses the system `ssh` executable without a local intermediate shell, so the
user's configuration, keys, agent, and host-key checking are inherited. The
`python3 -c <stub>` remote command is built as a single POSIX-shell-quoted
argument. The Python program is not sent over stdin, which is reserved for
JSONL.

## D5 — String commands use a shell; list commands do not

A string `exec("...")` is executed through shell semantics; a list
`exec(["prog", "arg"])` is executed as an argument vector. The Python `exec`
operator chooses `subprocess.run(..., shell=...)` from the JSON type of the
command argument, so the distinction survives the wire.

## D6 — Request IDs and node IDs are independent counters

Node IDs are assigned in creation order starting at `1`. Protocol request IDs
come from a separate per-invocation counter starting at `0`; the bootstrap uses
`0` and node requests follow. This keeps responses correlatable when node
execution later becomes repeatable.

## D7 — Starlark file options enable top-level control flow and reassignment

`ExecFileOptions` is used with `TopLevelControl` and `GlobalReassign` enabled.
Default Starlark forbids top-level `for` loops and reassigning a top-level name;
the plan requires calls reached through loops/conditionals and a
final-binding-wins rule, both of which need these options.

## D8 — Raw JSONL forwarding and stop-on-failure

Node responses are validated for `request_id`, then the complete original line
is written to stdout unchanged. A node-level `error` or a nonzero `status`
returns `engine.ErrNodeFailed`; the caller exits nonzero without printing an
additional stderr message. Bootstrap acknowledgments are internal.

## D9 — Transport failures are human-readable stderr errors

Anything that prevents a valid JSONL response (SSH startup failure, Python
startup failure, unexpected EOF, malformed JSON, `request_id` mismatch) is
reported on stderr with a nonzero exit status and is never emitted as JSONL.
SSH stderr is appended to those messages when available.
