package graph

import (
	"reflect"
	"testing"
)

func TestAddAssignsSequentialIDs(t *testing.T) {
	g := New()
	a := g.Add(StringCommand("date"))
	b := g.Add(ListCommand([]string{"date", "+%Y"}))

	if a.ID != 1 {
		t.Fatalf("first node ID = %d, want 1", a.ID)
	}
	if b.ID != 2 {
		t.Fatalf("second node ID = %d, want 2", b.ID)
	}
	if g.Len() != 2 {
		t.Fatalf("Len() = %d, want 2", g.Len())
	}
	if !a.Command.Shell {
		t.Errorf("string command Shell = false, want true")
	}
	if b.Command.Shell {
		t.Errorf("list command Shell = true, want false")
	}
	if got := b.Command.Argv; !reflect.DeepEqual(got, []string{"date", "+%Y"}) {
		t.Errorf("Argv = %v, want [date +%%Y]", got)
	}
}

func TestListCommandCopiesSlice(t *testing.T) {
	argv := []string{"a", "b"}
	cmd := ListCommand(argv)
	argv[0] = "mutated"
	if cmd.Argv[0] != "a" {
		t.Errorf("ListCommand retained a reference to the caller's slice")
	}
}

func TestAssignNames(t *testing.T) {
	g := New()
	a := g.Add(StringCommand("a"))
	b := g.Add(StringCommand("b"))

	if err := g.AssignNames(map[string]*Node{"x": a, "y": b}); err != nil {
		t.Fatal(err)
	}
	if a.Name != "x" || b.Name != "y" {
		t.Fatalf("names = %q, %q; want x, y", a.Name, b.Name)
	}
}

func TestAssignNamesRejectsMultipleNames(t *testing.T) {
	g := New()
	a := g.Add(StringCommand("a"))
	g.Add(StringCommand("b"))

	err := g.AssignNames(map[string]*Node{"zeta": a, "alpha": a})
	if err == nil {
		t.Fatal("expected an error")
	}
	want := "node 1 is bound to multiple names: alpha, zeta"
	if err.Error() != want {
		t.Fatalf("error = %q, want %q", err, want)
	}
}
