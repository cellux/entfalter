// Package load evaluates Starlark .ent files and builds their node graph.
package load

import (
	"fmt"
	"os"

	"go.starlark.net/starlark"
	"go.starlark.net/syntax"

	"ent/internal/graph"
)

// fileOptions enables the Starlark surface described by the plan: control flow
// (if/for) at the top level and reassignment of top-level names, which is what
// makes the final-binding-wins rule observable.
var fileOptions = &syntax.FileOptions{
	TopLevelControl: true,
	GlobalReassign:  true,
}

// File reads, evaluates, and returns the graph for a Starlark .ent file.
func File(path string) (*graph.Graph, error) {
	src, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return Source(path, src)
}

// Source evaluates Starlark source and returns the constructed graph. Each
// exec(...) call appends one node in the order Starlark evaluates it. After
// evaluation the module's final globals are inspected to name nodes.
func Source(filename string, src any) (*graph.Graph, error) {
	g := graph.New()
	predeclared := starlark.StringDict{"exec": newExecBuiltin(g)}

	thread := &starlark.Thread{Name: "ent"}
	globals, err := starlark.ExecFileOptions(fileOptions, thread, filename, src, predeclared)
	if err != nil {
		return nil, err
	}

	bindings := make(map[string]*graph.Node)
	for name, value := range globals {
		if node, ok := value.(*nodeValue); ok {
			bindings[name] = node.node
		}
	}
	if err := g.AssignNames(bindings); err != nil {
		return nil, err
	}
	return g, nil
}

// newExecBuiltin returns the native `exec` built-in bound to g. It accepts a
// string command or a list of strings and returns an opaque node value.
func newExecBuiltin(g *graph.Graph) *starlark.Builtin {
	return starlark.NewBuiltin("exec", func(
		_ *starlark.Thread,
		_ *starlark.Builtin,
		args starlark.Tuple,
		kwargs []starlark.Tuple,
	) (starlark.Value, error) {
		if len(kwargs) != 0 {
			name, _ := kwargs[0][0].(starlark.String)
			return nil, fmt.Errorf("exec: unexpected keyword argument %q", string(name))
		}
		if len(args) != 1 {
			return nil, fmt.Errorf("exec: got %d arguments, want 1", len(args))
		}
		cmd, err := command(args[0])
		if err != nil {
			return nil, err
		}
		return &nodeValue{node: g.Add(cmd)}, nil
	})
}

// command converts a Starlark value into a graph command.
func command(v starlark.Value) (graph.Command, error) {
	switch v := v.(type) {
	case starlark.String:
		return graph.StringCommand(string(v)), nil
	case *starlark.List:
		if v.Len() == 0 {
			return graph.Command{}, fmt.Errorf("exec: command list is empty")
		}
		argv := make([]string, v.Len())
		for i := 0; i < v.Len(); i++ {
			elem, ok := v.Index(i).(starlark.String)
			if !ok {
				return graph.Command{}, fmt.Errorf(
					"exec: command list element %d is %s, want string", i, v.Index(i).Type())
			}
			argv[i] = string(elem)
		}
		return graph.ListCommand(argv), nil
	default:
		return graph.Command{}, fmt.Errorf(
			"exec: argument is %s, want string or list of strings", v.Type())
	}
}

// nodeValue is the opaque Starlark value returned by exec. It wraps the graph
// node created by the call so the node cannot be confused with another value.
type nodeValue struct {
	node *graph.Node
}

func (v *nodeValue) String() string        { return fmt.Sprintf("<ent.node %d>", v.node.ID) }
func (v *nodeValue) Type() string          { return "ent.node" }
func (v *nodeValue) Freeze()               {}
func (v *nodeValue) Truth() starlark.Bool  { return starlark.True }
func (v *nodeValue) Hash() (uint32, error) { return uint32(v.node.ID), nil }
