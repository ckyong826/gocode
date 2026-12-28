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
type approvalScopeKey struct{}
type forceApprovalKey struct{}

// WithFreshApprovalRequired marks ctx so write/shell retries after uncertain
// effects require explicit fresh approval even when running in ModeFullAccess.
func WithFreshApprovalRequired(ctx context.Context) context.Context {
	return context.WithValue(ctx, forceApprovalKey{}, true)
}

// ApprovalScope is a version identity, not an authorization decision.
func ApprovalScope(ctx context.Context) string {
	value, _ := ctx.Value(approvalScopeKey{}).(string)
	return value
}

// ExecuteWithOutput uses the same authorization and execution pipeline.
// The sink is serialized and must honor its supplied cancellation context.
func (e *Executor) ExecuteWithOutput(ctx context.Context, call provider.ToolCall, sink func(context.Context, OutputDelta)) (Outcome, error) {
	return e.ExecuteScoped(ctx, call, sink, e.NewScope())
}

// ExecuteScoped is the same permission pipeline with run-local guidance state.
// The caller advances the observed state only after the next model response.
func (e *Executor) ExecuteScoped(ctx context.Context, call provider.ToolCall, sink func(context.Context, OutputDelta), scope *Scope) (Outcome, error) {
	return e.ExecuteScopedWithMutationJournal(ctx, call, sink, scope, nil)
}

// MutationJournalHooks persist authorized side-effecting tool actions.
type MutationJournalHooks struct {
	WithOrderLock func(func() error) error
	Intent        func(target string) error
	Start         func(target string) error
}

func (e *Executor) ExecuteScopedWithMutationJournal(ctx context.Context, call provider.ToolCall, sink func(context.Context, OutputDelta), scope *Scope, hooks *MutationJournalHooks) (Outcome, error) {
	if scope == nil || scope.owner != e {
		return Outcome{}, errors.New("invalid instruction scope owner")
	}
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
	permission := e.decision(entry.capability)
	if force, _ := ctx.Value(forceApprovalKey{}).(bool); force && permission == allow &&
		(entry.capability == CapabilityWrite || entry.capability == CapabilityShell) {
		permission = ask
	}
	if permission == deny {
		return failure(StatusDenied, FailurePermission, "permission denied")
	}
	// Preserve safe no-approver denial even if guidance is present.
	if permission == ask && e.approve == nil {
		return failure(StatusDenied, FailurePermission, "permission denied: approval required")
	}
	guidance, err := scope.inspect(ctx, call.Name, entry.capability, args)
	if err != nil {
		if ctx.Err() != nil {
			return cancelled(ctx.Err())
		}
		if errors.Is(err, errWorkspace) {
			return failure(StatusFailed, FailureOperation, errWorkspace.Error())
		}
		return failure(StatusFailed, FailureGuidance, "applicable AGENTS.md unavailable; operation deferred")
	}
	if message, changed := scope.deferIfUnseen(guidance); changed {
		return failure(StatusFailed, FailureGuidance, message)
	}
	var precondition mutationSnapshot
	nativeMutation := e.registry.workspace != nil && entry.capability == CapabilityWrite &&
		(call.Name == "write" || call.Name == "edit")
	checkTarget := permission == ask || (hooks != nil && nativeMutation)
	if checkTarget {
		precondition, err = e.mutationPrecondition(ctx, call.Name, args)
		if err != nil {
			if ctx.Err() != nil {
				return cancelled(ctx.Err())
			}
			return failure(StatusFailed, FailureOperation, "cannot verify mutation precondition")
		}
	}
	switch permission {
	case ask:
		approvalCtx := context.WithValue(ctx, approvalScopeKey{}, guidance.version+":"+precondition.fingerprint)
		approved, err := e.approve(approvalCtx, call)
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
	journalled := hooks != nil && (entry.capability == CapabilityWrite || entry.capability == CapabilityShell)
	var target string
	if journalled {
		if hooks.Intent == nil || hooks.Start == nil {
			return Outcome{}, errors.New("mutation journal requires both intent and start hooks")
		}
		if nativeMutation {
			target, err = pathArg(args)
			if err != nil {
				return failure(StatusFailed, FailureArguments, err.Error())
			}
		}
		if err := hooks.Intent(target); err != nil {
			return Outcome{}, err
		}
		if err := ctx.Err(); err != nil {
			return cancelled(err)
		}
	}
	checkAuthorization := func() (Outcome, error) {
		// Re-resolve all applicable sources, including previously absent ones,
		// immediately after approval and before the operation can have effects.
		latest, err := scope.inspect(ctx, call.Name, entry.capability, args)
		if err != nil {
			if ctx.Err() != nil {
				return cancelled(ctx.Err())
			}
			return failure(StatusFailed, FailureGuidance, "applicable AGENTS.md unavailable after approval; operation deferred")
		}
		if message, changed := scope.deferIfUnseen(latest); changed {
			return failure(StatusFailed, FailureGuidance, message)
		}
		if latest.version != guidance.version || latest.key != guidance.key {
			return failure(StatusFailed, FailureGuidance, "applicable guidance changed during approval; obtain fresh authorization")
		}
		if checkTarget {
			current, err := e.mutationPrecondition(ctx, call.Name, args)
			if err != nil || !current.matches(precondition) {
				if ctx.Err() != nil {
					return cancelled(ctx.Err())
				}
				return failure(StatusFailed, FailureGuidance, "mutation target changed during approval; obtain fresh authorization")
			}
		}
		return Outcome{}, nil
	}
	if permission == ask && !journalled {
		if outcome, err := checkAuthorization(); err != nil || outcome.Status != "" {
			return outcome, err
		}
	}
	// Keep the checked authority attached to native mutation until its
	// final replacement boundary. This is not a filesystem transaction.
	replacementAuthorized := false
	if nativeMutation {
		ctx = context.WithValue(ctx, mutationCommitKey{}, func(commitCtx context.Context) error {
			fresh, err := scope.inspect(commitCtx, call.Name, entry.capability, args)
			if err != nil {
				return &staleGuidanceError{message: "applicable guidance unavailable before mutation"}
			}
			if message, changed := scope.deferIfUnseen(fresh); changed {
				return &staleGuidanceError{message: message}
			}
			if fresh.key != guidance.key || fresh.version != guidance.version {
				return &staleGuidanceError{message: "applicable guidance changed before mutation; obtain fresh authorization"}
			}
			if checkTarget {
				current, err := e.mutationPrecondition(commitCtx, call.Name, args)
				if err != nil || !current.matches(precondition) {
					return &staleGuidanceError{message: "mutation target changed before replacement; obtain fresh authorization"}
				}
			}
			if err := commitCtx.Err(); err != nil {
				return err
			}
			replacementAuthorized = true
			return nil
		})
	}
	// Stream provisional output for display. The final correlated result is
	// still withheld until the agent persists the outcome.
	if sink != nil {
		ctx = context.WithValue(ctx, outputSinkKey{}, func(outputCtx context.Context, stream, text string) {
			sink(outputCtx, OutputDelta{CallID: call.ID, Stream: stream, Text: text})
		})
	}
	if journalled {
		var authOutcome Outcome
		var authErr error
		startAction := func() error {
			if err := ctx.Err(); err != nil {
				authOutcome, authErr = cancelled(err)
				return nil
			}
			authOutcome, authErr = checkAuthorization()
			if authErr != nil || authOutcome.Status != "" {
				return nil
			}
			return hooks.Start(target)
		}
		var startErr error
		if hooks.WithOrderLock != nil {
			startErr = hooks.WithOrderLock(startAction)
		} else {
			startErr = startAction()
		}
		if startErr != nil {
			return Outcome{}, startErr
		}
		if authErr != nil || authOutcome.Status != "" {
			return authOutcome, authErr
		}
		if err := ctx.Err(); err != nil {
			return cancelled(err)
		}
	}
	outcome, err := op(ctx)
	if err := ctx.Err(); err != nil {
		// The operation may already have had side effects. Cancellation is not rollback.
		outcome.CallID, outcome.Status, outcome.Failure = call.ID, StatusCancelled, FailureCancelled
		return outcome, err
	}
	if err != nil {
		var stale *staleGuidanceError
		if errors.As(err, &stale) {
			return failure(StatusFailed, FailureGuidance, stale.Error())
		}
		out, opErr := failure(StatusFailed, FailureOperation, err.Error())
		out.RejectedBeforeReplace = nativeMutation && !replacementAuthorized
		return out, opErr
	}
	if !outcome.validOperationResult(entry.capability) {
		return Outcome{CallID: call.ID, Status: StatusFailed, Failure: FailureOperation}, errors.New("tool returned invalid outcome")
	}
	outcome.CallID = call.ID
	return outcome, nil
}
