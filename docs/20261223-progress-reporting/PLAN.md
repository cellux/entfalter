# Plan: Progress Reporting, Event Streaming, and Execution UIs

## 1. Goal and motivation

Entfalter currently reports a node only once, after its `run` handler has
finished. `internal/engine` calls `Reporter.NodeOutcome` with a final status,
result, or error, and the default reporter writes one JSONL line. The channel
is duplex, but the protocol and Python stub expose no intermediate events.

This milestone adds a structured event stream and two human-oriented
renderers:

1. Every executable leaf node emits authoritative node-start and node-end
   lifecycle events.
2. A Python operation can emit request-scoped operation-start,
   operation-progress, and operation-end events while it runs. Each operation
   event carries its own template and named values, so different operations
   within one node can describe themselves independently.
3. A leaf node can configure node-level human-readable start/end messages in
   its prepared data:

   ```clojure
   (assoc node :report-templates
          {:start "Starting {node}"
           :end   "Finished {node}: {status}"})
   ```

   Operation templates come from the Python `report.start/progress/end` calls.
   The engine substitutes named values and uses renderer defaults when a
   template is absent.
4. A terminal renderer maintains a compact live region. It shows up to a
   configurable number of active-node lines at the bottom, updates those lines
   in place, and leaves completed summaries above the live region. If more
   nodes are active than visible slots it shows `... and K more active`.
5. A non-terminal logging renderer emits one final summary line per node that
   actually ran, including success or failure. Intermediate progress is not
   logged.
6. Execution concurrency is independently bounded at 10 active leaf nodes per
   target by default; terminal capacity is independently bounded at 10 visible
   active lines by default.

The existing parallel semantics remain intact: `(parallel ...)` waits for all
branches, branches use separate sessions when running through `Run`, and
queued branches still run after a sibling failure. Ctrl-C/user cancellation is
important but is explicitly deferred from this milestone.

## 2. Scope and non-goals

### In scope

- Define a versioned, extensible event envelope for lifecycle and Python
  operation events.
- Preserve request correlation and per-request ordering while allowing events
  from separate concurrent sessions to interleave at the engine event sink.
- Keep one in-flight operation per session. A session receives zero or more
  intermediate events followed by the final response for the outstanding
  request; no general multi-request session multiplexer is introduced.
- Extend the Python stub with an ambient request-local reporting API exposed
  through the `ent.report` namespace:
  `report.start(template, values)`, `report.progress(template, values)`, and
  `report.end(template, values)`.
- Allow operation events to carry operation-specific templates and values. The
  engine's generic node lifecycle events remain authoritative for node status,
  duration, and completion.
- Emit node start/end and operation events for executable leaf nodes only.
  Structural nodes such as `parallel`, `run`, `with-cleanup`, and test suites
  do not consume execution permits or appear as active UI entries in this
  milestone.
- Add a per-target concurrency scheduler with a default maximum of 10 active
  leaf executions. Excess branches queue instead of creating unbounded active
  work.
- Add terminal, logging, and raw JSONL output modes. Human output is the
  default: terminal when output is a TTY, logging otherwise. Raw JSONL remains
  explicitly selectable.
- Keep reporting, session writes, and renderer state race-safe.
- Add protocol, Python, engine, scheduler, renderer, CLI, local integration,
  and race-detector coverage.

### Out of scope

- A shared remote worker pool or multiple in-flight operations on one Python
  process/session. Parallel branches continue to use separate local or SSH
  sessions.
- A central Ent `report` multimethod. Declarative node-level
  `:report-templates` plus operation-owned templates are the first
  implementation; a multimethod can be added later if templates are
  insufficient.
- A rich terminal tree or general dashboard. The first terminal view is a live
  list of active leaf nodes plus completed summaries.
- A general template language. Named `{placeholder}` substitution is enough;
  node authors control the templates and the Python values they report.
- Ctrl-C cancellation, cancellation propagation to SSH/Python sessions, or
  cancellation of queued/running nodes.
- Changes to node result/status semantics or ordinary sequential fail-fast
  behavior.

## 3. Current implementation and constraints

### 3.1 Engine

`internal/engine/engine.go` runs each graph node through `core.RunNode` in
`execContext.execNode`. It reports exactly one final `NodeOutcome` after the
handler returns. `execContext.RPC` sends one request and immediately performs
one blocking receive; it validates the matching `request_id` and decodes the
final result.

`Reporter.WithTarget` already attributes reports from target runs, and
`lockedReporter` protects custom reporters during parallel execution. The new
event sink must preserve this target attribution and serialize renderer output
without serializing unrelated node execution.

### 3.2 Transport and Python stub

`internal/local` and `internal/remote` expose runners backed by JSONL stdin and
stdout. The transport is full-duplex, but the current client uses a strict
send/receive pair. `internal/python/stub.py` reads a request, invokes its
operator synchronously, and writes one response only after the operator
returns.

Generated Python operations receive only their declared arguments. The builtin
reporting API therefore infers the active request from ambient request-local
state rather than adding a user-visible context argument. Python `contextvars`
with cleanup in `finally` are appropriate even though the first milestone
keeps dispatch synchronous.

### 3.3 Parallel execution

`execContext.runBranchesParallel` currently starts every branch in a separate
Go goroutine, gives each child context a fresh session factory, waits for all
branches, and merges state afterward. Thus `Run` can execute branches against
separate SSH/Python sessions, but a single session is not a concurrent request
multiplexer.

The new scheduler must share one limiter across all work for the same target.
All local work without an explicit target uses one local execution domain.
Different targets have independent limiters. Only executable leaf nodes acquire
permits; structural coordinators must release/avoid permits before waiting for
children, preventing nested parallel deadlocks.

## 4. Desired semantics

### 4.1 Event envelope and ordering

Every normalized engine event has a common envelope containing:

- schema version;
- a run-scoped event ID assigned monotonically by the engine event sink;
- event type;
- request identity when associated with a Python operation;
- node identity and optional target identity;
- a controller-assigned UTC timestamp (durations use the controller's monotonic
  clock rather than remote wall clocks);
- type-specific structured payload.

Python-to-engine operation events preserve wire order within their session; the
engine assigns their run-scoped IDs when they enter the common event sink.

The initial event types are `node-start`, `operation-start`,
`operation-progress`, `operation-end`, and `node-end`. The wire format should
distinguish an event from a final response explicitly,
for example with an `event` discriminator. Events from separate sessions may
interleave at the engine sink. Within one request, start precedes progress,
progress precedes explicit/automatic end, and the final response closes the
request. Since there is only one in-flight request per session, a simple
receive loop is sufficient: consume and forward events until the matching
final response arrives.

Unknown future event types must not corrupt the stream. Raw mode forwards them
as JSONL; human renderers may ignore them until they are supported.

### 4.2 Leaf-node and operation lifecycle

The engine emits one authoritative `node-start` immediately before
`core.RunNode` and one authoritative `node-end` after final outcome
classification. The node-end event contains final status, duration, result, and error data so
raw output retains the current machine-readable final outcome. Python operation
events never complete the node and cannot override
engine-owned node identity, status, duration, target, or error fields.

A Python operation may emit `operation-start`, `operation-progress`, and
`operation-end` events. Each carries its own template and named values. These
events update the active node's displayed description and may change as a node
performs multiple Python operations. If a node makes several `py-rpc` calls,
each operation's events are associated with the same active node and the latest
operation values remain available until `node-end`.

The stub emits an automatic operation-end event on normal return or exception
when the operation did not emit one explicitly. An automatic event has no
caller template, carries the operation outcome (`ok` or `failed`) and concise
error metadata when applicable, and exists primarily for stream completeness.
After an explicit `report.end`, further reporting calls for that request fail
rather than producing events after operation-end. The engine still guarantees
node-end even if the operation fails before reporting.

Structural nodes are not lifecycle entries in this milestone. They may retain
existing final outcome behavior internally, but they do not appear in the live
leaf-node list and do not consume a leaf execution permit.

### 4.3 Python reporting API

Expose these three public functions through the builtin `ent.report`
namespace. A `.ent` file uses them from `py/define` code as follows:

```clojure
(require '[ent.report :as report])

(py/define (download-op item)
  (report/start
    "Downloading {item}"
    {"item" item})
  ;; ...
  (report/progress
    "Downloading {item} ({current}/{total})"
    {"item" item "current" current "total" total})
  ;; ...
  (report/end
    "Downloaded {item}"
    {"item" item})
  (return result))
```

The linked Python functions call the ambient request-local primitive installed
by the stub; ordinary operation parameters do not change.

The first argument is an operation-owned plain template string and the second
is a JSON-compatible dictionary of named values. The dispatcher sets
request-local context before invoking the operator and clears it in `finally`.
Each call emits a valid event and flushes stdout promptly. Reporting must never
write arbitrary text to the protocol stream.

A serialization or write failure is a request/session failure, not a silently
ignored presentation error. The API does not include a generic arbitrary-event
call in this milestone; the event envelope remains extensible for a later API
addition.

### 4.4 Templates and substitution

`prepare` may attach a `:report-templates` map to a node. Its fixed optional
keys are `:start` and `:end`, each containing a plain string with `{name}`
placeholders for node-level lifecycle messages. Operation templates are carried
by the corresponding Python operation event. A future generic `:progress`
entry may be added if a non-Python leaf needs node-level progress, but it is not
required for this milestone.

Node-level templates use generic engine values (`node`, `node_id`, `target`,
`status`, and `error` as applicable); duration is not part of the reporting
contract for now. Operation messages use the operation event's named values
together with non-overridable node identity/target metadata. Python event
values may not override engine-owned node fields such as status or error.
Custom operation-specific values therefore belong in `ent.report` calls rather
than being inferred from arbitrary node data.

Missing templates use generic renderer defaults. Missing placeholders must
render safely (using a visible fallback or leaving the placeholder intact)
rather than crashing node execution. Escaping and truncation are renderer
concerns.

### 4.5 Terminal renderer

The terminal renderer is the default when its output is a TTY and can be
selected explicitly. It maintains `ui-live-lines` active leaf slots, default
10. A starting node takes a slot when one is available; progress updates its
line; completion moves one final summary into ordinary output above the live
region. Redraws are serialized and terminal control sequences are never
written by the logging or raw renderers.

If more nodes are active than visible slots, the renderer keeps the configured
number of stable slots and displays:

```text
... and K more active
```

Hidden active nodes still receive events and receive a final summary when they
finish. As slots become available, hidden nodes are promoted FIFO by start
order. UI capacity never limits execution.

### 4.6 Logging and raw renderers

The logging renderer is the default when output is not a TTY and can be
selected explicitly. It emits exactly one final summary line for every leaf
node that started and ran. Each line uses this fixed human-readable prefix:

```text
<TIMESTAMP> [<STATUS>] node=<NODE_NAME> target=<TARGET> — <RENDERED_MESSAGE>
```

`TIMESTAMP` is the controller-generated UTC timestamp in RFC 3339 format at
second precision. `STATUS` is exactly `[OK]` or `[FAILED]`. `NODE_NAME` and
`TARGET` are always present:
unnamed nodes use `node-<id>`, local execution uses `local`, named target nodes
use their node name, and anonymous target nodes use `node-<id>`. This uses
Entfalter identities rather than exposing SSH user/host/port details. Duration
is deliberately not part of the fixed prefix or required template values. The
renderer suppresses intermediate progress lines.

Raw mode emits the structured event stream as JSONL, including intermediate
operation events and leaf lifecycle events. Leaf `node-end` carries the final
result/error outcome. Existing final outcomes for structural nodes remain
available as raw outcome records even though structural nodes are omitted from
the human active-node UI. Raw mode is explicitly selectable for machine
consumers and must not emit terminal escape sequences or human-only summary
text.

### 4.7 Concurrency and failure behavior

`max-concurrency` defaults to 10 active leaf executions per target. It is
independent from `ui-live-lines`, which defaults to 10 visible active entries.
The limiter is keyed by execution domain: un-targeted local work uses one
singleton local key; an initial CLI SSH target uses one key for that endpoint;
and `(run target ...)` uses the target endpoint identity (host, port, and user,
not the identity-file path). Thus duplicate target nodes that address the same
endpoint share a limiter, while separate QEMU guests with distinct forwarded
ports have independent limiters.

A `(parallel ...)` block still waits for all branches. Excess branches queue,
but queued branches are still started after a sibling fails. Started work is
not cancelled by ordinary node failure. Ctrl-C cancellation and the behavior
of cancelled queued/running nodes are deferred to a later milestone.

## 5. Implementation design and affected areas

### 5.1 Protocol and session receive path

Extend `internal/protocol` with typed event structures and a decoder that can
distinguish event lines from final response lines. Keep request IDs and node/
target references consistent with current `Request`/`Response` types. Preserve wire order within each session and assign a monotonic run-scoped event
ID when each event reaches the engine sink. Preserve raw operation-event fields
for raw mode where useful.

Keep the one-request-per-session model. Do not add a waiter registry or a
concurrent reader multiplexer. Update the local and SSH runner receive path so
`RPC` loops over `Receive`: intermediate event lines go to the session event
sink; the matching final response returns to the caller. Send serialization
must remain safe for the existing execution model.

Malformed event lines and event-stream I/O failures must fail the active
request cleanly and close/unblock the session with useful stderr diagnostics.

### 5.2 Engine event production

Introduce a structured engine event sink behind the existing reporter/output
boundary. In `execContext.execNode`, emit generic leaf start before
`core.RunNode` and generic leaf end exactly once after success/failure
classification. In `RPC`, forward decoded remote events with the active node
and target context, filling missing envelope metadata from the request.

Track start time and the latest operation display state per leaf. Ensure
parallel branches can publish events concurrently while renderers see
serialized callbacks. Preserve `Reporter.WithTarget` attribution and provide a
compatibility adapter for custom reporters that only understand final outcomes,
avoiding duplicate leaf final records. Continue exposing structural-node final
outcomes to raw/custom reporters while human renderers ignore them.

### 5.3 Python stub and builtin reporting API

Update `internal/python/stub.py` to establish request-local metadata during
operator dispatch. Add the builtin reporting namespace/object used by
transpiled Python operations. Implement `start`, `progress`, and `end` as
JSONL operation events carrying the caller-supplied template and values, with
immediate flush and valid request/node metadata.

Use a `finally` path for context cleanup and automatic operation-end handling.
The engine's node-end remains authoritative if the operation raises before or
while reporting. Update `internal/pygen`/builtin loading so `.ent` files can
access the reporting API through the selected builtin namespace without
changing ordinary `py/define` argument conventions.

### 5.4 Node templates

Extend the node data contract and boundary validation as needed for
`:report-templates`. Add helpers in the engine to read the two fixed node-level
keys (`:start` and `:end`), validate strings, merge generic/runtime/Python
values, and substitute named placeholders safely. Keep this metadata declarative and serializable; do not
store executable formatting functions in node data.

Add representative templates to a built-in or test node and document how a
user-defined `defnode` sets them in `prepare`. Verify missing keys and missing
values use safe generic behavior.

### 5.5 Per-target concurrency scheduler

Add a shared execution-domain limiter registry to the root execution context
and share it with child/parallel contexts. Keep the existing wait-for-all
branch goroutines, but acquire a domain permit in `execNode` immediately before
a leaf becomes active and before it opens a session or emits node-start.
Goroutines beyond the limit may wait on the limiter, but they consume no remote
session/process slot until admitted. Release the permit after node-end on every
success, failure, and setup-error path.

Introduce an explicit core predicate/metadata classification for structural
nodes. Initially it includes `graph`, `file-node`, `parallel`, `run`,
`with-cleanup`, and `test-suite-op`; every other graph node is a leaf unless
explicitly marked structural by core. Structural coordination never acquires a
permit while waiting for children, preventing nested-parallel deadlocks.

Preserve isolated child contexts, separate session creation, target
attribution, state merging, wait-for-all behavior, and existing error
precedence. Tests must prove that one target never exceeds 10 active leaves,
different targets do not block one another, queued leaves eventually run after
failures, sessions are not opened before admission, and nested parallel
composition does not deadlock.

### 5.6 Renderers and CLI

Separate event production from output policy in a renderer package or equivalent
layer. The implementing agent may use any widely used, actively maintained Go
library that materially improves terminal rendering, live-region management,
TTY handling, or terminal styling; the choice should be documented in
`DECISIONS.md` when made. Implement:

- a terminal renderer with stable active slots, FIFO hidden-node promotion,
  overflow aggregation, completed summaries, redraw locking, and cleanup;
- a logging renderer with one final summary per started leaf and no progress
  lines;
- a raw JSONL renderer for the complete event stream;
- automatic TTY/non-TTY selection plus explicit renderer mode,
  `ui-live-lines` (default 10), and `max-concurrency` (default 10 per target)
  CLI options.

The exact CLI flag spelling should follow existing CLI conventions, but the
three modes and defaults are fixed by this plan.

The reporting builtin is `ent.report`, not `ent.modules.report`. The
`ent.modules.*` namespace remains reserved for node types and their associated
helpers.

## 6. Testing and verification

Add or update tests in these areas:

- `internal/protocol`: event schema, discriminator, run-scoped IDs at the
  engine boundary, decoding, unknown event forwarding/ignoring, malformed
  lines, and per-session ordering.
- `internal/local` and `internal/remote`: receive-loop handling of events before
  the final response and stream failure behavior. Do not test unsupported
  multiple in-flight requests.
- `internal/python`: request-local `report.start/progress/end`, correlation,
  flushing, automatic end on success/exception, context cleanup, and invalid
  event handling.
- `internal/core`: `:report-templates` data validation and representative
  `prepare` behavior; structural nodes excluded from lifecycle UI entries.
- `internal/engine`: node start/end exactly once, operation templates and
  values updating the containing node, Python operation events never
  overriding engine-owned node fields, progress forwarding, target
  attribution, interleaved events from separate sessions, final outcome
  compatibility,
  bounded per-target concurrency, queued work after failure, wait-for-all, and
  nested-parallel deadlock prevention.
- renderer tests with a fake event stream and clock: live slot updates,
  completed output, overflow indicator, FIFO promotion, template substitution,
  fixed logging prefix fields/format, raw JSONL, and failure formatting.
- CLI tests for TTY auto-selection, non-TTY logging, explicit terminal/log/raw
  modes, and the two independent numeric limits.
- local integration tests using multiple real Python sessions and a long-running
  Python operation that emits start/progress/end events.
- `go test -race ./...` coverage for concurrent reporters, session readers,
  renderer state, and scheduler state.

At each implementation boundary keep `go test -count=1 ./...` passing. Before
completion also run `go vet ./...`, `go test -race ./...`, `make build`, and the
relevant fast/integration Ent suites.

## 7. Decisions settled during review

- One in-flight operation per session is retained; streaming uses a receive
  loop, not a general request multiplexer.
- The concurrency limit is per target/execution domain, with all un-targeted
  local work sharing one local domain.
- Only executable leaf nodes consume concurrency permits or appear in the
  active-node UI.
- Node-specific presentation uses declarative `:report-templates` from
  `prepare` for node-start/node-end; there is no `report` multimethod in this
  milestone.
- The reporting builtin lives in `ent.report`; `ent.modules.*` remains for
  node types and associated helpers.
- Python exposes only `report.start`, `report.progress`, and `report.end` for
  now. Each call supplies its own template and named values. Operation events
  update the containing node but cannot override engine-owned node lifecycle
  fields, and the engine always supplies node-level fallback messages.
- Human output is the default (TTY terminal, otherwise logging); raw JSONL is
  explicitly selectable.
- Logging summaries use the fixed format
  `<TIMESTAMP> [<STATUS>] node=<NODE_NAME> target=<TARGET> — <RENDERED_MESSAGE>`;
  timestamps use UTC RFC 3339 at second precision and status is exactly `[OK]`
  or `[FAILED]`; timestamp, status, node name, and target are mandatory.
  Unnamed nodes use
  `node-<id>`, local execution uses `local`, named targets use their node
  name, and anonymous targets use `node-<id>`. Duration is omitted for now.
- Ctrl-C/user cancellation is deferred and must not be conflated with ordinary
  node failure.
