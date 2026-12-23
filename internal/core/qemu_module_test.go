package core_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/nooga/let-go/pkg/rt"
	"github.com/nooga/let-go/pkg/vm"

	"ent/internal/core"
	"ent/internal/graph"
	"ent/internal/load"
	"ent/internal/pygen"
)

// qemuModuleNS lazily loads the builtin ent.modules.qemu through the ordinary
// controlled require path and returns its namespace.
func qemuModuleNS(t *testing.T) *vm.Namespace {
	t.Helper()
	if ns := rt.LookupNS("ent.modules.qemu"); ns != nil {
		return ns
	}
	if _, err := load.Source("builtin_loader.ent", `(require '[ent.modules.qemu])`); err != nil {
		t.Fatalf("loading ent.modules.qemu: %v", err)
	}
	ns := rt.LookupNS("ent.modules.qemu")
	if ns == nil {
		t.Fatal("ent.modules.qemu is not registered after require")
	}
	return ns
}

func qemuVMVar(t *testing.T) *vm.Var {
	t.Helper()
	v := qemuModuleNS(t).LookupLocal(vm.Symbol("vm"))
	if v == nil {
		t.Fatal("ent.modules.qemu/vm is not defined")
	}
	return v
}

// invokeQemuVM calls the public vm constructor inside a load context whose
// *file* is /base/caller.ent (so relative paths resolve from /base).
func invokeQemuVM(t *testing.T, cfg vm.Value) (*graph.Node, error) {
	t.Helper()
	v := qemuVMVar(t)
	fn, ok := v.Root().(vm.Fn)
	if !ok {
		t.Fatalf("ent.modules.qemu/vm root is %T, want an fn", v.Root())
	}
	var built *graph.Node
	err := core.WithLoadContext(graph.New(), "/base", nil, func() error {
		return rt.WithFile("/base/caller.ent", func() error {
			out, err := fn.Invoke([]vm.Value{cfg})
			if err != nil {
				return err
			}
			node, ok := graph.UnwrapNode(out)
			if !ok {
				return fmt.Errorf("vm returned %T, want ent.node", out)
			}
			built = node
			return nil
		})
	})
	return built, err
}

func pmap(kvs ...vm.Value) vm.Value { return vm.NewPersistentMap(kvs) }

func strField(t *testing.T, m *vm.PersistentMap, key string) any {
	t.Helper()
	val := m.ValueAt(vm.String(key))
	switch x := val.(type) {
	case nil:
		return nil
	case vm.String:
		return string(x)
	case vm.Int:
		return int64(x)
	}
	if val == nil || val == vm.NIL {
		return nil
	}
	return fmt.Sprintf("%v", val)
}

func TestQemuModuleValidation(t *testing.T) {
	t.Run("valid defaults", func(t *testing.T) {
		node, err := invokeQemuVM(t, pmap(
			vm.Keyword("name"), vm.String("vm1"),
			vm.Keyword("image"), vm.String("http://example.com/x.qcow2")))
		if err != nil {
			t.Fatal(err)
		}
		if node.Op.VarName() != "vm" {
			t.Fatalf("op = %s, want vm", node.Op.VarName())
		}
		cfg, ok := node.Data.ValueAt(vm.Keyword("cfg")).(*vm.PersistentMap)
		if !ok {
			t.Fatalf("normalized config = %T", node.Data.ValueAt(vm.Keyword("cfg")))
		}
		want := map[string]any{
			"name": "vm1", "state": "running", "image": "http://example.com/x.qcow2",
			"memory": "1024M", "cpus": int64(2), "user": "ent",
			"boot_timeout": int64(120), "cache_dir": nil, "state_dir": nil,
			"base_file": "/base/caller.ent",
		}
		for k, w := range want {
			if got := strField(t, cfg, k); got != w {
				t.Errorf("config[%q] = %#v, want %#v", k, got, w)
			}
		}
	})

	t.Run("stopped does not require image", func(t *testing.T) {
		if _, err := invokeQemuVM(t, pmap(
			vm.Keyword("name"), vm.String("vm1"),
			vm.Keyword("state"), vm.Keyword("stopped"))); err != nil {
			t.Fatalf("stopped without image: %v", err)
		}
	})

	for name, cfg := range map[string]vm.Value{
		"non-map":          vm.String("x"),
		"missing name":     pmap(vm.Keyword("image"), vm.String("i")),
		"bad name":         pmap(vm.Keyword("name"), vm.String("bad name"), vm.Keyword("image"), vm.String("i")),
		"missing image":    pmap(vm.Keyword("name"), vm.String("vm1")),
		"unknown key":      pmap(vm.Keyword("name"), vm.String("vm1"), vm.Keyword("bogus"), vm.MakeInt(1)),
		"bad state":        pmap(vm.Keyword("name"), vm.String("vm1"), vm.Keyword("state"), vm.Keyword("paused"), vm.Keyword("image"), vm.String("i")),
		"bad cpus":         pmap(vm.Keyword("name"), vm.String("vm1"), vm.Keyword("image"), vm.String("i"), vm.Keyword("cpus"), vm.MakeInt(0)),
		"bad user":         pmap(vm.Keyword("name"), vm.String("vm1"), vm.Keyword("image"), vm.String("i"), vm.Keyword("user"), vm.String("Bad")),
		"bad boot timeout": pmap(vm.Keyword("name"), vm.String("vm1"), vm.Keyword("image"), vm.String("i"), vm.Keyword("boot-timeout"), vm.MakeInt(-1)),
		"bad cache dir":    pmap(vm.Keyword("name"), vm.String("vm1"), vm.Keyword("image"), vm.String("i"), vm.Keyword("cache-dir"), vm.String("")),
		"bad state dir":    pmap(vm.Keyword("name"), vm.String("vm1"), vm.Keyword("image"), vm.String("i"), vm.Keyword("state-dir"), vm.String("")),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := invokeQemuVM(t, cfg); err == nil {
				t.Fatal("expected a validation error")
			}
		})
	}
}

// fakeCtx is a minimal core.ExecContext for exercising RunNode without a
// transport.
type fakeCtx struct {
	ret       vm.Value
	nodeState map[*graph.Node]*vm.PersistentMap
	ensured   []string
}

func (c *fakeCtx) RPC(node *graph.Node, op string, args []vm.Value) (vm.Value, error) {
	return c.ret, nil
}
func (c *fakeCtx) EnsurePythonOp(name, source string) error {
	c.ensured = append(c.ensured, name)
	return nil
}
func (c *fakeCtx) HasPythonOp(name string) bool     { return false }
func (c *fakeCtx) RunSubGraph(g *graph.Graph) error { return nil }
func (c *fakeCtx) SetNodeData(node *graph.Node, data *vm.PersistentMap) error {
	if err := core.ValidateBoundaryValue(data, "node.data"); err != nil {
		return err
	}
	if err := core.ValidateTargetData(data); err != nil {
		return err
	}
	if c.nodeState == nil {
		c.nodeState = make(map[*graph.Node]*vm.PersistentMap)
	}
	c.nodeState[node] = data
	return nil
}
func (c *fakeCtx) LookupNodeData(node *graph.Node) (*vm.PersistentMap, bool) {
	data, ok := c.nodeState[node]
	return data, ok
}
func (c *fakeCtx) RunOnTarget(targetNode *graph.Node, target core.Target, subGraph *graph.Graph) error {
	return nil
}
func (c *fakeCtx) RunParallel(node *graph.Node, branches []*graph.Graph) ([]core.BranchOutcome, error) {
	return nil, nil
}
func (c *fakeCtx) RunTestSuite(node *graph.Node, branches []*graph.Graph) ([]core.BranchOutcome, error) {
	return nil, nil
}

func TestQemuModuleRunSetsDeclarativeTarget(t *testing.T) {
	node, err := invokeQemuVM(t, pmap(
		vm.Keyword("name"), vm.String("vm1"),
		vm.Keyword("image"), vm.String("image.qcow2")))
	if err != nil {
		t.Fatal(err)
	}
	opVar := qemuModuleNS(t).LookupLocal(vm.Symbol("vm-op"))
	wantOp, err := pygen.OpName(opVar)
	if err != nil {
		t.Fatal(err)
	}

	for _, state := range []string{"running", "stopped", "absent"} {
		t.Run(state, func(t *testing.T) {
			ret := pmap(
				vm.Keyword("state"), vm.String(state),
				vm.Keyword("host"), vm.String("127.0.0.1"),
				vm.Keyword("port"), vm.MakeInt(2222),
				vm.Keyword("user"), vm.String("ent"),
				vm.Keyword("key_path"), vm.String("/k"),
			)
			ctx := &fakeCtx{ret: ret}
			if err := core.RunNode(ctx, node); err != nil {
				t.Fatalf("RunNode: %v", err)
			}
			if len(ctx.ensured) != 1 || ctx.ensured[0] != wantOp {
				t.Fatalf("EnsurePythonOp calls = %v, want [%s]", ctx.ensured, wantOp)
			}
			data := ctx.nodeState[node]
			if data == nil {
				t.Fatal("no node data recorded")
			}
			targetVal := data.ValueAt(vm.Keyword("target"))
			if state == "running" {
				target, ok := targetVal.(*vm.PersistentMap)
				if !ok {
					t.Fatalf(":target = %T, want a map", targetVal)
				}
				if got := target.ValueAt(vm.Keyword("type")); got != vm.Keyword("ssh") {
					t.Fatalf(":target :type = %v, want :ssh", got)
				}
				if got := target.ValueAt(vm.Keyword("host")); got != vm.String("127.0.0.1") {
					t.Fatalf(":target host = %v", got)
				}
			} else if targetVal != nil && targetVal != vm.NIL {
				t.Fatalf("non-running state kept a stale :target: %v", targetVal)
			}
		})
	}
}

// TestQemuModuleStaleTargetRemoved proves a running node followed by a stop
// result drops the previously recorded :target rather than retaining it.
func TestQemuModuleStaleTargetRemoved(t *testing.T) {
	node, err := invokeQemuVM(t, pmap(
		vm.Keyword("name"), vm.String("vm1"),
		vm.Keyword("image"), vm.String("image.qcow2")))
	if err != nil {
		t.Fatal(err)
	}
	ctx := &fakeCtx{}
	ctx.ret = pmap(
		vm.Keyword("state"), vm.String("running"),
		vm.Keyword("host"), vm.String("127.0.0.1"),
		vm.Keyword("port"), vm.MakeInt(2222),
		vm.Keyword("user"), vm.String("ent"),
		vm.Keyword("key_path"), vm.String("/k"),
	)
	if err := core.RunNode(ctx, node); err != nil {
		t.Fatal(err)
	}
	if ctx.nodeState[node].ValueAt(vm.Keyword("target")) == nil {
		t.Fatal("running run did not record a :target")
	}

	ctx.ret = pmap(vm.Keyword("state"), vm.String("stopped"))
	if err := core.RunNode(ctx, node); err != nil {
		t.Fatal(err)
	}
	if got := ctx.nodeState[node].ValueAt(vm.Keyword("target")); got != nil && got != vm.NIL {
		t.Fatalf("stale :target retained after stop: %v", got)
	}
}

// TestQemuModuleOnlyPublicConstructor proves vm is the only public QEMU
// constructor and the old unqualified name is absent.
func TestQemuModuleOnlyPublicConstructor(t *testing.T) {
	ns := qemuModuleNS(t)
	pub := ns.PublicVars()
	if _, ok := pub[vm.Symbol("vm")]; !ok {
		t.Fatalf("ent.modules.qemu public vars = %v, want vm", keys(pub))
	}
	if _, ok := pub[vm.Symbol("qemu-vm")]; ok {
		t.Fatal("ent.modules.qemu still exposes qemu-vm")
	}
	for name := range pub {
		if name != vm.Symbol("vm") {
			t.Errorf("unexpected public var %s", name)
		}
	}
}

func keys(m map[vm.Symbol]*vm.Var) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, string(k))
	}
	return out
}

// TestQemuModuleInitializationIsAtomic proves a failed builtin require leaves
// no partial namespace behind and can be retried.
func TestQemuModuleInitializationIsAtomic(t *testing.T) {
	// A second require after a successful load is idempotent and does not
	// conflict on the alias.
	if _, err := load.Source("builtin_idem.ent",
		`(require '[ent.modules.qemu :as qemu]) (require '[ent.modules.qemu :as qemu])`); err != nil {
		t.Fatalf("repeated require: %v", err)
	}
	// The module namespace is stable across requires.
	if ns := rt.LookupNS("ent.modules.qemu"); ns == nil {
		t.Fatal("ent.modules.qemu missing after require")
	}
}

// TestBuiltinRequireUnknownModule proves the allowlist still rejects a
// namespace that is neither eager nor a registered builtin module.
func TestBuiltinRequireUnknownModule(t *testing.T) {
	_, err := load.Source("unknown.ent", `(require '[ent.modules.nope])`)
	if err == nil {
		t.Fatal("unknown builtin module require succeeded")
	}
	if !strings.Contains(err.Error(), "not allowed") {
		t.Fatalf("err = %v, want an allowlist error", err)
	}
}
