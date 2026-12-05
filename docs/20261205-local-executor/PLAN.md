# Local executor for Ent

## Purpose

This document is the implementation plan for adding a local direct executor to Ent while preserving the existing SSH executor. It defines the desired behavior, boundaries, interfaces, tests, and acceptance criteria for this milestone. `PHASES.md`, `DECISIONS.md`, and `DIARY.md` will be created only after this plan has been reviewed and is ready for implementation.

## Goal

Allow Ent to execute its Starlark-generated node graph through a Python JSONL server running on the same machine as Ent, without making SSH mandatory.

The command-line selection rule is:

```text
ent <file.ent>                 # direct local executor
ent -h <host> <file.ent>       # SSH executor
```

When `-h` is absent, Ent launches the local `python3` executable found through the process environment's `PATH`. When `-h` is present, Ent retains the current SSH behavior unchanged.

## Existing behavior to preserve

- The `.ent` file is loaded into the existing ordered graph.
- The engine sends the bootstrap request first, then node requests one at a time.
- Request IDs, node IDs, JSONL request/response shapes, raw response forwarding, and stop-on-failure behavior remain unchanged.
- Bootstrap acknowledgments remain internal; node responses are forwarded unchanged to stdout.
- Node-level errors and nonzero command statuses are forwarded as JSONL and produce a nonzero exit status.
- Transport, startup, protocol, and bootstrap failures are human-readable on stderr and produce a nonzero exit status.
- The existing SSH invocation continues to use the system `ssh` executable and the remote command `python3 -c <stub>`.

## Executor/session abstraction

Refactor the current SSH-specific naming and construction so the engine depends on a generic executor/session boundary rather than a remote-only concept.

The shared session contract should continue to provide:

- sending one protocol request;
- receiving one raw JSONL response line; and
- closing the underlying process/transport and reporting its wait/close result.

The engine should use a host-independent session factory, such as `func() (Session, error)`. SSH-specific host capture and local/Docker configuration belong in CLI wiring or executor constructors, not in the engine API. The engine should continue to expose the existing protocol execution behavior through this contract. The abstraction must permit future executors, including one that starts the Python server in a running Docker container, without requiring changes to protocol sequencing or node execution logic.

The design should keep process startup and transport-specific diagnostics in executor packages, while keeping bootstrap, response decoding, request-ID validation, raw forwarding, and fail-fast behavior in the shared engine.

## Direct executor

Add a direct/local executor that:

1. starts `python3` as a local child process using `exec.Command` or equivalent direct process invocation, not a local shell;
2. passes `-c` and the existing embedded Python stub as arguments;
3. connects the child process's stdin, stdout, and stderr to the session implementation;
4. exchanges the same JSONL protocol as the SSH executor;
5. captures stderr so startup, premature exit, and communication errors can include useful diagnostics; and
6. closes and waits for the local process when execution finishes.

The local executor must start one Python server per Ent invocation, just as the SSH executor starts one remote server per invocation. It must inherit the local process environment and working directory, allowing `python3` resolution and Python behavior to follow the same environment available to Ent. Its command must be equivalent to `exec.Command("python3", "-c", python.Stub())`; no local shell is involved.

Local transport errors should use the same category and quality of human-readable messages as SSH transport errors, while identifying the local Python process rather than SSH where appropriate. A missing `python3`, failed process start, unexpected EOF, malformed output, or premature process termination must never be emitted as JSONL node output. Closing the session must close the protocol input and wait for the child process, reporting a nonzero process exit or other wait failure. If execution already produced an error, that earlier error remains the primary result while close is still attempted.

## CLI parsing and wiring

Update `internal/cli` so the host option is optional:

- no `-h` plus exactly one file selects direct execution;
- `-h <host>` plus exactly one file selects SSH execution;
- an explicitly empty or whitespace-only host remains invalid when `-h` is supplied;
- zero or multiple files remain invalid;
- unknown flags and malformed flag values remain usage errors;
- help text documents both invocation forms.

Represent executor selection explicitly in the parsed configuration, rather than relying on an empty host string in `main`. For example, the configuration can distinguish direct mode from SSH mode while retaining the host only for SSH mode.

Update `main.go` to construct the selected executor/session factory and pass it to the shared engine. Loading errors, executor startup errors, protocol errors, close/wait errors, and execution outcomes must retain the current exit-code and output rules. Engine-originated diagnostics should use generic wording such as “executor” rather than “remote server”, so they remain accurate in both modes.

## SSH compatibility

Keep the current SSH executor's externally observable behavior intact:

- invoke the system `ssh` executable directly;
- preserve the existing remote command construction and shell quoting;
- inherit normal SSH configuration, credentials, agent, and host-key checking;
- preserve stderr handling and the existing process close/wait implementation.
- surface an SSH close/wait failure through the shared engine, following the newly defined generic close-error rule.

Other than that deliberate close-error propagation, only the abstraction around its session construction and shared engine usage should change unless tests reveal a necessary compatibility fix.

## Testing

Add or update unit tests for:

### CLI

- direct invocation with one file;
- SSH invocation with `-h <host>`;
- `-h=<host>` form;
- missing/empty host behavior;
- missing or multiple files;
- help/usage text mentioning both forms;
- unknown flags.

### Direct executor

- construction of the local command as `python3 -c <stub>` without a shell;
- local session request/response round trip using a controlled Python process or test command;
- inherited environment behavior where practical;
- missing executable/startup failure diagnostics;
- unexpected EOF and stderr inclusion;
- close/wait behavior and process exit handling.

Tests must avoid depending on a particular developer machine beyond the available Python interpreter. Where a real `python3` dependency would make tests fragile, use an injectable command factory or controlled executable while keeping a focused test that verifies the production command shape.

### Shared engine and SSH regression

- adapt existing engine tests to the generic session/executor abstraction;
- retain tests for bootstrap request ID `0`, sequential node request IDs, raw JSONL forwarding, malformed/mismatched responses, bootstrap errors, and stop-on-failure;
- add tests for close/wait errors, including the rule that close failure fails an otherwise successful run but does not replace an earlier execution error;
- retain SSH shell-quoting and command-construction tests;
- add wiring tests demonstrating that direct mode selects the local executor and host mode selects SSH without duplicating engine behavior.

Use an internal injectable command factory for direct-executor tests. It should allow tests to simulate a missing interpreter, controlled stderr, protocol output, and process exit behavior without depending on the machine’s actual `python3`; production construction must still use `python3 -c <stub>`.

Run the complete Go test suite, race tests, vet, and formatting checks. Manually verify both forms with a local/test SSH setup when available:

```text
ent examples/exec.ent
ent -h <host> examples/exec.ent
```

The direct run must produce the same node JSONL records and exit behavior as an equivalent SSH run against the same machine.

## Non-goals

- Changing the JSONL protocol or Python stub/bootstrap semantics.
- Adding an explicit executor flag in this milestone; executor selection is based on whether `-h` is supplied.
- Implementing the Docker executor now.
- Supporting multiple hosts, concurrent execution, retries, timeouts, custom environments, or remote file operations.
- Replacing the system `ssh` executable or changing SSH command semantics.
- Adding automated SSH integration tests that require an external host.

## Acceptance criteria

The milestone is complete when:

1. `ent <file.ent>` executes successfully through a local `python3` JSONL server.
2. `ent -h <host> <file.ent>` retains the existing SSH execution behavior.
3. Both modes use the same engine and protocol implementation.
4. Local and SSH transport failures are clear, nonzero, and never incorrectly emitted as node JSONL.
5. Session close/wait failures are surfaced for otherwise successful runs, without masking an earlier execution error.
6. Existing tests remain passing, with direct-executor and CLI-selection coverage added.
7. The executor boundary is suitable for adding a future Docker-backed session without changing engine protocol logic.
