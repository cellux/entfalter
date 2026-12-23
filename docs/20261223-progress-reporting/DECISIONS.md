# Design decisions

## Purpose and rules

This file records the design decisions that shape the implementation of this
milestone.

- It is deliberately separate from `PHASES.md` (ordered work) and `DIARY.md`
  (append-only progress log):
  - A **phase** is finished and then never changes.
  - A **decision** stays in force and is referenced by several phases until it
    is explicitly superseded.
  - `DIARY.md` records *that* a decision was resolved, not the decision itself.
- Decisions are never deleted. When a decision changes, mark the old one
  `superseded by Dn` and add a new decision entry.
- The implementing agent will add decisions after thoroughly analyzing the
  reviewed implementation plan.

## Decisions

### D1 — Event envelope discriminator

Every wire event carries `"event": "<type>"` and `"version": 1`. A line whose
top-level JSON object has a non-empty `event` string is an event; every other
line is an ordinary response. Unknown `event` values decode into the same
`protocol.Event` shape and are forwarded unchanged in raw mode, so a future
event type cannot corrupt the stream.

### D2 — Reporter compatibility and the event sink

`engine.Reporter` keeps its existing `NodeOutcome`/`WithTarget` surface, so
custom reporters and the existing JSONL reporter are unaffected. Structured
lifecycle/operation output is delivered through a separate, optional
`engine.EventSink` (`Emit(Event)` + `Flush()`) that the engine discovers from
the reporter by type assertion. When a reporter implements `EventSink`:

- leaf nodes emit `node-start`/`node-end`/operation events and do **not** also
  receive a leaf `NodeOutcome`;
- structural nodes still receive the ordinary `NodeOutcome` so raw/custom
  reporters retain final structural outcomes while human renderers ignore them.

A reporter with no `EventSink` continues to receive one `NodeOutcome` per node,
exactly as before.

### D3 — Template substitution is engine-side

The engine owns template selection, value merging, and `{name}` substitution;
each `engine.Event` carries both the raw `Template`/`Values` and a rendered
`Message`. Renderers display `Message` and apply only presentation concerns
(defaults, truncation, the fixed logging prefix). Missing placeholders are left
intact rather than crashing node execution. Node values are
`node`/`node_id`/`target`/`status`/`error`; Python operation values are merged
beneath those, so an operation can never override engine-owned fields.

### D4 — Structural node classification lives in core

`core.IsStructuralNode` classifies `graph`, `file-node`, `parallel`, `run`,
`with-cleanup`, and `test-suite-op` as structural. Only non-structural nodes
consume a concurrency permit and appear in the live leaf list; structural
coordination never holds a permit while waiting for children, which is what
prevents nested-parallel deadlock.

### D5 — Per-domain limiter without a new dependency

The scheduler is a registry of buffered-channel semaphores keyed by execution
domain (`local` for un-targeted local work, otherwise `host:port:user`).
Adding a leaf wait does not consume a session/process until admitted. The
standard library is sufficient; `golang.org/x/sync` is not needed.

### D6 — Terminal rendering with ANSI control sequences

The terminal renderer uses ANSI cursor/erase sequences and
`golang.org/x/term.IsTerminal` for TTY detection rather than a third-party TUI
library. The live region is redrawn under a single renderer mutex; non-terminal
renderers never emit control sequences.

### D7 — `ent.report` builtin and wire primitives

> **Superseded by D9** for the call spelling inside `py/define` bodies. The
> `ent.report` module, the wire primitives, and the `ent_runtime` module are
> unchanged.

`ent.report` is a lazily loaded builtin module (embedded `.ent` source in
`internal/modules`) exposing `start`, `progress`, and `end` as pygen
`py/define` functions. A `.ent` file uses them from `py/define` bodies through
pygen dependency linking with fully-qualified keywords, for example
`(:ent.report/start "..." {...})`. The stub installs a synthetic
`ent_runtime` Python module in `sys.modules`; the linked functions import from
it and call the ambient request-local primitives.

The plan's illustrative `(report/start ...)` and `::report/start` spellings do
not work in let-go v1.13.0: the reader resolves an alias-qualified `::`
keyword before the same file's `(require ...)` has run, so the alias is not yet
registered. A fully-qualified keyword such as `:ent.report/start` needs no
alias and is the supported spelling.

### D8 — Logging summary format

The logging renderer emits exactly one final line per started leaf using
`<TIMESTAMP> [<STATUS>] node=<NODE_NAME> target=<TARGET> — <MESSAGE>`, where
`TIMESTAMP` is the controller UTC time in RFC 3339 at second precision and the
status token is exactly `[OK]` or `[FAILED]`. An unnamed node renders as
`node-<id>`; a nil target renders as `local`; a target node uses its name or
`node-<id>`. Duration is not part of this prefix.

### D9 — pygen links namespaced-symbol dependencies

pygen now treats a **namespaced symbol** in a `py/define`/`py/function` body as
an additional dependency-reference form alongside the existing `::dep`
keyword. A symbol such as `report/start` or `ent.report/start` is linked when
it resolves to a var holding a `:pygen/kind` node map; otherwise the symbol is
left unchanged, preserving prior behavior.

Resolution order (new native `ent.pygen.linker/resolve-sym-var*`) is: the
defining var's namespace alias table (`report` -> `ent.report`), then the
global namespace registry (`ent.report`). Unqualified symbols are locals, never
dependencies. This makes `(report/start "..." {...})` and
`(ent.report/start "..." {...})` both work inside `py/define` bodies.

The alias-qualified `::report/start` keyword spelling remains unsupported: it
fails in let-go's reader before pygen runs, because the same file's
`(require ...)` alias has not been registered yet. That would require a
reader/loader change in let-go or `internal/load`, not pygen.

### D10 — Terminal completed summaries share the logging format

> **Superseded by D11**: terminal live lines now carry the prefix too.

The terminal renderer commits each completed leaf using the same fixed line as
the logging renderer (D8):
`<TIMESTAMP> [<STATUS>] node=<NODE_NAME> target=<TARGET> — <MESSAGE>`. Only the
live region differs: active lines stay compact (the current start/operation
message), while completed lines are written above it in the shared format.
This keeps `-ui log` and `-ui terminal` identical except for the in-place live
region.

### D11 — Terminal live lines use the shared prefix

Both completed summaries and in-progress terminal live lines use the shared
prefix `<TIMESTAMP> [<STATUS>] node=<NODE_NAME> target=<TARGET> — <MESSAGE>`.
The status token is `[OK]`/`[FAILED]` for a completed leaf and `[..]` for a
still-active one, rendered by one `statusToken`/`prefixLine` pair so the two
lines cannot drift. `-ui log` remains final-only: intermediate reports are not
logged. The overflow aggregate line (`... and K more active`) stays unprefixed
because it does not name a single node.

### D12 — Human output colorization

The logging and terminal renderers colorize human lines:

- timestamp, the `node=`/`target=` labels, and the `—` separator: dim
- `[OK]`: green; `[FAILED]`: red; `[..]`: yellow
- node value: cyan; target value: magenta
- a failed summary's message: red

Color is enabled by default only when the output is a TTY, `NO_COLOR` is unset,
and `TERM` is not `dumb`. `render.Options.Color` forces it on or off for tests
and for a future CLI flag. Raw mode never emits color; the live-region control
sequences (cursor up / erase) are independent of SGR color and unchanged.
