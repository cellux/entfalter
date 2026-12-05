# Implementation diary

## Purpose

This file is an append-only log of completed implementation work. Each future entry will include a timestamp, and earlier entries will not be edited. Pending work will be maintained in a single `HANDOFF` section at the end of the file, updated before each context flush.

## 2026-12-05T21:56Z — Initial `ent` implementation

Implemented the first version of the `ent` executable as specified in `PLAN.md`.

Delivered:

- Go module `ent` with packages `internal/{cli,graph,load,protocol,python,remote,engine}` and `main.go`.
- `go.starlark.net` pinned to a revision compatible with the sandbox Go 1.24
  toolchain (see `DECISIONS.md` D1).
- Starlark `exec` built-in producing an ordered node graph, with final-global
  name discovery and deterministic duplicate-name errors.
- JSONL protocol types and request builders.
- Embedded `stub.py` (inline `python3 -c` server) and `bootstrap.py`
  (`exec` operator) read through `embed.FS` (D2, D3).
- System-`ssh` transport with one-at-a-time request/response execution, raw
  JSONL forwarding, and stop-on-failure (D4, D8).
- CLI `ent -h <host> <file.ent>` with the documented exit behavior.
- Unit tests for CLI parsing, graph construction, Starlark loading, protocol
  marshaling, engine execution, shell quoting, and a local Python round trip.

Verification:

- `go test -race ./...` passes; `go vet ./...` and `gofmt -l` are clean.
- A local fake `ssh` shim on `PATH` (drops the host, runs the remote command
  locally) executed `examples/exec.ent` end to end: two JSONL node records on
  stdout, exit 0.
- Confirmed fail-fast behavior (`exit 5` node stops later nodes, exit 1), a
  Starlark load error on stderr only, and an `OSError` surfaced as a forwarded
  JSONL error response with exit 1.
- No real SSH target was available in the sandbox (nothing listening on port
  22), so the plan's `ent -h localhost examples/exec.ent` manual check is still
  pending.

## HANDOFF

- Run the manual verification against a real host:
  `ent -h <host> examples/exec.ent`.
- Add automated end-to-end tests once the Docker-container node exists; the
  plan defers SSH integration tests to that environment.
- Future operators (`read`, `write`) can be added to `bootstrap.py` and
  registered in `OPERATORS` without changing the inline stub.
- Explicit dependencies, conditionals, multiple hosts, and concurrent
  execution remain out of scope for this iteration per `PLAN.md`.
