# Implementation phases

## Purpose and rules

This file turns `PLAN.md` (the milestone specification) into an ordered set of
implementable, independently testable phases.

- Each phase should represent a cohesive, independently testable unit of work.
- Once a phase is finished, it does not change.
- Progress is recorded separately in the append-only `DIARY.md`.
- Design decisions that stay in force across phases live in `DECISIONS.md`.
- The implementing agent will add phases only after thoroughly analyzing the
  reviewed implementation plan.

## Phases

1. **Protocol event envelope** — add the `event` discriminator, the typed
   `Event` envelope, schema version, and a line decoder that separates events
   from final responses while preserving unknown event types.
2. **Engine lifecycle events** — emit authoritative `node-start`/`node-end` for
   executable leaf nodes, forward Python operation events through a receive
   loop in `RPC`, and classify structural nodes so they never appear in the
   lifecycle UI or hold permits.
3. **Per-target concurrency scheduler** — a shared execution-domain limiter
   registry (default 10 active leaves per domain) acquired by leaves only.
4. **Node `:report-templates`** — validate and read the declarative
   `:start`/`:end` templates, merge generic/runtime/Python values, and render
   `{name}` placeholders safely.
5. **Python reporting API** — ambient request-local context in `stub.py`,
   `report.start/progress/end` primitives, explicit flush, and automatic
   operation-end on return/exception with context cleanup.
6. **`ent.report` builtin** — an embedded builtin module exposing the reporting
   functions to `py/define` bodies through pygen dependency linking.
7. **Renderers** — logging, raw JSONL, and terminal live-region renderers
   behind one output boundary, with independent `ui-live-lines` capacity.
8. **CLI and wiring** — `--ui`, `--ui-live-lines`, and `--max-concurrency`
   options, automatic TTY/non-TTY selection, and main wiring.
9. **Verification and documentation** — local integration coverage with a
   long-running Python operation, `go test -race ./...`, `go vet`, `make
   build`, and the fast Ent suite; diary and decision updates.
