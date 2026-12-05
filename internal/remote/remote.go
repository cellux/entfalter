// Package remote runs the Python server on a target host over the system ssh
// executable and exchanges JSONL with it.
package remote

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

// Runner is a live ssh session running the Python server.
type Runner struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout *bufio.Reader
	stderr *lockedBuffer
}

// Start launches `ssh <host> python3 -c <stub>` and returns a connected Runner.
// The user's normal ssh configuration, keys, agent, and host-key checking are
// inherited because the system ssh executable is used directly, without an
// intermediate local shell.
func Start(host, stub string) (*Runner, error) {
	cmd := exec.Command("ssh", host, remoteCommand(stub))

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("ssh stdin: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("ssh stdout: %w", err)
	}
	stderr := &lockedBuffer{}
	cmd.Stderr = stderr

	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("starting ssh: %w", err)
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
			return nil, fmt.Errorf("unexpected end of remote output after %q%s", line, r.stderrSuffix())
		}
		return nil, fmt.Errorf("remote server closed the connection: %w%s", err, r.stderrSuffix())
	}
	return line, nil
}

// Close shuts down the ssh session.
func (r *Runner) Close() error {
	_ = r.stdin.Close()
	if err := r.cmd.Wait(); err != nil {
		return fmt.Errorf("ssh exited: %w%s", err, r.stderrSuffix())
	}
	return nil
}

func (r *Runner) stderrSuffix() string {
	s := strings.TrimSpace(r.stderr.String())
	if s == "" {
		return ""
	}
	return "\nssh stderr: " + s
}

// remoteCommand builds the remote shell command that starts the Python server.
func remoteCommand(stub string) string {
	return "python3 -c " + shellQuote(stub)
}

// shellQuote quotes s for interpretation by a POSIX shell.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// lockedBuffer is a concurrency-safe buffer used for the ssh stderr stream.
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
