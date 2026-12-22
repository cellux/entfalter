package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"ent/internal/cli"
	"ent/internal/engine"
	"ent/internal/protocol"
	"ent/internal/python"
)

// Exercise the first use of let-go's printer in a fresh process. Earlier
// tests can initialize it and hide a race during concurrent transpilation.
func TestParallelColdStart(t *testing.T) {
	if file := os.Getenv("ENT_TEST_COLD_START"); file != "" {
		if code := run([]string{file}); code != 0 {
			t.Fatalf("exit code %d", code)
		}
		return
	}
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 is not available")
	}
	file := filepath.Join(t.TempDir(), "parallel.ent")
	if err := os.WriteFile(file, []byte(`(parallel (repeat 4 (graph (exec "true"))))`), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestParallelColdStart$")
	cmd.Env = append(os.Environ(), "ENT_TEST_COLD_START="+file)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("parallel cold start: %v\n%s", err, out)
	}
}

// fakeSession is only used to observe factory wiring; no protocol exchange is
// attempted by these tests.
type fakeSession struct{}

func (*fakeSession) Send(protocol.Request) error { return nil }
func (*fakeSession) Receive() ([]byte, error)    { return nil, nil }
func (*fakeSession) Close() error                { return nil }

func TestSessionFactorySelectsLocal(t *testing.T) {
	origLocal, origRemote := startLocal, startRemote
	defer func() { startLocal, startRemote = origLocal, origRemote }()

	var gotStub string
	startLocal = func(stub string) (engine.Session, error) {
		gotStub = stub
		return &fakeSession{}, nil
	}
	startRemote = func(host, stub string) (engine.Session, error) {
		t.Fatalf("remote executor selected for local mode")
		return nil, nil
	}

	if _, err := sessionFactory(&cli.Config{Mode: cli.ModeLocal, File: "x.ent"})(); err != nil {
		t.Fatalf("open: %v", err)
	}
	if gotStub != python.Stub() {
		t.Fatalf("local stub was not the embedded stub")
	}
}

func TestSessionFactorySelectsSSHAndKeepsHost(t *testing.T) {
	origLocal, origRemote := startLocal, startRemote
	defer func() { startLocal, startRemote = origLocal, origRemote }()

	var gotHost, gotStub string
	startLocal = func(stub string) (engine.Session, error) {
		t.Fatalf("local executor selected for SSH mode")
		return nil, nil
	}
	startRemote = func(host, stub string) (engine.Session, error) {
		gotHost, gotStub = host, stub
		return &fakeSession{}, nil
	}

	cfg := &cli.Config{Mode: cli.ModeSSH, Host: "user@host", File: "x.ent"}
	if _, err := sessionFactory(cfg)(); err != nil {
		t.Fatalf("open: %v", err)
	}
	if gotHost != "user@host" {
		t.Fatalf("host = %q, want user@host", gotHost)
	}
	if gotStub != python.Stub() {
		t.Fatalf("SSH stub was not the embedded stub")
	}
}
