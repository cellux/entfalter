package load

import (
	"reflect"
	"strings"
	"testing"
)

func TestStringAndListCommands(t *testing.T) {
	g, err := Source("test.ent", `
exec("date")
date2 = exec(["date", "+%Y%m%d-%H%M%S"])
`)
	if err != nil {
		t.Fatalf("Source: %v", err)
	}
	nodes := g.Nodes()
	if len(nodes) != 2 {
		t.Fatalf("got %d nodes, want 2", len(nodes))
	}

	first := nodes[0]
	if first.Name != "" {
		t.Errorf("first node name = %q, want empty", first.Name)
	}
	if !first.Command.Shell {
		t.Errorf("first command Shell = false, want true")
	}
	if got := first.Command.Argv; !reflect.DeepEqual(got, []string{"date"}) {
		t.Errorf("first argv = %v, want [date]", got)
	}

	second := nodes[1]
	if second.Name != "date2" {
		t.Errorf("second node name = %q, want date2", second.Name)
	}
	if second.Command.Shell {
		t.Errorf("second command Shell = true, want false")
	}
	if got := second.Command.Argv; !reflect.DeepEqual(got, []string{"date", "+%Y%m%d-%H%M%S"}) {
		t.Errorf("second argv = %v", got)
	}
}

func TestCreationOrderAcrossControlFlow(t *testing.T) {
	g, err := Source("test.ent", `
def run(x):
    exec(x)

run("a")
for i in ["b", "c"]:
    exec(i)
if True:
    exec("d")
`)
	if err != nil {
		t.Fatalf("Source: %v", err)
	}
	want := []string{"a", "b", "c", "d"}
	nodes := g.Nodes()
	if len(nodes) != len(want) {
		t.Fatalf("got %d nodes, want %d", len(nodes), len(want))
	}
	for i, node := range nodes {
		if node.ID != i+1 {
			t.Errorf("node %d ID = %d, want %d", i, node.ID, i+1)
		}
		if got := node.Command.Argv[0]; got != want[i] {
			t.Errorf("node %d command = %q, want %q", i, got, want[i])
		}
	}
}

func TestFinalBindingWins(t *testing.T) {
	g, err := Source("test.ent", `
a = exec("first")
a = exec("second")
`)
	if err != nil {
		t.Fatalf("Source: %v", err)
	}
	nodes := g.Nodes()
	if len(nodes) != 2 {
		t.Fatalf("got %d nodes, want 2", len(nodes))
	}
	if nodes[0].Name != "" {
		t.Errorf("first node name = %q, want empty", nodes[0].Name)
	}
	if nodes[1].Name != "a" {
		t.Errorf("second node name = %q, want a", nodes[1].Name)
	}
}

func TestMultipleNamesError(t *testing.T) {
	_, err := Source("test.ent", `
a = exec("x")
b = a
`)
	if err == nil {
		t.Fatal("expected an error")
	}
	if !strings.Contains(err.Error(), "a, b") {
		t.Fatalf("error = %q, want it to list names a, b", err)
	}
}

func TestInvalidExecArguments(t *testing.T) {
	cases := []string{
		`exec(1)`,
		`exec([])`,
		`exec(["a", 2])`,
		`exec("a", "b")`,
		`exec("a", foo="b")`,
	}
	for _, src := range cases {
		t.Run(src, func(t *testing.T) {
			if _, err := Source("test.ent", src); err == nil {
				t.Fatalf("expected an error for %s", src)
			}
		})
	}
}
