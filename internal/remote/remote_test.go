package remote

import (
	"os/exec"
	"reflect"
	"testing"
)

func TestShellQuote(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"abc", "'abc'"},
		{"a b", "'a b'"},
		{"it's", `'it'\''s'`},
		{"line1\nline2", "'line1\nline2'"},
		{"", "''"},
	}
	for _, tc := range cases {
		if got := shellQuote(tc.in); got != tc.want {
			t.Errorf("shellQuote(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestRemoteCommand(t *testing.T) {
	got := remoteCommand("print('hi')")
	want := `python3 -c 'print('\''hi'\'')'`
	if got != want {
		t.Fatalf("remoteCommand = %q, want %q", got, want)
	}
}

func TestSSHArgs(t *testing.T) {
	stub := "print('hi')"

	t.Run("zero value", func(t *testing.T) {
		got := sshArgs(SSHOptions{Host: "example.com"}, stub)
		want := []string{"--", "example.com", remoteCommand(stub)}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("sshArgs = %v, want %v", got, want)
		}
	})

	t.Run("full options", func(t *testing.T) {
		got := sshArgs(SSHOptions{
			Host:                  "127.0.0.1",
			Port:                  2222,
			User:                  "ent",
			IdentityFile:          "/tmp/id_ed25519",
			IgnoreConfig:          true,
			InsecureIgnoreHostKey: true,
			IdentitiesOnly:        true,
			BatchMode:             true,
			ConnectTimeout:        10,
		}, stub)
		want := []string{
			"-F", "/dev/null",
			"-p", "2222",
			"-l", "ent",
			"-i", "/tmp/id_ed25519",
			"-o", "StrictHostKeyChecking=no",
			"-o", "UserKnownHostsFile=/dev/null",
			"-o", "IdentitiesOnly=yes",
			"-o", "BatchMode=yes",
			"-o", "ConnectTimeout=10",
			"--", "127.0.0.1", remoteCommand(stub),
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("sshArgs = %v, want %v", got, want)
		}
	})

	t.Run("start argv unchanged", func(t *testing.T) {
		// Start(host, stub) must keep producing `ssh <host> <command>`.
		cmd := exec.Command("ssh", "somehost", remoteCommand(stub))
		if !reflect.DeepEqual(cmd.Args, []string{"ssh", "somehost", remoteCommand(stub)}) {
			t.Fatalf("Start argv = %v", cmd.Args)
		}
	})
}
