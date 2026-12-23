# Diary

## Purpose

This file is an append-only, timestamped log of completed implementation work
for the `PLAN.md` milestones. Earlier entries must never be edited. Pending work
is tracked in a single `HANDOFF` section at the end.

## 2026-12-23T13:00Z — Phase 1: load-context plumbing and builtin `require`

- Added `ModuleLoader` and `WithLoadContextRequirer` to `internal/core`, and
  carried the module loader through the active load state; `WithNestedLoadContext`
  preserves it without re-acquiring `graphMu`/`loadMu`.
- Added `internal/core/require.go`: libspec parsing/validation (`:as`, `:refer`,
  `:refer :all`, `:rename`, `:exclude`, bare and vector specs), the explicit
  `{ent.core, ent.pygen}` allowlist, and binding application.
- Added the private `require*` primitive and the public `ent.core/require`
  wrapper in `core.lg`; stopped excluding `require` in `.ent` namespaces;
  silenced the core-shadow warning via `ns.Exclude("require")`.
- Updated `TestPublicAndPrivateVars` for the new public/private name.
- Added builtin-requirement tests (bare, alias, refer, refer-all, rename,
  exclude, multi-spec, allowlist, private/unknown, invalid options, aliases) and
  a core test proving `require*` is unavailable outside a load.
- Verified `go test ./internal/load/ ./internal/core/`.

## 2026-12-23T13:02Z — Phase 2: path modules, cache, and cycles

- Refactored `sourceLocked` into `evalScriptLocked` (shared namespace setup,
  panic recovery, `*out*` discard, filename wrapping, success/failure namespace
  removal) plus the temporary top-level `sourceLocked`.
- Added `requireModuleLocked`, `resolveModulePath` (empty/`.ent` checks,
  relative-to-baseDir, abs+clean, `EvalSymlinks`), `moduleNSName`
  (`ent.scripts.path_<sha256>`), and a process-global `moduleCache` guarded by
  `loadMu`.
- Wired the module loader into the top-level load context; required modules
  evaluate in a fresh isolated graph that is discarded, so standalone module
  nodes never reach the requiring graph while public node constructors invoked
  by the caller still append to it.
- Added path tests: relative/nested/absolute resolution, discarded standalone
  nodes, macros/values/defnodes/node-valued defs, same-basename distinct
  namespaces, symlink cache sharing, cache var identity, cycles, missing/
  malformed/runtime errors, failed-module non-publication, refer conflicts,
  graph-import cache isolation, namespace lifetimes, and concurrent loads.

## 2026-12-23T13:03Z — Phase 3: compatibility and verification

- Ran `gofmt -l .` (clean), `go vet ./...` (clean), `go test -count=1 ./...`
  (all packages pass), `go test -race ./...` (all packages pass), and
  `make build` (succeeds).
- Confirmed existing `(graph ...)` node registration, implicit `py` alias, core
  referral, and top-level namespace cleanup are unchanged by the suite.

## HANDOFF

Implementation is complete for the reviewed plan. No pending work. The
decisions that shaped it are recorded in `DECISIONS.md`; the phase status is in
`PHASES.md`.
