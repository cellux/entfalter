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

## D1 — Node reporting goes through a narrow `Reporter` interface

`internal/engine` defines `Reporter.NodeResponse(node, resp, raw)` and the
`jsonlReporter` implementation writes `raw` unchanged. `NewJSONLReporter(w)`
takes the destination and `DefaultReporter()` returns one pointed at the
unexported `defaultOutput` seam (os.Stdout in production). `Run` and `Execute`
accept a `Reporter`; a nil reporter falls back to `DefaultReporter()` inside
`Execute`. Only validated node responses flow through the interface — CLI,
load, bootstrap, transport, protocol, and close/wait failures stay Go errors
printed by `main`. A reporter error aborts the run immediately (wrapped, never
`ErrNodeFailed`).

## D2 — Loaded files get deterministic `ent.scripts.<NAME>` namespaces

`load.Source` derives the namespace from `filename`: basename, `.ent` suffix
stripped, validated against `^[A-Za-z][A-Za-z0-9_-]*$`, then prefixed with
`ent.scripts.`. Rejected (with filename-bearing errors, before any namespace is
created): empty names, trailing path separators, `.`/`..`, empty identifiers,
leading digits, dots, and other punctuation. Dots stay reserved for future
multi-level `ent.scripts.DIR.NAME` namespaces. This keeps user scripts cleanly
separated from `ent.core` (a `core.ent` file becomes `ent.scripts.core`).

Each load creates the namespace fresh and removes it with
`defer rt.RemoveNS(nsName)`; `rt.CurrentNS` is saved and restored around the
evaluation. `loadMu` still serializes loads, so concurrent loads of the same
filename each see a clean namespace.

## D3 — `internal/graph` is generic over `vm.Value`

`graph.Node` is `{ID, Name, Op string, Args []vm.Value}` and
`Graph.Add(op string, args ...vm.Value)` copies the args slice. `Command`,
`StringCommand`, and `ListCommand` are gone; the graph has no `exec`-specific
knowledge, so future node types are just different ops.

## D4 — `exec` lives in embedded let-go code (`ent.core/core.lg`)

`internal/load/core.lg` is embedded and compiled at init into the internal
`ent.core` namespace. It defines the public `exec` (arity 1) and private
helpers, and does all argument validation in Lisp: strings pass verbatim;
anything `sequential?` is `(vec ...)`-materialized, rejected when empty, and
checked element-by-element with clear "element N is <type>, want string"
errors; everything else is rejected with the formatted type. Types are
formatted via `(if (nil? x) "nil" (str (type x)))` because `(type nil)` is nil
and `(str nil)` is "".

All public vars of `ent.core` are referred into each `ent.scripts.<NAME>` with
`:refer :all` (`ns.Refer(core, "", true)`), so `exec` is unqualified in `.ent`
files while `^:private add-node*` is not. The file namespace's `AllVars`
therefore contains only vars the `.ent` file itself defines. Standard Clojure
shadowing follows: `(def exec (exec "date"))` fails because the local `exec`
var is interned unbound before the RHS runs, while `(let [n (exec "date")]
(def exec n))` names the node `exec`.

## D5 — `add-node*` is a private Go primitive bound to the active graph

Go registers a single variadic native in `ent.core`: `add-node*` validates a
non-empty `vm.String` operator, requires an active load, appends
`activeGraph.Add(op, args...)`, and returns the opaque `*nodeValue`. It is
marked private through `(*vm.Var).SetPrivate()` and is never referred into
script namespaces. `activeGraph` is a package var set only for the duration of
`source(...)` and cleared with `defer`; because `loadMu` serializes loads it
needs no additional synchronization. Calling the primitive outside a load
errors.

## D6 — `ent.core` is initialized eagerly and preserved

`init()` creates `ent.core`, installs `add-node*`, and compiles `core.lg`, all
with `rt.CurrentNS` saved and restored so package initialization does not leave
the runtime pointed at `ent.core`. Creating it in `init` also means
`rt.AllNSes()` already contains it before any test measures the registry, so
`TestNamespacesDoNotLeak` passes in isolation. Loads never remove `ent.core`.

## D7 — `protocol.NodeRequest` uses an explicit type switch

`NodeRequest(requestID, node) (Request, error)` validates the node, guards lazy
realization with `defer vm.RecoverPanic(&err)`, and encodes each argument with
an explicit `vm` type switch. The switch deliberately spells out every accepted
type: let-go sets and records implement `vm.Seq`/`vm.Sequable`, so a generic
fallback would wrongly accept them. Handled: nil/`vm.NIL`, `vm.Boolean`, `vm.Int`, `vm.Float`,
`vm.Float32` (NaN/±Inf rejected), `vm.String`, ordered sequentials
(`vm.ArrayVector`, `vm.PersistentVector`, `*vm.List`, `*vm.Cons`, `*vm.LazySeq`
resolved before reading, `*vm.Range`), and string-keyed maps (`vm.Map`,
`*vm.PersistentMap`, `*vm.SortedMap`). Empty collections marshal as `[]`;
everything else (sets, records, transients, functions, symbols, keywords,
opaque node values) errors. `engine.Execute` builds the request before
`Session.Send`, so an encoding failure stops before anything is sent.
