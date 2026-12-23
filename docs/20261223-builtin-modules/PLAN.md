# Builtin QEMU module

## Purpose

This document specifies the migration of Entfalter's QEMU node from the
built-in `ent.core/qemu-vm` symbol to a lazily loaded builtin module named
`ent.modules.qemu`, whose public constructor is `vm`.

The change is intentionally breaking. User programs will write:

```clojure
(require '[ent.modules.qemu :as qemu])

(qemu/vm {:name "test"
          :image "image.qcow2"})
```

The plan also establishes the conventions that future modules should follow
when moving from ordinary path modules into builtin modules.

## Goals

1. Move the public QEMU node out of `ent.core` and expose only
   `ent.modules.qemu/vm`.
2. Make builtin modules lazy: requiring a builtin compiles it on first use and
   subsequent requires reuse the initialized namespace.
3. Compile builtin module source with the same baseline environment as user
   `.ent` modules, minimizing the friction of promoting a useful user module to
   a builtin.
4. Store the QEMU module as ordinary `.ent` source at
   `internal/modules/qemu.ent`.
5. Keep QEMU behavior, configuration validation, Python operator behavior,
   persistence, idempotency, and target execution semantics unchanged except
   for the API and target-data changes described below.
6. Make targetability declarative: a node is targetable when its returned node
   data contains a valid `:target` map. `(run target subgraph)` reads that map
   from the target node's effective runtime data instead of consulting a
   separately registered target table.
7. Use Clojure/let-go's standard dynamic `*file*` value for file-relative
   behavior. Relative paths are resolved from the file that calls `qemu/vm`,
   never from the embedded module source.
8. Update all repository-owned examples, integration fixtures, tests, and
   user-facing documentation to the new API.

## Non-goals

- No compatibility alias for `qemu-vm` will remain in `ent.core`.
- No new `deftarget` macro will be introduced in this change.
- No user-visible protocol contract is changed. Pygen-generated operator
  identifiers are derived from the defining var's namespace and name, so moving
  the private Python operator necessarily changes that internal identifier;
  tests must accept the new generated name rather than adding special naming
  support to preserve the old one.
- No general filesystem module packaging redesign beyond what is needed for
  builtin module loading and shared namespace preparation.

## Current implementation relevant to the change

- `internal/core/qemu_vm.lg` is embedded and compiled directly into
  `ent.core`; it defines public `qemu-vm` and private QEMU helpers.
- `internal/core/core.go` owns core initialization and embeds the QEMU source.
- `internal/core/require.go` resolves an explicit allowlist of builtin
  namespaces, currently including `ent.core` and `ent.pygen`.
- `internal/load/load.go` creates user namespaces by referring public
  `ent.core` vars and aliasing `py` to `ent.pygen`, then evaluates `.ent` files.
- `let-go` provides `core/*file*`, bound by `rt.WithFile` while a file is being
  evaluated.
- `ExecContext` currently stores target descriptions separately through
  `RegisterTarget`/`LookupTarget`, and `register-target*` is the core primitive
  used by QEMU.
- `RunNode` accepts a node returned by a node handler and stores its returned
  data as the effective runtime snapshot.

## Design

### 1. Ordinary module source and builtin source registry

Create an `internal/modules` package that has no dependency on `internal/core`
or `internal/load`. It embeds `qemu.ent` and exposes builtin module metadata or
source through a small registry API. The package is responsible only for
shipping module source; it must not compile the source during package
initialization.

The source moves from `internal/core/qemu_vm.lg` to:

```text
internal/modules/qemu.ent
```

The source is written as ordinary module code. It defines `vm`, uses the
standard automatically provided `py` alias and public core forms such as
`defnode` and `py-rpc`, and does not call QEMU-specific core primitives.
Builtin module source may require other builtin modules by namespace, but it
must not require relative filesystem `.ent` modules: embedded source has no
meaningful filesystem-relative dependency location. Such a require must fail
with a clear error.

Private helper names should use the module-local `vm` naming convention where
that improves clarity (`vm-keys`, `normalize-vm-cfg`, `vm-op`, etc.). The
transport-level Python operator identifier may remain `qemu_vm` if retaining it
avoids an unrelated protocol change.

### 2. Lazy builtin initialization

Extend the existing controlled `require` path so builtin namespace symbols can
be initialized lazily. `ent.modules.qemu` is an allowed builtin namespace, but
it is not compiled by `internal/core` startup and need not exist in the runtime
namespace registry before its first require.

The active load context will provide a builtin-module resolver to the core
require primitive. On `require '[ent.modules.qemu ...]`, the resolver will:

1. find the source in the `internal/modules` registry;
2. create the `ent.modules.qemu` namespace if it has not already been loaded;
3. prepare it with the same baseline environment as user `.ent` namespaces;
4. compile `qemu.ent` into it while preserving and restoring
   `rt.CurrentNS`, `*out*`, `*file*`, and load state;
5. cache the successfully initialized namespace for subsequent requires;
6. remove an incompletely initialized namespace on failure so a failed load
   cannot leave a partially defined builtin behind.

The existing path-module resolver remains responsible for filesystem `.ent`
modules. Builtin and path module loading should share namespace preparation,
visibility, error recovery, and conflict behavior wherever their source model
allows.

The shared preparation contract for builtin and user modules is:

- normal let-go core environment;
- public `ent.core` vars referred unqualified;
- the automatic `py` alias for `ent.pygen`;
- the same restricted names/unmapping used for user `.ent` files;
- controlled `require` behavior while a load is active;
- no implicit aliases that exist only for QEMU.

The builtin resolver must not eagerly compile QEMU merely because `ent` is
started. Requiring `ent.core` or `ent.pygen` must not initialize QEMU. Builtin
initialization is atomic: a failed initialization removes any partial namespace
and cache entry, returns an error from `require`, and aborts the current `ent`
invocation before later forms are evaluated. The CLI reports the error and
exits nonzero; library callers receive the error. A later independent require
may retry because no broken state is cached. An in-progress builtin stack must
be tracked separately from the namespace registry so recursive builtin
requires report a clear cycle instead of observing a partially compiled
namespace.

When compiling builtin source, the active module loader must know that the
current module is embedded. A relative path libspec from builtin source is
rejected before it can accidentally resolve against the caller's `baseDir`.
Builtin dependencies are namespace-based only.

### 3. QEMU public surface

Change the module definition from:

```clojure
(defnode qemu-vm [cfg] ...)
```

to:

```clojure
(defnode vm [cfg] ...)
```

Only `vm` is public in `ent.modules.qemu`. QEMU validation helpers, the
Python operator, ISO helpers, and other implementation vars remain private.

The node's behavior and accepted configuration keys remain unchanged. The
normalized configuration will use the standard `*file*` dynamic value to carry
the calling `.ent` file's path into the Python operator. The Python path
resolver will derive the declaring directory from that path and fall back to
the current working directory when `*file*` is absent. The embedded source
path `internal/modules/qemu.ent` must never become the base for a user's QEMU
paths.

### 4. Declarative target data

Remove the QEMU-specific call to `register-target*`. A running QEMU node will
return itself with both its result and an explicitly typed target descriptor,
conceptually:

```clojure
(assoc node
       :result res
       :target (when (= "running" (get res :state))
                 (assoc res :type :ssh)))
```

The implementation must remove a stale `:target` when a subsequent invocation
returns a non-running state, rather than retaining an old target association.

`:target` is authoritative node state. When a returned node contains `:target`,
recording the node performs structural validation: the value must be a map with
a keyword `:type`. Type-specific validation occurs when `(run ...)` consumes
the value. `:ssh` is the only supported type in this milestone; unknown types
may remain as node data but fail clearly when passed to `(run ...)`. The same
structural validation applies to all runtime node-data writes so malformed
reserved target data cannot be stored through a custom execution operation.

When `(run targets subgraph)` executes, `run-targets*` will resolve each target
node's effective runtime data through the existing node-data mechanism, extract
`:target`, validate the selected type's required fields, and convert an `:ssh`
map into the internal Go `Target` used by SSH execution. Missing or malformed
target data will produce an indexed, actionable error. The SSH descriptor uses:

```clojure
{:type :ssh
 :host "..."
 :port 2222
 :user "..."
 :key_path "..."}
```

The internal `Target` Go type and `RunOnTarget` transport operation remain
useful; only the separate registration/lookup storage is removed. `ExecContext`
will no longer expose `RegisterTarget` or `LookupTarget`, and engine parallel
contexts will no longer copy target tables.

Ordinary node data from a child context continues to be merged back under the
existing node-state rules, but `:target` descriptors never cross a child-context
boundary. This applies both to SSH target subcontexts and to parallel/test
branch contexts. A child may read an inherited parent `:target` while it runs,
and a child node may hold its own `:target`, but that child value is stripped
before any state is merged upward. `:result`, `:status`, and other ordinary
fields remain eligible for propagation.

If the parent already has a snapshot for the same `*graph.Node`, its own
controller-side `:target` is preserved while the child's non-target fields are
merged. If it has no snapshot, child state may create ordinary parent state but
never a parent `:target`. The graph identity remains the original node pointer;
no node copy or replacement is created. This prevents a target descriptor such
as `127.0.0.1` produced inside an SSH session from being interpreted from the
controller's network perspective.

### 5. Migration and compatibility

Remove the `qemu-vm` definition from `ent.core` entirely. Calls without the
module require must fail as unresolved symbols, and requiring the module must
be necessary before `qemu/vm` resolves.

Update all repository-owned uses in:

- `examples/qemu_exec.ent`;
- `tests/integration/*.ent` QEMU fixtures;
- core/module/load/engine tests that refer to `qemu-vm` or inspect its old
  namespace;
- comments and user-facing documentation that describe the old API.

Internal tests that exercise private QEMU behavior should locate the operator
through `ent.modules.qemu` after loading the builtin, not through
`ent.core/qemu-vm`.

### 6. Verification

The implementation must verify at least:

- `ent.modules.qemu` is not compiled during ordinary startup;
- requiring the builtin creates it lazily and aliases it as `qemu`;
- `qemu/vm` is the only public QEMU constructor and the old unqualified
  `qemu-vm` is unavailable;
- repeated requires are idempotent and do not duplicate definitions or fail
  alias conflict checks;
- builtin source receives the same core/public/`py` environment as a user path
  module;
- `qemu.ent` can be evaluated as an ordinary path module in a test fixture
  without builtin-only aliases or primitives;
- QEMU validation, normalized configuration, Python transpilation, image
  handling, VM lifecycle, idempotency, and cleanup tests continue to pass;
- running QEMU nodes expose a typed `{:type :ssh ...}` `:target` descriptor in
  their runtime data;
- structural target validation happens when node data is recorded, while
  type-specific validation happens when `(run ...)` consumes it;
- `(run vm subgraph)` extracts target data from node state and executes against
  the expected SSH target;
- missing, malformed, unsupported, stopped, or absent target data fails safely
  and does not reuse stale target information;
- ordinary node state from nested target runs and parallel branches follows
  existing merge rules, while child-produced `:target` descriptors are
  excluded from every upward child-context merge;
- parallel and nested graph execution preserves node data semantics without a
  target registry;
- all migrated examples and integration fixtures use the explicit module
  require and `qemu/vm` form;
- the full Go test suite and race-sensitive tests remain green.

## Implementation notes

The exact registry/resolver function signatures between `internal/modules`,
`internal/load`, and `internal/core`, and the shared namespace-preparation
helper location, remain implementation choices. They must preserve the load
lock/import-stack behavior and the namespace environment shared by user and
builtin modules. The resolver must retain an embedded-module marker so
relative path requires from builtin source cannot use the caller's base
`baseDir`.
