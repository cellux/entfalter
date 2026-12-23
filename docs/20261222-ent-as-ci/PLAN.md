# Ent as CI: initial implementation plan

## Purpose

This document is the milestone specification for using Ent itself to test Ent
node types. It defines the initial `.ent`-based CI suites, the CI-specific node
surface needed to support them, and the boundary between tests that should move
from Go into `.ent` files and tests that should remain Go unit/integration tests.

## Goal

Create a working Ent-based test suite for a defined subset of Entfalter:

- a fast suite for the ordinary local workflows of `exec` and user-defined
  Python nodes;
- a slow integration suite for user-facing `qemu-vm` workflows, including
  running graphs on a VM target and cleaning the VM up;
- CI-specific graph nodes for assertions and suite orchestration;
- two explicit Makefile targets that run the suites independently;
- preservation of Go tests for implementation-boundary, transport, fixture,
  and fault-injection behavior that cannot be expressed as ordinary Ent use.

The suites are black-box tests. They exercise nodes as an Ent user would,
using ordinary `.ent` code and observable results. They do not inject fake
sessions, execution contexts, transports, or Python operators.

## Graph composition model

This milestone also replaces `import` with uniform graph composition:

- a single node is itself a graph-valued component;
- `graph` composes components sequentially;
- `parallel` composes components concurrently;
- a string-valued expression in a graph-taking position denotes an `.ent`
  file, so `(let [path "case.ent"] (graph path))` is supported;
- a vector in a graph-taking position denotes one sequential graph composed
  from its elements;
- `with-cleanup`, `run`, and `test-suite` use the same node/graph/path
  coercion rules;
- `import` is removed from the public Ent surface.

File paths may be relative to the currently loaded file or absolute, must end
in `.ent`, and fail immediately if the file cannot be found or loaded. A file
reference becomes a synthetic file-composition node, which executes the
loaded file's children sequentially and exposes its child structure and result
summary. The canonical absolute path is retained as internal file metadata and
identity, while the display/node name defaults to the basename with its `.ent`
suffix removed and may be overridden by `named`; that default must satisfy the
existing node-name rules, so names such as `foo.bar.ent` are rejected. Node-name
validation is not relaxed for paths. Two file-composition nodes with the same
effective name in one parent composition are a duplicate-name error.

`graph` and `parallel` produce synthetic composition nodes when they have more
than one child. Single-child forms collapse to the child, and empty `graph`
and `parallel` forms are no-ops. A sequential graph preserves child order and
is fail-fast by default; `(graph {:continue-on-error true} ...)` executes all
children and aggregates child check and ordinary node failures, but
infrastructure/session failures still abort immediately. The options map is
strict and currently
accepts only `:continue-on-error`. `parallel` always waits for all branches and
aggregates their outcomes. Automatic retry policy is deferred to a separate
planning session.

Composition nodes expose two structural views of their children:

- `:nodes` is a map from effective child names to named child node values;
- `:children` is an ordered vector containing every child node value.

Every value in `:nodes` is also present in `:children`, while unnamed children
appear only in `:children`. At runtime, the composition node's reserved `:status` holds its aggregate
framework status, while its `:result` contains an ordered `:children` vector
of outcome maps. Each outcome includes the child's name when it has one,
status, and the child's full `:result` value by reference rather than a deep
copy; vector position supplies its index. The runtime outcome vector does not
duplicate node references.

`named` remains generic: it coerces a node/graph/path value as needed and only
names the resulting wrapped node. Consequently, both lexical references and
`get-in` can address nested children, for example
`(get-in p [:nodes :right])` or `(get-in p [:children 1])`.

All nodes, including synthetic composition nodes, report post-execution
framework status and result body through the same reporter interface. The
public reporter contract has no raw-response event; raw executor responses are
internal protocol details. The reporter receives a structured outcome rather
than positional status/result arguments:

```go
type NodeError struct {
    Type    string
    Message string
    Details any
}

type NodeOutcome struct {
    Status string
    Result any
    Error  *NodeError
}
```

The Ent-facing error map uses `:type`, `:message`, and optional `:details`
keys; successful outcomes omit `Error`. Promotion of a node's `:status :failed`
under ordinary execution uses a distinct `NodeStatusFailed` error type, so it
can be distinguished from transport, protocol, and operator execution errors.
Before JSONL emission, the reporter
projects Ent values to JSON-compatible values, converting keyword map keys and
keyword status values to strings.

Execution errors produce a `NodeOutcome` with `Status: "failed"` and a
populated `Error`, even when no runtime node snapshot can be committed. The
default JSONL reporter may emit every result;
future reporters/UIs may present only top-level nodes or a requested subtree,
using the recursive result tree for context. Filtering is a presentation
concern and is outside this milestone. Map-based naming shorthand is
intentionally outside this milestone.

## Current contenders and migration boundary

The existing tests contain the following candidate groups:

1. **Ent DSL and graph construction** (`internal/load/load_test.go`):
   `exec`, `import`, `graph`, `with-cleanup`, `parallel`, `named`, `defnode`,
   and `py/define` behavior.
2. **Node lifecycle and validation** (`internal/core/core_test.go`,
   `internal/core/defnode_test.go`, and `internal/core/boundary_test.go`):
   construction, preparation, execution, runtime data, cleanup, parallelism,
   and validation.
3. **Local end-to-end execution** (`internal/local/local_test.go`):
   `exec`, user-defined Python nodes, imported graphs, parallel graphs, and
   `resolve-node`.
4. **Engine orchestration** (`internal/engine/engine_test.go`):
   cleanup, parallel branches, target execution, reporting, and failure
   handling.
5. **QEMU implementation and integration** (`internal/core/qemu_vm_test.go`
   and `qemu_integration_test.go`): VM lifecycle, image/ISO/process behavior,
   remote execution, idempotency, cleanup, and user-defined Python nodes on a
   VM.
6. **Implementation-boundary tests** (`internal/graph`, `internal/protocol`,
   `internal/pygen`, CLI, SSH, local transport, and Python-server tests).

The first migration selects ordinary user workflows from groups 3 and 5:

- `exec` local workflows;
- user-defined Python nodes against the local executor;
- `qemu-vm` boot, target execution, idempotent reuse, failure cleanup,
  successful teardown, and parallel two-VM execution;
- user-defined Python nodes against a QEMU target.

Tests remain in Go when their primary purpose is to verify Go internals,
protocol encoding, namespace mechanics, malformed transport responses, fake
sessions, shimmed external tools, image/ISO generation, process identity,
error injection, or other behavior that is not ordinary Ent use. Ordinary
user-visible invalid inputs and failures may be covered by `.ent` tests when
that is useful; engine-internal faults remain Go tests.

## Suite layout and invocation

Each suite owns its own test files. There is no shared test-case directory in
this milestone:

```text
tests/
  fast/
    main.ent
    exec.ent
    python-node.ent
  integration/
    main.ent
    qemu-exec.ent
    qemu-python-node.ent
    qemu-idempotent.ent
    qemu-parallel.ent
```

`main.ent` in each directory explicitly references its sibling test files
through graph-taking forms; it does not discover files dynamically. Each file
is one self-contained test case: it builds and runs its nodes, performs its
checks, and has no shared mutable fixture with another case.

The loader already returns a loaded `.ent` file as a sequential graph and
sets the graph name from the file basename. The synthetic file-composition
node can therefore use the basename as the test identity and does not need a
test registration DSL.

The Makefile will expose two independent targets, proposed as:

```make
 test-ent-fast         # tests/fast/main.ent
 test-ent-integration  # tests/integration/main.ent; slow/QEMU prerequisites
```

The fast target runs the Ent executable against the fast entry point and
fails when the suite reports failed checks. The integration target does the
same for the integration entry point and is responsible for the existing QEMU
prerequisites/image environment. The normal CLI reporter remains the
user-facing default for this milestone: the suite summary is machine-readable
JSONL on `stdout`, with a nonzero exit status and normal concise CLI error
handling on failure. Custom reporter injection remains a future embedding/API
feature, not a prerequisite for these Make targets.

Existing Go targets, including the existing QEMU-tagged Go integration target,
remain available during migration until their selected black-box coverage has
been replaced.

## Proposed CI node surface

The minimum new public node surface is deliberately small.

Every node has a reserved runtime `:status` field, defaulting to `:ok` when
its handler completes normally. Node types may set it to `:failed` using their
own domain-specific logic. The reserved field accepts only the Ent keywords
`:ok` and `:failed`; node-specific states belong in the node's `:result` body.
The JSONL reporter serializes framework statuses as `"ok"` and `"failed"`.

Failed execution outcomes may carry a common error envelope:

```clojure
{:type "NodeExecutionError"
 :message "..."}
```

Node types may add error-specific details, while operator-specific result
payloads retain their own meanings, such as the integer process exit
`:status` returned by `exec`. All JSON object keys decoded from executor
responses become Ent keywords at the Ent boundary, so ordinary results are
accessed uniformly with forms such as `(get result :stdout)`.

### `check`

`check` is a generic assertion node exposed as a macro. Its public form is:

```clojure
(check "doubler returns 42"
  (= 42 (get (:result (resolve-node ctx doubler)) :value)))
```

The macro captures the expression and expands to a runtime predicate node;
the expression is not evaluated while the graph is being loaded. A test file
may contain multiple checks; under `test-suite`, all checks run even when an
earlier check fails. Each check records observable runtime data such as:

```clojure
{:status :failed
 :result {:message "..."}}
```

Under `test-suite` execution, a failed check is retained as node status/result
data and does not stop its test graph. This allows all checks in a test case
and all independent test cases to complete so the suite can report an
aggregate. Under ordinary `graph`, `parallel`, `run`, or `with-cleanup`
execution, a child with `:status :failed` is promoted to a node failure using
the normal execution policy. Test code may use normal comparisons, `if`, `=`,
`get`, `resolve-node`, and related Ent forms inside the captured expression.

The node must set its reserved runtime `:status` to `:ok` or `:failed` and
preserve the diagnostic message in its `:result` data so the suite driver can
inspect it after branch execution. It should validate its ordinary user-facing
arguments, but should not expose Go-only test seams.

### `test-suite`

`test-suite` is the test driver. It accepts an ordered collection of
self-contained test-case graph components, executes them concurrently with the
existing parallel execution machinery, waits for every branch (including
cleanup), and aggregates all `check` results. An empty suite is a no-op, but
a single test case remains a suite node so suite aggregation and failure
semantics are preserved. Every non-empty test case must execute at least one
`check`; a case with no checks is an invalid/vacuous test failure.

The composition node's runtime snapshot separates framework status from
its result body:

```clojure
{:status :failed
 :result {:children [{:name "..."
                      :status :failed
                      :result {:checks [...]}}
                     ...]
          :failures [...]}}
```

The child outcome records contain framework status and child result bodies;
the composition node itself keeps those details under `:result`.

The exact representation may use the existing Ent map conventions, but it
must retain the test basename, every failed check message, and the common
`:error` envelope for unexpected branch failures. `test-suite` runs cases in a
permissive status mode: failed node statuses remain inspectable and do not
abort the case, while genuine execution errors are recorded as failed test
entries. A composition becomes `:failed` when its checks or execution outcomes
fail, even when execution continues. All branches and cleanup still complete.
The suite emits one summary/reporting
record and returns a shared `ErrTestFailed` sentinel only *after* all branches
have completed. `main` recognizes that sentinel, exits `1`, and does not print
a redundant generic error because the summary is already on `stdout`.
Consequently, a failed assertion or unexpected branch failure does not prevent
independent test cases or cleanup from running, while the process still exits
nonzero when the aggregate contains failures.

The public form hides a dedicated suite execution path. The permissive status
mode is inherited by nested `graph`, `parallel`, `with-cleanup`, and `run`
compositions, including child contexts used for target execution.


```clojure
(test-suite "exec.ent" "python-node.ent")
```

Internally, that path may add a `RunTestSuite`-style `ExecContext` method and
core primitive. It must reuse `parallel`'s isolation, deterministic branch
ordering, and branch cleanup semantics rather than introduce a second general
parallel executor. Unlike the public `parallel` primitive, it must retain
branch outcomes and collected `check` data after all cleanup has completed so
it can produce the aggregate even when a branch has an unexpected execution
error. No process-global assertion state is permitted.

## Intended test cases

### Fast suite

`tests/fast/exec.ent` should cover ordinary local `exec` use, including shell
and argv forms where useful, and check observable stdout/status results.

`tests/fast/python-node.ent` should define a small `py/define` operator and a
`defnode`, execute it through the local executor, and verify its returned
value. It should also exercise the ordinary `resolve-node`/runtime-data path
needed by a downstream node where that is part of the user workflow.

The fast suite should be hermetic apart from required local `python3` and the
ordinary local shell executor.

### Integration suite

`tests/integration/qemu-exec.ent` should boot a VM, run a graph on the VM,
verify target-attributed `exec` results, and always remove the VM with
`with-cleanup`.

`tests/integration/qemu-python-node.ent` should run the user-defined Python
node workflow against a QEMU target and verify that the result is the same
kind of ordinary node result as on the local executor.

`tests/integration/qemu-idempotent.ent` should exercise repeated `qemu-vm`
use, observable idempotent behavior, an intentional nonzero `exec` result, and
cleanup that still removes the VM. The nonzero command is a normal node-defined
`:failed` outcome and is verified with `check`, not treated as an engine error.

`tests/integration/qemu-parallel.ent` should move the existing successful
two-VM parallel workflow into Ent: boot both VMs, run the same graph against
both targets, check each target's result, and tear both down.

## Implementation approach

1. Add the CI node definitions to the Ent core surface, keeping them generic
   and separate from `exec`/`qemu-vm` implementation details.
2. Extend the execution context only as needed for check-result collection,
   per-test check counting, suite aggregation, execution-policy inheritance,
   and the post-execution framework-status reporter event. Keep branch state
   isolated and avoid process-global assertion state.
3. Ensure failed checks and node-defined domain failures are represented as
   node status/result data. Ordinary composition execution promotes failed
   statuses to node failures; `test-suite` uses a permissive status mode so
   tests can inspect and assert those statuses. `RPC` returns decoded operator
   results even when an operator-specific result status is nonzero; only
   top-level protocol/executor errors are execution errors. Unexpected
   execution failures are captured as failed suite entries after all branch
   cleanup completes. Return the shared `ErrTestFailed` sentinel for
   an unsuccessful aggregate.
4. Make suite aggregation deterministic by preserving imported graph order and
   graph basenames, even though branches execute concurrently.
5. Replace existing `.ent` `import` usage in examples, tests, and core
   documentation with graph-taking path forms; remove the public `import`
   surface and update loader tests.
6. Add the fast and integration `.ent` entry points and test-case files.
7. Add Makefile targets and document their prerequisites/environment.
8. Migrate the selected black-box coverage from Go, then remove the duplicate
   black-box Go tests. Retain the Go tests only when they cover implementation
   boundaries, fault injection, shims, or other behavior not exercised by the
   `.ent` suites.

## Explicit non-goals

- Migrating all existing Go tests.
- Replacing Go tests for graph/protocol serialization, Python transpilation,
  transport framing, fake sessions, shims, or injected infrastructure errors.
- Dynamic test discovery, a shared test-case library, or multiple test cases in
  one `.ent` file.
- Map-based naming shorthand for graph children.
- A general mocking framework in Ent.
- Rich assertion syntax beyond the macro-based boolean-plus-message `check`
  node.
- Expected-error wrappers, retries, timeouts, or test selection/filtering.
- Custom reporter selection from the CLI; reporter injection for embedders is a
  later API feature.
- Preserving the legacy raw executor-response reporter event.

## Acceptance criteria

1. Graph-taking forms accept nodes, graph values, vectors, and relative or
   absolute `.ent` paths; missing/unloadable paths fail clearly, and `import`
   is no longer public.
2. File, sequential, and parallel composition nodes preserve child order or
   concurrency semantics, support single-child/empty-form optimizations, share
   the `:status`/`:children` result shape, and report through the common
   reporter interface.
3. Sequential graphs default to fail-fast and support
   `{:continue-on-error true}` aggregation for ordinary node failures; parallel
   compositions always wait for all branches. `test-suite` explicitly enables
   permissive status handling for its cases.
4. Every node has a separate framework `:status` and `:result` body, defaults
   to `:ok` on normal completion, and reports them through a post-execution
   event distinct from raw executor responses. Decoded JSON object keys are
   available as Ent keywords.
5. `tests/fast/main.ent` references its own test files as graph components and
   runs them as isolated branches through `test-suite`.
6. `tests/integration/main.ent` independently references and runs its own QEMU
   test files through `test-suite`.
7. The macro form `(check "message" expression)` defers evaluation until node
   execution; multiple checks per file run and all failed checks are retained.
   Every non-empty test case contains at least one executed check.
8. `test-suite` waits for all cases, reports a deterministic aggregate with
   test names, failed-check messages, and unexpected branch errors, returns
   `ErrTestFailed` on an unsuccessful aggregate, and causes a nonzero process
   exit without duplicate generic stderr output.
9. The fast suite covers local `exec` and user-defined Python nodes.
10. The integration suite covers QEMU boot/target execution, idempotent
    reuse, intentional nonzero command status with cleanup, successful teardown,
    parallel two-VM execution, and a user-defined Python node on a QEMU target.
11. `make test-ent-fast` and `make test-ent-integration` invoke the two suites
    independently and return appropriate exit codes.
12. Selected duplicate black-box Go tests are removed; Go unit and
    infrastructure tests that remain continue to pass, and the migration does
    not weaken cleanup, target isolation, or error reporting.
13. The final implementation documents which original Go tests were migrated,
    which remain by design, and why.
