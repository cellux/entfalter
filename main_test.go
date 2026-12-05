package main

import (
	"testing"

	"ent/internal/cli"
	"ent/internal/engine"
	"ent/internal/protocol"
	"ent/internal/python"
)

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
