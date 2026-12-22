# Replace Starlark with `let-go` for `.ent` files

## Purpose

This document is the implementation plan for replacing Entfalter's Starlark frontend (`go.starlark.net`) with the Clojure-like Go Lisp dialect `github.com/nooga/let-go`. It defines the target `.ent` language surface, node-construction and naming semantics, hermeticity boundary, package changes, tests, and acceptance criteria for this milestone. `PHASES.md`, `DECISIONS.md`, and `DIARY.md` will be created only after this plan has been reviewed and is ready for implementation.

## Goal

Reimplement Entfalter's existing `.ent` file loading and graph construction on top of `github.com/nooga/let-go`, removing `go.starlark.net` completely while keeping all downstream graph execution, JSONL protocol, CLI, and local/SSH executor behavior unchanged.

This milestone establishes the Lisp foundation needed for future graph-oriented capabilities (fact nodes, specificity-based dispatch, dynamic graph reshaping, and self-hosted VM-based test suites) without introducing those higher-level features yet.

## Existing behavior to preserve

- CLI invocation forms remain unchanged:
  - `ent <file.ent>` uses the direct local Python executor.
  - `ent -h <host> <file.ent>` uses the SSH executor.
- `internal/graph`, `internal/cli`, `internal/engine`, `internal/protocol`, `internal/python`, `internal/local`, and `internal/remote` retain their existing runtime behavior and contracts.
- Every node receives a sequential numeric ID starting at `1` in creation order.
- The graph remains an ordered linear list of `exec` nodes where each node implicitly follows the previous node.
- Request IDs, JSONL request/response envelopes, raw JSONL forwarding on stdout, fail-fast behavior on nonzero command status or operator error, and human-readable stderr errors for pre-execution, transport, protocol, and bootstrap failures remain unchanged.
- Pre-execution failures (file read, parse, evaluation, invalid `exec` arguments, duplicate node names) exit with status `1`, print a human-readable message to stderr, and emit nothing on stdout.

## Frontend migration and dependencies

- Remove `go.starlark.net` (and any unused indirect dependencies) from `go.mod` and `go.sum`.
- Add `github.com/nooga/let-go` to `go.mod` and `go.sum`, updating the `go` version directive in `go.mod` if required by `let-go` (the repository environment runs Go 1.27).
- Update `examples/exec.ent` to `let-go` syntax:

```clojure
;; this file can be executed locally by running `ent examples/exec.ent`
;; or on a host by running `ent -h localhost examples/exec.ent`
;; the output is a log of node executions, with one line per node

(exec "date")

;; this node has name `date2`
(def date2 (exec ["date" "+%Y%m%d-%H%M%S"]))
```

- Update Starlark-specific comments in `main.go` and `internal/graph/graph.go` so documentation accurately reflects the `let-go` frontend.

## `.ent` evaluation model and `exec` semantics

A `.ent` file is evaluated by `let-go` as a sequence of top-level forms in order.

Expose a native `exec` function in the `.ent` file's namespace:

```clojure
(exec "date")
(exec ["date" "+%Y%m%d-%H%M%S"])
(exec '("date" "+%Y%m%d-%H%M%S"))
```

### Argument rules

`exec` requires exactly one argument, validated in this order:

1. **String command** — executed with shell semantics (`graph.StringCommand`):
   - Check string type first. Any Lisp string value is accepted verbatim as the shell command string (including `""`, matching prior Starlark behavior; invalid shell commands fail at execution time).
2. **Argument-vector command** — executed without a shell (`graph.ListCommand`):
   - Any non-empty **ordered sequential collection** of strings is accepted, including vectors (`[...]`), lists (`'(...)`, `(list ...)`), and lazy or constructed seqs (such as those returned by `cons`, `concat`, `map`, or `rest`).
   - Check specifically for ordered sequential collection types rather than arbitrary `Sequable` values, so unordered/associative collections (all map, set, and record types) are rejected.
   - `exec` eagerly materializes the full sequence into a Go `[]string` and validates every element **before** calling `g.Add(cmd)`. If realizing a lazy sequence throws an error or encounters a non-string element partway through, no node is appended to the graph.
   - Empty sequences are rejected.
   - Every element must be a string; empty string elements (such as `(exec ["echo" ""])` or `(exec [""])`) are accepted verbatim, matching prior Starlark behavior. Non-string elements are rejected with a clear error identifying the invalid element index and type.
3. **Rejected arguments**:
   - Wrong arity (0 arguments or more than 1 argument).
   - Unordered or associative collections: maps (`{...}`), sets (`#{...}`), and records.
   - `nil`, numbers, booleans, keywords, symbols, functions, node objects, or any other non-string, non-sequential value.

### Opaque node value and creation order

- Each valid call to `(exec ...)` appends one node to the file's `graph.Graph` in evaluation order and returns an opaque Ent node value (a custom `let-go` `vm.Value` wrapping `*graph.Node`).
- The opaque node value must satisfy:
  - **Identity equality**: `(= a b)` is true if and only if both refer to the exact same `*graph.Node`; two distinct calls with identical commands (`(= (exec "x") (exec "x"))`) are not equal.
  - **Truthiness**: always truthy in `if`/`when`/`and`/`or` (matching prior Starlark behavior).
  - **Hashability**: hashable (e.g., based on node ID) so node values can be stored in sets or used as map keys without panicking.
  - **Readable formatting**: formats readably (for example `<ent.node 1>`).
  - **Opaque Go interop**: `Unbox()` returns the opaque node wrapper/pointer—never a Go `string`, `[]string`, or collection—so it cannot be confused with strings or sequential values if passed back into `exec` or Go interop.
- Every `(exec ...)` call reached during evaluation is recorded in creation order, including calls inside `defn`, `let`, `if`, `when`, `do`, `doseq`, and `defmacro` expansions.
- Standard Clojure/Lisp laziness applies: constructing an unrealized lazy sequence that contains `(exec ...)` calls (for example via `map` without forcing it via `doseq`/`doall`/`vec`) does not execute those calls until realized.
- A `.ent` file with no `exec` calls (including an empty or comment-only file) is valid and produces an empty graph.

## Node naming semantics

After evaluating all forms in a `.ent` file, inspect the vars interned in that file's namespace:

- Any non-private var interned in the file's namespace whose final root value is an Ent node object assigns that var's unqualified symbol name verbatim to that node (via `graph.AssignNames`).
- Vars interned via `def` anywhere during evaluation participate in naming—whether at top level or inside `when`, `if`, `do`, `let`, `defn`, or macro expansions.
- Lexical bindings (`let`, `fn` parameters, `loop`, `doseq` bindings) do not intern namespace vars and therefore do not name nodes.
- **Private vars**: vars marked private (for example `(def ^:private step (exec "date"))`) are skipped during naming; the node remains in the graph unnamed.
- **Unbound vars**: vars declared without a value (for example `(def a)`) are safely skipped without error or panic.
- **Bare calls and non-node vars**: bare `(exec ...)` calls remain unnamed, and vars bound to non-node values (strings, numbers, functions, collections containing nodes, etc.) are ignored.
- **Final-binding-wins**:
  - Redefining a var from one node to another (`(def a (exec "first")) (def a (exec "second"))`) leaves the first node in the graph unnamed and names the second `a`.
  - Redefining a var from a node to a non-node (`(def a (exec "first")) (def a "not-a-node")`) leaves the node in the graph unnamed.
- **Shadowing `exec`**: shadowing `exec` with a node (`(def exec (exec "date"))`) is permitted and follows standard final-binding-wins (the node receives the name `"exec"`).
- **Lisp symbol characters**: var names containing Lisp-idiomatic characters (such as `date-2` or `install-pkg!`) pass through verbatim as `node.Name`.
- **Multiple names error**: if one node object is bound to multiple final non-private vars (for example `(def a (exec "x")) (def b a)`), report a deterministic graph-construction error listing the sorted names.
- Only vars defined in the `.ent` file's own namespace are inspected; inherited/referred core vars are never scanned as node bindings.

## Hermeticity by default, isolation, and concurrency

`.ent` evaluation is intended to build an execution graph without performing compile-time side effects on the controller host. The goal for this milestone is **hermeticity by default** in the `.ent` namespace for trusted `.ent` files, plus strict protection of Ent's JSONL `stdout`. Hardening against deliberate escapes through qualified lookups into `let-go`'s global namespace registry (such as `(io/slurp ...)` or `(core/println ...)`) is explicitly deferred to a later stage for implementation simplicity.

### Isolation and concurrency

- Each `load.Source` / `load.File` call evaluates in a fresh, uniquely named namespace bound to that load's `graph.Graph`.
- When `load.Source` returns (whether on success or error), the temporary namespace must be removed/deregistered from `let-go`'s registry (or otherwise freed) so repeated loads do not leak namespaces or retain `*graph.Graph` memory.
- `load.Source` must be safe for concurrent calls under `go test -race ./...`. Because `let-go` uses package-level global runtime state (such as namespace registries and core bindings), `internal/load` should serialize `load.Source` execution behind a package mutex unless `let-go`'s API provides fully independent per-call VM instances with no shared mutable state.

### Allowed vs. excluded unqualified surface

The `.ent` file's namespace exposes:

- `let-go`'s pure core language primitives and macros—specifically supporting the constructs verified by this milestone (`def`, `defn`, `fn`, `let`, `if`, `when`, `do`, `doseq`, `defmacro`, strings, vectors, lists, lazy seqs such as `concat`/`map`/`rest`, and pure string-formatting functions such as `str`, `pr-str`, `prn-str`, `print-str`, `println-str`).
- The unqualified `exec` builtin bound to the current load's `graph.Graph`.

The `.ent` file's namespace excludes (must not refer or bind unqualified) side-effecting, host-escape, and non-deterministic core forms, where present in the pinned `let-go` core namespace:

- **Host filesystem and resource I/O**: `slurp`, `spit`, `load-file`, `load`, `read-line`, etc.
- **Dynamic evaluation and reading**: `eval`, `load-string`, `read`, `read-string`, etc.
- **Namespace loading, switching, introspection, and mutation**: `ns`, `in-ns`, `require`, `use`, `refer`, `import`, `find-ns`, `all-ns`, `the-ns`, `resolve`, `ns-resolve`, `intern`, `create-ns`, `remove-ns`, `alias`, `alter-var-root`, etc.
- **Process termination and concurrency**: `exit`, `go`, `future`, etc. (keeping graph construction single-threaded and deterministic).
- **Compile-time printing**: `print`, `println`, `pr`, `prn`, `printf`, `newline`, etc. Debug output during execution will be modeled as a dedicated node type in a future milestone rather than a compile-time side effect.

### Stdout protection and implementation notes

- As defense in depth, configure/redirect `let-go`'s standard output stream away from `os.Stdout` (for example to `io.Discard` or a controlled buffer) so `.ent` loading can never corrupt Ent's JSONL stdout stream.
- Record in `DECISIONS.md` the exact mechanism used in `let-go` to build the restricted `.ent` namespace, the concrete list of excluded core symbols found in the pinned `let-go` version, and whether qualified lookups into `let-go`'s global registry remain reachable (as an explicitly deferred hardening item).

## Package structure and `internal/load` API

Keep `internal/load` as the sole package that imports `github.com/nooga/let-go`.

- `load.File(path string) (*graph.Graph, error)` reads the file and delegates to `load.Source(path, string(src))`.
- `load.Source(filename, src string) (*graph.Graph, error)` evaluates the Lisp source, assigns final non-private var names, cleans up the temporary namespace, and returns the `*graph.Graph`.
- Error handling:
  - Pass `filename` to `let-go`'s reader/compiler so syntax and runtime errors retain source location context.
  - Consistently include `filename` in returned errors (including `exec` validation errors and `AssignNames` errors when `let-go` does not already include it).
  - Recover any unexpected panics escaping `let-go` evaluation and return them as clear Go errors so malformed inputs or runtime failures never crash `ent` with an unhandled panic.

## Testing and verification

Replace the Starlark test cases in `internal/load/load_test.go` with comprehensive `let-go` unit tests covering:

1. **String and vector commands**: bare `(exec "date")` and named `(def date2 (exec ["date" "+%Y%m%d-%H%M%S"]))`, plus empty string `(exec "")` and empty argv elements `(exec ["echo" ""])`.
2. **Other ordered sequential collections**: quoted lists `'("echo" "hi")`, `(list "echo" "hi")`, and lazy/constructed seqs such as `(concat ["echo"] ["hi"])`, `(cons "echo" ["hi"])`, and `(map str ["echo" 1])`.
3. **Creation order across control flow**: `defn`, `doseq`, `when`, `if`, `do`, `let`, and a user-defined `defmacro`.
4. **Opaque node value semantics**: truthiness (`(if (exec "a") ...)`), identity equality (`(= a b)` true for alias, `(= (exec "x") (exec "x"))` false for distinct nodes), and hashability (using node values in a set and as map keys).
5. **Naming semantics and edge cases**:
   - nested `def` inside `when`/`do` assigns a node name;
   - lexical bindings (`let`) do not assign node names;
   - `^:private` vars (`(def ^:private step (exec "date"))`) are skipped (node unnamed);
   - unbound vars (`(def a)`) are skipped without error;
   - non-node vars (strings, numbers, functions, vectors containing nodes) are ignored;
   - Lisp symbol characters (`date-2`, `install-pkg!`) pass through verbatim;
   - shadowing `exec` (`(def exec (exec "date"))`) names the node `"exec"`;
   - final-binding-wins for both node → node redefinition and node → non-node redefinition;
   - multiple names bound to one node (`(def a (exec "x")) (def b a)`) returns a deterministic error listing `a, b` and including `filename`.
6. **Invalid `exec` arguments and atomic validation**:
   - 0 arguments `(exec)` and 2 arguments `(exec "a" "b")`;
   - `nil`, integers, booleans, keywords, functions, and another node value `(exec (exec "a"))`;
   - maps `(exec {:a "b"})` and sets `(exec #{"a" "b"})`;
   - empty sequential collections `(exec [])`, `(exec '())`, `(exec (rest ["a"]))`;
   - sequential collections with non-string elements `(exec ["a" 2])`, `(exec ["a" nil])`;
   - mid-sequence failure (e.g. a lazy seq failing partway through or containing a non-string after valid strings) fails without adding a partial node and includes `filename` in the error.
7. **Empty and comment-only files**: return a valid empty graph with 0 nodes.
8. **Syntax and runtime errors**: malformed forms (e.g. unclosed paren), unbound symbols, and runtime exceptions return errors including `filename` without panicking.
9. **Hermeticity and stdout cleanliness**:
   - pure string formatters (e.g. `str`, `pr-str`) work inside `.ent` files;
   - calling excluded unqualified forms present in `let-go` (`println`, `print`, `slurp`, `spit`, `eval`, `load-file`, `load-string`, `require`, `ns`, `in-ns`, `resolve`, `exit`, etc.) returns an error;
   - capturing process `stdout` during loading confirms zero bytes are written to stdout.
10. **Namespace isolation, cleanup, and concurrency**:
    - sequential `load.Source` calls do not leak `def` bindings from an earlier load into a later load;
    - concurrent `load.Source` calls across goroutines succeed cleanly with distinct graphs and pass `go test -race ./...`.
11. **Example file loading**: `load.File("../../examples/exec.ent")` loads cleanly and yields the expected 2 nodes (`date` unnamed shell command and `date2` argv command).

Run the full verification suite:

- `go test ./...`
- `go test -race ./...`
- `go vet ./...`
- `gofmt -l .` (no unformatted files)
- `make build`
- Manual end-to-end check with the local executor:
  - `./ent examples/exec.ent` (verifying JSONL output on stdout and exit code 0)
  - and `./ent -h <host> examples/exec.ent` when an SSH target is available.

## Explicit non-goals for this milestone

- Fact nodes, multi-level fact merging, specificity-based dispatch, or dynamic graph reshaping (`reshape`).
- Explicit node dependencies (DAGs), parallel execution, or engine-managed retries.
- Debug/log node types or new Python bootstrap operators.
- Multi-file `.ent` imports (`require`/`load`) or reusable libraries across files.
- Docker or QEMU VM executors and self-hosted Entfalter test suites.
- Hardening/fortifying against qualified namespace registry escapes (e.g. `(io/slurp ...)`, `(core/println ...)`) or adversarial untrusted `.ent` code (postponed to a later stage).

## Acceptance criteria

This milestone is complete when:

1. `go.starlark.net` is removed from the module and replaced with `github.com/nooga/let-go`.
2. `examples/exec.ent` is migrated to `let-go` syntax and runs end-to-end with `./ent examples/exec.ent` producing the same JSONL node records and exit behavior as before.
3. `(exec ...)` supports string commands (shell) and non-empty ordered sequential collections of strings (argv, eagerly and atomically validated before node creation), while rejecting maps, sets, records, empty collections, non-string elements, and invalid arities/types.
4. Opaque node values, creation order, naming from non-private interned namespace vars (skipping private and unbound vars), final-binding-wins, and deterministic duplicate-name errors all match the specified semantics.
5. `.ent` evaluation is hermetic by default in the file's namespace (excluding unqualified host I/O, dynamic eval/read, namespace switching/introspection/mutation, process exit/concurrency, and compile-time printing), writes nothing to Ent's stdout, cleans up temporary namespaces, and is goroutine-safe across separate `load.Source` calls.
6. All unit tests, race tests, `go vet`, formatting checks, and `make build` pass cleanly.
