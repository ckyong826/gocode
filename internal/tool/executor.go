package tool

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/ckyong826/gocode/internal/provider"
)

type Mode string

const (
	ModeDefault    Mode = "default"
	ModeReadOnly   Mode = "read-only"
	ModeFullAccess Mode = "full-access"
)

// Approver is the client boundary. It sees the exact original tool call and
// must honor cancellation. A missing approver never grants approval.
type Approver func(context.Context, provider.ToolCall) (bool, error)

type decision uint8

const (
	deny decision = iota
	allow
	ask
)

// Executor is the mandatory tool execution boundary for the agent. Registered
// tools are trusted harness code; their Prepare methods must not execute the
// requested operation. One call is processed synchronously.
type Executor struct {
	registry *Registry
	mode     Mode
	approve  Approver
}

func NewExecutor(registry *Registry, mode Mode, approve Approver) (*Executor, error) {
	if registry == nil {
		return nil, errors.New("tool registry is required")
	}
	if mode == "" {
		mode = ModeDefault
	}
	switch mode {
	case ModeDefault, ModeReadOnly, ModeFullAccess:
	default:
		return nil, errors.New("invalid permission mode")
	}
	return &Executor{registry: registry, mode: mode, approve: approve}, nil
}

// The initial policy only recognizes the four trusted native capabilities.
// Unknown registered capabilities fail closed even in full-access mode.
func (e *Executor) decision(name string) decision {
	switch name {
	case "read":
		return allow
	case "write", "edit", "shell":
		switch e.mode {
		case ModeDefault:
			return ask
		case ModeFullAccess:
			return allow
		}
	}
	return deny
}

func (e *Executor) Definitions() []provider.ToolDefinition {
	return e.registry.Definitions()
}

// Execute returns correlated tool errors for model-correctable failures and
// permission denials. Cancellation and approval infrastructure failures are
// run errors. There is no retry or rollback. The agent must handle both.
func (e *Executor) Execute(ctx context.Context, call provider.ToolCall) (provider.ToolResult, error) {
	failure := func(message string) (provider.ToolResult, error) {
		return provider.ToolResult{CallID: call.ID, Content: message, IsError: true}, nil
	}
	if err := ctx.Err(); err != nil {
		return provider.ToolResult{}, err
	}
	if strings.TrimSpace(call.ID) == "" {
		return provider.ToolResult{}, errors.New("tool call ID is required")
	}
	t, ok := e.registry.Resolve(call.Name)
	if !ok {
		return failure("unknown tool")
	}
	args, err := decodeArguments(call.ArgumentsJSON)
	if err != nil {
		return failure(err.Error())
	}
	op, err := t.Prepare(args)
	if cancelled := ctx.Err(); cancelled != nil {
		return provider.ToolResult{}, cancelled
	}
	if err != nil {
		if errors.Is(err, ErrInvalidArguments) {
			return failure(err.Error())
		}
		return failure("tool preparation failed")
	}
	if op == nil {
		return provider.ToolResult{}, errors.New("tool returned no operation")
	}
	switch e.decision(call.Name) {
	case deny:
		return failure("permission denied")
	case ask:
		if e.approve == nil {
			return failure("permission denied: approval required")
		}
		approved, err := e.approve(ctx, call)
		if cancelled := ctx.Err(); cancelled != nil {
			return provider.ToolResult{}, cancelled
		}
		if err != nil {
			return provider.ToolResult{}, fmt.Errorf("tool approval: %w", err)
		}
		if !approved {
			return failure("permission denied")
		}
	}
	if err := ctx.Err(); err != nil {
		return provider.ToolResult{}, err
	}
	output, err := op(ctx)
	if cancelled := ctx.Err(); cancelled != nil {
		return provider.ToolResult{}, cancelled
	}
	if err != nil {
		var report reportedFailure
		if errors.As(err, &report) {
			return failure(report.Error())
		}
		return failure(err.Error())
	}
	return provider.ToolResult{CallID: call.ID, Content: output}, nil
}
