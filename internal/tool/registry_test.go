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
	capability  tool.Capability
	definitions int
	prepares    int
	executions  int
}

func (f *fakeTool) Definition() provider.ToolDefinition {
	f.definitions++
	return f.def
}

func (f *fakeTool) Capability() tool.Capability { return f.capability }

func (f *fakeTool) Prepare(_ tool.Arguments) (tool.Operation, error) {
	f.prepares++
	return func(context.Context) (tool.Outcome, error) {
		f.executions++
		outcome := tool.Outcome{Status: tool.StatusSucceeded, Content: "ok"}
		if f.capability == tool.CapabilityShell {
			exit := 0
			outcome.ExitCode = &exit
		}
		return outcome, nil
	}, nil
}

func named(name string) *fakeTool {
	capability := tool.CapabilityUnknown
	switch name {
	case "read":
		capability = tool.CapabilityRead
	case "write", "edit":
		capability = tool.CapabilityWrite
	case "shell":
		capability = tool.CapabilityShell
	}
	return &fakeTool{capability: capability, def: provider.ToolDefinition{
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
	if read.prepares != 0 || edit.prepares != 0 || read.executions != 0 || edit.executions != 0 {
		t.Fatal("registry must never prepare or execute tools")
	}
	e, err := tool.NewExecutor(r, tool.ModeFullAccess, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"read", "edit"} {
		if got, err := e.Execute(context.Background(), call(name)); err != nil || got.IsError() {
			t.Fatalf("registered tool %s: %v, %v", name, got, err)
		}
	}
	if read.executions != 1 || edit.executions != 1 {
		t.Fatal("advertised names must resolve to the registered implementations")
	}
}

func TestR002_UnknownTool(t *testing.T) {
	r, err := tool.NewRegistry(named("read"))
	if err != nil {
		t.Fatal(err)
	}
	e, err := tool.NewExecutor(r, tool.ModeFullAccess, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"missing", "READ", ""} {
		if got, err := e.Execute(context.Background(), call(name)); err != nil || got.Failure != tool.FailureUnknownTool {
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
	f.capability = tool.CapabilityWrite
	e, err := tool.NewExecutor(r, tool.ModeReadOnly, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := e.Execute(context.Background(), call("read")); err != nil || got.IsError() || f.executions != 1 {
		t.Fatal("registration name and capability must remain stable")
	}
	if got, err := e.Execute(context.Background(), call("changed")); err != nil || got.Failure != tool.FailureUnknownTool {
		t.Fatal("mutating definitions must not rename the registered tool")
	}
}

func TestR006_EmptyRegistry(t *testing.T) {
	r, err := tool.NewRegistry()
	if err != nil || len(r.Definitions()) != 0 {
		t.Fatalf("registry=%v error=%v", r, err)
	}
	e, err := tool.NewExecutor(r, tool.ModeFullAccess, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := e.Execute(context.Background(), call("read")); err != nil || got.Failure != tool.FailureUnknownTool {
		t.Fatal("empty registry must resolve nothing")
	}
}

func TestR007_RejectUnsupportedCapability(t *testing.T) {
	for _, capability := range []tool.Capability{tool.CapabilityUnknown, tool.Capability(255)} {
		f := named("read")
		f.capability = capability
		r, err := tool.NewRegistry(f)
		if r != nil || !errors.Is(err, tool.ErrInvalidDefinition) {
			t.Fatalf("registry=%v error=%v; invalid capability must not be advertised", r, err)
		}
	}
}
