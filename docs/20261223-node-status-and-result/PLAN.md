# Plan: Context-Aware `node-status` and `node-result` Helpers

## 1. Goal and motivation

Downstream Ent expressions often need to inspect a preceding node's runtime
state. The current spelling passes the execution context through every lookup:

```clojure
(get (:result (resolve-node ctx shell-out)) :stdout)
(:status (resolve-node ctx failing))
```

This is correct but unnecessarily verbose, especially in checks. This
milestone adds two public `ent.core` helpers:

```clojure
(node-status shell-out)
(node-result shell-out)
```

`node-result` also provides convenience arities for the common `get` and
`get-in` forms:

```clojure
(node-result shell-out :stdout)
(node-result foo [:foo :bar :baz])
(node-result foo :stdout "default")
(node-result foo [:foo :bar :baz] "default")
```

The helpers use a hidden dynamically bound `*ctx*` in the background. They keep
the runtime context implicit without changing the existing node model or
requiring changes to `let-go`.

All current examples and tests should be rewritten to use these helpers where
they are inspecting a node's `:status` or `:result`. Existing `resolve-node`
coverage remains where it tests the general runtime-snapshot API or where a
whole resolved node is needed.

## 2. Scope and non-goals

### In scope

- Add a private dynamic `ent.core/*ctx*` var.
- Bind `*ctx*` for the dynamic extent of every node `run` invocation.
- Add public `ent.core/node-status` and `ent.core/node-result` helpers.
- Make the helpers resolve the referenced node through the active execution
  context, returning the node's current runtime `:status` or `:result`.
- Add `node-result` arities for direct-key lookup, vector-path lookup, and
  defaults, matching the corresponding `get`/`get-in` behavior.
- Raise an explicit error when either helper is used without an active
  execution context.
- Raise an explicit error when either helper receives a non-`ent.node` value.
- Return `nil` when the active context exists but the referenced node has no
  `:status` or `:result` value.
- Preserve the existing `resolve-node` API and its prepared-data fallback.
- Update relevant examples, `.ent` tests, Go tests, and documentation to use
  the new helpers.

### Out of scope

- Changing `let-go` source or vendoring a modified `let-go` implementation.
- Making direct keyword access on a node automatically consult the active
  runtime context. `(-> shell-out :result :stdout)` therefore remains outside
  this milestone's API.
- Removing or deprecating `resolve-node`.
- Changing the immutable graph or per-execution node-state model.
- Adding helpers for arbitrary node data keys; callers can continue to use
  `resolve-node` for those cases.

## 3. Desired semantics

### Runtime lookup

During node execution, `*ctx*` is bound to the same execution context exposed
as the `ctx` argument to a node's `run` function. `node-status` and `node-result`
resolve the supplied canonical node against that context, so they observe the
latest runtime snapshot stored by an earlier node execution. They use the
existing effective-snapshot semantics of `resolve-node`: a stored runtime
snapshot wins, and prepared data is used as the fallback when no runtime
snapshot exists.

The public wrappers will delegate to the shared private `node-field*`
primitive, which supplies the helper-specific validation and reads the
requested key from the effective snapshot.

### No active execution context

Calling either helper while loading a file, constructing a graph, or evaluating
an unrelated expression must fail explicitly. It must not silently inspect
prepared node data, because prepared data normally has no `:status` or
`:result` and such a call would otherwise hide a programming error.

The error should identify the helper and state that it requires an active node
execution context.

### Missing field during execution

When `*ctx*` is active but the effective snapshot has not produced the
requested field, the one-argument helper returns `nil`. This includes a node
that has not run yet and whose prepared data lacks the key, or a runtime
snapshot that simply lacks the requested key. If prepared data contains the
requested key and no runtime snapshot exists, that prepared value is returned,
matching `resolve-node`.

For `node-result`, the two- and three-argument forms apply ordinary `get` or
`get-in` missing-value behavior: they return `nil` without a default, or the
provided default when one is supplied.

### Invalid argument

A non-node argument must fail explicitly with an error identifying the helper,
the received value type, and the requirement for an `ent.node`. If both the
execution context is inactive and the argument is invalid, the inactive-context
error takes precedence.

### Concurrency and nesting

`*ctx*` must be bound on the per-invocation `vm.ExecContext` already created by
`core.RunNode`, not in a process-global root binding. Parallel branches must
therefore see their own dynamically scoped binding while sharing the correct
underlying Ent execution context for that branch. Nested node execution must
restore the outer binding when it returns.

## 4. Implementation design

### 4.1 `ent.core/*ctx*`

Define a private dynamic var in `internal/core/core.lg`, initialized to `nil`.
It is an implementation detail: user code should use `node-status` and
`node-result`, not reference `*ctx*` directly.

At the point where `RunNode` creates the child `vm.ExecContext` used to invoke
`run-node`, push a binding for this var to the same wrapped `ent.ctx` value that
is passed as the first `run-node` argument. Pop it in a `defer` cleanup. The
binding must be scoped to the invocation and must use the child execution
context, preserving the existing parallel isolation guarantees.

If the var cannot be found after core initialization, fail initialization or
node invocation with an internal error rather than silently running without the
binding.

### 4.2 Public helpers

Expose `node-status` and `node-result` from `ent.core` and include them in the
public-var tests. Implement one private Go primitive, `node-field*`, as the
shared lookup and validation path. Its arguments are a helper name, the
context value, the node value, and the requested keyword. The public wrappers
remain small `.lg` functions:

```clojure
(defn node-status [node]
  (node-field* "node-status" *ctx* node :status))

(defn node-result
  ([node]
   (node-field* "node-result" *ctx* node :result))
  ([node key-or-path]
   (if (vector? key-or-path)
     (get-in (node-result node) key-or-path)
     (get (node-result node) key-or-path)))
  ([node key-or-path not-found]
   (if (vector? key-or-path)
     (get-in (node-result node) key-or-path not-found)
     (get (node-result node) key-or-path not-found))))
```

A vector second argument selects `get-in` path semantics. Any non-vector second
argument selects direct `get` semantics; lists and other non-vector values are
not interpreted as paths. The three-argument form passes the supplied default
to the corresponding `get`/`get-in` operation.

`node-field*` must validate the active context before validating the node, so
an inactive-context error wins when both inputs are invalid. Its errors should
identify the public helper, the received value type, and the expected type.
The primitive then reads the effective data with the same precedence as
`resolve-node`: `ctx.LookupNodeData(node)` when a runtime snapshot exists,
otherwise `node.Data`; a missing key returns `vm.NIL`/`nil`. The primitive must
not mutate the node or its prepared `Data` map.

Register `node-field*` as a private primitive only. Do not expose it to user
namespaces. The lookup does not need a separate runtime-only path and does not
need to return a resolved node wrapper.

### 4.3 Existing runtime behavior

Do not change the meaning of `resolve-node`:

- it still requires an explicit context and node;
- it still returns a runtime snapshot when one exists;
- it still falls back to prepared node data when no runtime snapshot exists;
- it still preserves the canonical node pointer.

The new helpers are convenience accessors for the two most common fields, not
replacement snapshot objects.

## 5. Files and affected areas

### Core runtime

- `internal/core/core.lg`
  - define private dynamic `*ctx*`;
  - expose `node-status` and `node-result` as wrappers around `node-field*`.
- `internal/core/core.go`
  - register the private `node-field*` primitive;
  - bind and unbind `*ctx*` around `RunNode`'s per-call VM invocation, adjusting
    the existing `invokeNode` seam to receive the Ent context if needed;
  - keep all binding operations on the per-call child `vm.ExecContext`.
- `internal/core/runtime.go`
  - update the invocation helper only if that is the cleanest location for
    context binding; retain callback-scope cleanup and isolation behavior.

### Tests

- `internal/core/core_test.go`
  - public/private var inventories include the new public helpers, private
    `*ctx*`, and private `node-field*`;
  - helper behavior with an active context;
  - all `node-result` arities, including direct-key lookup, vector-path
    lookup, and defaults;
  - inactive-context errors;
  - invalid-argument errors;
  - missing-field `nil` behavior;
  - dynamic-binding cleanup and isolation across concurrent node calls.
- `internal/core/defnode_test.go`
  - a downstream node can call `node-status` and `node-result` without a
    `ctx` argument and observe a predecessor's runtime snapshot;
  - nested execution restores the outer context.
- `internal/core/boundary_test.go` and related runtime tests, if affected by
  the chosen binding seam.
- `internal/engine/engine_test.go` and `internal/local/local_test.go`
  - end-to-end helper behavior through actual engine/local execution;
  - per-run and parallel isolation.
- `internal/load/load_test.go`
  - public helper visibility and private `*ctx*` visibility rules.
- `qemu_integration_test.go`, where applicable
  - update user-defined node checks to use the helpers.

### Examples and Ent tests

Rewrite current uses of patterns such as:

```clojure
(get (:result (resolve-node ctx node)) :key)
(:status (resolve-node ctx node))
```

where the intent is specifically to inspect `:result` or `:status`:

```clojure
(node-result node :key)
(node-status node)
```

For nested result data, use a vector path; for optional values, pass a default:

```clojure
(node-result node [:outer :inner])
(node-result node :key default-value)
```

The existing `tests/fast/exec.ent` is a primary example. Update examples and
other test fixtures only where this improves the expression; retain explicit
`resolve-node` examples that document general snapshot access or prepared-data
fallback.

## 6. Testing and acceptance criteria

The milestone is complete when all of the following hold:

1. A check can inspect a previous execution with:
   ```clojure
   (= "shell-ok" (node-result shell-out :stdout))
   ```
   and can inspect nested results and defaults with:
   ```clojure
   (node-result foo [:foo :bar :baz])
   (node-result foo :missing "default")
   ```
   It can inspect status with:
   ```clojure
   (= :failed (node-status failing))
   ```
2. The helpers observe runtime data rather than mutating or replacing the
   canonical graph node.
3. Calling either helper outside node execution raises the documented explicit
   error.
4. Passing a non-node raises the documented explicit error.
5. A missing `:status` or `:result` in the effective snapshot during an active
   execution returns `nil`; prepared data is honored as the existing fallback
   when no runtime snapshot exists. `node-result` defaults are returned by the
   two- and three-argument forms according to `get`/`get-in` semantics.
6. Parallel executions cannot leak one branch's `*ctx*` into another branch.
7. Nested execution restores the outer dynamic binding.
8. Existing `resolve-node` behavior remains fully tested and unchanged.
9. Current examples and tests use the new helpers wherever they inspect only a
   node's `:status` or `:result`.
10. The full project test suite, race suite, formatting, vetting, and relevant
    integration checks pass.

Suggested verification commands:

```text
go test -count=1 ./...
go test -race ./...
go vet ./...
gofmt -l .
make build
./ent examples/exec.ent
make test-qemu
```

## 7. Risks and mitigations

| Risk | Mitigation |
|---|---|
| Binding `*ctx*` on the root VM context could leak contexts across parallel branches. | Bind only on the per-node child `vm.ExecContext` created by `RunNode`; add concurrent isolation tests. |
| A helper could accidentally read prepared data when used outside execution. | Validate that `*ctx*` unwraps to an active `ExecContext` before resolving; add load-time and direct-call error tests. |
| Helper-specific validation could diverge between `node-status` and `node-result`. | Share a private validation/lookup implementation and test both helpers symmetrically. |
| `node-result` path dispatch could accidentally treat arbitrary sequential values as paths. | Restrict path mode to vectors; use direct `get` semantics for every non-vector second argument and test both modes. |
| Rewriting every `resolve-node` use could remove useful coverage of the general API. | Replace only status/result convenience cases; retain explicit `resolve-node` tests and documentation. |
| Dynamic binding cleanup could interfere with existing lazy callback bindings. | Integrate with the existing `invokeNode` cleanup structure and test errors/panics restore bindings. |
| The hidden var could become an accidental public API. | Mark `*ctx*` private, keep it out of user-facing examples, and test namespace visibility. |
