// Package local runs the Python server as a direct child process on the same
// machine as Ent and exchanges JSONL with it.
package local

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"sync"

	"ent/internal/protocol"
)

// Runner is a live local session running the Python server.
type Runner struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout *bufio.Reader
	stderr *lockedBuffer
}

// commandFactory creates the command for one local server invocation. Tests
// inject a factory; production always uses command.
type commandFactory func() *exec.Cmd

// command builds the production local invocation. The interpreter is resolved
// through the process environment's PATH and runs without an intermediate
// local shell.
func command(stub string) *exec.Cmd {
	return exec.Command("python3", "-c", stub)
}

// Start launches `python3 -c <stub>` directly and returns a connected Runner.
// The child inherits Ent's environment and working directory.
func Start(stub string) (*Runner, error) {
	return start(func() *exec.Cmd { return command(stub) })
}

func start(newCmd commandFactory) (*Runner, error) {
	cmd := newCmd()

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("python3 stdin: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("python3 stdout: %w", err)
	}
	stderr := &lockedBuffer{}
	cmd.Stderr = stderr

	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("starting python3: %w", err)
	}
	return &Runner{
		cmd:    cmd,
		stdin:  stdin,
		stdout: bufio.NewReader(stdout),
		stderr: stderr,
	}, nil
}

// Send writes one request as a single JSONL line.
func (r *Runner) Send(req protocol.Request) error {
	data, err := json.Marshal(req)
	if err != nil {
		return fmt.Errorf("encoding request: %w", err)
	}
	data = append(data, '\n')
	if _, err := r.stdin.Write(data); err != nil {
		return fmt.Errorf("writing request: %w", err)
	}
	return nil
}

// Receive reads one JSONL response line, including its trailing newline. The
// returned bytes are the raw line so callers can forward it unchanged.
func (r *Runner) Receive() ([]byte, error) {
	line, err := r.stdout.ReadBytes('\n')
	if err != nil {
		if len(line) > 0 {
			return nil, fmt.Errorf("unexpected end of local output after %q%s", line, r.stderrSuffix())
		}
		return nil, fmt.Errorf("local server closed the connection: %w%s", err, r.stderrSuffix())
	}
	return line, nil
}

// Close closes the protocol input and waits for the child process.
func (r *Runner) Close() error {
	_ = r.stdin.Close()
	if err := r.cmd.Wait(); err != nil {
		return fmt.Errorf("python3 exited: %w%s", err, r.stderrSuffix())
	}
	return nil
}

func (r *Runner) stderrSuffix() string {
	s := strings.TrimSpace(r.stderr.String())
	if s == "" {
		return ""
	}
	return "\npython3 stderr: " + s
}

// lockedBuffer is a concurrency-safe buffer used for the child stderr stream.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}
