# Phases

## Purpose

This file turns the reviewed `PLAN.md` milestone specification into an ordered
set of independently implementable and testable phases. Each completed phase is
recorded as finished and is not changed afterward.

## Phase 1 — Load-context plumbing and the builtin `require` surface

Make the controlled `require` form exist and work against the explicit builtin
allowlist, with no path modules yet.

- Add a `ModuleLoader` callback to `internal/core` and thread it through the
  active load state without acquiring `graphMu`/`loadMu` again in nested loads.
- Add the private Go primitive `require*` and the public Let-Go `require`
  wrapper in `ent.core`.
- Parse and validate libspecs in Go: `:as`, `:refer`, `:refer :all`, `:rename`,
  `:exclude`, bare specs, duplicate/invalid options, unknown/private refers.
- Resolve builtin symbols only from the explicit allowlist (`ent.core`,
  `ent.pygen`).
- Apply aliases and refers through let-go's namespace API.
- Stop unmapping `require` in `.ent` namespaces.
- Tests: builtin requirements, allowlist rejection, private vars, rename,
  exclude, multi-libspec forms.

## Phase 2 — Path modules, cache, and cycle detection

- Add canonical path resolution, hashed module namespace names, and a
  process-global module cache in `internal/load`.
- Add `requireModuleLocked`: isolated graph, no node leakage into the requiring
  graph, nested relative resolution, cache publish only on success, cleanup on
  failure.
- Reject cycles with a path chain and reject `require` outside a file load.
- Tests: relative/absolute paths, nested modules, node-constructor behavior,
  cache identity, symlink canonicalization, cycles, failures.

## Phase 3 — Compatibility, isolation, and verification

- Confirm existing `(graph ...)` behavior, implicit `py` alias, core referral,
  and namespace cleanup are unchanged.
- Run `gofmt`, `go vet`, `go test -count=1 ./...`, `go test -race ./...`, and
  `make build`.

## Status

- Phase 1: finished
- Phase 2: finished
- Phase 3: finished
