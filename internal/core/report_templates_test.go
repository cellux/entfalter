package core

import (
	"testing"

	"github.com/nooga/let-go/pkg/vm"

	"ent/internal/graph"
)

func reportTemplates(t *testing.T, entries ...vm.Value) *vm.PersistentMap {
	t.Helper()
	m := vm.NewPersistentMap(entries)
	return vm.EmptyPersistentMap.
		Assoc(vm.Keyword("report-templates"), m).(*vm.PersistentMap)
}

func TestValidateReportTemplates(t *testing.T) {
	t.Run("valid", func(t *testing.T) {
		data := reportTemplates(t,
			vm.Keyword("start"), vm.String("Starting {node}"),
			vm.Keyword("end"), vm.String("Finished {node}: {status}"))
		if err := ValidateReportTemplates(data); err != nil {
			t.Fatalf("ValidateReportTemplates: %v", err)
		}
	})

	t.Run("absent", func(t *testing.T) {
		if err := ValidateReportTemplates(vm.EmptyPersistentMap); err != nil {
			t.Fatalf("ValidateReportTemplates: %v", err)
		}
	})

	t.Run("not a map", func(t *testing.T) {
		data := vm.EmptyPersistentMap.
			Assoc(vm.Keyword("report-templates"), vm.String("nope")).(*vm.PersistentMap)
		if err := ValidateReportTemplates(data); err == nil {
			t.Fatal("expected an error for a non-map :report-templates")
		}
	})

	t.Run("unknown key", func(t *testing.T) {
		data := reportTemplates(t, vm.Keyword("progress"), vm.String("x"))
		if err := ValidateReportTemplates(data); err == nil {
			t.Fatal("expected an error for an unknown template key")
		}
	})

	t.Run("non-string value", func(t *testing.T) {
		data := reportTemplates(t, vm.Keyword("start"), vm.Int(3))
		if err := ValidateReportTemplates(data); err == nil {
			t.Fatal("expected an error for a non-string template")
		}
	})
}

func TestIsStructuralNode(t *testing.T) {
	for _, name := range structuralOpNames {
		op := coreVar(name)
		if op == nil {
			t.Fatalf("%s is not defined", name)
		}
		if !IsStructuralNode(graph.NewNode(op)) {
			t.Errorf("%s should be structural", name)
		}
	}
	if IsStructuralNode(graph.NewNode(coreVar("exec"))) {
		t.Error("exec should be a leaf")
	}
	if IsStructuralNode(nil) || IsStructuralNode(graph.NewNode(nil)) {
		t.Error("nil node/op should not be structural")
	}
}
