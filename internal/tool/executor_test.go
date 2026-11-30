package tool_test

import (
	"context"
	"errors"
	"testing"

	"github.com/ckyong826/gocode/internal/provider"
	"github.com/ckyong826/gocode/internal/tool"
)

type validatingTool struct {
	*fakeTool
}

func (f *validatingTool) Prepare(args tool.Arguments) (tool.Operation, error) {
	f.prepares++
	if err := args.CheckFields("path"); err != nil {
		return nil, err
	}
	if _, err := args.RequiredString("path"); err != nil {
		return nil, err
	}
	return func(context.Context) (tool.Outcome, error) {
		f.executions++
		return tool.Outcome{Status: tool.StatusSucceeded, Content: "ok"}, nil
	}, nil
}

func executor(t *testing.T, mode tool.Mode, approve tool.Approver, tools ...tool.Tool) *tool.Executor {
	t.Helper()
	r, err := tool.NewRegistry(tools...)
	if err != nil {
		t.Fatal(err)
	}
	e, err := tool.NewExecutor(r, mode, approve)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func call(name string) provider.ToolCall {
	return provider.ToolCall{ID: "call-1", Name: name, ArgumentsJSON: `{"path":"main.go"}`}
}

func TestG001_PermissionMatrix(t *testing.T) {
	for _, mode := range []tool.Mode{tool.ModeDefault, tool.ModeReadOnly, tool.ModeFullAccess} {
		for _, name := range []string{"read", "write", "edit", "shell", "other"} {
			t.Run(string(mode)+"/"+name, func(t *testing.T) {
				f := named(name)
				asked := 0
				e := executor(t, mode, func(_ context.Context, c provider.ToolCall) (bool, error) {
					asked++
					if c != call(name) || f.prepares != 1 || f.executions != 0 {
						t.Error("approval must follow preparation and precede execution")
					}
					return true, nil
				}, f)
				result, err := e.Execute(context.Background(), call(name))
				allowed := name != "other" && (name == "read" || mode != tool.ModeReadOnly)
				wantAsked := 0
				if allowed && name != "read" && mode == tool.ModeDefault {
					wantAsked = 1
				}
				if err != nil || result.CallID != "call-1" || result.IsError() == allowed || asked != wantAsked || (f.executions == 1) != allowed {
					t.Fatalf("result=%#v error=%v asked=%d executions=%d", result, err, asked, f.executions)
				}
			})
		}
	}
}

func TestG002_DeniedOrMissingApproval(t *testing.T) {
	for _, approve := range []tool.Approver{nil, func(context.Context, provider.ToolCall) (bool, error) { return false, nil }} {
		f := named("write")
		result, err := executor(t, tool.ModeDefault, approve, f).Execute(context.Background(), call("write"))
		if err != nil || !result.IsError() || result.CallID != "call-1" || f.executions != 0 {
			t.Fatalf("result=%#v error=%v executions=%d", result, err, f.executions)
		}
	}
}

func TestG003_ValidateBeforeApproval(t *testing.T) {
	for _, raw := range []string{`{"path":1}`, `{"path":"x","extra":true}`, `{"path":"x","path":"y"}`, "{"} {
		f := &validatingTool{fakeTool: named("write")}
		asked := 0
		e := executor(t, tool.ModeDefault, func(context.Context, provider.ToolCall) (bool, error) {
			asked++
			return true, nil
		}, f)
		c := call("write")
		c.ArgumentsJSON = raw
		result, err := e.Execute(context.Background(), c)
		if err != nil || !result.IsError() || result.CallID != c.ID || asked != 0 || f.executions != 0 {
			t.Fatalf("result=%#v error=%v asked=%d executions=%d", result, err, asked, f.executions)
		}
	}
}

func TestG004_UnknownTool(t *testing.T) {
	e := executor(t, tool.ModeFullAccess, nil, named("read"))
	result, err := e.Execute(context.Background(), call("missing"))
	if err != nil || !result.IsError() || result.CallID != "call-1" {
		t.Fatalf("result=%#v error=%v", result, err)
	}
}

func TestG005_CancellationBeforeExecution(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f := named("write")
	e := executor(t, tool.ModeDefault, func(context.Context, provider.ToolCall) (bool, error) {
		cancel()
		return true, nil
	}, f)
	_, err := e.Execute(ctx, call("write"))
	if !errors.Is(err, context.Canceled) || f.executions != 0 {
		t.Fatalf("error=%v executions=%d", err, f.executions)
	}
	f = named("read")
	_, err = executor(t, tool.ModeDefault, nil, f).Execute(ctx, call("read"))
	if !errors.Is(err, context.Canceled) || f.prepares != 0 || f.executions != 0 {
		t.Fatalf("error=%v prepares=%d executions=%d", err, f.prepares, f.executions)
	}
}

func TestG006_ApproverError(t *testing.T) {
	f := named("write")
	cause := errors.New("approval unavailable")
	e := executor(t, tool.ModeDefault, func(context.Context, provider.ToolCall) (bool, error) {
		return false, cause
	}, f)
	_, err := e.Execute(context.Background(), call("write"))
	if !errors.Is(err, cause) || f.executions != 0 {
		t.Fatalf("error=%v executions=%d", err, f.executions)
	}
}

func TestG007_InvalidConfiguration(t *testing.T) {
	r, err := tool.NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tool.NewExecutor(r, tool.Mode("typo"), nil); err == nil {
		t.Fatal("unknown permission mode must be rejected")
	}
	if _, err := tool.NewExecutor(nil, tool.ModeDefault, nil); err == nil {
		t.Fatal("nil registry must be rejected")
	}
}

func TestG008_CapabilityNotNameControlsPermission(t *testing.T) {
	f := named("read")
	f.capability = tool.CapabilityWrite
	e := executor(t, tool.ModeReadOnly, nil, f)
	result, err := e.Execute(context.Background(), call("read"))
	if err != nil || result.Status != tool.StatusDenied || result.Failure != tool.FailurePermission || f.executions != 0 {
		t.Fatalf("write capability masquerading as read: %v, %v", result, err)
	}
}
