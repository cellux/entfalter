// Package cli parses Ent's command line.
package cli

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
)

// ErrHelp reports that the user asked for help; the usage message has already
// been written.
var ErrHelp = errors.New("help requested")

// Mode identifies the transport selected for this invocation.
type Mode int

const (
	// ModeLocal runs the Python server as a local child process.
	ModeLocal Mode = iota
	// ModeSSH runs the Python server on a host over SSH.
	ModeSSH
)

// Config holds parsed command-line options.
type Config struct {
	// Mode is the selected executor transport.
	Mode Mode
	// Host is the sole SSH target for this invocation. It is empty in local
	// mode.
	Host string
	// File is the path to the .ent file to load.
	File string
}

// hostValue remembers whether -h was supplied, including an explicitly empty
// value.
type hostValue struct {
	value string
	set   bool
}

func (h *hostValue) String() string { return h.value }

func (h *hostValue) Set(value string) error {
	h.value = value
	h.set = true
	return nil
}

// Parse parses `ent <file.ent>` or `ent -h <host> <file.ent>`.
func Parse(args []string, usage io.Writer) (*Config, error) {
	fs := flag.NewFlagSet("ent", flag.ContinueOnError)
	fs.SetOutput(usage)
	fs.Usage = func() {
		fmt.Fprintln(usage, "usage: ent <file.ent>")
		fmt.Fprintln(usage, "       ent -h <host> <file.ent>")
		fmt.Fprintln(usage, "")
		fmt.Fprintln(usage, "Without -h, ent runs the Python server locally over stdin/stdout.")
		fmt.Fprintln(usage, "With -h, ent runs the Python server on the host over SSH.")
		fmt.Fprintln(usage, "<host> is passed directly to ssh; user@host and other ssh destinations are accepted.")
	}
	var host hostValue
	fs.Var(&host, "h", "target SSH destination, e.g. user@host (omit to run locally)")

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil, ErrHelp
		}
		return nil, err
	}

	rest := fs.Args()
	if len(rest) != 1 {
		return nil, fmt.Errorf("expected exactly one .ent file, got %d", len(rest))
	}

	cfg := &Config{File: rest[0], Mode: ModeLocal}
	if host.set {
		if strings.TrimSpace(host.value) == "" {
			return nil, errors.New("missing host for -h")
		}
		cfg.Mode = ModeSSH
		cfg.Host = host.value
	}
	return cfg, nil
}
