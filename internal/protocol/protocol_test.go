package protocol

import (
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"strings"
	"testing"

	"github.com/nooga/let-go/pkg/vm"

	"ent/internal/graph"
)

// execVar builds a test operator var for protocol-level node construction.
func execVar() *vm.Var { return vm.NewVar(nil, "ent.core", "exec") }

// formJSON builds a node, encodes it, and returns the marshaled request form.
func formJSON(t *testing.T, op string, args ...vm.Value) string {
	t.Helper()
	node := graph.New().Add(execVar(), args...)
	req, err := NodeRequest(7, node, op, args...)
	if err != nil {
		t.Fatalf("NodeRequest: %v", err)
	}
	raw, err := json.Marshal(req.Request)
	if err != nil {
		t.Fatalf("marshal request form: %v", err)
	}
	return string(raw)
}

func TestNodeRequestStringCommand(t *testing.T) {
	g := graph.New()
	node := g.Add(execVar(), vm.String("date"))

	got, err := json.Marshal(mustRequest(t, 1, node))
	if err != nil {
		t.Fatal(err)
	}
	want := `{"request_id":1,"node":{"id":1},"request":["exec","date"]}`
	if string(got) != want {
		t.Fatalf("marshal = %s, want %s", got, want)
	}
}

func TestNodeRequestVectorCommandNamed(t *testing.T) {
	g := graph.New()
	node := g.Add(execVar(), vm.NewArrayVector([]vm.Value{vm.String("date"), vm.String("+%Y%m%d-%H%M%S")}))
	node.Name = "date2"

	got, err := json.Marshal(mustRequest(t, 4, node))
	if err != nil {
		t.Fatal(err)
	}
	want := `{"request_id":4,"node":{"id":1,"name":"date2"},"request":["exec",["date","+%Y%m%d-%H%M%S"]]}`
	if string(got) != want {
		t.Fatalf("marshal = %s, want %s", got, want)
	}
}

func mustRequest(t *testing.T, id int, node *graph.Node) Request {
	t.Helper()
	req, err := NodeRequest(id, node, "exec", node.Args...)
	if err != nil {
		t.Fatalf("NodeRequest: %v", err)
	}
	return req
}

func TestNodeRequestScalars(t *testing.T) {
	cases := []struct {
		name string
		arg  vm.Value
		want string
	}{
		{"nil sentinel", vm.NIL, `["exec",null]`},
		{"go nil", nil, `["exec",null]`},
		{"true", vm.TRUE, `["exec",true]`},
		{"false", vm.FALSE, `["exec",false]`},
		{"int", vm.MakeInt(42), `["exec",42]`},
		{"float", vm.Float(3.5), `["exec",3.5]`},
		{"float32", vm.Float32(2.5), `["exec",2.5]`},
		{"string", vm.String("x"), `["exec","x"]`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := formJSON(t, "exec", tc.arg); got != tc.want {
				t.Fatalf("form = %s, want %s", got, tc.want)
			}
		})
	}
}

func TestNodeRequestCollections(t *testing.T) {
	big := make([]vm.Value, 40)
	wantBig := make([]string, 40)
	for i := range big {
		big[i] = vm.MakeInt(i + 1)
		wantBig[i] = fmt.Sprintf("%d", i+1)
	}

	emptyLazy := emptyLazySeq(t)

	cases := []struct {
		name string
		arg  vm.Value
		want string
	}{
		{"array vector", vm.NewArrayVector([]vm.Value{vm.String("a"), vm.String("b")}), `["exec",["a","b"]]`},
		{"persistent vector >32", vm.NewPersistentVector(big), `["exec",[` + strings.Join(wantBig, ",") + `]]`},
		{"list", vm.NewList([]vm.Value{vm.String("a"), vm.String("b")}), `["exec",["a","b"]]`},
		{"cons", vm.NewCons(vm.String("a"), vm.NewList([]vm.Value{vm.String("b")}).(vm.Seq)), `["exec",["a","b"]]`},
		{"empty vector", vm.NewArrayVector(nil), `["exec",[]]`},
		{"empty list", vm.NewList(nil), `["exec",[]]`},
		{"empty lazy seq", emptyLazy, `["exec",[]]`},
		{"map type", vm.Map{vm.String("k"): vm.String("v")}, `["exec",{"k":"v"}]`},
		{"persistent map", vm.NewPersistentMap([]vm.Value{vm.String("k"), vm.String("v")}), `["exec",{"k":"v"}]`},
		{"sorted map", vm.NewSortedMap(nil, []vm.Value{vm.String("b"), vm.MakeInt(2), vm.String("a"), vm.MakeInt(1)}), `["exec",{"a":1,"b":2}]`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := formJSON(t, "exec", tc.arg); got != tc.want {
				t.Fatalf("form = %s, want %s", got, tc.want)
			}
		})
	}
}

func TestNodeRequestRejections(t *testing.T) {
	failingLazy := failingLazySeq(t)
	thunk, err := vm.NativeFnType.Wrap(func([]vm.Value) (vm.Value, error) { return vm.NIL, nil })
	if err != nil {
		t.Fatal(err)
	}
	recordType := vm.NewRecordType("Point", []vm.Keyword{vm.Keyword("x")})
	record := vm.NewRecord(recordType, vm.NewPersistentMap([]vm.Value{vm.Keyword("x"), vm.MakeInt(1)}))

	opaque := graph.WrapNode(graph.New().Add(execVar(), vm.String("x")))
	graphFixture := graph.New()
	graphFixture.Add(execVar(), vm.String("x"))
	opaqueGraph := graph.WrapGraph(graphFixture)
	cases := []struct {
		name string
		arg  vm.Value
	}{
		{"opaque ent.node", opaque},
		{"opaque ent.graph", opaqueGraph},
		{"NaN float", vm.Float(math.NaN())},
		{"Inf float", vm.Float(math.Inf(1))},
		{"NaN float32", vm.Float32(math.NaN())},
		{"non-string map key", vm.Map{vm.MakeInt(1): vm.String("v")}},
		{"persistent map non-string key", vm.NewPersistentMap([]vm.Value{vm.MakeInt(1), vm.String("v")})},
		{"go set", vm.Set{vm.String("a"): struct{}{}}},
		{"persistent set", vm.NewPersistentSet([]vm.Value{vm.String("a")})},
		{"record", record},
		{"failing lazy seq", failingLazy},
		{"function", thunk},
		{"keyword", vm.Keyword("k")},
		{"symbol", vm.Symbol("s")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			node := graph.New().Add(execVar(), tc.arg)
			if _, err := NodeRequest(1, node, "exec", tc.arg); err == nil {
				t.Fatalf("NodeRequest accepted %T, want an error", tc.arg)
			}
		})
	}
}

func TestNodeRequestRejectsInvalidNode(t *testing.T) {
	if _, err := NodeRequest(1, nil, "exec"); err == nil {
		t.Fatal("NodeRequest(nil) succeeded, want an error")
	}
	if _, err := NodeRequest(1, graph.New().Add(execVar()), ""); err == nil {
		t.Fatal("NodeRequest with empty op succeeded, want an error")
	}
}

// emptyLazySeq returns a lazy seq whose thunk yields nothing.
func emptyLazySeq(t *testing.T) vm.Value {
	t.Helper()
	thunk, err := vm.NativeFnType.Wrap(func([]vm.Value) (vm.Value, error) { return vm.NIL, nil })
	if err != nil {
		t.Fatal(err)
	}
	return vm.NewLazySeq(thunk.(vm.Fn))
}

// failingLazySeq returns a lazy seq whose realization errors.
func failingLazySeq(t *testing.T) vm.Value {
	t.Helper()
	thunk, err := vm.NativeFnType.Wrap(func([]vm.Value) (vm.Value, error) {
		return vm.NIL, fmt.Errorf("boom")
	})
	if err != nil {
		t.Fatal(err)
	}
	return vm.NewLazySeq(thunk.(vm.Fn))
}

func TestBootstrapRequest(t *testing.T) {
	const source = "print('hi')\n"
	req := BootstrapRequest(source)

	if req.RequestID != BootstrapRequestID {
		t.Errorf("RequestID = %d, want %d", req.RequestID, BootstrapRequestID)
	}
	if BootstrapRequestID != 0 {
		t.Errorf("BootstrapRequestID = %d, want 0", BootstrapRequestID)
	}
	if req.Node != nil {
		t.Errorf("bootstrap request has a node: %+v", req.Node)
	}
	want := []any{"eval", source}
	if !reflect.DeepEqual(req.Request, want) {
		t.Errorf("Request = %#v, want %#v", req.Request, want)
	}

	raw, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"node"`) {
		t.Errorf("bootstrap JSON contains a node field: %s", raw)
	}
}

func TestUnmarshalSuccessResponse(t *testing.T) {
	raw := `{"request_id":1,"node":{"id":1,"name":"date2"},` +
		`"result":{"stdout":"20261205\n","stderr":"","status":0}}`

	var resp Response
	if err := json.Unmarshal([]byte(raw), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.RequestID != 1 {
		t.Errorf("RequestID = %d, want 1", resp.RequestID)
	}
	if resp.Node == nil || resp.Node.ID != 1 || resp.Node.Name != "date2" {
		t.Errorf("Node = %+v", resp.Node)
	}
	if resp.Error != nil {
		t.Errorf("Error = %+v, want nil", resp.Error)
	}
	if resp.Result == nil || resp.Result["stdout"] != "20261205\n" {
		t.Errorf("Result = %+v", resp.Result)
	}
	if status, ok := ResponseStatus(resp); !ok || status != 0 {
		t.Errorf("ResponseStatus = (%d, %v), want (0, true)", status, ok)
	}
}

func TestUnmarshalGenericResults(t *testing.T) {
	for name, raw := range map[string]string{
		"exec":    `{"request_id":1,"result":{"stdout":"x","stderr":"","status":0}}`,
		"qemu_vm": `{"request_id":2,"node":{"id":1},"result":{"name":"vm1","state":"running","changed":false,"port":2222}}`,
	} {
		t.Run(name, func(t *testing.T) {
			var resp Response
			if err := json.Unmarshal([]byte(raw), &resp); err != nil {
				t.Fatal(err)
			}
			if resp.Result == nil {
				t.Fatal("Result = nil")
			}
		})
	}
}

func TestResponseStatus(t *testing.T) {
	cases := []struct {
		name   string
		result map[string]any
		want   int
		ok     bool
	}{
		{"absent", map[string]any{"stdout": "x"}, 0, false},
		{"zero", map[string]any{"status": float64(0)}, 0, true},
		{"nonzero", map[string]any{"status": float64(7)}, 7, true},
		{"json number", map[string]any{"status": json.Number("3")}, 3, true},
		{"fractional", map[string]any{"status": 1.5}, 0, false},
		{"string", map[string]any{"status": "x"}, 0, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := ResponseStatus(Response{Result: tc.result})
			if got != tc.want || ok != tc.ok {
				t.Fatalf("ResponseStatus = (%d, %v), want (%d, %v)", got, ok, tc.want, tc.ok)
			}
		})
	}
}

func TestDecodeValue(t *testing.T) {
	decoded, err := DecodeValue(map[string]any{
		"s":   "x",
		"i":   float64(42),
		"f":   3.5,
		"b":   true,
		"n":   nil,
		"vec": []any{float64(1), "two"},
		"sub": map[string]any{"k": "v"},
	})
	if err != nil {
		t.Fatal(err)
	}
	m, ok := decoded.(*vm.PersistentMap)
	if !ok {
		t.Fatalf("DecodeValue = %T, want *vm.PersistentMap", decoded)
	}
	if got := m.ValueAt(vm.String("s")); got != vm.Value(vm.String("x")) {
		t.Errorf("s = %v", got)
	}
	if got := m.ValueAt(vm.String("i")); got != vm.Value(vm.MakeInt(42)) {
		t.Errorf("i = %v (%T)", got, got)
	}
	if got := m.ValueAt(vm.String("f")); got != vm.Value(vm.Float(3.5)) {
		t.Errorf("f = %v", got)
	}
	if got := m.ValueAt(vm.String("b")); got != vm.TRUE {
		t.Errorf("b = %v", got)
	}
	if got := m.ValueAt(vm.String("n")); got != vm.NIL {
		t.Errorf("n = %v", got)
	}
	vec, ok := m.ValueAt(vm.String("vec")).(vm.ArrayVector)
	if !ok {
		t.Fatalf("vec = %T, want vm.ArrayVector", m.ValueAt(vm.String("vec")))
	}
	if len(vec) != 2 || vec[0] != vm.Value(vm.MakeInt(1)) || vec[1] != vm.Value(vm.String("two")) {
		t.Errorf("vec = %v", vec)
	}
}

func TestEvalRequest(t *testing.T) {
	req := EvalRequest(5, "OPERATORS['x'] = lambda: 1")
	if req.RequestID != 5 || req.Node != nil {
		t.Fatalf("request = %+v", req)
	}
	if len(req.Request) != 2 || req.Request[0] != "eval" || req.Request[1] != "OPERATORS['x'] = lambda: 1" {
		t.Fatalf("request form = %#v", req.Request)
	}
}

func TestUnmarshalErrorResponse(t *testing.T) {
	raw := `{"request_id":1,"node":{"id":1},` +
		`"error":{"type":"FileNotFoundError","message":"boom","traceback":"tb\n"}}`

	var resp Response
	if err := json.Unmarshal([]byte(raw), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Result != nil {
		t.Errorf("Result = %+v, want nil", resp.Result)
	}
	if resp.Error == nil || resp.Error.Type != "FileNotFoundError" || resp.Error.Message != "boom" {
		t.Fatalf("Error = %+v", resp.Error)
	}
	if got := resp.Error.Error(); !strings.Contains(got, "FileNotFoundError: boom") {
		t.Errorf("Error() = %q", got)
	}
}
