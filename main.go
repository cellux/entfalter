// Command ent loads one let-go .ent file and executes its exec(...) nodes on a
// local Python 3 process or on one SSH target.
package main

import (
	"errors"
	"fmt"
	"os"

	"ent/internal/cli"
	"ent/internal/engine"
	"ent/internal/load"
	"ent/internal/local"
	"ent/internal/python"
	"ent/internal/remote"
)

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	cfg, err := cli.Parse(args, os.Stderr)
	if err != nil {
		if errors.Is(err, cli.ErrHelp) {
			return 0
		}
		fmt.Fprintln(os.Stderr, "ent:", err)
		return 2
	}

	g, err := load.File(cfg.File)
	if err != nil {
		fmt.Fprintln(os.Stderr, "ent:", err)
		return 1
	}

	if err := engine.Run(sessionFactory(cfg), g, engine.DefaultReporter()); err != nil {
		if errors.Is(err, engine.ErrNodeFailed) || errors.Is(err, engine.ErrTestFailed) {
			// The failing node/test outcome was already reported to stdout.
			return 1
		}
		fmt.Fprintln(os.Stderr, "ent:", err)
		return 1
	}
	return 0
}

// Executor constructors are variables so wiring tests can observe which mode is
// selected without starting a real process.
var (
	startLocal = func(stub string) (engine.Session, error) {
		return local.Start(stub)
	}
	startRemote = func(host, stub string) (engine.Session, error) {
		return remote.Start(host, stub)
	}
)

// sessionFactory selects the executor transport from the parsed configuration.
// SSH host capture stays here, outside the host-independent engine API.
func sessionFactory(cfg *cli.Config) engine.SessionFactory {
	if cfg.Mode == cli.ModeSSH {
		host := cfg.Host
		return func() (engine.Session, error) {
			return startRemote(host, python.Stub())
		}
	}
	return func() (engine.Session, error) {
		return startLocal(python.Stub())
	}
}
