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
