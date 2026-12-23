# Clojure-style `require` for builtin namespaces and `.ent` files

## Purpose

This document is the implementation plan for adding a controlled, Clojure-style
`(require ...)` form to `.ent` files. It will support an explicit allowlist of
Entfalter-provided namespaces and path-based `.ent` modules, while preserving
the existing distinction between `(graph ...)` loading and namespace loading:
`graph` evaluates a file and registers its nodes in a graph; `require` evaluates
a file for its public definitions and does not add its standalone nodes to the
requiring graph.

`PHASES.md`, `DECISIONS.md`, and `DIARY.md` will be created only after this
plan has been reviewed and is ready for implementation.

## Goal

Enable forms such as:

```clojure
(require '[ent.pygen :as py])
(require '[ent.pygen :refer [define]])
(require '[ent.pygen :refer :all])
(require '["./lib.ent" :as lib])
(require '["/absolute/path/lib.ent" :refer [build-node]])
(require '[ent.core])
```

The implementation must:

- follow Clojure libspec syntax and semantics for `:as`, `:refer`, `:refer :all`,
  `:rename`, and `:exclude`;
- allow a bare requirement with no bindings;
- expose only public vars, including public functions, values, macros, and
  `defnode` constructors;
- keep existing implicit bindings for compatibility: public `ent.core` vars are
  referred into every `.ent` namespace and `py` remains aliased to `ent.pygen`;
- allow `.ent` modules to require their own dependencies recursively;
- resolve relative paths against the file containing the current `require`;
- accept absolute paths;
- canonicalize required paths with absolute normalization and symlink
  resolution;
- cache successful requirements by canonical path and reuse them like Clojure;
- stop the whole Entfalter load/execution with a filename-bearing error if any
  required namespace fails to load.

## Existing behavior to preserve

- `(graph "file.ent")` remains the graph-loading mechanism. It evaluates the
  file and registers nodes produced while evaluating it in the resulting graph.
- `(require '["file.ent" ...])` evaluates the file in an isolated graph and
  discards standalone graph nodes. Public definitions remain available through
  the required namespace. A public var bound to an `ent.node` remains a valid
  value and can be accessed by the requiring file.
- Existing automatic `ent.core` referral and `py -> ent.pygen` aliasing remain.
- Existing `.ent` namespace hermeticity remains in force except that the
  controlled public `require` form is newly available.
- Existing path-valued graph imports, cycle detection, active-load serialization,
  stdout protection, panic recovery, and `rt.CurrentNS` restoration remain.
- Required namespaces are not removed after their first successful load; the
  cache owns their lifetime. The top-level script namespace remains temporary
  and is removed after its load.
- Builtin implementation namespaces `ent.pygen.ast`, `ent.pygen.parser`,
  `ent.pygen.emit`, and `ent.pygen.linker` are not directly require-able.

## Public require surface

### Libspec syntax

Implement the Clojure-shaped call form with one or more quoted libspecs:

```clojure
(require '[lib.ns])
(require '[lib.ns :as alias])
(require '[lib.ns :refer [one two]])
(require '[lib.ns :refer :all])
(require '[lib.ns :refer :all :exclude [private-name]])
(require '[lib.ns :refer [old] :rename {old new}])
(require '[lib.ns :as alias]
         '["relative/path.ent" :refer :all])
```

The first element of a libspec may be either:

- a namespace symbol, resolved only against the explicit builtin allowlist; or
- a string ending in `.ent`, resolved as a path relative to the current file or
  as an absolute path.

The supported options are `:as`, `:refer`, `:rename`, and `:exclude`.
`:reload`, `:reload-all`, and other Clojure options are out of scope. Invalid
option shapes, duplicate options, invalid aliases, unknown vars, private vars,
conflicting aliases, and conflicting referred names are errors.

`require` returns `nil` after all specs have loaded and bindings have been
applied. A bare spec loads and caches the namespace without adding bindings.

### Visibility and bindings

Only public vars in the target namespace are eligible. Private vars remain
private and must not be made available through an alias or `:refer`.

- `:as alias` installs a namespace alias; qualified lookup sees public vars.
- `:refer [names]` imports the named public vars into the current namespace.
- `:refer :all` imports all public vars, subject to `:exclude`.
- `:rename {source target}` changes the local referred name and applies to the
  selected referred vars.
- `:exclude` removes names from the `:refer :all` selection; excluding a name
  that is not public is harmless only when it is not otherwise requested.
- Public macros are treated as public vars and follow the same rules.
- A public var containing an `ent.node` is imported as a value; importing it
  does not append that node to the current graph.

Bindings must use the runtime's namespace APIs (`Alias`, `ReferList`, and
`ImportVar` or equivalent) so aliases remain namespace-qualified and imported
vars retain their original var identity and metadata.

## Namespace allowlist and cache

The initial builtin allowlist is exactly:

```text
ent.core
ent.pygen
```

The allowlist is explicit and must not be inferred from `rt.AllNSes()`. This
prevents `.ent` files from requiring `let-go` implementation namespaces such as
`io`, `string`, `hash`, or Entfalter's internal `ent.pygen.*` namespaces.

Builtin namespaces are already initialized before `.ent` evaluation. Requiring
a builtin is idempotent and uses the existing namespace object.

Path requirements use a process-global cache protected by the existing load
serialization mutex:

```text
canonical absolute path -> loaded module namespace
```

Canonicalization must:

1. reject an empty path and paths that do not end in `.ent`;
2. resolve relative paths against the requiring file's directory;
3. make the path absolute and clean it;
4. resolve symlinks with `filepath.EvalSymlinks`;
5. use the resulting canonical path as the cache key.

The namespace name for a path module is not derived directly from the path.
Use a deterministic valid name such as:

```text
ent.scripts.path_<sha256-hex-of-canonical-path>
```

The hash is an implementation detail; callers use the `:as` alias or
`:refer` bindings. This permits files with the same basename in different
directories to coexist.

Successful modules remain registered and cached for the process lifetime. A
module that fails to load produces an error and the entire Entfalter execution
stops; no partially initialized module may be published as a successful cache
entry.

## Required `.ent` module loading

Add a separate required-module loader in `internal/load` while keeping the
existing graph file loader behavior intact.

When a path module is not cached:

1. read the canonical file;
2. create its deterministic `ent.scripts.path_<hash>` namespace;
3. refer public `ent.core` vars and preserve the implicit `py` alias;
4. evaluate the file with `rt.CurrentNS` set to the module namespace;
5. provide the module with the same `require` callback, so nested relative
   requirements resolve against the module's own directory;
6. evaluate into a fresh isolated graph/load context;
7. discard that graph after evaluation, without appending its nodes to the
   requiring file's graph;
8. publish the namespace to the cache only after evaluation succeeds;
9. restore the caller's current namespace and load context on every exit.

Definitions created by the module stay in its namespace. Top-level standalone
node forms may create nodes in the isolated graph, but those nodes are not
registered in the requiring graph. If a public `def` stores a node value, the
var remains accessible through the required namespace.

Required modules may themselves require builtin namespaces and other path
modules. Maintain an active canonical-path loading stack and reject cycles with
an error that shows the path chain. A failed dependency propagates as a load
error and aborts the top-level Entfalter execution.

The current top-level `.ent` namespace remains a temporary
`ent.scripts.<NAME>` namespace. It may require cached path modules but is not
itself added to the module cache.

## Implementation design

### `internal/core`

- Add a private Go primitive, for example `require*`, to the `ent.core`
  namespace. It receives the evaluated libspec values and applies the require
  operation to the current script namespace.
- Add a public Let-Go `require` function in `internal/core/core.lg` that forwards
  its variadic specs to the private primitive, or expose the validated native
  implementation directly if that is necessary for compiler/runtime behavior.
- Remove `require` from `internal/load.excludedCoreNames` only after the new
  controlled implementation is available; do not restore the runtime's generic
  filesystem `require`.
- Keep parsing and validation of symbols, strings, option keywords, vectors,
  refer lists, rename maps, and excludes in a focused Go implementation so it
  can access namespace and loader state safely.
- The primitive must resolve builtin symbols only from the explicit allowlist,
  never through arbitrary global namespace lookup.
- The primitive must obtain the current namespace and active file base directory
  from the active load context and use a path-module loader callback supplied by
  `internal/load`. It must reject calls when no file-load context is active,
  with a clear error such as `require: only available while loading a .ent
  file`; this prevents `require` from running inside node execution callbacks
  such as a `defnode` `run` body. Load-time evaluation, including nested
  required modules and load-time function calls, remains allowed.

### `internal/core` load context

Extend the active load state/callback contract without creating a package cycle:

- retain the existing graph and relative-path graph loader;
- add a required-module namespace loader callback carrying the current base
  directory and active require stack;
- preserve the callback through nested load contexts and restore all prior state
  with `defer`;
- ensure nested module evaluation does not reacquire `graphMu` or `loadMu`.

### `internal/load`

- Add the module cache, canonicalization, hash namespace generation, and active
  require stack to the serialized loader state.
- Separate `loadGraphFile` behavior from `loadRequiredModule` behavior rather
  than making `(graph ...)` retain namespaces.
- Reuse the existing syntax validation, panic recovery, `*out*` discard, and
  filename error wrapping for required modules.
- Ensure a failed load removes any provisional cache entry/namespace and never
  leaves a partially initialized module available for a later successful
  lookup.
- Add helpers for applying libspec options with Clojure visibility and conflict
  semantics.

### `internal/pygen` and builtin namespace exposure

No new public namespaces are added. `ent.pygen` remains the public namespace;
its `ast`, `parser`, `emit`, and `linker` namespaces remain implementation
helpers and are excluded from the allowlist.

## Testing

Add focused tests covering:

1. **Builtin requirements**
   - bare `(require '[ent.pygen])`;
   - `:as` alias lookup;
   - explicit `:refer` lookup;
   - `:refer :all`;
   - `:rename` and `:exclude`;
   - multiple libspecs in one form;
   - requiring `ent.core` through an alias/refer;
   - rejection of non-allowlisted namespaces, including
     `ent.pygen.ast`, `io`, and `string`;
   - private vars are not accessible.
2. **Path requirements**
   - relative and absolute `.ent` paths;
   - nested relative requirements resolve against the dependency's directory;
   - `:as`, `:refer`, `:refer :all`, `:rename`, and `:exclude` for path modules;
   - public functions, values, macros, node constructors, and node-valued defs
     are accessible;
   - standalone module nodes do not appear in the requiring graph;
   - invoking a required public node constructor from the caller does append a
     newly created node to the caller's graph;
   - same-basename files in different directories receive distinct hashed
     namespaces;
   - canonical path and symlink aliases share one cached module.
3. **Caching and failures**
   - repeated requirements evaluate a module once and reuse its var identity;
   - nested dependency caching works;
   - missing files, malformed forms, invalid libspecs, unknown/private refers,
     alias conflicts, and module runtime errors stop loading with clear errors;
   - cyclic path requirements report the cycle and abort execution;
   - failed modules are not published as successful cache entries.
4. **Compatibility and isolation**
   - existing implicit `py` alias and core referral still work;
   - existing `(graph "file.ent")` behavior still registers nodes and does not
     populate the require cache;
   - top-level script namespaces are still cleaned up;
   - required module namespaces remain available in the cache;
   - repeated and concurrent top-level loads remain race-free.

## Verification

Run:

```text
go test -count=1 ./...
go test -race ./...
go vet ./...
gofmt -l .
make build
```

Also run targeted loader tests for builtin requirements, path requirements,
cache identity, symlink canonicalization, cycle errors, and graph-vs-require
node registration.

## Explicit non-goals

- `:reload`, `:reload-all`, or arbitrary runtime namespace loading.
- Requiring arbitrary namespaces from the global `let-go` registry.
- Direct requiring of Entfalter implementation namespaces under `ent.pygen.*`.
- Making `(graph ...)` cache or retain a file namespace.
- Adding a new project-root/module search path.
- Supporting non-`.ent` path modules.
