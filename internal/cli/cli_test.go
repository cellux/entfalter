package cli

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
)

func TestParseDirect(t *testing.T) {
	cfg, err := Parse([]string{"exec.ent"}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Mode != ModeLocal {
		t.Fatalf("mode = %v, want ModeLocal", cfg.Mode)
	}
	if cfg.Host != "" || cfg.File != "exec.ent" {
		t.Fatalf("config = %+v", cfg)
	}
}

func TestParseSSH(t *testing.T) {
	cfg, err := Parse([]string{"-h", "localhost", "exec.ent"}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Mode != ModeSSH {
		t.Fatalf("mode = %v, want ModeSSH", cfg.Mode)
	}
	if cfg.Host != "localhost" || cfg.File != "exec.ent" {
		t.Fatalf("config = %+v", cfg)
	}
}

func TestParseEqualsForm(t *testing.T) {
	cfg, err := Parse([]string{"-h=user@host", "run.ent"}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Mode != ModeSSH || cfg.Host != "user@host" {
		t.Fatalf("config = %+v", cfg)
	}
}

func TestParseHelpMentionsBothForms(t *testing.T) {
	var usage bytes.Buffer
	_, err := Parse([]string{"-help"}, &usage)
	if !errors.Is(err, ErrHelp) {
		t.Fatalf("err = %v, want ErrHelp", err)
	}
	text := usage.String()
	for _, want := range []string{"ent <file.ent>", "ent -h <host> <file.ent>"} {
		if !strings.Contains(text, want) {
			t.Fatalf("usage does not mention %q:\n%s", want, text)
		}
	}
}

func TestParseErrors(t *testing.T) {
	cases := []struct {
		name string
		args []string
	}{
		{"no file", nil},
		{"empty host", []string{"-h", "", "exec.ent"}},
		{"whitespace host", []string{"-h", "  ", "exec.ent"}},
		{"ssh without file", []string{"-h", "localhost"}},
		{"too many files", []string{"-h", "localhost", "a.ent", "b.ent"}},
		{"too many local files", []string{"a.ent", "b.ent"}},
		{"unknown flag", []string{"-x", "exec.ent"}},
		{"missing host value", []string{"-h"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Parse(tc.args, io.Discard); err == nil {
				t.Fatalf("expected an error for %v", tc.args)
			}
		})
	}
}

func TestParseSSHUserAtHost(t *testing.T) {
	cfg, err := Parse([]string{"-h", "user@example.com", "run.ent"}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Mode != ModeSSH || cfg.Host != "user@example.com" {
		t.Fatalf("config = %+v, want user@example.com in SSH mode", cfg)
	}
}

func TestParseOutputDefaults(t *testing.T) {
	cfg, err := Parse([]string{"exec.ent"}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.UI != "auto" {
		t.Errorf("UI = %q, want auto", cfg.UI)
	}
	if cfg.LiveLines != DefaultLiveLines || cfg.MaxConcurrency != DefaultMaxConcurrency {
		t.Fatalf("limits = %d/%d, want %d/%d", cfg.LiveLines, cfg.MaxConcurrency, DefaultLiveLines, DefaultMaxConcurrency)
	}
}

func TestParseOutputOptions(t *testing.T) {
	cfg, err := Parse([]string{"-ui", "raw", "-ui-live-lines", "3", "-max-concurrency", "7", "exec.ent"}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.UI != "raw" || cfg.LiveLines != 3 || cfg.MaxConcurrency != 7 {
		t.Fatalf("config = %+v", cfg)
	}
}

func TestParseOutputErrors(t *testing.T) {
	cases := [][]string{
		{"-ui", "bogus", "exec.ent"},
		{"-ui-live-lines", "0", "exec.ent"},
		{"-ui-live-lines", "-1", "exec.ent"},
		{"-max-concurrency", "0", "exec.ent"},
		{"-max-concurrency", "-2", "exec.ent"},
	}
	for _, args := range cases {
		if _, err := Parse(args, io.Discard); err == nil {
			t.Fatalf("expected an error for %v", args)
		}
	}
}

func TestParseHelpMentionsOutputOptions(t *testing.T) {
	var usage bytes.Buffer
	if _, err := Parse([]string{"-help"}, &usage); !errors.Is(err, ErrHelp) {
		t.Fatalf("err = %v, want ErrHelp", err)
	}
	for _, want := range []string{"-ui", "-ui-live-lines", "-max-concurrency"} {
		if !strings.Contains(usage.String(), want) {
			t.Fatalf("usage does not mention %q:\n%s", want, usage.String())
		}
	}
}
