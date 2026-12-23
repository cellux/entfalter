# Implementation diary

## Purpose and rules

This file is an append-only log of completed implementation work.

- Every entry must include a timestamp.
- Earlier entries must never be edited.
- Pending work is tracked in a single `HANDOFF` section at the end of the file.
- The `HANDOFF` section must be updated before every context flush so another
  agent can continue from the recorded state.
- The implementing agent will add the first diary entry and `HANDOFF` section
  when implementation work begins.

## 2026-12-23T18:20:00Z — Analysis

Read `PLAN.md` and the current engine, protocol, local/remote runners, Python
stub, pygen, load, core, CLI, and main. Wrote the ordered phases in `PHASES.md`
and the in-force decisions in `DECISIONS.md` (D1–D8).

## 2026-12-23T18:26:00Z — Phase 1: protocol event envelope

- Added `internal/protocol/event.go`: `Event` envelope with an `event`
  discriminator, schema version, and a preserved raw line; `DecodeLine`
  distinguishes events from responses and survives unknown event types.
- Added `internal/protocol/event_test.go`.

## 2026-12-23T18:29:00Z — Phase 2: engine lifecycle and operation events

- `core.IsStructuralNode` classifies `graph`, `file-node`, `parallel`, `run`,
  `with-cleanup`, and `test-suite-op` (D4).
- `engine.Event` + `engine.EventSink`; the engine discovers a sink from the
  reporter by type assertion and keeps legacy `NodeOutcome` behavior otherwise
  (D2).
- `execNode` emits `node-start`/`node-end` and runs under the display name; the
  `RPC`/`EnsurePythonOp` receive path loops over `Receive`, forwarding
  operation events for the active node.
- Run-scoped monotonic event IDs are assigned under a shared emit mutex.
- Added `internal/engine/engine_events_test.go`.

## 2026-12-23T18:30:00Z — Phases 3–4: scheduler and templates

- Added the per-domain buffered-channel limiter (D5) with `RunOptions{ Domain,
  MaxConcurrency, Target, Clock }` and `RunWithOptions`/`ExecuteWithOptions`.
  Leaves acquire before opening a session; structural nodes never do.
- Engine-side template selection/substitution (D3) with safe missing
  placeholders, generic defaults, and non-overridable node identity values.
- Added `core.ValidateReportTemplates`/`ValidateReportTemplates` boundary
  validation and `core.ParallelVar` for tests.
- Added `internal/core/report_templates_test.go`.

## 2026-12-23T18:32:00Z — Phases 5–6: Python reporting API and `ent.report`

- Rewrote `internal/python/stub.py` with a `ContextVar` request-local reporting
  context, `report.start/progress/end` primitives, immediate flush, explicit
  end suppression, and automatic `operation-end` on return/exception with
  context cleanup in `finally`. It installs a synthetic `ent_runtime` module.
- Added the builtin `internal/modules/report.ent` (`ent.report`) with `start`,
  `progress`, and `end` pygen functions and registered it in
  `internal/modules`.
- Verified end to end: `(:ent.report/start ...)` inside a `py/define` body
  links and runs (D7). Added `tests/fast/progress.ent` and included it in the
  fast suite.
- Added `internal/python/report_test.go` and updated the existing Python/local
  round-trip tests to skip intermediate events.

## 2026-12-23T18:33:00Z — Phases 7–9: renderers, CLI, verification

- Added `internal/render` with logging, raw JSONL, and ANSI terminal
  live-region renderers, TTY/auto selection, FIFO hidden-node promotion,
  overflow aggregation, unknown-event raw forwarding, and flush cleanup
  (D6, D8). Added `internal/render/render_test.go`.
- Added `-ui`, `-ui-live-lines`, and `-max-concurrency` to the CLI with
  validation, and wired renderer/domain/limits through `main.go`
  (`golang.org/x/term` for TTY detection).
- Added `internal/cli/cli_test.go` coverage.
- `go test ./...`, `go test -race ./...`, `go vet ./...`, `make build`, and
  `make test-ent-fast` all pass.

## 2026-12-23T18:44:00Z — pygen namespaced-symbol dependency linking

Follow-up requested after review: make the plan's `(report/start ...)` spelling
work by teaching pygen to link namespaced-symbol dependencies (D9).

- Added the `ent.pygen.linker/resolve-sym-var*` native in
  `internal/pygen/pygen.go`: it resolves a namespaced symbol through the
  defining var's namespace alias table (`report` -> `ent.report`) and then the
  global registry (`ent.report`), returning nil for unqualified or unresolved
  symbols.
- Generalized the linker in `internal/pygen/linker.lg`: namespaced symbols
  that resolve to a `:pygen/kind` var are collected and rewritten just like
  `::dep` keywords; unresolved symbols are emitted unchanged.
- Added pygen tests for alias resolution, fully-qualified resolution,
  unresolved-symbol non-regression, and real Python execution.
- Switched `tests/fast/progress.ent` to the alias spelling and a
  fully-qualified spelling for its two operations, and updated the
  `ent.report` comment and D9.

## 2026-12-23T18:47:00Z — terminal completed summaries match logging

User feedback: `-ui log` and `-ui terminal` showed different completed-leaf
formats (logging had the fixed prefix, terminal showed only the message).

- Extracted `summaryLine` in `internal/render/render.go` and used it from both
  the logging renderer and the terminal renderer's `commit`; only the live
  region now differs between the two modes (D10).
- Updated `internal/render/render_test.go` to assert the terminal summary
  format and added a dedicated parity test.

## 2026-12-23T18:49:00Z — terminal live lines use the shared prefix

Follow-up to the terminal/log parity change: the user wants the prefix on the
terminal's active/live lines too, while `-ui log` stays final-only (D11).

- Refactored `internal/render/render.go` around `statusToken` + `prefixLine`;
  `summaryLine` (completed) and `activeLine` (in progress, `[..]`) both use it.
  Node-start and operation events now store a prefixed line in the live entry.
- Updated `internal/render/render_test.go` and added
  `TestTerminalActiveLineUsesPrefix`.

## 2026-12-23T19:10:00Z — colorized human output

Requested: colorize the terminal output.

- Added SGR styling to the shared `prefixLine` in `internal/render/render.go`:
  dim timestamp/labels/separator, green `[OK]`, red `[FAILED]`, yellow `[..]`,
  cyan node, magenta target, red failed message (D12). The overflow line is dim.
- Color is gated on `render.Options.Color` when set, otherwise on TTY with
  `NO_COLOR` unset and `TERM` not `dumb`. Raw output and control sequences are
  unaffected.
- Added color tests (styled summary, explicit off, auto-on-TTY, `NO_COLOR`).

## HANDOFF

**Status: implementation complete and verified.**

The milestone has protocol events, engine lifecycle/operation events with a
per-target concurrency scheduler, engine-side template substitution, a Python
request-local reporting API, the `ent.report` builtin, pygen namespaced-symbol
dependency linking, and logging/raw/terminal renderers with CLI selection.

Verification run last:

- `go test -count=1 ./...` — pass
- `go test -race ./...` — pass
- `go vet ./...` — pass
- `make build` — pass
- `make test-ent-fast` — pass (includes `tests/fast/progress.ent`)

Notes and possible follow-ups (not required by this milestone):

1. Both `(report/start ...)` and `(ent.report/start ...)` now work inside
   `py/define` bodies (D9). The alias-qualified `::report/start` keyword
   spelling still fails in let-go's reader before pygen runs; fixing that
   would need a let-go reader or `internal/load` change, not pygen.
2. `ent.report`-linked functions import the stub's synthetic `ent_runtime`
   module. If the stub module is ever renamed, update `report.ent` too.
3. Ctrl-C cancellation remains deferred per the plan and is not implemented.
