// Package modules ships the source of Entfalter's builtin modules as ordinary
// `.ent` text. It has no dependency on internal/core or internal/load: it only
// holds the embedded source and a small lookup registry. Compilation and
// namespace preparation are the module loader's job (internal/load), so this
// package's initialization never compiles any source.
package modules

import (
	_ "embed"
	"sort"
)

// qemu.ent is the builtin QEMU module. It defines the public `vm` node
// constructor and every private helper it needs, using only the standard
// module environment (public ent.core vars, the `py` alias, clojure.core).
//
//go:embed qemu.ent
var qemuSrc string

// report.ent is the builtin `ent.report` reporting module. Unlike the
// ent.modules.* node-type namespaces it exposes presentation helpers used from
// py/define bodies, linked into the caller's generated Python.
//
//go:embed report.ent
var reportSrc string

// Source is one embedded builtin module.
type Source struct {
	// NS is the fully qualified namespace the source must be compiled into.
	NS string
	// File is a stable, display-only path for diagnostics and *file* handling.
	// It never names a readable file on disk.
	File string
	// Code is the module's .ent source.
	Code string
}

// registry maps a builtin namespace to its embedded source. Ordering does not
// matter; Names returns a sorted view for deterministic diagnostics.
var registry = map[string]Source{
	"ent.modules.qemu": {
		NS:   "ent.modules.qemu",
		File: "internal/modules/qemu.ent",
		Code: qemuSrc,
	},
	"ent.report": {
		NS:   "ent.report",
		File: "internal/modules/report.ent",
		Code: reportSrc,
	},
}

// Lookup returns the embedded source for a builtin namespace.
func Lookup(ns string) (Source, bool) {
	src, ok := registry[ns]
	return src, ok
}

// IsBuiltin reports whether ns is a lazily loaded builtin module.
func IsBuiltin(ns string) bool {
	_, ok := registry[ns]
	return ok
}

// Names returns every builtin namespace, sorted for deterministic messages.
func Names() []string {
	out := make([]string, 0, len(registry))
	for ns := range registry {
		out = append(out, ns)
	}
	sort.Strings(out)
	return out
}
