// Package python embeds the Python programs that make up Ent's server.
//
// The programs are kept as ordinary, readable .py files and embedded with
// embed.FS; the Go code never assembles them from string fragments.
package python

import "embed"

// FS holds the embedded Python sources.
//
//go:embed *.py
var FS embed.FS

// Stub is the minimal inline server program passed to `python3 -c`. It
// implements the JSONL request loop and the `eval` operator.
func Stub() string { return read("stub.py") }

// Bootstrap is the program sent in the initial `eval` request. It installs the
// `exec` operator and its dispatch entry.
func Bootstrap() string { return read("bootstrap.py") }

func read(name string) string {
	src, err := FS.ReadFile(name)
	if err != nil {
		// Embedded files are present by construction; a missing file is a
		// build mistake, not a runtime condition.
		panic("python: embedded source missing: " + name)
	}
	return string(src)
}
