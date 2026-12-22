# Plan: Per-Node Runtime Data (`resolve-node` & `run` Return Contract)

## 1. Goal & Motivation

During load time, a `defnode`'s `(prepare [node] ...)` clause can already attach data to a node functionally via `(assoc node :k v)`. During execution time, however, `(run [ctx node] ...)` currently discards its return value: nodes have no general way to store runtime data or facts on themselves for downstream nodes to read (only `qemu-vm` has a special-cased `register-target*`).

This milestone adds a clean, functional, per-run node data mechanism that is completely symmetric with `prepare`:

1. **`run` return contract**: Every node's `run` implementation must return either:
   - an updated `ent.node` for the **currently executing node** (e.g., `(assoc node :result res :fact ...)`), whose updated `Data` map is recorded in the active execution context `ctx`; or
   - `nil`, leaving the node's runtime data unchanged.
   Returning anything else (a non-node value, or a different `ent.node`) is a runtime error.
2. **`(resolve-node ctx target-node)`**: A public `ent.core` function that returns the latest `ent.node` snapshot for `target-node` in `ctx` (carrying any data attached during `run`, falling back to `target-node`'s load-time `prepare` data if no runtime data has been stored yet). Downstream nodes inspect it with standard Clojure lookup: `(:result (resolve-node ctx prev))`, `(get (resolve-node ctx prev) :k dflt)`, `(contains? ...)`.
3. **Immutable `Graph`, isolated per-run state**: Runtime data lives in `engine`'s `execContext` (not mutated on `*graph.Node`), so executing the same sub-graph across multiple targets via `(run [vm1 vm2] sub-graph)` or repeated `engine.Run` calls stays completely isolated and race-free.
4. **Built-in node updates**:
   - `exec` and `qemu-vm` return `(assoc node :result res)` from `run` (with `qemu-vm` still calling `register-target*` when `"state" == "running"`).
   - `with-cleanup` and `run` return `nil`.

### Non-Goals

- Built-in assertion nodes (`check`/`assert`), `expect-failure`, or continue-on-failure test suites (next milestone, built directly on top of `resolve-node`).
- Replacing `register-target*` / `LookupTarget` on `ExecContext` (kept intact for now; can be unified later if desired).
- Cross-target result aggregation on the controller `run` node (each `RunOnTarget` gets its own isolated child `execContext`; nodes inside the sub-graph passed to `run` share that child `ctx`).

---

## 2. Architecture & Canonical Node Identity

### The Pointer-Identity Invariant

In `internal/engine`, both `targets` (`map[*graph.Node]core.Target`) and the new `nodeState` (`map[*graph.Node]*vm.PersistentMap`) are keyed by the canonical `*graph.Node` pointer stored in `Graph.Nodes()`.

Previously, `nodeValue.Assoc` / `Dissoc` shallow-copied `*graph.Node` to a brand-new `&copy` pointer. If `RunNode` ever passed a runtime-snapshot copy into `run [ctx node]`, or if `run` returned `(assoc node :result res)`, `&copy` would no longer equal the canonical `*graph.Node` pointer—breaking both exact identity validation (`retNode == executingNode`) and `register-target*` / `LookupTarget` if a node is re-run.

#### Clean Fix in `internal/graph`

Give `nodeValue` an immutable override `data` map alongside the canonical `*Node` pointer:

```go
type nodeValue struct {
	node *Node             // canonical *Node pointer (preserved across Assoc/Dissoc/WrapNodeWithData)
	data *vm.PersistentMap // optional immutable override; nil falls back to node.Data
}
```

Consequences:
- `WrapNode(n)` → `&nodeValue{node: n}` (`nodeData()` returns `n.Data`, or `vm.EmptyPersistentMap` if `n == nil || n.Data == nil`).
- `WrapNodeWithData(n *Node, data *vm.PersistentMap) vm.Value`: wraps canonical `n` with explicit override `data` (if `n == nil`, returns `vm.NIL`; if `data == nil`, uses `vm.EmptyPersistentMap`, distinguishing an explicit empty override from `data == nil` fallback).
- `UnwrapNode(v)` → always returns `v.node` (the canonical `*Node` pointer!), rejecting `nv == nil || nv.node == nil`.
- `UnwrapNodeData(v) (*vm.PersistentMap, bool)` → rejects `nv == nil || nv.node == nil`; otherwise returns `v.nodeData()` (the effective immutable map: `v.data` when non-nil, else `v.node.Data` or `vm.EmptyPersistentMap`).
- `Assoc(k, val)` / `Dissoc(k)` → returns `&nodeValue{node: v.node, data: updated}` without ever mutating `v.node.Data` and while **preserving `v.node` pointer identity**. Note that `(dissoc node :last-key)` produces non-nil `data: vm.EmptyPersistentMap`, so it cleanly overrides load-time `node.Data` rather than falling back to it.
- `Equals(other vm.Value) bool` → guards `v != nil && o != nil && v.node != nil && o.node != nil` and returns `o.node == v.node && o.nodeData().Equals(v.nodeData())` (verified in `let-go v1.13.0`: `(*vm.PersistentMap).Equals(vm.Value) bool` exists in `pkg/vm/persistent_map.go:1027` and `=` dispatches custom types to `Equals`).
- `Hash() uint32` → **must remain `uint32(v.node.ID)` and must NOT call `v.nodeData().Hash()`**. In `let-go v1.13.0` (`pkg/vm/persistent_map.go:780-799`), `(*vm.PersistentMap).Hash()` lazily mutates non-atomic `_hash`/`_hasHash` fields, which would cause a data race under `-race` when concurrent `engine.Run` calls share a `Graph`. Using `uint32(v.node.ID)` preserves the `Equals ⇒ Hash` invariant (`o.node == v.node ⇒ o.node.ID == v.node.ID`) and stays race-free.
- `commit-node*` (`internal/core/core.go`): extracts both `node` (`UnwrapNode`) and `data` (`UnwrapNodeData`) from the `prepare`-returned `ent.node` and registers it via `g.AppendWithData(node, data)`, which preserves `Name: n.Name`, defensively copies `Args` (`append([]vm.Value(nil), n.Args...)`), and stores `Data: data` (defaulting `nil` to `vm.EmptyPersistentMap`). `Append(n)` checks `n == nil` and delegates to `AppendWithData(n, n.Data)`.
- `AssignNames` (`internal/load/load.go`): continues to work unchanged via `UnwrapNode`. By design, `(def a (exec "x")) (def b (assoc a :extra 1))` refers to the same canonical graph node `v.node`, so binding both top-level vars triggers `AssignNames`'s multiple-names error as expected.

---

## 3. Component Designs

### 3.1 `internal/graph` (`graph.go`, `graph_test.go`)

- Update `nodeValue` to `{node *Node, data *vm.PersistentMap}` with nil guards (`v == nil || v.node == nil`) in `nodeData()`, `UnwrapNodeData()`, and `Equals()`. Keep `Hash()` as `uint32(v.node.ID)`.
- Add `WrapNodeWithData(n *Node, data *vm.PersistentMap) vm.Value` and `UnwrapNodeData(v vm.Value) (*vm.PersistentMap, bool)`.
- Add `(g *Graph) AppendWithData(n *Node, data *vm.PersistentMap) (*Node, error)` preserving `Name: n.Name`, defensively copying `Args`, and storing `data` (defaulting `nil` to `vm.EmptyPersistentMap`); have `Append(n)` check `n == nil` and delegate to `AppendWithData(n, n.Data)`.
- Verify in `graph_test.go`:
  - `Assoc`/`Dissoc` preserve `UnwrapNode(updated) == n` (canonical pointer identity) while leaving `n.Data` untouched.
  - `Dissoc` removing the last key of a node with non-empty `n.Data` produces a non-nil `vm.EmptyPersistentMap` override (`UnwrapNodeData` returns empty map, not `n.Data`).
  - `UnwrapNodeData` returns the updated map on `Assoc`/`Dissoc`/`WrapNodeWithData`, returns `n.Data` on `WrapNode(n)`, and rejects `nil`, `vm.NIL`, non-nodes, and `&nodeValue{node: nil}`.
  - `WrapNode(n).Equals(WrapNodeWithData(n, nonEmpty))` is `false`; `WrapNodeWithData(n, d).Equals(WrapNodeWithData(n, d))` is `true`.

### 3.2 `internal/core` (`core.go`, `core.lg`, `exec.lg`, `qemu_vm.lg`)

#### `ExecContext` Extension

Add two methods to `core.ExecContext` (and forward them through `markingContext` in `internal/core/core.go`, noting neither returns an error):

```go
SetNodeData(node *graph.Node, data *vm.PersistentMap)
LookupNodeData(node *graph.Node) (*vm.PersistentMap, bool)
```

#### `RunNode` Execution & Return Validation (`internal/core/core.go`)

1. **Snapshot input**: Before calling `mm.Invoke(...)`, check `if data, ok := ctx.LookupNodeData(node); ok`, wrap as `graph.WrapNodeWithData(node, data)`; otherwise wrap as `graph.WrapNode(node)`.
2. **Return value contract**: Inspect `(ret, err) := mm.Invoke(...)`:
   - If `err != nil`: preserve existing `findRPCError` recovery and return the error (never mutating `nodeState`).
   - If `ret == nil || ret == vm.NIL`: succeed; leave `nodeState` unchanged.
   - Else if `retNode, ok := graph.UnwrapNode(ret); ok`:
     - If `retNode != node`: return `fmt.Errorf("core: node %d run returned a different node (node %d)", node.ID, retNode.ID)`.
     - Extract `data, _ := graph.UnwrapNodeData(ret)` and call `ctx.SetNodeData(node, data)`.
     - Return `nil`.
   - Else:
     - Return `fmt.Errorf("core: node %d run returned %s, want ent.node or nil", node.ID, argType(ret))`.

#### Public `resolve-node` (`internal/core/core.go` + `internal/core/core.lg`)

- Add private Go primitive `resolve-node*` in `internal/core/core.go`:
  - `(resolve-node* ctx node)` validates `ctx` is `ExecContext` and `node` is `ent.node`.
  - Calls `data, ok := ctx.LookupNodeData(targetNode)`.
  - If `ok`, returns `graph.WrapNodeWithData(targetNode, data)`.
  - Otherwise, returns `graph.WrapNode(targetNode)` (falling back to `targetNode`'s load-time `prepare` data).
- Expose public `resolve-node` in `internal/core/core.lg`:
  ```clojure
  (defn resolve-node [ctx node]
    (resolve-node* ctx node))
  ```
  Because `ent.core` is referred `:all` into every script namespace, both core builtins and user `.ent` `defnode`s can call `(resolve-node ctx other-node)` directly.

#### Built-in Nodes

- `internal/core/exec.lg`:
  ```clojure
  (defnode exec [cmd]
    (prepare [node]
      (assoc node :cmd (normalize-exec-cmd cmd)))
    (run [ctx node]
      (let [res (py-rpc ctx node #'exec-op (get node :cmd cmd))]
        (assoc node :result res))))
  ```
- `internal/core/qemu_vm.lg`:
  ```clojure
  (defnode qemu-vm [cfg]
    (prepare [node]
      (assoc node :cfg (normalize-qemu-vm-cfg cfg)))
    (run [ctx node]
      (let [res (py-rpc ctx node #'qemu-vm-op (get node :cfg cfg))]
        (when (= "running" (get res "state"))
          (register-target* ctx node res))
        (assoc node :result res))))
  ```
- `internal/core/core.lg`:
  - `run-node #'with-cleanup` and `run-node #'run`: already return `vm.NIL` from `runWithCleanup` / `runTargets`.

### 3.3 `internal/engine` (`engine.go`)

- Add `nodeState map[*graph.Node]*vm.PersistentMap` to `execContext` (initialized in `newExecContext`).
- Implement (guarding `node == nil` in both methods):
  ```go
  func (c *execContext) SetNodeData(node *graph.Node, data *vm.PersistentMap) {
      if node == nil {
          return
      }
      if data == nil {
          data = vm.EmptyPersistentMap
      }
      c.nodeState[node] = data
  }

  func (c *execContext) LookupNodeData(node *graph.Node) (*vm.PersistentMap, bool) {
      if node == nil {
          return nil, false
      }
      data, ok := c.nodeState[node]
      return data, ok
  }
  ```
- Because `RunSubGraph` (used by `with-cleanup`) shares `c`, nodes in `body` and `cleanup` share `c.nodeState` seamlessly.
- Because `RunOnTarget` calls `Run(factory, subGraph, child)`, each target run gets a fresh, isolated `execContext` with its own `nodeState`, so running the same `subGraph` across multiple targets never leaks or races.

---

## 4. Phased Implementation Plan

Every phase boundary must keep `go test -count=1 ./...` and `go test -race ./...` green.

### Phase 1: `internal/graph` — Canonical Pointer-Preserving `nodeValue`
- Update `nodeValue` in `internal/graph/graph.go` to hold `{node *Node, data *vm.PersistentMap}`.
- Add `WrapNodeWithData`, `UnwrapNodeData`, and `(*Graph).AppendWithData`.
- Update `commitNode` in `internal/core/core.go` to pass `UnwrapNodeData` into `AppendWithData`.
- Update and expand `internal/graph/graph_test.go` to cover canonical identity preservation across `Assoc`/`Dissoc`/`WrapNodeWithData`, `UnwrapNodeData`, and `Equals`.

### Phase 2: `internal/core` & `internal/engine` — `SetNodeData`/`LookupNodeData`, `RunNode` Return Contract, & `resolve-node`
- Add `SetNodeData` and `LookupNodeData` to `core.ExecContext`, `core`'s `markingContext`, `engine`'s `execContext`, and `core_test.go`'s `fakeContext` (lazily initializing its `nodeState` map in `SetNodeData`, matching `RegisterTarget`). Extend `TestMarkingContextMarksEveryMethod` (`internal/core/core_test.go:840-873`) to verify `SetNodeData`/`LookupNodeData` forwarding through `markingContext`.
- Update `core.RunNode` to pass runtime snapshots into `run-node` and enforce the `ent.node` (same canonical node) or `nil` return contract.
- Add `resolve-node*` primitive and public `ent.core/resolve-node`.
- Update `internal/core/exec.lg` and `internal/core/qemu_vm.lg` to return `(assoc node :result res)`.
- Update all existing tests affected by the strict `ent.node | nil` return contract and new vars:
  - `internal/core/core_test.go`: `TestPublicAndPrivateVars` (add `"resolve-node"` to `want`, `"resolve-node*"` to `priv`), `TestRegisterMethodExecutesThroughRunNode` (return `nil` instead of raw `ctx.RPC` value).
  - `internal/load/load_test.go`: `TestInternalPrimitivesAreNotAccessible` (add `"resolve-node*"`).
  - `internal/core/defnode_test.go`: `TestDefnodePrepareAndRun` (return `(assoc node :result ...)` instead of raw `py-rpc` return value) and `TestDefnodeSkipsTranspileWhenInstalled` / `TestDefnodeWithoutPrepare` / `TestDefnodePrivateNameAndParamShadowing` (return `(assoc node :result ...)` or `nil`).
  - `internal/engine/engine_test.go`: `TestExecuteCustomGoOp` (return `nil` after `ctx.RPC(...)`).
  - `internal/local/local_test.go`: `TestUserEntPyNodeOverLocalSession` (`doubler` returns `(assoc node :result ...)`).
  - `qemu_integration_test.go`: `pyNodeDriverTemplate` / `TestQemuUserPyNodeEndToEnd` (`doubler` returns `(assoc node :result ...)`).

### Phase 3: Focused Tests & End-to-End Verification
- Add unit tests in `internal/core/core_test.go` and `internal/core/defnode_test.go`:
  - `run` returning `(assoc node :k v)` stores data in `ctx` without mutating `node.Data`.
  - `run` returning `(dissoc node :k)` (removing the last `prepare` key) persists an empty map in `ctx` so `(resolve-node ctx n)` does **not** fall back to `n.Data`'s `:k`.
  - `run` returning `nil` leaves `nodeState` unchanged.
  - `run` returning a non-node (string/map/int) fails with a clear error.
  - `run` returning a *different* `ent.node` fails with a clear error.
  - `resolve-node` reads runtime data stored by an earlier node, and falls back to `prepare` data when a node has no runtime updates (or hasn't run yet).
  - `resolve-node` validates its arguments (non-ctx, non-node).
  - `exec` and `qemu-vm` store `:result` readable via `resolve-node`.
  - Re-executing a node in the same `ctx` receives its previously stored runtime snapshot.
- Add tests in `internal/engine/engine_test.go` and `internal/local/local_test.go`:
  - Multi-node `.ent` script where node 1 stores runtime facts via `(assoc node :fact ...)` and node 2 reads them via `(resolve-node ctx n1)` and passes them to a `py/define` operator over real `python3`.
  - `with-cleanup` body → cleanup sharing `nodeState` via `resolve-node`.
  - Running the same sub-graph twice (or against two targets via `run`) isolates `nodeState` per run with zero mutation of the `Graph` (verified under `-race`).
- Update `TestQemuUserPyNodeEndToEnd` in `qemu_integration_test.go` so `doubler` returns `(assoc node :result ...)` and a follow-up node reads `(:result (resolve-node ctx d))` on the live VM.
- Run full verification suite: `go test -count=1 ./...`, `go test -race ./...`, `go vet ./...`, `go vet -tags=qemu ./...`, `gofmt -l .`, `make build`, `./ent examples/exec.ent`, and `make test-qemu`.

---

## 5. Risks & Mitigations

| Risk | Mitigation |
|---|---|
| Existing tests have `defnode`/`RegisterMethod` handlers returning raw RPC maps (`ctx.RPC(...)` / `py-rpc`), which will now fail the strict `ent.node | nil` return check. | Phase 2 explicitly updates all enumerated fixtures across `core_test.go`, `defnode_test.go`, `engine_test.go`, `load_test.go`, `local_test.go`, and `qemu_integration_test.go`. |
| Calling `(*vm.PersistentMap).Hash()` inside `nodeValue.Hash()` would race under `-race` on shared `Graph`s because `let-go v1.13.0` lazily writes non-atomic `_hash`/`_hasHash` fields. | `nodeValue.Hash()` stays `uint32(v.node.ID)` (preserving `Equals ⇒ Hash` without touching `PersistentMap.Hash()`). |
| `nodeValue.Assoc` returning a `nodeValue` with `data != nil` during `prepare` could lose `data` if `commit-node*` only called `g.Append(n)` reading `n.Data`. | `commit-node*` explicitly reads `UnwrapNodeData(vs[1])` and calls `g.AppendWithData(node, data)` (preserving `Name` and defensively copying `Args`). |
| Storing `resolve-node`'s result on another node or re-running a node with `register-target*` could mismatch `targets[*graph.Node]`. | `nodeValue` preserves canonical `v.node *Node` across `Assoc`, `Dissoc`, and `WrapNodeWithData`, so `UnwrapNode` always yields the canonical `*Node` key. |
