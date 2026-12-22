# Design decisions

## Purpose and rules

This file records the design decisions that shape the implementation of this
milestone.

- It is deliberately separate from `PHASES.md` (ordered work) and `DIARY.md`
  (append-only progress log):
  - A **phase** is finished and then never changes.
  - A **decision** stays in force and is referenced by several phases until it
    is explicitly superseded.
  - `DIARY.md` records *that* a decision was resolved, not the decision itself.
- Decisions are never deleted. When a decision changes, mark the old one
  `superseded by Dn` and add a new decision entry.

## D1 — qemu-vm builds the cloud-init seed ISO without external tools

In force.

The plan built the NoCloud seed ISO with `xorriso` (falling back to
`genisoimage`/`mkisofs`) and raised a clear error when none were installed.
`qemu-vm` is meant to work on any Linux KVM host, so `qemu_vm.py` now prefers an
installed external tool but falls back to a small, dependency-free
ISO 9660 + Joliet writer (`_build_seed_iso`) that produces the same `cidata`
volume carrying `meta-data` and `user-data`.

- External tools, when present, are used unchanged
  (`-volid cidata -joliet -rock`); `_find_iso_tool` returns `None` rather than
  raising when none is installed.
- The built-in writer emits a Primary Volume Descriptor (label `cidata`), a
  Joliet level-3 Supplementary Volume Descriptor (real lower-case/hyphenated
  names, so no reliance on ISO9660 8.3 mangling), L/M path tables, and both
  directory trees, with a `.tmp` + `os.replace` atomic write.
- Validated by an independent ISO parser and `file(1)` in
  `internal/core/qemu_vm_test.go`.
