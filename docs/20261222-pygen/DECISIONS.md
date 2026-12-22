# Design decisions

## Purpose and rules

This file records the design decisions that shape the implementation of this
milestone.

- It is deliberately separate from `PHASES.md` (ordered work) and `DIARY.md`
  (append-only progress log):
  - A **phase** is finished and then never changes.
  - A **decision** stays in force and is referenced by several phases until
    it is explicitly superseded.
  - `DIARY.md` records *that* a decision was resolved, not the decision itself.
- Decisions are never deleted. When a decision changes, mark the old one
  `superseded by Dn` and add a new decision entry.

## D1 — `ent.pygen` is a dependency-free let-go package

`internal/pygen` embeds `ast.lg`, `parser.lg`, `emit.lg`, `linker.lg`, and
`core.lg` and compiles them into `ent.pygen.ast`, `ent.pygen.parser`,
`ent.pygen.emit`, `ent.pygen.linker`, and `ent.pygen` in dependency order,
saving/restoring `rt.CurrentNS`. It depends only on `let-go` and the standard
library; it knows nothing about graphs, nodes, exec, or qemu-vm. Embedded `.lg`
files omit `(ns ...)`; `pygen.go` wires aliases (`str`→`string`, `ast`, `emit`,
`linker`, `parser`, `hash`) and exclusions (`alias`, `compare`) explicitly.

## D2 — Var metadata lookup goes through Go natives

`ent.pygen.linker` installs `var-ns*`, `var-name*`, and `resolve-dep-var*`.
`resolve-dep-var*` resolves a `::dep` keyword relative to the origin var's
`NSRef` when the keyword's namespace matches the origin's, falling back to
`rt.LookupNS`. This keeps `::helper` resolution working after `internal/load`
has removed `ent.scripts.<NAME>` from the global registry, because a var keeps a
direct namespace pointer alive as long as it is reachable.

## D3 — `defnode` stores its run handler on the operator var

`defnode` expands to a `defn` constructor plus a `(fn [ctx node] ...)` handler
attached to the operator var's metadata under `:ent.core/run-fn`. `run-node`
dispatches unknown operators through a `:default` method that looks the handler
up. This means repeated `.ent` loads never add entries to the global
`ent.core/run-node` multimethod; when the graph is dropped, its vars and
closures are collected with it. Explicit `defmethod`/`RegisterMethod` still win.

A node only enters the graph through `commit-node*`, which rejects already
registered nodes and mismatched operators, so a throwing `prepare` can never
leave a half-registered node behind.

## D4 — No bootstrap program; operators install lazily

`internal/python/stub.py` starts with only the `eval` kernel.
`engine.execContext` opens the session lazily and `requestID` starts at 0, so
the first `EnsurePythonOp` sends `request_id: 1`. `py-rpc` skips transpilation
and installation entirely when `HasPythonOp` reports the wire operator is
already present in the session.

## D5 — pygen adaptations forced by the `let-go` reader

These are behavioural adaptations of the port, not features of the original:

- `let-go`'s reader expands `#{...}` into a `(hash-set ...)` call form (with
  reversed element order) rather than a literal set value. `parser.lg`
  recognizes `hash-set` as a set literal so `#{1 2}` still compiles to a Python
  set; `parse-expr`'s `set?` branch remains for programmatically-constructed
  sets.
- `let-go`'s reader rejects `://` as a keyword, so floor division uses the
  valid AST keyword `:floor-div` while the surface syntax stays `//`.
- `not=` is not a pygen comparison symbol; pygen code uses `!=` (which also
  exists in Clojure).
- pygen has no `do`/multi-statement `if`: multi-statement branches are vectors
  (the parser maps them to statement lists).
- `if-else` rejects a literal `nil` branch (the original does too, via `nil?`),
  so conditional expressions returning `None` use a real `if` statement.
- Adjacent string literals are not a pygen construct; multi-line strings are
  written as a single escaped literal.

## D6 — `.ent` scripts get `py` and early `rt.CurrentNS`

`internal/load` pre-aliases `py` → `ent.pygen` on every script namespace and
sets `rt.CurrentNS` to that namespace before `validateSyntax`, so auto-resolved
keywords (`::helper`, `::py/foo`) bind correctly and no filesystem `require` is
needed. `require` stays excluded from `.ent` files.
