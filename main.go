// Command ent loads one let-go .ent file and executes its exec(...) nodes on a
// local Python 3 process or on one SSH target.
package main

import (
	"errors"
	"fmt"
	"os"

	"golang.org/x/term"

	"ent/internal/cli"
	"ent/internal/engine"
	"ent/internal/load"
	"ent/internal/local"
	"ent/internal/python"
	"ent/internal/remote"
	"ent/internal/render"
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

	mode, err := render.ParseMode(cfg.UI)
	if err != nil {
		fmt.Fprintln(os.Stderr, "ent:", err)
		return 2
	}
	renderer := render.New(render.Options{
		Mode:      mode,
		TTY:       term.IsTerminal(int(os.Stdout.Fd())),
		LiveLines: cfg.LiveLines,
		Out:       os.Stdout,
	})

	opts := engine.RunOptions{
		Domain:         executionDomain(cfg),
		MaxConcurrency: cfg.MaxConcurrency,
	}
	if err := engine.RunWithOptions(sessionFactory(cfg), g, renderer, opts); err != nil {
		if errors.Is(err, engine.ErrNodeFailed) || errors.Is(err, engine.ErrTestFailed) {
			// The failing node/test outcome was already reported to stdout.
			return 1
		}
		fmt.Fprintln(os.Stderr, "ent:", err)
		return 1
	}
	return 0
}

// executionDomain keys the per-target concurrency limiter. Local runs share
// one domain; an SSH invocation uses its endpoint identity so duplicate target
// nodes addressing the same host share a limiter.
func executionDomain(cfg *cli.Config) string {
	if cfg.Mode == cli.ModeSSH {
		return "ssh:" + cfg.Host
	}
	return "local"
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
