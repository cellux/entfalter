# Decisions

## Purpose

This file records the design decisions that shape the implementation of the
milestones in `PLAN.md`. Decisions remain in force across phases until they are
explicitly superseded; superseded decisions are retained and linked to their
replacements.

## D1 — `internal/modules` ships source, `internal/load` compiles it

`internal/modules` is a leaf package that only embeds `.ent` source and exposes
a registry (`Lookup`, `IsBuiltin`, `Names`). It has no dependency on
`internal/core` or `internal/load` and compiles nothing during package
initialization. All compilation, namespace preparation, caching, and error
recovery stay in `internal/load`, where the load lock and import stack already
live.

## D2 — One namespace-preparation path for path and builtin modules

Builtin modules are compiled by the same `evalScriptLocked` routine as path
modules, so they see exactly the same environment (public `ent.core` vars
referred unqualified, the automatic `py` alias, unmapped restricted core names,
`*out*` redirection, `*file*` binding, and controlled `require`). An `embedded`
marker is threaded through the load state; while set, a filesystem-relative
`require` is rejected before it can resolve against the caller's `baseDir`.

## D3 — Lazy, atomic, cycle-safe builtin initialization

A builtin module is compiled on its first `require`, not at `ent` startup. Its
namespace is cached process-globally on success. A failed initialization removes
the partial namespace and cache entry so a later independent `require` retries.
An in-progress builtin stack, separate from the namespace registry, makes a
recursive builtin require report a clear cycle instead of observing a partially
compiled namespace (the registry already contains the in-progress namespace, so
the resolver consults the builtin loader before trusting `rt.LookupNS`).

## D4 — `*file*` carries the caller's location; Python derives the directory

`internal/core/qemu_vm.lg` used the internal `active-base-dir*` primitive. The
builtin module must not depend on QEMU-specific core internals, so it uses the
standard `*file*` dynamic value instead. The normalized config carries
`base_file` (the calling `.ent` file's path) and the Python path resolver derives
the declaring directory with `os.path.dirname`, falling back to the current
working directory when `*file*` is absent. The embedded module's own path
(`internal/modules/qemu.ent`) is never used as a base because `prepare` runs in
the caller's file scope.

## D5 — Targetability is declarative `:target` node data

The separate `RegisterTarget`/`LookupTarget` storage is removed. A running `vm`
node returns itself with `:result` and a typed `:target` descriptor; a
non-running result removes a stale `:target`. `:target` is structurally
validated (a map with a keyword `:type`) whenever node data is recorded, while
type-specific validation happens when `(run ...)` consumes the value. `:ssh` is
the only supported type in this milestone; an unknown type stays as node data
and fails clearly when consumed.

## D6 — Child-produced targets never cross a child-context merge

Both SSH target subcontexts and parallel/test-suite branches merge ordinary
child nodes back under the existing rules, but strip the reserved `:target` key.
If the parent already holds a snapshot for the same canonical `*graph.Node`, its
own controller-side `:target` is preserved while the child's non-target fields
are merged. This keeps a target such as `127.0.0.1` observed inside an SSH
session from being reinterpreted from the controller's network perspective. A
target subcontext remains fresh per target (state does not leak between
sequential target runs); parallel branches inherit a read-only parent snapshot so
they can read an inherited `:target` while they run.
