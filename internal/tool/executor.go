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

type DenialReason string

func (r DenialReason) Error() string { return "permission denied: " + string(r) }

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

// Only recognized trusted capabilities are allowed; the default is deny.
func (e *Executor) decision(capability Capability) decision {
	switch capability {
	case CapabilityRead:
		return allow
	case CapabilityWrite, CapabilityShell:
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

// IsReadOnly reports whether name resolves to a read-only tool that requires no
// interactive approval in the executor's current mode.
func (e *Executor) IsReadOnly(name string) bool {
	entry, ok := e.registry.resolve(name)
	return ok && entry.capability == CapabilityRead && e.decision(entry.capability) == allow
}

// Execute returns correlated tool errors for model-correctable failures and
// permission denials. Cancellation and approval infrastructure failures are
// run errors. There is no retry or rollback. The agent must handle both.
func (e *Executor) Execute(ctx context.Context, call provider.ToolCall) (Outcome, error) {
	return e.ExecuteWithOutput(ctx, call, nil)
}

// OutputDelta is bounded, transient tool output, not an execution outcome.
type OutputDelta struct {
	CallID string
	Stream string
	Text   string
}

type outputSinkKey struct{}

// ExecuteWithOutput uses the same authorization and execution pipeline.
// The sink is serialized and must honor its supplied cancellation context.
func (e *Executor) ExecuteWithOutput(ctx context.Context, call provider.ToolCall, sink func(context.Context, OutputDelta)) (Outcome, error) {
	failure := func(status Status, kind Failure, message string) (Outcome, error) {
		return Outcome{CallID: call.ID, Status: status, Failure: kind, Content: message}, nil
	}
	cancelled := func(err error) (Outcome, error) {
		return Outcome{CallID: call.ID, Status: StatusCancelled, Failure: FailureCancelled}, err
	}
	if err := ctx.Err(); err != nil {
		return cancelled(err)
	}
	if strings.TrimSpace(call.ID) == "" {
		return Outcome{}, errors.New("tool call ID is required")
	}
	entry, ok := e.registry.resolve(call.Name)
	if !ok {
		return failure(StatusFailed, FailureUnknownTool, "unknown tool")
	}
	args, err := decodeArguments(call.ArgumentsJSON)
	if err != nil {
		return failure(StatusFailed, FailureArguments, err.Error())
	}
	op, err := entry.tool.Prepare(args)
	if err := ctx.Err(); err != nil {
		return cancelled(err)
	}
	if err != nil {
		if errors.Is(err, ErrInvalidArguments) {
			return failure(StatusFailed, FailureArguments, err.Error())
		}
		return failure(StatusFailed, FailurePreparation, "tool preparation failed")
	}
	if op == nil {
		return Outcome{CallID: call.ID, Status: StatusFailed, Failure: FailurePreparation}, errors.New("tool returned no operation")
	}
	switch e.decision(entry.capability) {
	case deny:
		return failure(StatusDenied, FailurePermission, "permission denied")
	case ask:
		if e.approve == nil {
			return failure(StatusDenied, FailurePermission, "permission denied: approval required")
		}
		approved, err := e.approve(ctx, call)
		if err := ctx.Err(); err != nil {
			return cancelled(err)
		}
		if reason, ok := err.(DenialReason); !approved && ok {
			return failure(StatusDenied, FailurePermission, reason.Error())
		}
		if err != nil {
			return Outcome{CallID: call.ID, Status: StatusFailed, Failure: FailureApproval}, fmt.Errorf("tool approval: %w", err)
		}
		if !approved {
			return failure(StatusDenied, FailurePermission, "permission denied")
		}
	}
	if err := ctx.Err(); err != nil {
		return cancelled(err)
	}
	if sink != nil {
		ctx = context.WithValue(ctx, outputSinkKey{}, func(outputCtx context.Context, stream, text string) {
			sink(outputCtx, OutputDelta{CallID: call.ID, Stream: stream, Text: text})
		})
	}
	outcome, err := op(ctx)
	if err := ctx.Err(); err != nil {
		// The operation may already have had side effects. Cancellation is not rollback.
		outcome.CallID, outcome.Status, outcome.Failure = call.ID, StatusCancelled, FailureCancelled
		return outcome, err
	}
	if err != nil {
		return failure(StatusFailed, FailureOperation, err.Error())
	}
	if !outcome.validOperationResult(entry.capability) {
		return Outcome{CallID: call.ID, Status: StatusFailed, Failure: FailureOperation}, errors.New("tool returned invalid outcome")
	}
	outcome.CallID = call.ID
	return outcome, nil
}
