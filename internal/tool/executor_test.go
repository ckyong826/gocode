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
		for _, name := range []string{"read", "write", "edit", "shell"} {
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
				allowed := name == "read" || mode != tool.ModeReadOnly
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

type outcomeTool struct {
	*fakeTool
	outcome tool.Outcome
}

func (f *outcomeTool) Prepare(tool.Arguments) (tool.Operation, error) {
	return func(context.Context) (tool.Outcome, error) {
		return f.outcome, nil
	}, nil
}

func TestG009_OperationOutcomeInvariants(t *testing.T) {
	zero, nonzero := 0, 7
	tests := []struct {
		name    string
		tool    string
		outcome tool.Outcome
		valid   bool
	}{
		{"read success", "read", tool.Outcome{Status: tool.StatusSucceeded}, true},
		{"shell success", "shell", tool.Outcome{Status: tool.StatusSucceeded, ExitCode: &zero}, true},
		{"shell exit", "shell", tool.Outcome{Status: tool.StatusFailed, Failure: tool.FailureExit, ExitCode: &nonzero}, true},
		{"shell launch failure", "shell", tool.Outcome{Status: tool.StatusFailed, Failure: tool.FailureLaunch}, true},
		{"shell timeout", "shell", tool.Outcome{Status: tool.StatusFailed, Failure: tool.FailureTimeout, ExitCode: &nonzero}, true},
		{"operation failure", "read", tool.Outcome{Status: tool.StatusFailed, Failure: tool.FailureOperation}, true},
		{"success with failure", "shell", tool.Outcome{Status: tool.StatusSucceeded, Failure: tool.FailureTimeout, ExitCode: &zero}, false},
		{"success with nonzero exit", "shell", tool.Outcome{Status: tool.StatusSucceeded, ExitCode: &nonzero}, false},
		{"shell success without exit", "shell", tool.Outcome{Status: tool.StatusSucceeded}, false},
		{"failure without reason", "read", tool.Outcome{Status: tool.StatusFailed}, false},
		{"unknown reason", "read", tool.Outcome{Status: tool.StatusFailed, Failure: "unknown"}, false},
		{"zero nonzero-exit", "shell", tool.Outcome{Status: tool.StatusFailed, Failure: tool.FailureExit, ExitCode: &zero}, false},
		{"missing nonzero-exit", "shell", tool.Outcome{Status: tool.StatusFailed, Failure: tool.FailureExit}, false},
		{"launch with exit", "shell", tool.Outcome{Status: tool.StatusFailed, Failure: tool.FailureLaunch, ExitCode: &nonzero}, false},
		{"read with exit", "read", tool.Outcome{Status: tool.StatusSucceeded, ExitCode: &zero}, false},
		{"read with shell failure", "read", tool.Outcome{Status: tool.StatusFailed, Failure: tool.FailureTimeout}, false},
		{"operation reports denial", "read", tool.Outcome{Status: tool.StatusDenied, Failure: tool.FailurePermission}, false},
		{"operation reports cancellation", "read", tool.Outcome{Status: tool.StatusCancelled, Failure: tool.FailureCancelled}, false},
		{"operation assigns call ID", "read", tool.Outcome{CallID: "other", Status: tool.StatusSucceeded}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := &outcomeTool{fakeTool: named(tt.tool), outcome: tt.outcome}
			got, err := executor(t, tool.ModeFullAccess, nil, f).Execute(context.Background(), call(tt.tool))
			if got.CallID != "call-1" {
				t.Fatalf("uncorrelated result: %#v", got)
			}
			if tt.valid {
				if err != nil || got.Status != tt.outcome.Status || got.Failure != tt.outcome.Failure || got.ModelResult().IsError != tt.outcome.IsError() {
					t.Fatalf("valid outcome rejected: %#v, %v", got, err)
				}
			} else if err == nil || got.Status != tool.StatusFailed || got.Failure != tool.FailureOperation || !got.ModelResult().IsError || got.ExitCode != nil {
				t.Fatalf("invalid outcome accepted: %#v, %v", got, err)
			}
		})
	}
}
