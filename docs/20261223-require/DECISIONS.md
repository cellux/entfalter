# Design decisions

## Purpose

This file records the design decisions that shape the implementation of the
`PLAN.md` milestones. Decisions remain in force across phases until explicitly
superseded; superseded decisions are retained.

## D1 — No wholesale reuse of let-go's `require`

let-go's native `require` (`rt.CoreRequiref`) supports only `:as` and `:refer`
(all or an explicit vector), accepts only `ArrayVector` libspecs, and resolves
namespaces through the generic filesystem `nsLoader`. It has no `:rename`,
`:exclude`, path `.ent` specs, graph-vs-module distinction, canonical-path
cache, cycle detection, or allowlist. The `:rename` support in the Lisp `ns`
macro is an expansion-time `def`, and it has no `:exclude` at all.

Decision: implement Entfalter's controlled `require` as a Go primitive with its
own parser and validation, exactly as `PLAN.md` requires, and reuse let-go's
namespace *binding* API (`Alias`, `ReferList`, `ImportVar`) rather than
reimplementing binding metadata. The runtime's generic `require` is not
restored.

## D2 — Private Go primitive plus public Let-Go wrapper

`ent.core/require*` is a private native that owns parsing, allowlist resolution,
module loading, and binding application. `ent.core/require` is a public
variadic wrapper in `core.lg` that forwards its quoted specs. `require` is
removed from `load.excludedCoreNames`; `ns.Exclude("require")` silences let-go's
warn-on-core-shadow for the deliberate shadow of `clojure.core/require`.

## D3 — Explicit builtin allowlist

Builtin symbols resolve only against the literal set `{ent.core, ent.pygen}`.
The allowlist is never derived from `rt.AllNSes()`, so `let-go` implementation
namespaces (`io`, `string`, `hash`, `let-go.*`) and `ent.pygen.ast/parser/emit/
linker` stay unreachable.

## D4 — Referred names go through `ReferList`; renames through `ImportVar`

Plain `:refer`/`:refer :all` selections are installed with
`Namespace.ReferList`. This keeps refers separate from interns, so a later
`(def name ...)` in the requiring namespace shadows the refer instead of
re-rooting the source var (the failure mode of installing refers with
`ImportVar`). `:rename` targets use `ImportVar`, which maps the receiving
namespace's local name directly to the original var so `@renamed` derefs it to
the source value and var identity is preserved. `:as` uses `Alias`.

Known consequence: `ReferList` is keyed by target namespace, so two separate
`require`s of the *same* namespace with disjoint `:refer` lists replace rather
than union their selections. This matches let-go's own `refer-list`-based `ns`
macro behavior.

## D5 — Process-global module cache under `loadMu`

Path modules are cached by canonical absolute path in a package-level map. The
map is protected by the existing `loadMu`, which is held for the whole
top-level load and therefore for every nested `require`, so no new lock is
introduced. Cache keys require `filepath.EvalSymlinks`, so a file and its
symlink aliases share one namespace and one set of vars.

## D6 — Deterministic hashed module namespace names

A required module's namespace is `ent.scripts.path_<sha256-hex-of-canonical-
path>`. Hashing decouples the namespace name from the file path, so
same-basename files in different directories coexist and callers address
modules only through `:as`/`:refer`.

## D7 — Namespace lifetime

The top-level `.ent` namespace remains temporary (`temporary=true`) and is
removed after its load. A required module namespace is removed on failure but
kept on success (`temporary=false`), and only published to the cache after its
evaluation returns nil.

## D8 — `require` is load-time only

`require*` reads the active load state; with none it fails with
`require: only available while loading a .ent file`. Because node `run` bodies
execute outside a load context, they cannot load namespaces. Builtin requires
need only an active load; path requires additionally need the module loader
(always present for real `.ent` loads).

## D9 — Unified cycle/stack detection

Required modules push the same `loadFrame` stack used by `(graph ...)` imports,
so cycles that cross graph imports and requires are detected, and the error
renders the active path chain via `pathChain`.
