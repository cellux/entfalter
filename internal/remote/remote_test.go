package remote

import "testing"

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
