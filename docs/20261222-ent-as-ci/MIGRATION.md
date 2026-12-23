# Go test migration

## Purpose

Records which original Go tests the Ent CI suites replace, which remain by
design, and why.

## Migrated out of Go

The following black-box coverage now lives in `.ent` suites and the duplicate
Go tests were removed.

### QEMU end-to-end

- **Removed:** `qemu_integration_test.go` (the whole `//go:build qemu` file).
- **Replaced by:** `tests/integration/`:
  - `qemu-exec.ent` — boot, target-attributed `exec`, `with-cleanup` teardown;
  - `qemu-python-node.ent` — user-defined Python node on a QEMU target;
  - `qemu-idempotent.ent` — idempotent reuse, intentional nonzero command,
    cleanup removes the VM;
  - `qemu-parallel.ent` — two VMs concurrently, same graph on both targets,
    both torn down.
- **Run with:** `make test-ent-integration`.

### Local end-to-end

- **Removed from `internal/local/local_test.go`:**
  - `TestEngineRunOverLocalSession` → `tests/fast/exec.ent`;
  - `TestUserEntPyNodeOverLocalSession` → `tests/fast/python-node.ent`;
  - `TestResolveNodeOverLocalSession` → `tests/fast/python-node.ent`;
  - `TestParallelOverLocalSession` → `tests/fast` / `tests/integration`;
  - `TestParallelImportedGraphsOverLocalSession` → path components in
    `tests/integration`.
- **Run with:** `make test-ent-fast`.

## Retained by design

The remaining Go tests cover implementation boundaries, transport framing,
fixtures, shims, and fault injection that ordinary Ent use cannot express:

- `internal/local` — command shape, missing executable, partial-line framing,
  EOF/close diagnostics, startup round trip and inherited environment.
- `internal/protocol` — request/response encoding, keyword decoding, response
  status extraction, malformed responses.
- `internal/engine` — structured reporter contract and projection, parallel
  isolation and state merge, cleanup error precedence, target session seams,
  injected session failures, concurrency/race behavior.
- `internal/core` — `defnode`/node lifecycle, boundary-value validation, and
  the `qemu-vm` implementation fixtures (config normalisation, ISO writer,
  image download/cache, process identity, stop/restart) that need shims rather
  than real VMs.
- `internal/graph`, `internal/load`, `internal/pygen`, `internal/python`,
  `internal/remote`, `internal/cli`, `main_test.go` — graph/protocol
  serialization, loader cycle/namespace/syntax mechanics, Python transpilation,
  server framing, SSH shims, CLI wiring.

## Why

The suites are black-box: they exercise nodes as an Ent user would and assert
observable results. Tests whose primary purpose is to verify Go internals,
protocol encoding, namespace mechanics, malformed transport responses, fake
sessions, shimmed tools, image/ISO generation, process identity, or error
injection stay in Go. The migration did not weaken cleanup, target isolation,
or error reporting: those properties are still covered by the engine and core
Go tests, and are additionally exercised end to end by the suite.
