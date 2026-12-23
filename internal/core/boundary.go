package core

import (
	"errors"
	"fmt"

	"github.com/nooga/let-go/pkg/vm"
)

// ErrDeferredBoundaryValue signals that a deferred value (a *vm.LazySeq or
// *vm.Delay) would cross a node execution boundary. The runtime rejects, rather
// than implicitly re-binds, such values: a lazy callback created in one
// execution context may be consumed only while that context is still live.
// internal/engine re-exports this exact sentinel so callers can use errors.Is
// consistently across both packages without an import cycle.
var ErrDeferredBoundaryValue = errors.New("deferred value cannot cross node boundary")

// ValidateBoundaryValue reports an error wrapping ErrDeferredBoundaryValue when
// v contains a *vm.LazySeq or *vm.Delay anywhere reachable through a known
// built-in immutable let-go collection. path names the position of v (for
// example "node.args[1]") and every error names the offending position and
// concrete Go type.
//
// The validator never realizes a lazy value, never invokes user code, and never
// mutates its input. Only the concrete built-in containers enumerated below are
// traversed; metadata, mutable holders, functions, vars, and unknown/opaque Go
// values are left opaque on purpose.
func ValidateBoundaryValue(v vm.Value, path string) error {
	if v == nil || v == vm.NIL {
		return nil
	}

	switch x := v.(type) {
	case *vm.LazySeq:
		return deferredBoundaryError(path, v)
	case *vm.Delay:
		return deferredBoundaryError(path, v)

	// Immutable positional vectors.
	case vm.ArrayVector:
		for i, e := range x {
			if err := ValidateBoundaryValue(e, indexSegment(path, i)); err != nil {
				return err
			}
		}
		return nil
	case vm.PersistentVector:
		return validateIndexed(path, x.RawCount(), x.Nth)
	case *vm.PersistentVector:
		if x == nil {
			return nil
		}
		return validateIndexed(path, x.RawCount(), x.Nth)

	// Lists and the seq views of the built-in collections. More (not Next) is
	// used so a lazy tail is inspected rather than forced.
	case *vm.List:
		if x == nil {
			return nil
		}
		return validateSeq(path, x)
	case *vm.Cons:
		if x == nil {
			return nil
		}
		return validateSeq(path, x)
	case *vm.ArrayVectorSeq:
		if x == nil {
			return nil
		}
		return validateSeq(path, x)
	case *vm.PersistentVectorSeq:
		if x == nil {
			return nil
		}
		return validateSeq(path, x)
	case *vm.ChunkedCons:
		if x == nil {
			return nil
		}
		return validateSeq(path, x)
	case *vm.TypedArraySeq:
		if x == nil {
			return nil
		}
		return validateSeq(path, x)

	// Maps: both keys and values are validated.
	case vm.Map:
		return validateMapSeq(path, x.Seq())
	case *vm.PersistentMap:
		if x == nil {
			return nil
		}
		return validateMapSeq(path, x.Seq())
	case *vm.SortedMap:
		if x == nil {
			return nil
		}
		return validateMapSeq(path, x.Seq())
	case vm.MapEntry:
		if err := ValidateBoundaryValue(x.Key, path+"[0]"); err != nil {
			return err
		}
		return ValidateBoundaryValue(x.Value, path+"[1]")
	case *vm.MapSeq:
		if x == nil {
			return nil
		}
		return validateMapSeq(path, x)
	case *vm.SortedMapSeq:
		if x == nil {
			return nil
		}
		return validateMapSeq(path, x)

	// Sets.
	case vm.Set:
		return validateSeq(path, x.Seq())
	case *vm.PersistentSet:
		if x == nil {
			return nil
		}
		return validateSeq(path, x.Seq())
	case *vm.SortedSet:
		if x == nil {
			return nil
		}
		return validateSeq(path, x.Seq())
	case *vm.SetSeq:
		if x == nil {
			return nil
		}
		return validateSeq(path, x)
	case *vm.SortedSetSeq:
		if x == nil {
			return nil
		}
		return validateSeq(path, x)

	case *vm.PersistentQueue:
		if x == nil {
			return nil
		}
		return validateSeq(path, x.Seq())

	default:
		// Metadata wrappers, mutable references, functions, vars, and every
		// other value are opaque for this milestone.
		return nil
	}
}

// validateIndexed walks a positional collection through its index accessor.
func validateIndexed(path string, n int, nth func(int) vm.Value) error {
	for i := 0; i < n; i++ {
		if err := ValidateBoundaryValue(nth(i), indexSegment(path, i)); err != nil {
			return err
		}
	}
	return nil
}

// validateSeq walks a built-in sequence. It rejects a *vm.LazySeq before
// touching First (which would force it) and steps with More so a lazy cons tail
// is reported rather than realized.
func validateSeq(path string, s vm.Seq) error {
	for i := 0; s != nil && s != vm.EmptyList; i++ {
		if _, ok := s.(*vm.LazySeq); ok {
			return deferredBoundaryError(indexSegment(path, i), s)
		}
		if c, ok := s.(vm.Counted); ok && c.RawCount() == 0 {
			return nil
		}
		if err := ValidateBoundaryValue(s.First(), indexSegment(path, i)); err != nil {
			return err
		}
		s = s.More()
	}
	return nil
}

// validateMapSeq walks a map iteration. Elements are normally vm.MapEntry
// values; when a key is present its rendered name becomes the value's path.
func validateMapSeq(path string, s vm.Seq) error {
	for i := 0; s != nil && s != vm.EmptyList; i++ {
		if _, ok := s.(*vm.LazySeq); ok {
			return deferredBoundaryError(indexSegment(path, i), s)
		}
		if c, ok := s.(vm.Counted); ok && c.RawCount() == 0 {
			return nil
		}
		first := s.First()
		if entry, ok := first.(vm.MapEntry); ok {
			keyPath := mapKeySegment(path, entry.Key)
			if err := ValidateBoundaryValue(entry.Key, keyPath); err != nil {
				return err
			}
			if err := ValidateBoundaryValue(entry.Value, keyPath); err != nil {
				return err
			}
		} else if err := ValidateBoundaryValue(first, indexSegment(path, i)); err != nil {
			return err
		}
		s = s.More()
	}
	return nil
}

func deferredBoundaryError(path string, v vm.Value) error {
	return fmt.Errorf("%w: %s is %T", ErrDeferredBoundaryValue, path, v)
}

func indexSegment(path string, i int) string {
	return fmt.Sprintf("%s[%d]", path, i)
}

// mapKeySegment renders a map key for an error path without invoking arbitrary
// user String implementations: only the scalar key types are named, everything
// else falls back to its type name.
func mapKeySegment(path string, key vm.Value) string {
	switch k := key.(type) {
	case vm.String:
		return fmt.Sprintf("%s[%q]", path, string(k))
	case vm.Keyword:
		return fmt.Sprintf("%s[%s]", path, k.String())
	case vm.Symbol:
		return fmt.Sprintf("%s[%s]", path, string(k))
	default:
		return fmt.Sprintf("%s[%T]", path, key)
	}
}

// validateNodeArgsBoundary validates a node's argument list. It is the
// commit-time and RunNode-entry guard for the node.args boundary.
func validateNodeArgsBoundary(args []vm.Value) error {
	for i, a := range args {
		if err := ValidateBoundaryValue(a, indexSegment("node.args", i)); err != nil {
			return err
		}
	}
	return nil
}

// validateNodeDataBoundary validates an effective node data map. It is used
// before a node is appended and before runtime data replaces existing state. In
// addition to the deferred-value boundary it enforces the structural shape of
// the reserved :target key so malformed target descriptors are rejected at
// write time.
func validateNodeDataBoundary(data *vm.PersistentMap) error {
	if data == nil {
		return nil
	}
	if err := ValidateBoundaryValue(data, "node.data"); err != nil {
		return err
	}
	if err := ValidateTargetData(data); err != nil {
		return err
	}
	return ValidateReportTemplates(data)
}

// reportTemplateKeys are the fixed optional node-level presentation keys.
var reportTemplateKeys = []string{"start", "end"}

// ValidateReportTemplates structurally validates the reserved :report-templates
// node-data key. When present it must be a map whose only keys are the fixed
// node-level templates :start and :end, each holding a plain string. Operation
// templates are carried by Python operation events, not node data.
func ValidateReportTemplates(data *vm.PersistentMap) error {
	if data == nil {
		return nil
	}
	val := data.ValueAt(vm.Keyword("report-templates"))
	if val == nil || val == vm.NIL {
		return nil
	}
	m, ok := val.(*vm.PersistentMap)
	if !ok {
		return fmt.Errorf(":report-templates is %s, want a map", argType(val))
	}
	for s := m.Seq(); s != nil && s != vm.EmptyList; s = s.Next() {
		entry, ok := s.First().(vm.MapEntry)
		if !ok {
			return fmt.Errorf(":report-templates contains a non-entry")
		}
		key, ok := entry.Key.(vm.Keyword)
		if !ok {
			return fmt.Errorf(":report-templates key %s is not a keyword", argType(entry.Key))
		}
		known := false
		for _, name := range reportTemplateKeys {
			if key == vm.Keyword(name) {
				known = true
				break
			}
		}
		if !known {
			return fmt.Errorf(":report-templates key %s is not supported (want :start or :end)", key)
		}
		if _, ok := entry.Value.(vm.String); !ok {
			return fmt.Errorf(":report-templates %s is %s, want a string", key, argType(entry.Value))
		}
	}
	return nil
}
