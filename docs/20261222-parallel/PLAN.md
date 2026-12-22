# Plan: General-Purpose `parallel` Combinator & `(named ...)` Node Tagging

## 1. Goal & Motivation

Entfalter already models serial execution natively (top-level `.ent` files and `(graph ...)` sub-graphs). To express concurrent provisioning (such as booting multiple VMs in parallel before running a shared playbook against them) and parallel test suites (a `tests/main.ent` driver importing and running independent test files concurrently), Entfalter needs the dual combinator: **`parallel`**.

This milestone adds two composable primitives plus thread-safe reporting:

1. **`(named key node)` (replaces implicit `def`-based naming)**: Tags a node in the current active graph with a name (`:vm1` or `"vm1"`). This becomes the **single, explicit** way to name a node everywhere—at top level of `.ent` files, inside `(graph ...)`, inside `(with-cleanup ...)`, and inside `(parallel ...)`. Implicit post-load `def`-based naming (`Graph.AssignNames` and namespace-var scanning in `internal/load`) is removed, so `def` is plain Clojure `def` with zero graph-naming side effects (e.g., `(def a (exec "x")) (def b a)` is completely valid and leaves the node anonymous unless `(named ...)` is called). Duplicate names within a graph or across branches of a `parallel` are rejected at load time. `examples/exec.ent` is updated from `(def date2 (exec ...))` to `(named :date2 (exec ...))`.
2. **`(parallel branch1 branch2 ...)`**: A general-purpose node type (like `with-cleanup` and `run`) that executes its branch graphs concurrently in isolated execution contexts:
   - Works identically locally, under `ent -h <host>`, and inside `(run vm (graph (parallel ...)))` by reusing the enclosing context's `SessionFactory`.
   - Collects every branch's named nodes into `:nodes` (`{:vm1 <ent.node>, :vm2 <ent.node>, ...}`) on the `parallel` node at **load time**, so downstream forms can extract child node handles cleanly:
     ```clojure
     (def vms
       (parallel
         (named :vm1 (qemu-vm cfg1))
         (named :vm2 (qemu-vm cfg2))))

     (let [{:keys [vm1 vm2]} (:nodes vms)]
       (run [vm1 vm2] (import "setup.ent")))
     ```
   - Waits for **all** branches to finish before returning (so sibling VMs' `with-cleanup` always runs even if another branch fails), merges completed branch `nodeState` and `targets` back into the parent `ctx` (enabling `(resolve-node ctx vm1)` and `(run [vm1 vm2] ...)` right after `parallel`), emits a summary record via `Reporter.NodeResult`, and returns `(assoc node :result ...)` on success (or a clear error if any branch failed).
3. **Graph naming & concurrency-safe `Reporter`**:
   - Imported graphs remember their source label (e.g., `"exec.ent"`) so `parallel` summaries and logs identify each branch.
   - `jsonlReporter` synchronizes writes with a shared mutex, and `RunParallel` wraps any `Reporter` in a locking adapter so even custom/test reporters are race-free during parallel execution.

### Non-Goals

- Failure-capturing nodes (`try`/`expect-fail`), assertion helpers, or migrating `qemu_integration_test.go` into `tests/main.ent` (built directly on top of `parallel` + `resolve-node` in the following milestone).
- Bounded concurrency limits / worker pools (e.g. `:max-concurrency`; easy to add later as an option map if needed).
- Parallel execution *within* `(run [vm1 vm2] sub-graph)` itself (remains sequential for now; users can already run targets in parallel via `parallel`).

---

## 2. Architecture & Component Designs

### 2.1 `internal/graph` — Graph Name, In-Graph Node Naming, & Named-Node Index

#### Struct & API Additions (`internal/graph/graph.go`)

```go
type Graph struct {
	name  string
	nodes []*Node
}
```

- `(g *Graph) Name() string` / `(g *Graph) SetName(name string)`: stores an optional display label for the graph (set by `internal/load` to `filepath.Base(filename)` on loaded/imported files; empty for anonymous inline `(graph ...)`).
- `(g *Graph) SetNodeName(node *Node, name string) error`:
  1. Validates `node != nil` and `name` is a valid unqualified node name (non-empty, no `/`, no leading `:`, no whitespace—enforcing the exact same unqualified-name contract whether supplied as a keyword or string so `vm.Keyword(name)` is always a valid simple keyword).
  2. Verifies `node` is registered in `g.nodes` (exact pointer match); if not, returns an error (`"graph: node is not in the active graph"`).
  3. Checks if `node.Name != ""` and `node.Name != name`: returns `"node %d is already named %q, cannot rename to %q"`.
  4. Checks if any *other* node in `g.nodes` already has `other.Name == name`: returns `"duplicate node name %q in graph"`.
  5. Sets `node.Name = name` and returns `nil`.
- `(g *Graph) NamedNodes() map[string]*Node`: returns a shallow snapshot map of direct nodes in `g.nodes` with `node.Name != ""`, keyed by `node.Name` (does **not** recurse into sub-graphs of nested `with-cleanup`/`parallel` nodes; callers sort keys when building persistent maps or error messages).
- **Remove `(g *Graph) AssignNames(bindings map[string]*Node) error`**: implicit `def`-based naming is retired in favor of explicit `(named key node)` → `SetNodeName`.

### 2.2 `internal/load` — Setting Graph Name & Removing `def`-Based Naming

In `internal/load/load.go`:
- Set `g.SetName(filepath.Base(filename))` on every loaded/imported graph `g` before returning.
- Remove the post-evaluation `ns.AllVars()` → `g.AssignNames(bindings)` loop; node naming now happens exclusively via `(named key node)` during evaluation.
- Update `examples/exec.ent`: replace `(def date2 (exec ["date" "+%Y%m%d-%H%M%S"]))` with `(named :date2 (exec ["date" "+%Y%m%d-%H%M%S"]))`.
- No changes to `excludedCoreNames` or namespace cleanup; `named` and `parallel` are public in `ent.core` and automatically referred into `ent.scripts.<NAME>`.

### 2.3 `internal/core` — `named`, `parallel`, & `ExecContext.RunParallel`

#### `ExecContext` Extension (`internal/core/core.go`)

```go
// BranchOutcome summarizes one completed branch of a parallel node.
type BranchOutcome struct {
	Index  int
	Name   string // branch graph's Name() if non-empty, else "branch-<Index>"
	Status string // "ok" or "failed"
	Err    error  // nil when Status == "ok"
}
```

Add one method to `core.ExecContext` (forwarded and error-marked through `markingContext` in `internal/core/core.go`):

```go
RunParallel(node *graph.Node, branches []*graph.Graph) ([]BranchOutcome, error)
```

#### Private Go Primitives (`internal/core/core.go`)

1. `name-node*`: `(name-node* name node)`
   - Validates `name` is a non-empty string (`vm.String`) and `node` is a wrapped `ent.node` (`graph.UnwrapNode`).
   - Validates an active load context exists (`state := activeLoad.Load()`).
   - Calls `state.graph.SetNodeName(n, string(name))` (rejects nodes outside the active graph, duplicate names, and renaming).
   - Returns `vs[1]` (the node value itself, preserving any `Data` and canonical identity).
2. `parallel-branch*`: `(parallel-branch* f)`
   - Runs zero-arg thunk `f` inside a fresh nested `graph.New()` via `WithNestedLoadContext(sub, state.baseDir, ...)`, returning a vector of one or more `ent.graph` values.
   - **Realization happens inside `WithNestedLoadContext`** (never after returning to the outer graph), so realizing a lazy sequence that creates nodes (e.g., `(parallel (map exec ["a" "b"]))` inside a `try`) can never leak nodes into the outer graph:
     - If `sub.Len() > 0`: returns `[WrapGraph(sub)]` (inline nodes/expressions).
     - Else if `result` is an `ent.graph`: returns `[WrapGraph(inner)]` (the `(parallel (import "a.ent") ...)` and explicit `(graph)` cases).
     - Else if `result` is a sequential collection (materialized via `seqValues`, extended to also handle `*vm.ArrayVectorSeq`, `*vm.PersistentVectorSeq`, `*vm.ChunkedCons`, and `*vm.Repeat`, while still rejecting maps/sets/records): materialize the elements *inside* `WithNestedLoadContext`; reject if realizing appended nodes to `sub` (`"parallel: lazy sequence branch created nodes during realization; wrap in (graph ...)"`), reject if empty, validate every element is an `ent.graph`, and return that vector of `ent.graph`s (the `(let [suites [(import "a.ent") (import "b.ent")]] (parallel suites))` case).
     - Else: returns a clear load error (`"parallel: branch produced neither nodes nor a graph"`).
3. `parallel-node*`: `(parallel-node* branch-groups)`
   - Flattens `branch-groups` (each element is a vector of `ent.graph`s from `parallel-branch*`) into a slice `branches []*graph.Graph`.
   - Rejects empty `branches` (`"parallel: requires at least one branch"`).
   - Collects shallow named nodes (`branch.NamedNodes()`) across all branches:
     - For each branch, inspect `branch.NamedNodes()` (sorted by name for deterministic errors and map construction).
     - If any name appears in more than one branch, return a clear load-time error: `"parallel: duplicate node name %q across branches"`.
     - Build a `*vm.PersistentMap` mapping `vm.Keyword(name)` → `graph.WrapNode(node)` for every named node across all branches.
   - Creates a draft node with `Op = coreVar("parallel")`, `Args = [vector of WrapGraph(b)...]`, and `Data = vm.EmptyPersistentMap.Assoc(vm.Keyword("nodes"), namedNodesMap).(*vm.PersistentMap)`, and appends it to the active graph via `state.graph.AppendWithData(draft, data)`, returning the registered `ent.node`.
4. `run-parallel*`: `(run-parallel* ctx node branches)`
   - Unwraps `ctx`, `node`, and `branches` (slice of `*graph.Graph` from `seqValues` + `UnwrapGraph`).
   - Calls `outcomes, err := ctx.RunParallel(node, branches)`.
   - If `err != nil`, returns `vm.NIL, err` (already marked by `markingContext`).
   - Builds a decoded `let-go` result map:
     ```clojure
     {"status" 0
      "branches" [{"index" 0 "name" "exec.ent" "status" "ok"}
                  {"index" 1 "name" "branch-1" "status" "ok"}]}
     ```
     and returns it so `run-node #'parallel` returns `(assoc node :result res)`!

#### Public `ent.core` Surface (`internal/core/core.lg`)

1. `(named key node)`:
   - Accepts a simple (unqualified) keyword (`(and (keyword? key) (nil? (namespace key)))`) or a valid unqualified string (non-empty, no `/`, no leading `:`, no whitespace—enforced in both `named` and `Graph.SetNodeName`). Rejects namespaced keywords, empty/invalid strings, and other types with a clear `ex-info`.
   - Extracts the string name `(if (keyword? key) (name key) key)`.
   - Calls `(name-node* name-str node)` and returns `node`.
2. `(defmacro parallel [& branches] ...)`:
   - Rejects zero branches at macroexpansion time (`(when (empty? branches) (throw (ex-info "parallel: requires at least one branch" {})))`).
   - Expands (using `(var ent.core/...)` for private primitives, matching `graph` and `with-cleanup` in `let-go v1.13.0`):
     ```clojure
     ((var ent.core/parallel-node*)
      [~@(map (fn [b] `((var ent.core/parallel-branch*) (fn [] ~b))) branches)])
     ```
   - Notice: because each branch is thunked inside `parallel-branch*`, inline expressions like `(parallel (named :vm1 (qemu-vm cfg1)) (named :vm2 (qemu-vm cfg2)))` capture each branch's nodes into its own sub-graph rather than leaking them into the enclosing graph!
   - And `(parallel (import "a.ent") (import "b.ent"))` AND `(let [gs [(import "a.ent") (import "b.ent")]] (parallel gs))` both work seamlessly with the exact same syntax!
3. `(defmethod run-node #'parallel [ctx node] ...)`:
   - Unpacks `(node-args* node)` (expects 1 arg: the vector of branch `ent.graph`s).
   - Calls `(let [res (run-parallel* ctx node (nth args 0))] (assoc node :result res))` (honoring the strict `ent.node | nil` return contract from the previous milestone!).

### 2.4 `internal/engine` — Concurrency-Safe Reporting & `execContext.RunParallel`

#### Thread-Safe `Reporter` (`internal/engine/engine.go`)

- Add `mu *sync.Mutex` to `jsonlReporter` (initialized in `NewJSONLReporter`, shared across `WithTarget` copies; `NodeResponse`/`NodeResult` guard `if r.mu != nil` defensively against zero-value structs) so concurrent writes to `r.w` never race or interleave partial lines.
- Add an internal `lockedReporter` struct wrapping any `Reporter` with a shared `*sync.Mutex`:
  - `newLockedReporter(r)` short-circuits if `r` is already a `lockedReporter` (avoiding redundant nested locks on nested `parallel`).
  - `NodeResponse`, `NodeResult`, AND `WithTarget` all acquire `r.mu` around calls to `r.inner` (protecting stateful custom `Reporter` implementations when sibling branches run `(run vm ...)` concurrently; `WithTarget` returns a `lockedReporter` sharing the same mutex).
  - `RunParallel` wraps `c.reporter` in `lockedReporter` before handing it to branch goroutines, keeping the 3-method `Reporter` interface unchanged while guaranteeing every reporter is race-free during `parallel`.

#### Parent State Inheritance & `execContext.RunParallel` (`internal/engine/engine.go`)

To support `(parallel (run vm1 ...) (run vm2 ...))` (targets registered before `parallel`) and `(resolve-node ctx prior)` inside branches (runtime data stored before `parallel`) without data races:
- Add read-only `parentTargets map[*graph.Node]core.Target` and `parentNodeState map[*graph.Node]*vm.PersistentMap` fields to `execContext`.
- `LookupTarget(node)` checks `c.targets` first, then falls back to `c.parentTargets`. `LookupNodeData(node)` checks `c.nodeState` first, then falls back to `c.parentNodeState`.
- `RegisterTarget` and `SetNodeData` write **only** to the branch-local `c.targets` / `c.nodeState` maps, keeping parent snapshots strictly immutable and branch-local writes cleanly separated for post-wait merging.

```go
func (c *execContext) RunParallel(node *graph.Node, branches []*graph.Graph) ([]core.BranchOutcome, error)
```

Step-by-step execution:
1. Validate `len(branches) > 0` and no nil branch.
2. Wrap `c.reporter` in `locked := newLockedReporter(c.reporter)`.
3. Before spawning goroutines (single-threaded), build flattened read-only snapshots `snapTargets` (`c.parentTargets` overlaid with `c.targets`) and `snapNodeState` (`c.parentNodeState` overlaid with `c.nodeState`) so nested `parallel` sees all ancestor state too.
4. Allocate `outcomes := make([]core.BranchOutcome, len(branches))` and `children := make([]*execContext, len(branches))`.
5. For each `i, branch := range branches`, launch a goroutine tracked by `sync.WaitGroup`:
   - Label `name := branch.Name()`; if `name == ""`, `name = fmt.Sprintf("branch-%d", i)`.
   - Create isolated `child := newExecContext(c.open, nil, locked)` with `child.parentTargets = snapTargets` and `child.parentNodeState = snapNodeState` (read-only shared snapshots; branch writes stay in `child.targets` / `child.nodeState`).
   - Run `runErr := child.run(branch)`; then `closeErr := child.close()`.
   - `err := runErr; if err == nil { err = closeErr }`.
   - Record `children[i] = child` and `outcomes[i] = BranchOutcome{Index: i, Name: name, Status: "ok"|"failed", Err: err}`.
6. `wg.Wait()` — **every branch runs to completion** (sibling `with-cleanup` blocks always finish).
7. **Merge branch-local writes back into `c`** (post-`Wait`, strictly single-threaded, zero locks needed):
   - Count how many branches wrote each `*graph.Node` in their local `child.nodeState` and `child.targets`.
   - For every `*graph.Node` written by **exactly one** branch, copy its entry into `c.nodeState[n]` / `c.targets[n]` (skipping any `*graph.Node` written by multiple branches, which can only happen if the same unnamed `ent.graph` was passed to two branches).
   - Note: this runs even for branches that succeeded alongside a failed sibling, and even if a branch failed mid-way after completing earlier nodes.
8. **Report summary via `c.reporter.NodeResult(node, summary)`**:
   - Build deterministic branch summary slice in index order `0..len-1`:
     each entry has `{"index": i, "name": name, "status": "ok"|"failed"}` plus `"error": err.Error()` when `err != nil && err != ErrNodeFailed` (exact sentinel check so a joined `combineCleanupErrors` error containing both a non-`ErrNodeFailed` body error and a cleanup `ErrNodeFailed` is never misclassified as a pure node failure).
   - Overall `"status"` is `0` if all branches succeeded, else `1`.
   - Call `if repErr := c.reporter.NodeResult(node, summary); repErr != nil { return outcomes, repErr }`.
9. **Error-precedence rule** (consistent with `combineCleanupErrors`):
   - If all branches succeeded: return `outcomes, nil`.
   - Inspect failed branches in index order:
     - If **every** failed branch has `o.Err == ErrNodeFailed` (exact sentinel—every failure already emitted its failing JSONL response line): return `outcomes, ErrNodeFailed`.
     - If **any** failed branch has `o.Err != ErrNodeFailed` (transport/runtime/close/joined-cleanup error): collect all such errors formatted with their branch name (`fmt.Errorf("parallel branch %q: %w", o.Name, o.Err)`, or `%v` defensively if `errors.Is(o.Err, ErrNodeFailed)`) and return `outcomes, errors.Join(nonNodeErrs...)`.
   - Also update `combineCleanupErrors` (`internal/core/core.go`) with an explicit `case cleanupFailed:` arm (`fmt.Errorf("%w (cleanup also failed: %v)", bodyErr, cleanupErr)`) so a non-`ErrNodeFailed` body error followed by an `ErrNodeFailed` cleanup never leaves `ErrNodeFailed` in the unwrap chain (preserving `errors.Is(err, bodyErr)` while keeping `errors.Is(err, ErrNodeFailed) == false` so `main.go` prints the real error to stderr).

#### Isolated Dynamic Bindings for Concurrent `core.RunNode` (`internal/core/core.go`)

In `let-go v1.13.0`, calling `mm.Invoke(...)` directly runs on `vm.RootExecContext` (the shared process-global dynamic binding stack), which would let concurrent `parallel` branches using `(binding [...])` corrupt or leak dynamic bindings across goroutines. Update `core.RunNode` to invoke `mm` via `vm.RootExecContext.Child().Invoke(mm, []vm.Value{wrapContext(ctx), in})` so every node execution gets an isolated per-goroutine binding stack.

---

## 3. Phased Implementation Plan

Every phase boundary must keep `go test -count=1 ./...` and `go test -race ./...` green.

### Phase 1: `internal/graph` & `internal/load` — Graph Name, `SetNodeName`, & Retiring `AssignNames`
- Add `name string`, `Name()`, `SetName(string)`, `SetNodeName(*Node, string)`, and `NamedNodes()` to `internal/graph/graph.go`.
- Note: Wait to remove `AssignNames` and `internal/load`'s `AllVars()` naming loop until Phase 2 (when `named` exists so `examples/exec.ent` and `load_test.go` can migrate atomically while keeping `go test ./...` green at the Phase 1 boundary!).
- Update `internal/load/load.go` to call `g.SetName(filepath.Base(filename))`.
- Add unit tests for `Name`/`SetName`, `SetNodeName`, and `NamedNodes` in `internal/graph/graph_test.go`.

### Phase 2: `internal/core`, `internal/engine`, `internal/load`, & `examples/exec.ent` — `named`, `parallel`, `RunParallel`, Thread-Safe Reporting, & Dropping `AssignNames`
- Add `BranchOutcome` and `RunParallel(node *graph.Node, branches []*graph.Graph) ([]BranchOutcome, error)` to `core.ExecContext`, `markingContext`, `engine.execContext`, and `core_test.go`'s `fakeContext` (including `TestMarkingContextMarksEveryMethod`).
- Add `mu *sync.Mutex` to `jsonlReporter` and `lockedReporter` in `internal/engine/engine.go`; implement `execContext.RunParallel` with isolated child contexts, parent state snapshots, wait-for-all semantics, post-wait `nodeState`/`targets` merge, `NodeResult` summary, and the error-precedence rule.
- Update `core.RunNode` to invoke `mm` via `vm.RootExecContext.Child().Invoke(...)` for per-goroutine dynamic-binding isolation, and add the `case cleanupFailed:` arm to `combineCleanupErrors` in `internal/core/core.go` (updating `TestRunWithCleanupDualFailureRules` if needed).
- Add private primitives `name-node*`, `parallel-branch*`, `parallel-node*`, `run-parallel*` in `internal/core/core.go` and public `named`, `parallel`, `run-node #'parallel` in `internal/core/core.lg`.
- Remove `Graph.AssignNames` from `internal/graph/graph.go` (and `TestAssignNames*` in `graph_test.go`) and remove the post-evaluation `ns.AllVars()` naming loop from `internal/load/load.go`.
- Update `examples/exec.ent` to use `(named :date2 (exec ["date" "+%Y%m%d-%H%M%S"]))`.
- Update `internal/load/load_test.go`:
  - Replace the old `TestNaming*` (`def`-naming) tests with tests verifying that plain `(def a (exec "x"))` / `(def b a)` do **not** name nodes or error, and that `(named ...)` names nodes at top level and inside `(graph ...)`/`(parallel ...)` while rejecting duplicates and renames.
  - Migrate the 5 non-`TestNaming*` tests that asserted `def`-based naming:
    - `TestStringAndVectorCommands` (`(named :date2 (exec ...))`)
    - `TestAssocNodeBindingSharesIdentity` (rewrite to `(named :b (assoc (named :a (exec "x")) :extra 1))` to preserve canonical node identity coverage across `assoc`)
    - `TestNamespaceIsolationBetweenLoads` (`(named :leaked ...)`)
    - `TestConcurrentLoads` (`(named :only ...)`)
    - `TestImportLoadsRelativeFile` (`(named :lib-node ...)`)
  - Update `TestInternalPrimitivesAreNotAccessible` for `name-node*`, `parallel-branch*`, `parallel-node*`, `run-parallel*`.
- Update `TestPublicAndPrivateVars` (`core_test.go`) for `named`, `parallel`, `name-node*`, `parallel-branch*`, `parallel-node*`, `run-parallel*`.

### Phase 3: Comprehensive Unit, Concurrency, & End-to-End Tests
- `internal/core/core_test.go`:
  - `named` validation (keyword, string, rejects namespaced keyword / empty string / non-node / node outside active graph / duplicate name / renaming).
  - `parallel` macro expansion & load-time validation (0 branches, non-graph branch, duplicate names across branches, inline branches, imported graphs, collection-of-graphs branch, `:nodes` map population with keyword keys).
  - `run-node #'parallel` attaches `:result` readable via `resolve-node`.
- `internal/engine/engine_test.go`:
  - Concurrent execution proof (e.g., two branches synchronizing on a channel/barrier to prove they genuinely run concurrently, not sequentially!).
  - Isolated per-branch sessions, `nodeState`, and `targets`; post-`parallel` merge allows downstream `(resolve-node ctx n)` and `(run [vm1 vm2] ...)`.
  - Wait-for-all semantics when one branch fails while a sibling is still running (sibling completes and its `with-cleanup` runs).
  - Both error-precedence paths: all-`ErrNodeFailed` returns `ErrNodeFailed`; mixed/non-`ErrNodeFailed` returns joined non-`ErrNodeFailed` error with branch name.
  - Duplicate unnamed graph `(parallel g g)` stays isolated and does not clobber/race.
  - `parallel` inside `(run vm (graph (parallel ...)))` opens separate target sessions per branch (with mutex/atomic synchronization on any shared counters/slices in overridden `openTargetSession` test hooks under `-race`).
  - Parent state inheritance: `(parallel (run vm1 ...) (run vm2 ...))` accesses targets registered *before* `parallel`, and `(resolve-node ctx prior)` inside a `parallel` branch reads runtime data stored *before* `parallel` (including across nested `parallel`).
  - `engine.Execute` (nil `open` factory): non-RPC branches succeed; RPC branch fails cleanly with `"no session factory"` without racing.
  - Thread-safe `jsonlReporter` and `lockedReporter` verified under `go test -race ./...`.
  - Concurrent `(binding [...])` isolation across parallel branches (proving sibling goroutines do not leak or corrupt dynamic bindings under `-race`), plus a branch with non-`ErrNodeFailed` body error + `ErrNodeFailed` cleanup error verifying `errors.Is(err, ErrNodeFailed) == false`.
- `internal/local/local_test.go`:
  - End-to-end `.ent` script using `(parallel (named :a (exec ...)) (named :b (exec ...)))` + a downstream `defnode` reading `(:result (resolve-node ctx (:a (:nodes p))))` and `(:b (:nodes p))` against real local `python3` processes, plus importing two sibling `.ent` files in parallel.
- `qemu_integration_test.go` (`//go:build qemu`):
  - Add a live test booting two QEMU VMs (or running two branches against a VM / in parallel) with `parallel` + `named` + `with-cleanup` and verifying clean teardown and zero leftover processes.
- Full verification: `go test -count=1 ./...`, `go test -race ./...`, `go vet ./...`, `go vet -tags=qemu ./...`, `gofmt -l .`, `make build`, `./ent examples/exec.ent`, and `make test-qemu`.

---

## 4. Risks & Mitigations

| Risk | Mitigation |
|---|---|
| Concurrent writes to `Reporter` (especially `bytes.Buffer` in tests) race or interleave JSONL bytes under `-race`. | `jsonlReporter` holds a shared `*sync.Mutex`, AND `RunParallel` wraps `c.reporter` in `lockedReporter` so even lock-free custom `Reporter`s are serialized safely. |
| A failing branch aborting sibling branches mid-flight would skip a sibling VM's `with-cleanup` and leak QEMU processes. | `RunParallel` always waits (`wg.Wait()`) for all branches to finish cleanly before reporting and returning errors. |
| `(named :x ...)` called on a node from an outer graph, duplicated, or applied twice to the same node could create ambiguous names. | `Graph.SetNodeName` verifies membership in the active graph and rejects duplicate names and renames; removing `AssignNames` eliminates all `def`-vs-`named` ambiguity. |
| `parallel` inside `ent.scripts.<NAME>` expanding private `ent.core` primitives could fail cross-namespace lookup in `let-go v1.13.0`. | `parallel` macro invokes `parallel-node*` and `parallel-branch*` strictly via `(var ent.core/...)`, matching `graph`, `with-cleanup`, and `defnode`. |
| Shared `ent.graph` executed in two parallel branches (`(parallel g g)`) mutating or colliding on `c.nodeState[n]`. | Each branch has its own `child.nodeState`/`child.targets`, and post-wait merge skips any `*graph.Node` touched by more than one branch. |
