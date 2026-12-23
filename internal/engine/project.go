package engine

import (
	"fmt"
	"math"

	"github.com/nooga/let-go/pkg/vm"
)

// ProjectValue converts an Ent value into a JSON-compatible Go value for
// reporting. Keyword map keys, symbol keys, and keyword scalar values become
// strings (without their leading ':'); vectors and seqs become arrays; maps
// become objects; nil becomes nil. Values that are already JSON-compatible Go
// values are passed through unchanged so native controller results (for
// example nested error maps) can be reported directly.
func ProjectValue(v any) (any, error) {
	return projectValue(v, false)
}

// ProjectMap projects a native Go map with string keys, projecting each value.
func projectMapStringAny(in map[string]any) (map[string]any, error) {
	out := make(map[string]any, len(in))
	for k, val := range in {
		projected, err := ProjectValue(val)
		if err != nil {
			return nil, fmt.Errorf("key %q: %w", k, err)
		}
		out[k] = projected
	}
	return out, nil
}

// projectValue walks a value. inMapKey selects map-key stringification and
// rejects non-scalar keys, matching JSON's requirement that object keys be
// strings.
func projectValue(v any, inMapKey bool) (any, error) {
	if v == nil || v == vm.NIL {
		return nil, nil
	}
	switch x := v.(type) {
	case vm.Keyword:
		return string(x), nil
	case vm.Symbol:
		return string(x), nil
	case *vm.PersistentMap:
		if x == nil {
			return nil, nil
		}
		return projectMapSeq(x.Seq())
	case *vm.SortedMap:
		if x == nil {
			return nil, nil
		}
		return projectMapSeq(x.Seq())
	case vm.Map:
		out := make(map[string]any, len(x))
		for k, val := range x {
			ks, err := projectKey(k)
			if err != nil {
				return nil, err
			}
			projected, err := projectValue(val, false)
			if err != nil {
				return nil, err
			}
			out[ks] = projected
		}
		return out, nil
	case map[string]any:
		return projectMapStringAny(x)
	case *vm.PersistentVector:
		if x == nil {
			return nil, nil
		}
		return projectSeq(x.Seq())
	case vm.PersistentVector:
		return projectSeq(x.Seq())
	case vm.ArrayVector:
		return projectSeq(x.Seq())
	case *vm.List:
		if x == nil {
			return nil, nil
		}
		return projectSeq(x)
	case *vm.Cons:
		if x == nil {
			return nil, nil
		}
		return projectSeq(x)
	case *vm.LazySeq:
		return projectSeq(x.Resolve())
	case *vm.Range:
		return projectSeq(x)
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			projected, err := projectValue(e, false)
			if err != nil {
				return nil, err
			}
			out[i] = projected
		}
		return out, nil
	case []string:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = e
		}
		return out, nil
	case vm.Int:
		return int64(x), nil
	case vm.Float:
		return finiteProjectedFloat(float64(x))
	case vm.Float32:
		return finiteProjectedFloat(float64(x))
	case vm.Boolean:
		return bool(x), nil
	case vm.String:
		return string(x), nil
	case int:
		return int64(x), nil
	case int64:
		return x, nil
	case float64:
		return finiteProjectedFloat(x)
	case bool, string:
		return x, nil
	case vm.Value:
		return nil, fmt.Errorf("unsupported ent value %s", typeNameOf(x))
	default:
		return nil, fmt.Errorf("unsupported value type %T", v)
	}
}

// typeNameOf renders a vm value's type for an error message.
func typeNameOf(v vm.Value) string {
	if v == nil {
		return "nil"
	}
	if t := v.Type(); t != nil {
		return t.Name()
	}
	return fmt.Sprintf("%T", v)
}

// projectKey renders a map key as a string.
func projectKey(k any) (string, error) {
	switch x := k.(type) {
	case vm.Keyword:
		return string(x), nil
	case vm.Symbol:
		return string(x), nil
	case vm.String:
		return string(x), nil
	case string:
		return x, nil
	default:
		return "", fmt.Errorf("map key %T is not a keyword, symbol, or string", k)
	}
}

func projectSeq(seq vm.Seq) ([]any, error) {
	out := make([]any, 0)
	for s := seq; s != nil && s != vm.EmptyList; {
		if c, ok := s.(vm.Counted); ok && c.RawCount() == 0 {
			break
		}
		if ls, ok := s.(*vm.LazySeq); ok {
			s = ls.Resolve()
			continue
		}
		projected, err := projectValue(s.First(), false)
		if err != nil {
			return nil, err
		}
		out = append(out, projected)
		s = s.Next()
	}
	return out, nil
}

func projectMapSeq(seq vm.Seq) (map[string]any, error) {
	out := make(map[string]any)
	for s := seq; s != nil && s != vm.EmptyList; {
		if c, ok := s.(vm.Counted); ok && c.RawCount() == 0 {
			break
		}
		entry, ok := s.First().(vm.MapEntry)
		if !ok {
			return nil, fmt.Errorf("expected a map entry, got %T", s.First())
		}
		ks, err := projectKey(entry.Key)
		if err != nil {
			return nil, err
		}
		projected, err := projectValue(entry.Value, false)
		if err != nil {
			return nil, err
		}
		out[ks] = projected
		s = s.Next()
	}
	return out, nil
}

func finiteProjectedFloat(f float64) (any, error) {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return nil, fmt.Errorf("non-finite float %v", f)
	}
	return f, nil
}
