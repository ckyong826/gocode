package tool_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/ckyong826/gocode/internal/provider"
	"github.com/ckyong826/gocode/internal/tool"
)

type fakeTool struct {
	def         provider.ToolDefinition
	definitions int
	prepares    int
	executions  int
}

func (f *fakeTool) Definition() provider.ToolDefinition {
	f.definitions++
	return f.def
}

func (f *fakeTool) Prepare(_ tool.Arguments) (tool.Operation, error) {
	f.prepares++
	return func(context.Context) (string, error) {
		f.executions++
		return "ok", nil
	}, nil
}

func named(name string) *fakeTool {
	return &fakeTool{def: provider.ToolDefinition{
		Name: name, Description: "test tool", ParametersJSON: `{"type":"object"}`,
	}}
}

func TestR001_ResolveAndAdvertiseSameTools(t *testing.T) {
	read, edit := named("read"), named("edit")
	r, err := tool.NewRegistry(read, edit)
	if err != nil {
		t.Fatal(err)
	}
	want := []provider.ToolDefinition{read.def, edit.def}
	if got := r.Definitions(); !slices.Equal(got, want) {
		t.Fatalf("definitions=%#v; want %#v", got, want)
	}
	if got, ok := r.Resolve("read"); !ok || got != read {
		t.Fatal("read must resolve to the registered implementation")
	}
	if got, ok := r.Resolve("edit"); !ok || got != edit {
		t.Fatal("edit must resolve to the registered implementation")
	}
	if read.prepares != 0 || edit.prepares != 0 || read.executions != 0 || edit.executions != 0 {
		t.Fatal("registry must never prepare or execute tools")
	}
}

func TestR002_UnknownTool(t *testing.T) {
	r, err := tool.NewRegistry(named("read"))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"missing", "READ", ""} {
		if got, ok := r.Resolve(name); ok || got != nil {
			t.Fatal("unknown name must not resolve")
		}
	}
}

func TestR003_RejectDuplicateRegistration(t *testing.T) {
	r, err := tool.NewRegistry(named("read"), named("read"))
	if r != nil || !errors.Is(err, tool.ErrDuplicateTool) {
		t.Fatalf("registry=%v error=%v; want duplicate rejection", r, err)
	}
}

func TestR004_RejectInvalidDefinition(t *testing.T) {
	var typedNil *fakeTool
	tests := []struct {
		name string
		t    tool.Tool
	}{
		{"nil", nil},
		{"typed nil", typedNil},
		{"empty name", named("")},
		{"invalid name", named("read file")},
		{"missing description", &fakeTool{def: provider.ToolDefinition{Name: "read", ParametersJSON: "{}"}}},
		{"missing schema", &fakeTool{def: provider.ToolDefinition{Name: "read", Description: "read"}}},
		{"invalid schema", &fakeTool{def: provider.ToolDefinition{Name: "read", Description: "read", ParametersJSON: "{"}}},
		{"non-object schema", &fakeTool{def: provider.ToolDefinition{Name: "read", Description: "read", ParametersJSON: "[]"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r, err := tool.NewRegistry(tt.t)
			if r != nil || !errors.Is(err, tool.ErrInvalidDefinition) {
				t.Fatalf("registry=%v error=%v; want invalid definition", r, err)
			}
		})
	}
}

func TestR005_DefinitionSnapshot(t *testing.T) {
	f := named("read")
	want := f.def
	r, err := tool.NewRegistry(f)
	if err != nil {
		t.Fatal(err)
	}
	returned := r.Definitions()
	returned[0].Name = "changed"
	f.def.Name = "changed"
	if got := r.Definitions(); len(got) != 1 || got[0] != want || f.definitions != 1 {
		t.Fatal("registry must preserve its registration snapshot")
	}
	if got, ok := r.Resolve("read"); !ok || got != f {
		t.Fatal("registration name must remain stable")
	}
	if _, ok := r.Resolve("changed"); ok {
		t.Fatal("mutating definitions must not rename the registered tool")
	}
}

func TestR006_EmptyRegistry(t *testing.T) {
	r, err := tool.NewRegistry()
	if err != nil || len(r.Definitions()) != 0 {
		t.Fatalf("registry=%v error=%v", r, err)
	}
	if got, ok := r.Resolve("read"); ok || got != nil {
		t.Fatal("empty registry must resolve nothing")
	}
}
