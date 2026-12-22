# Plan: `pygen` Integration, `defnode`, and Pure-Lisp Target Operators

## 1. Goal & Motivation

Today Entfalter's target-side operators are written as raw embedded Python files:

- `internal/python/bootstrap.py` installs `exec` on every new Python session during a dedicated bootstrap round-trip.
- `internal/core/qemu_vm.py` (~770 lines) is loaded via a private `qemu-vm-py*` string and installed lazily through `ensure-python-op*`.

Our goal is that **neither Entfalter's core builtins nor users writing `.ent` files ever need to write raw Python scripts**. All target-side operator logic should be expressed in Lisp via `pygen`, compiled to Python on-demand, and installed lazily into target sessions over the existing JSONL `eval` channel.

Concretely, this milestone delivers:

1. **Full `let-go` port of `omkamra.pygen`** under `internal/pygen` (`ent.pygen.*`, with `ent.pygen` as the entry namespace), covering 100% of the Python language features supported by the original library plus the small, clean extensions needed to express `qemu-vm` idiomatically (`//`, bytes literals, tuple unpacking in assignment/`for`/comprehensions, `[:from ...]` in `:imports`, bare `(return)`).
2. **Pre-aliased `py` in `.ent` scripts** (and `ent.core`), pointing to `ent.pygen` so `.ent` files can write `(py/define ...)` without weakening `.ent` hermeticity (keeping `require` excluded for now).
3. **Node data + `defnode` + `py-rpc`**:
   - `ent.node` gains immutable key-value data (`assoc`, `dissoc`, `get`, keyword lookup `(:k node)`, `contains?`) while staying a distinct opaque type (`(map? node)` remains `false`).
   - `defnode` provides a clean `deftype`-style macro with optional load-time `(prepare [node] ...)` (returning an updated `ent.node` before graph insertion) and required execution-time `(run [ctx node] ...)`, storing its run handler on the operator `*vm.Var` rather than mutating global multimethod tables (zero leaks across repeated `.ent` loads).
   - `py-rpc` compiles a `py/define` operator var and its transitive `::dep` closure on-demand (only when not yet installed in the active session), installs it once via `EnsurePythonOp`, and invokes it over RPC.
4. **Full migration of `exec` and `qemu-vm` to `pygen` + `defnode` + `py-rpc`**:
   - Move `exec` into its own dedicated file `internal/core/exec.lg` alongside `internal/core/qemu_vm.lg`.
   - Delete `internal/python/bootstrap.py` and the engine's bootstrap round-trip; `internal/python/stub.py` starts with *only* the `eval` kernel and zero pre-installed operators.
   - Rewrite `internal/core/qemu_vm.py` into `py/define` forms inside `internal/core/qemu_vm.lg` and delete `internal/core/qemu_vm.py`.
5. **User-defined `.ent` nodes end-to-end**: `.ent` files can define target-side Python operators with `py/define` (including `::helper` dependencies), wrap them with `defnode` + `py-rpc`, and run them locally or against targets via `(run vm ...)` without touching Go core.

### Non-Goals

- Adding restricted `require` for `.ent` files (deferred to a future milestone; pre-aliasing `py` → `ent.pygen` is sufficient here).
- Cross-`.ent`-file symbol/var imports (today `(import "foo.ent")` imports a compiled `ent.graph`, not a namespace).
- Changing `internal/python/stub.py`'s wire protocol or adding non-Python target runtimes.
- Fact merging, specificity dispatch, graph reshaping, or parallel `run`.

---

## 2. Architecture & Package Dependency DAG

The package graph remains strictly acyclic:

```text
internal/graph   (Node with Data, Graph.Append, WrapNode/UnwrapNode, Associative/Lookup/Keyed)
      │
      ├──► internal/protocol  (EvalRequest, NodeRequest, DecodeValue; BootstrapRequest removed)
      │
      ├──► internal/pygen     (embedded ent.pygen.{ast,parser,emit,linker} + ent.pygen; zero ent/* deps)
      │         │
      │         ▼
      ├──► internal/core      (ent.core: core.lg, exec.lg, qemu_vm.lg; defnode, py-rpc, ExecContext)
      │         │
      │         ├──► internal/load   (pre-aliases py -> ent.pygen, sets CurrentNS before validateSyntax)
      │         │
      │         └──► internal/engine (bootstrap-free lazy sessions, HasPythonOp, EnsurePythonOp)
      │
internal/python               (stub.py only; bootstrap.py removed)
```

Notice `internal/pygen` depends **only** on `github.com/nooga/let-go/pkg/{compiler,rt,vm}` and the Go standard library. No `qemu-vm` or `exec` code exists in `internal/python`, `internal/protocol`, `internal/graph`, `internal/load`, `internal/pygen`, or `internal/engine`.

---

## 3. Component Designs

### 3.1 `internal/pygen` — Full `let-go` Port of `omkamra.pygen` + Extensions

#### File Layout & Namespaces

| File | Namespace | Role |
|---|---|---|
| `internal/pygen/pygen.go` | Go package `pygen` | Embeds `.lg` files, initializes namespaces in dependency order (saving/restoring `rt.CurrentNS`), installs small Go natives for `linker`, exports `InitErr()`, `Namespace()`, `OpName(*vm.Var)`, `TranspileOp(*vm.Var)`, `TranspileForms(vm.Value)`. |
| `internal/pygen/ast.lg` | `ent.pygen.ast` | Full AST constructor suite (with `alias` and `compare` excluded from `clojure.core` auto-refer via `ns.Exclude`). |
| `internal/pygen/parser.lg` | `ent.pygen.parser` | Full S-expression → AST parser covering every statement, expression, parameter model, comprehension, and pattern form from `omkamra.pygen.parser` plus the 5 extensions below. |
| `internal/pygen/emit.lg` | `ent.pygen.emit` | Full AST → Python 3 code emitter with CPython `_ast_unparse._Precedence` parity plus emission for the 5 extensions. |
| `internal/pygen/linker.lg` | `ent.pygen.linker` | Transitive `::dep` keyword collector, topological emitter, import hoister/deduplicator, SHA-1 symbol mangling (`<sanitized>__<sha1_8>`), plus `op-name` and `link-op-var`. |
| `internal/pygen/core.lg` | `ent.pygen` | Public `define`, `function`, `value`, `transpile`, `op-name`, `transpile-op`. |

#### `let-go v1.13.0` Porting Details (Verified Against Module Source)

1. **Embedded compilation without filesystem `require`**:
   `initPygen()` creates each namespace with `rt.NS(name)`, wires its aliases and exclusions explicitly in Go (`ns.Alias(vm.Symbol("str"), rt.LookupNS("string"))`, `ns.Alias(vm.Symbol("ast"), astNS)`, etc., and `astNS.Exclude("alias")`, `astNS.Exclude("compare")`), sets `rt.CurrentNS.SetRoot(ns)` (with `defer rt.CurrentNS.SetRoot(prev)`), and compiles each embedded `.lg` file with `compiler.NewCompiler(vm.NewConsts(), ns)`. Embedded `.lg` files omit `(ns ... (:require ...))` so initialization never triggers filesystem namespace lookup. Every `defn`/`def` across all five `ent.pygen.*` files must be audited against `clojure.core` (adding `ns.Exclude(...)` where intentionally shadowing, e.g., `alias`/`compare` in `ent.pygen.ast`, and `set`/`await` if ever shadowed) so startup emits zero `WARNING: ... already refers to` messages to `stderr`.
2. **Thread safety (`go test -race ./...`)**:
   `ent.pygen` (`op-name`, `transpile-op`, `transpile`, `linker`, `parser`, `emit`) must remain pure with respect to shared state—every atom or accumulator (such as `visited`/`visiting`/`import-seen` in `linker.lg`) is local to each invocation, with zero shared mutable globals—so concurrent execution (e.g., `engine_test.go`'s `TestExecuteConcurrent` running 8 goroutines calling `exec` → `py-rpc`) is race-free under `-race`.
3. **Go package exports (`internal/pygen/pygen.go`)**:
   Exports `const NamespaceName = "ent.pygen"`, `InitErr() error`, `Namespace() *vm.Namespace`, `OpName(v *vm.Var) (string, error)`, `TranspileOp(v *vm.Var) (string, error)`, and `TranspileForms(forms vm.Value) (string, error)`.
2. **Strings (`string` namespace)**:
   `let-go v1.13.0` ships the built-in `string` namespace with `starts-with?`, `ends-with?`, `includes?`, `blank?`, `split`, `join`, `replace` (supporting both string and regex `#"[.\-]"`), and `subs`. Aliasing `str` → `string` keeps `str/...` calls identical to `clojure.string`.
3. **SHA-1 hashing (`hash/sha1`)**:
   `let-go v1.13.0` ships a pure-Go `hash` namespace (`pkg/rt/hash_sha.go`) providing `(hash/sha1 s)` returning lowercase 40-char hex SHA-1 of `s`'s UTF-8 bytes. `(subs (hash/sha1 identity) 0 8)` produces the exact same 8-char suffix as JVM `omkamra.pygen` with zero JVM interop.
4. **Var identity & unloaded-script dependency resolution (`linker.lg` + Go natives)**:
   In `internal/load/load.go`, every loaded `.ent` script namespace (`ent.scripts.<NAME>`) is removed from `rt`'s global registry by `defer rt.RemoveNS(nsName)` as soon as loading completes, **before** `engine.Run` executes. However, every `*vm.Var` created in that namespace keeps a direct pointer `v.NSRef() *vm.Namespace` (verified in `let-go/pkg/vm/var.go`) which stays alive as long as the var is reachable from the graph/closures, and is GC'd cleanly once the graph is dropped.
   Therefore `pygen.go` installs three small private Go natives into `ent.pygen.linker`:
   - `var-ns*`: `(var-ns* v)` → `vm.String(v.NS())`
   - `var-name*`: `(var-name* v)` → `vm.String(v.VarName())`
   - `resolve-dep-var*`: `(resolve-dep-var* origin-var dep-kw)`:
     Given an optional `origin-var` (`*vm.Var` or `nil`) and a namespaced keyword `:ns/name`:
     1. If `origin-var != nil` and `origin-var.NSRef() != nil` and `origin-var.NS() == depNS`, look up `origin-var.NSRef().LookupLocal(vm.Symbol(depName))` first.
     2. Otherwise look up via `rt.LookupNS(depNS)` → `ns.LookupLocal(vm.Symbol(depName))`.
     3. Return the `*vm.Var` (or `vm.NIL` if absent, so `linker.lg` throws its descriptive `ex-info`).
   This guarantees:
   - `::helper` inside `(py/define (my-op ...) ...)` in an `.ent` file resolves cleanly at **execution time** (on-demand) even after `rt.RemoveNS("ent.scripts.<NAME>")` has run.
   - `::dep` across persistent namespaces (e.g., `:ent.core/...`) also resolves cleanly.
   - No namespace is ever leaked in `rt`'s global registry (`TestNamespacesDoNotLeak` stays green).
   - Note: `LookupLocal` finds both public and private (`defn-` / `^:private`) vars in the defining namespace, so `exec.lg` and `qemu_vm.lg` can mark their `py/define` operators and helpers `^:private` (e.g., `(py/define ^:private (exec-op command) ...)` or private vars) without polluting `ent.core`'s public refer set! Let's explicitly support `^:private` metadata on the name in `py/define` (or keep internal helpers in `ent.core` private via `^:private` or a private namespace—see Section 3.4 below!).
5. **Macro expansion across namespaces (`ent.pygen/define`)**:
   In `let-go v1.13.0`, syntax-quoting a private var from another namespace fails cross-namespace `Namespace.Lookup`. Because `ent.pygen/function`, `ent.pygen/value`, and `ent.pygen/define` are all public in `ent.pygen` (matching `omkamra.pygen.core`), AND `define` emits `(def ... (ent.pygen/value ...))` / `(def ... (ent.pygen/function ...))` (or direct map literals), expansion inside `ent.core` and `ent.scripts.<NAME>` works cleanly with zero lookup failures.
   Additionally, `define` supports metadata on `head` in **all three** natural positions—`(py/define ^:private name expr)`, `(py/define ^:private (fname args...) ...)`, and `(py/define (^:private fname args...) ...)`: because `let-go`'s reader wraps `^meta form` as `(with-meta form meta)`, `define` unwraps an outer `(with-meta inner outer-meta)` on `head` first, and if `inner` is a list also unwraps an inner `(with-meta bare-sym inner-meta)` on `(first inner)`, merging both metadata maps onto the emitted `(def (with-meta bare-sym merged-meta) ...)` (or bare `(def bare-sym ...)` when no metadata was given).
6. **String literal emission**:
   `let-go`'s `vm.String.String()` (called by `pr-str`) escapes `\"`, `\\`, `\t`, `\r`, `\n`, `\b`, `\f`, and `\uXXXX` for control chars `< 0x20` and `0x7f`—every one of which is a valid Python 3 string literal escape.
7. **Full `omkamra.pygen` parity**:
   All AST nodes (`module`, `arg`, `arguments`, `alias`, `import-stmt`, `import-from-stmt`, `class-def`, `function-def`, `async-function-def`, `return`, `expr-stmt`, `assign`, `augassign`, `if-stmt`, `while-stmt`, `for-stmt`, `async-for-stmt`, `break-stmt`, `continue-stmt`, `pass-stmt`, `raise-stmt`, `assert-stmt`, `delete-stmt`, `global-stmt`, `nonlocal-stmt`, `match-stmt`, `match-case`, `match-value`, `match-singleton`, `match-sequence`, `match-mapping`, `match-class`, `match-star`, `match-as`, `match-or`, `except-handler`, `try-stmt`, `with-item`, `with-stmt`, `async-with-stmt`, `list-expr`, `comprehension`, `list-comp`, `set-comp`, `dict-comp`, `generator-exp`, `if-exp`, `lambda`, `yield`, `yield-from`, `named-expr`, `await`, `binop`, `compare`, `boolop`, `unaryop`, `attribute`, `subscript`, `slice`, `tuple`, `dict`, `set`, `starred`, `keyword-arg`, `call`), all parser forms, all CPython precedence levels, and all validation errors from `omkamra.pygen` are ported faithfully.

#### Five Clean `pygen` Extensions (for `qemu-vm` and Idiomatic Python 3)

| # | Extension | Surface Syntax | Emitted Python | Notes |
|---|---|---|---|---|
| 1 | Floor division | `(// a b)` and `(update! a // b)` | `a // b` and `a //= b` | Use a valid AST op keyword `:floor-div` (NOT `://`, which `let-go`'s keyword reader rejects as `invalid token: ://`). In `let-go`, symbol `'//` splits as `ns=""`, `name="/"`, so `parser.lg` must match `'//` by exact symbol equality (map lookup in `arith-binop-symbol->kw` before any `namespace`/`name`/`qualified-symbol?` inspection) and never call `(name '//)` or `(keyword '//)`. Emits `"//"` and `"//="` at `precedence-term`. |
| 2 | Bytes literals | `(py-bytes "CD001")`, `(py-bytes [0])`, `(py-bytes [0 32])` | `b"CD001"`, `b"\x00"`, `b"\x00 "` | AST node `{:type :bytes-lit :bytes [...]}` (validated ints `0..255`; string form validates each codepoint `<= 255`). Emits `b"..."` with `\"`, `\\`, `\t`, `\r`, `\n`, printable ASCII `0x20..0x7e` literal, and `\xNN` for all other bytes. |
| 3 | Tuple unpacking targets | `(assign! [a b] expr)`, `(assign! [a [b c]] expr)`, `(for [k v] xs ...)`, `(async-for [k v] xs ...)`, `:for [[k v] xs]` | `a, b = expr`, `a, (b, c) = expr`, `for k, v in xs:`, `async for k, v in xs:`, `for k, v in xs` | AST node `{:type :tuple-target :elements [...]}` (non-empty vector of valid targets; single-element `[a]` emits `a,`). Nested `:tuple-target` children MUST be parenthesized in `emit.lg` (`a, (b, c)` and `a, (b,)`). Existing single-symbol forms remain unchanged. |
| 4 | `from ... import` in `:imports` metadata | `{:imports [os [:from urllib.parse urlparse] [:from mod a [b c]]]}` | `import os\nfrom urllib.parse import urlparse\nfrom mod import a\nfrom mod import b as c` | A `:from` entry accepts a module symbol followed by one or more `sym` or `[sym asname]` alias specs; `linker.lg` expands each into a `from module import <alias>` form, deduplicating by `[:from module name asname]` in deterministic first-seen order alongside `import` specs. |
| 5 | Bare `(return)` | `(return)` alongside `(return expr)` | `return` alongside `return expr` | `ast/return` accepts 0 or 1 arg (`:has-expr false` when omitted, distinguished from `(return nil)` which has `:has-expr true :expr nil` so `(return nil)` emits `return None` while `(return)` emits `return`). |

Additionally, verify and test three existing `omkamra.pygen` features that `qemu_vm.py` exercises heavily:
- **Slice subscript assignment**: `(assign! (py-slice record 2 10) expr)` → `record[2:10] = expr` (already parses as `:subscript` with `:slice` index and passes `assign-target?`).
- **Bare `raise`**: `(raise)` → `raise` (used in `download-image` and `ensure-running` rollback).
- **NUL character in strings**: `let-go`'s reader rejects `\x00` in string literals (`pkg/vm/string.go:304`), so `qemu_vm.lg` writes `"\u0000"`, which `emit-lit` (`pr-str`) emits as valid Python `"\u0000"` (for `.replace("\u0000", " ")` when parsing `/proc/<pid>/cmdline`).

#### On-Demand Operator Compilation (`ent.pygen/op-name` & `ent.pygen/transpile-op`)

- `(ent.pygen/op-name fn-var)`:
  Validates `fn-var` is a `*vm.Var` whose root is a `:pygen/kind :function` map; returns its deterministic mangled name string `"<sanitized_name>__<sha1_8>"` (e.g., `"exec_op__a1b2c3d4"`).
- `(ent.pygen/transpile-op fn-var)`:
  1. Validates `fn-var` is a `*vm.Var` holding a `:pygen/kind :function` map.
  2. Runs the linker starting directly from `fn-var` (emitting its transitive `::dep` closure, hoisted deduplicated imports, and `fn-var` itself as `def <op_name>(...): ...`), passing `fn-var` as the origin context for `resolve-dep-var*` (and each visited dep var as the origin context for its own dependencies!).
  3. Appends the registration statement `(assign! (py-at OPERATORS "<op_name>") <op_name_sym>)` → `OPERATORS["<op_name>"] = <op_name>`.
  4. Parses & emits the module to a Python 3 source string.

Wait: note the subtle case where a linked function has a dependency in the same unloaded script namespace, and that dependency has a *second* dependency in the same unloaded script namespace: passing the **currently visited `v`** as `origin-var` when resolving `v`'s `::dep` keywords handles arbitrary dependency depth cleanly!

---

### 3.2 `internal/graph` — Immutable Node Data & Draft/Append Lifecycle

#### Struct & API Changes (`internal/graph/graph.go`)

```go
type Node struct {
	ID   int
	Name string
	Op   *vm.Var
	Args []vm.Value
	Data *vm.PersistentMap // immutable key-value data attached by prepare (nil treated as EmptyPersistentMap)
}
```

- `NewNode(op *vm.Var, args ...vm.Value) *Node`:
  Constructs an unregistered draft node (`ID: 0`, `Op: op`, copied `Args`, `Data: vm.EmptyPersistentMap`).
- `(g *Graph) Append(n *Node) (*Node, error)`:
  Validates `n != nil`, `n.Op != nil`, and `n.ID == 0` (rejects already-registered nodes so a broken `prepare` can never double-register a node). Copies `n` (shallow-copying `Args` slice and preserving `Data`), assigns `ID = len(g.nodes) + 1`, appends to `g.nodes`, and returns the registered `*Node`.
- `(g *Graph) Add(op *vm.Var, args ...vm.Value) *Node`:
  Kept intact for Go callers and existing tests; creates `NewNode(op, args...)`, assigns `ID = len(g.nodes) + 1`, appends, and returns it.
- `nodeValue` implements four `let-go` interfaces (verified in `let-go/pkg/vm/value.go` and `pkg/rt/lang.go`):
  - `vm.Lookup` (`ValueAt(k)`, `ValueAtOr(k, dflt)`) → backs `(get node :k)` and `(:k node)`
  - `vm.KeywordLookup` (`ValueAtKeyword(k)`, `ValueAtKeywordOr(k, dflt)`) → fast path for `(:k node)`
  - `vm.Keyed` (`Contains(k)`) → backs `(contains? node :k)`
  - `vm.Associative` (`Assoc(k, v)`, `Dissoc(k)`) → backs `(assoc node :k v)` and `(dissoc node :k)`
  - **Immutability**: `Assoc` and `Dissoc` always return a *new* `&nodeValue{node: &copy}` with `copy.Data` updated via `PersistentMap.Assoc`/`Dissoc` (initializing from `vm.EmptyPersistentMap` if `nil`). They never mutate the receiver's `*Node` in place.
  - **Type safety**: `CoreIsMap` in `let-go` checks only `*vm.PersistentMap` and `*vm.SortedMap`, so `(map? node)` remains `false`, and `node` remains opaque (`ent.node`).
  - **Identity**: `Equals` and `Hash` continue to compare `*Node` pointer identity (`o.node == v.node`) and `v.node.ID`, preserving `AssignNames` and `targets[node]` behavior.

---

### 3.3 `internal/core` — `defnode`, `py-rpc`, and Var-Attached Run Dispatch

#### Private Go Primitives (`internal/core/core.go`)

Existing private primitives remain intact (`add-node*`, `node-op*`, `node-args*`, `rpc*`, `active-base-dir*`, `with-graph*`, `import-file*`, `with-cleanup*`, `ensure-python-op*`, `register-target*`, `run-targets*`, `run-with-cleanup*`, `graph?*`, `node?*`), with `qemu-vm-py*` removed and five new private primitives added:

1. `make-node*`: `(make-node* op & args)` — validates `op` is a non-nil `*vm.Var` and returns `graph.WrapNode(graph.NewNode(op, args...))`. Does **not** append to the graph.
2. `commit-node*`: `(commit-node* expected-op node)` — validates an active load context exists, `node` is an `ent.node` with `ID == 0` and `node.Op == expected-op`, appends it to the active graph via `state.graph.Append(node)`, and returns the registered `graph.WrapNode(registered)`.
3. `attach-node-run*`: `(attach-node-run* op-var run-fn)` — validates `op-var` is `*vm.Var` and `run-fn` is `vm.Fn`; stores `run-fn` on `op-var`'s metadata under keyword `:ent.core/run-fn` (materializing existing meta via `v.Meta()` so `:ns` and `:name` are preserved, initializing from `vm.EmptyPersistentMap` when `v.Meta()` is `vm.NIL`, then updating via `v.SetMeta`).
4. `lookup-node-run*`: `(lookup-node-run* op-var)` — returns the `vm.Fn` stored at `:ent.core/run-fn` in `op-var.Meta()`, or `vm.NIL` if absent.
5. `has-python-op?*`: `(has-python-op?* ctx name)` — unwraps `ctx`, calls `ctx.HasPythonOp(name)`, returns `vm.TRUE`/`vm.FALSE`.

#### `ExecContext` Update

Add one method to `core.ExecContext` (implemented by `markingContext` in `internal/core/core.go` and `execContext` in `internal/engine/engine.go`):

```go
HasPythonOp(name string) bool
```

This allows `py-rpc` to skip `pygen` transpilation entirely when the operator is already installed in the current session.

#### `run-node` `:default` Method (Zero Multimethod Leaks)

`ent.core/run-node` gains a `:default` method in `core.lg`:

```clojure
(defmethod run-node :default [ctx node]
  (let [op (node-op* node)
        run-fn (lookup-node-run* op)]
    (if run-fn
      (run-fn ctx node)
      (throw (ex-info (str "no method in multimethod 'run-node' for dispatch value: " op) {})))))
```

Properties:
- Any node defined via `defnode` (in `ent.core` OR in a user `.ent` file) dispatches through `:default` to the `run-fn` attached to its `*vm.Var`.
- Repeated `.ent` loads with `defnode` **never add entries to `ent.core/run-node`**; when a graph is GC'd, its script `*vm.Var`s and run closures are GC'd with it.
- Explicit `(defmethod run-node #'op ...)` (such as `with-cleanup`, `run`) and `core.RegisterMethod(op, fn)` still take priority over `:default`, preserving full backward compatibility.

#### The `defnode` Macro (`internal/core/core.lg`)

Syntax:

```clojure
(defnode <name> [param1 param2 ...]
  (prepare [node]        ;; optional: load-time validation / normalization
    ...                  ;; must return an ent.node (e.g. via assoc)
    )
  (run [ctx node]        ;; required: execution-time handler
    ...))
```

Compile-time validation in `defnode`:
- `<name>` must be a simple (unqualified) symbol or `(with-meta sym meta)` where `sym` is a simple symbol. Unwrap `bare-sym` for all `(var ~bare-sym)` forms and error strings, passing the original `<name>` only to `(defn ~name ...)`—`let-go`'s `varCompiler` (`pkg/compiler/compiler.go:2527`) does an unchecked `.(vm.Symbol)` assertion and panics on a `(with-meta ...)` list.
- `[params...]` must be a vector of simple symbols (no duplicates, no `&` rest args in this milestone—fail clearly if unsupported).
- Clauses must be lists starting with `prepare` or `run`:
  - At most one `prepare` clause; must have a 1-symbol binding vector `[node]` and a non-empty body. The binder symbol (unless `_`) must not collide with any header param name.
  - Exactly one `run` clause; must have a 2-symbol binding vector `[ctx node]` and a non-empty body. The binder symbols must not collide with each other (unless `_`) or with any header param name.
  - Any unknown or duplicate clause throws a clear `ex-info` at macroexpansion time.

Expansion (using `(var ent.core/...)` for every private `ent.core` primitive so expansion inside `ent.scripts.<NAME>` works in `let-go v1.13.0`, and explicit `(gensym ...)` bindings `draft-sym`, `prepared-sym`, `args-sym` so header parameters named `draft`, `prepared`, or `args` are never captured):

```clojure
(do
  (defn <name> [<p0> <p1> ...]
    (let [<draft-sym> ((var ent.core/make-node*) (var <bare-sym>) <p0> <p1> ...)
          <prepared-sym> <if prepare:
                           (let [<node-sym> <draft-sym>] <prepare-body...>)
                         else:
                           <draft-sym>>]
      ((var ent.core/commit-node*) (var <bare-sym>) <prepared-sym>)))
  ((var ent.core/attach-node-run*)
   (var <bare-sym>)
   (fn [<ctx-sym> <node-sym>]
     (let [<args-sym> ((var ent.core/node-args*) <node-sym>)]
       (when-not (= <N> (count <args-sym>))
         (throw (ex-info (str "<bare-sym>: expected <N> "
                              <if N=1 "argument" "arguments">
                              ", got " (count <args-sym>))
                         {})))
       (let [<p0> (nth <args-sym> 0)
             <p1> (nth <args-sym> 1)
             ...]
         <run-body...>))))
  (var <bare-sym>))
```

Notice:
- If `prepare` throws, `commit-node*` is never called → no invalid node enters the graph.
- If `prepare` returns a non-node, an already-committed node (`ID != 0`), or a node with a different `Op`, `commit-node*` throws a clear error before touching the graph.
- In `run`, `<ctx-sym>`, `<node-sym>`, AND the header parameter symbols (`<p0>`, `<p1>`, ...) are all in scope. Any extras `prepare` attached with `(assoc node :k v)` are read with `(:k node)` or `(get node :k fallback)`.
- Checking `(count args#)` in `run` catches synthetic malformed nodes (preserving `TestRunNodeRejectsWrongArgCount`).

#### The `py-rpc` Function (`internal/core/core.lg`)

Public signature:

```clojure
(defn py-rpc [ctx node op-var & args]
  (let [wire-op (ent.pygen/op-name op-var)]
    (when-not (has-python-op?* ctx wire-op)
      (ensure-python-op* ctx wire-op (ent.pygen/transpile-op op-var)))
    (apply rpc* ctx node wire-op args)))
```

Trace on first call in a session:
1. `ent.pygen/op-name` validates `op-var` is a `*vm.Var` holding a `:pygen/kind :function` map and computes `"<name>__<sha1_8>"`.
2. `(has-python-op?* ctx wire-op)` is `false` → `ent.pygen/transpile-op` compiles `op-var` + transitive `::dep`s + hoisted `:imports` + `OPERATORS["<wire-op>"] = <wire-op>` and installs it via `ensure-python-op*` (which lazily opens the session on the first `eval` request).
3. `(apply rpc* ctx node wire-op args)` sends `[wire-op, arg0, ...]` over JSONL, reports the response via `Reporter`, fails fast on error/nonzero status, and returns the decoded result map.

Trace on second call in the same session:
1. `(has-python-op?* ctx wire-op)` is `true` → skips `transpile-op` AND skips `eval`.
2. Sends only the RPC request directly.

---

### 3.4 Migrating `exec` and `qemu-vm` + Retiring `bootstrap.py`

#### `internal/core/exec.lg` (New File)

Compiled into `ent.core` right after `core.lg`. Uses `py` alias (wired in `initCore` just like `.ent` scripts):

- Private `exec-op` defined with `(py/define ^:private (exec-op command) {:imports [subprocess]} ...)`:
  - Identical behavior to the old `bootstrap.py`: string → `shell=True`, sequence → `list(command)` with `shell=False`, `subprocess.run(..., capture_output=True, text=True, errors="replace")`, returns `{"stdout": ..., "stderr": ..., "status": ...}`.
- Private `normalize-exec-cmd` validates string or non-empty sequential collection of strings (producing a vector), identical error messages to today.
- Public `exec` defined with `defnode`:
  ```clojure
  (defnode exec [cmd]
    (prepare [node]
      (assoc node :cmd (normalize-exec-cmd cmd)))
    (run [ctx node]
      (py-rpc ctx node #'exec-op (get node :cmd cmd))))
  ```
  Using `(get node :cmd cmd)` ensures synthetic `graph.New().Add(core.ExecVar(), vm.String("date"))` nodes constructed directly in Go unit tests (without calling `(exec ...)`) still execute cleanly.

#### `internal/core/qemu_vm.lg` (Rewritten — `internal/core/qemu_vm.py` Deleted)

All Python logic from `internal/core/qemu_vm.py` is expressed as `(py/define ^:private ...)` forms in `internal/core/qemu_vm.lg`, keeping 100% behavioral parity:

- Module-level state/constants via `(py/define ^:private ...)`:
  - `spawned-procs` (`{}`)
  - `iso-block` (`2048`)
  - `iso-dchars` (`"ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_"`)
- Helpers with `{:imports [...]}` metadata and `::helper` dependency references:
  - Log/command helpers: `tail`, `tail-log`, `run-cmd`
  - Path resolution & image caching: `resolve-dir`, `cache-dir`, `state-root`, `sanitize-basename`, `download-image`, `resolve-image`
  - Disk/keys/ISO artifacts: `ensure-disk`, `ensure-keys`, `find-iso-tool`, `iso-both16`, `iso-both32`, `iso-dir-record`, `iso-directory`, `iso-identifier`, `iso-path-table`, `build-seed-iso`, `ensure-seed`
  - Process lifecycle: `reap`, `proc-alive`, `vm-alive`, `stop-vm`
  - QEMU launch & SSH readiness: `kvm-available`, `free-port`, `port-available`, `pick-port`, `start-qemu`, `ssh-args`, `wait-ssh`
  - State & entry operator: `read-state`, `write-state`, `running-result`, `ensure-running`, `ensure-stopped`, `ensure-absent`, `qemu-vm-op`
- Public `qemu-vm` defined with `defnode`:
  ```clojure
  (defnode qemu-vm [cfg]
    (prepare [node]
      (assoc node :cfg (normalize-qemu-vm-cfg cfg)))
    (run [ctx node]
      (let [res (py-rpc ctx node #'qemu-vm-op (get node :cfg cfg))]
        (when (= "running" (get res "state"))
          (register-target* ctx node res))
        res)))
  ```
- Delete `internal/core/qemu_vm.py` and remove `//go:embed qemu_vm.py` and `qemu-vm-py*` from `internal/core/core.go`.

#### Retiring `internal/python/bootstrap.py`

- Delete `internal/python/bootstrap.py`.
- `internal/python/python.go`: remove `Bootstrap()`, keep `Stub()`.
- `internal/python/stub.py`: keep unchanged (just update doc comment mentioning bootstrap if desired).
- `internal/protocol/protocol.go`: remove `BootstrapRequestID` and `BootstrapRequest` (keep `EvalRequest`).
- `internal/engine/engine.go`:
  - Remove `bootstrap(s Session)` and `bootstrapped bool` from `execContext`.
  - `ensureSession()` opens the session lazily via `c.open()` when `c.session == nil` (no bootstrap eval sent).
  - `requestID` starts at `0`, so the first `EnsurePythonOp` sends `request_id: 1`, first `RPC` sends `request_id: 2`, etc.
  - Add `HasPythonOp(name string) bool` returning `c.loadedOps[name]`.

---

### 3.5 `internal/load` — Pre-Aliasing `py` & `CurrentNS` During Validation

In `internal/load/load.go`:

1. Initialize/check `pygen.InitErr()` (already guaranteed via `core.InitErr()` since `core` imports `pygen`).
2. Pre-alias `py` → `pygen.Namespace()` on every fresh script namespace:
   ```go
   pygenNS := pygen.Namespace()
   if pygenNS == nil {
       return nil, fmt.Errorf("%s: %s is not registered", filename, pygen.NamespaceName)
   }
   ns.Alias(vm.Symbol("py"), pygenNS)
   ```
3. **Critical fix for `::kw` and `::py/kw`**:
   Move `rt.CurrentNS.SetRoot(ns)` **before** `validateSyntax(filename, src)` (with `defer rt.CurrentNS.SetRoot(prevNS)` already in place!). Because `validateSyntax` invokes `compiler.NewLispReader`, `rt.CurrentNS` must point at `ent.scripts.<NAME>` before reading starts so auto-resolved keywords `::helper` resolve to `:ent.scripts.<NAME>/helper` and `::py/foo` resolves through `ns`'s `py` alias.
4. Keep `require` in `excludedCoreNames` (hermeticity preserved) and keep `defer rt.RemoveNS(nsName)` (zero namespace leaks).
5. Note on `AssignNames`: `(py/define ...)` binds a map (not an `ent.node`), and `(defnode ...)` binds a function (not an `ent.node`), so `AssignNames` naturally ignores both and only names vars whose final root is an `ent.node`!

---

## 4. Phased Implementation Plan

Every phase boundary must keep `go test -count=1 ./...` and `go test -race ./...` green.

### Phase 1: `internal/pygen` — Full `let-go` Port + Extensions + Tests
- Create `internal/pygen/{pygen.go,ast.lg,parser.lg,emit.lg,linker.lg,core.lg}` with `const NamespaceName = "ent.pygen"`, `InitErr()`, `Namespace()`, `OpName(*vm.Var)`, `TranspileOp(*vm.Var)`, and `TranspileForms(vm.Value)`.
- Port 100% of `omkamra.pygen` (`ast`, `parser`, `emit`, `linker`, `core`) to `let-go v1.13.0`, replacing JVM SHA-1 with `hash/sha1`, `clojure.string` with `string`, and var metadata lookup with Go natives (`var-ns*`, `var-name*`, `resolve-dep-var*` with `origin-var.NSRef()` fallback). Support outer and inner metadata unwrapping in `py/define` (`^:private name`, `^:private (fname ...)`, `(^:private fname ...)`), and audit exclusions so zero shadow warnings are emitted at startup.
- Add the 5 extensions: `//` (`:floor-div`, plus `update! //`), `(py-bytes ...)`, tuple unpacking targets in `assign!`/`for`/`async-for`/comprehensions (parenthesizing nested tuple targets), `[:from module sym-or-alias ...]` in `:imports` (deterministic first-seen order), and 0-arg `(return)`.
- Add `op-name` and `transpile-op` (pure per-call state, race-free).
- Write comprehensive `internal/pygen/pygen_test.go` porting the test coverage of `omkamra/pygen/core_test.clj` and `emit_test.clj`, testing all 5 extensions, slice assignment, bare `raise`, `"\u0000"`, unloaded-namespace `::dep` resolution, concurrent transpilation, and executing generated Python snippets with `python3`.

### Phase 2: `internal/graph` — Node Data & Draft/Append Lifecycle
- Add `Data *vm.PersistentMap` to `graph.Node`, `graph.NewNode`, and `(g *Graph) Append`.
- Implement `vm.Lookup`, `vm.KeywordLookup`, `vm.Keyed`, and `vm.Associative` on `nodeValue` (immutable copy-on-write, `(map? node) == false`).
- Add unit tests in `internal/graph/graph_test.go` verifying Go and `let-go` (`assoc`, `dissoc`, `get`, `(:k node)`, `contains?`, `map?`, `Append` validation).

### Phase 3: `internal/core` & `internal/engine` — `defnode`, `py-rpc`, `HasPythonOp`, & Var-Attached Run Dispatch
- Add `HasPythonOp(name string) bool` to `core.ExecContext`, `core`'s `markingContext`, `engine`'s `execContext` (`return c.loadedOps[name]`), and `core_test.go`'s `fakeContext` (including `TestMarkingContextMarksEveryMethod`).
- Add private primitives `make-node*`, `commit-node*`, `attach-node-run*`, `lookup-node-run*`, `has-python-op?*` in `internal/core/core.go` (handling `v.Meta() == vm.NIL` cleanly in `attach-node-run*`).
- Add `defnode`, `py-rpc`, and `run-node :default` to `internal/core/core.lg`, and wire the `py` alias to `pygen.Namespace()` inside `initCore()`.
- Leave `exec` and `qemu-vm` on their existing implementations during Phase 3 so the whole repo builds and passes tests cleanly.
- Update `internal/core/core_test.go` (`TestPublicAndPrivateVars`) and `internal/load/load_test.go` (`TestInternalPrimitivesAreNotAccessible`) for the new public/private vars, and add thorough unit tests in `internal/core/core_test.go` covering `defnode` (with/without `prepare`, metadata-wrapped `<name>`, parameter names `draft`/`prepared`/`args`, binder collision errors, validation abort leaving graph clean, wrong-arg-count in `run`, `assoc` data in `prepare` visible in `run`, zero `run-node` multimethod leak, `RegisterMethod` override compatibility) and `py-rpc` (lazy transpile only when `!HasPythonOp`, installs once via `EnsurePythonOp`, calls `RPC` with linked wire op name, preserves Go errors).

### Phase 4: Migrate `exec` to `internal/core/exec.lg` & Retire `bootstrap.py`
- Move `exec` out of `core.lg` into `internal/core/exec.lg`, expressed using `(py/define ^:private (exec-op command) ...)` + `(defnode exec [cmd] (prepare [node] ...) (run [ctx node] (py-rpc ctx node #'exec-op (get node :cmd cmd))))`.
- Delete `internal/python/bootstrap.py`; remove `python.Bootstrap()`.
- Remove `BootstrapRequestID` and `BootstrapRequest` from `internal/protocol/protocol.go`.
- Remove `bootstrap()` and `bootstrapped` from `internal/engine/engine.go`; start `requestID` at `0` so the first request is `1`.
- Update all affected tests in the same phase so `go test ./...` and `go test -race ./...` pass:
  - `internal/core/core_test.go`: update `TestRunNodeDispatchesExec` (expects `EnsurePythonOp` + wire op `pygen.OpName(exec-op)`).
  - `internal/load/load_test.go`: update `TestExecNormalizesToVector` (checks normalized vector on `node.Data` at `:cmd` while preserving raw arg in `node.Args[0]`).
  - `internal/engine/engine_test.go`: update mock session expectations for bootstrap-free lazy `EnsurePythonOp` on first `exec` (request IDs `1, 2, ...`, installed once and reused on subsequent `exec` nodes); update `TestExecuteEncodingErrorStopsBeforeSend` to use a `nativeOp` calling `ctx.RPC(...)` directly so `RPC`'s pre-send encoding guard stays covered without `py-rpc`'s prior `eval` install; verify `TestExecuteConcurrent` passes under `-race`.
  - `internal/python/python_test.go`, `internal/protocol/protocol_test.go`, `internal/local/local_test.go`: update from `BootstrapRequest(python.Bootstrap())` to `EvalRequest` + on-demand `exec` installation.

### Phase 5: Rewrite `qemu-vm` into `pygen` (`internal/core/qemu_vm.lg`) & Delete `qemu_vm.py`
- Port every constant and function from `internal/core/qemu_vm.py` into `(py/define ^:private ...)` forms in `internal/core/qemu_vm.lg` (using `"\u0000"` for the `/proc/<pid>/cmdline` NUL replacement, `py-bytes` for ISO binary literals, `//` for integer division, tuple unpacking, and `[:from urllib.parse urlparse]`).
- Rewrite `qemu-vm` using `defnode` (`prepare` + `run`) + `py-rpc`.
- Delete `internal/core/qemu_vm.py` and remove `//go:embed qemu_vm.py` and `qemu-vm-py*` from `internal/core/core.go`.
- Update tests in the same phase:
  - `internal/core/qemu_vm_test.go`: transpile `qemu_vm.lg` operators via `pygen.TranspileOp` and resolve mangled function names via `pygen.OpName(...)`, preserving all existing QEMU operator unit tests (`TestQemuVMExternalISOToolArgs`, `TestQemuVMBuiltinSeedISO`, `TestQemuVMImageDownloadAndCache`, `TestQemuVMImageDownloadFailureCleansTemp`, `TestQemuVMImageLocalPath`, `TestQemuVMSeedArgvAndBootFailureRollback`, `TestQemuVMIdempotentRunningAndAbsent`, `TestQemuVMStoppedAndRestart`).
  - `internal/core/core_test.go`: update `TestPublicAndPrivateVars` (remove `qemu-vm-py*`), `TestQemuVMValidation` (inspect `node.Data.ValueAt(vm.Keyword("cfg"))`), and `TestQemuVMDefmethodInstallsOperatorAndRegistersTarget` (wire op is `pygen.OpName(qemu-vm-op)`).
  - `internal/load/load_test.go`: remove `qemu-vm-py*` from `TestInternalPrimitivesAreNotAccessible`.

### Phase 6: `internal/load` User `.ent` Support & End-to-End Integration Tests
- Update `internal/load/load.go` to pre-alias `py` → `pygen.Namespace()` and set `rt.CurrentNS.SetRoot(ns)` before `validateSyntax`.
- Add tests in `internal/load/load_test.go` for `.ent` files using `py/define`, `::helper`, `defnode`, `py-rpc`, and `TestNamespacesDoNotLeak` with `defnode` + `py/define`.
- Add end-to-end tests in `internal/local/local_test.go` / `internal/engine/engine_test.go` executing a user-defined `.ent` file with `py/define` + `::helper` + `defnode` + `py-rpc` against a real `python3` process.
- Add a live QEMU test case in `qemu_integration_test.go` running a user-defined `pygen` + `defnode` node against a real QEMU VM over SSH via `(run vm ...)`.
- Run full verification suite:
  - `go test -count=1 ./...`
  - `go test -race ./...`
  - `go vet ./...` & `go vet -tags=qemu ./...`
  - `gofmt -l .`
  - `make build` & `./ent examples/exec.ent`
  - `make test-qemu` (live KVM QEMU verification)

---

## 5. Verification Strategy

1. **Unit parity for `pygen`**: Every feature in `omkamra/pygen/core_test.clj` and `emit_test.clj` is exercised in `internal/pygen/pygen_test.go`, plus all 5 extensions and real `python3` execution checks (including bytes literals, floor division, tuple unpacking, `from ... import`, and bare `return`).
2. **No regressions in existing behavior**:
   - `exec` string and vector commands produce identical JSONL output and exit codes.
   - `qemu-vm` produces valid ISO 9660 + Joliet images (both via `xorriso` and built-in stdlib writer), atomic image caching, CoW qcow2 disks, Ed25519 keys, `/proc` zombie-safe liveness checks, idempotent `running`/`stopped`/`absent` transitions, and boot-failure rollback.
   - All existing hermeticity tests (`excludedCoreNames`, `*out*` discard, `TestNamespacesDoNotLeak`, `TestInternalPrimitivesAreNotAccessible`) remain green.
3. **End-to-end user `.ent` extensibility**:
   - A standalone `.ent` script defines `(py/define (helper ...) ...)`, `(py/define (op ...) ...)` referencing `::helper` with `{:imports [...]}`, and `(defnode my-node [...] (prepare [node] ...) (run [ctx node] (py-rpc ctx node #'op ...)))`, loads cleanly (`load.Source`/`load.File`), leaves zero leaked namespaces or multimethod entries, and executes on both a real local `python3` process and a live QEMU VM over SSH.

---

## 6. Risks & Mitigations

| Risk | Mitigation |
|---|---|
| `::kw` in `.ent` files fails during `validateSyntax` if `rt.CurrentNS` is not set to `ns` yet. | Explicitly set `rt.CurrentNS.SetRoot(ns)` before `validateSyntax` (with `defer rt.CurrentNS.SetRoot(prevNS)`). Verified in `let-go/pkg/compiler/reader.go` line 330. |
| `rt.RemoveNS("ent.scripts.<NAME>")` deletes the script namespace before execution-time `py-rpc` links `::helper` deps. | `resolve-dep-var*` checks `origin-var.NSRef().LookupLocal(...)` first before falling back to `rt.LookupNS(...)`, passing each visited `*vm.Var` as origin for its own deps. |
| Repeated loads of `.ent` files with `defnode` leak methods into global `ent.core/run-node`. | Store `defnode` run functions in the operator `*vm.Var`'s metadata (`:ent.core/run-fn`) and dispatch via `run-node`'s `:default` method; GC reclaims script vars and closures when the graph is dropped. |
| `let-go` `defmacro` syntax-quoting private vars fails cross-namespace lookup in `ent.scripts.<NAME>`. | `defnode` invokes every private `ent.core` primitive via `((var ent.core/...) ...)`, matching the proven pattern used by `graph` and `with-cleanup`. |
| Subtle Python codegen bug in the 770-line `qemu_vm.py` → `qemu_vm.lg` port (especially ISO 9660 binary layout or `/proc` parsing). | Keep the entire `qemu_vm_test.go` suite (including independent Joliet ISO verification, download/cache, mock QEMU rollback, stop/restart, zombie handling) plus live `make test-qemu` running Debian 13 under KVM. |
| Re-transpiling `exec-op` or `qemu-vm-op` on every node invocation in a session. | Add `HasPythonOp(name string) bool` to `ExecContext` so `py-rpc` only invokes `ent.pygen/transpile-op` when the operator is not yet installed in that session. |
| `node.Data` mutating a node already stored in `Graph`. | `nodeValue.Assoc`/`Dissoc` return a new `&nodeValue` with a shallow-copied `Node` and updated `PersistentMap`; `commit-node*` rejects `ID != 0`. |
