// Package tool defines the native tool contract and registration boundary.
package tool

import (
	"context"

	"github.com/ckyong826/gocode/internal/provider"
)

// Operation is a prepared tool action. Only the execution pipeline may invoke
// it, after permission approval and a fresh cancellation check.
type Operation func(ctx context.Context) (Outcome, error)

// Tool is a trusted implementation registered by the harness, not the model.
// Prepare validates the arguments and binds them to an operation. It must not
// perform the requested side effect. Authorization belongs to the execution
// pipeline, not to Prepare or the registry. Native filesystem actions must
// enforce workspace boundaries at execution time as well.
type Tool interface {
	Definition() provider.ToolDefinition
	Capability() Capability
	Prepare(args Arguments) (Operation, error)
}

// Capability is trusted registration metadata, never supplied by the model.
type Capability uint8

const (
	CapabilityUnknown Capability = iota
	CapabilityRead
	CapabilityWrite
	CapabilityShell
)

type Status string

const (
	StatusSucceeded Status = "succeeded"
	StatusFailed    Status = "failed"
	StatusDenied    Status = "denied"
	StatusCancelled Status = "cancelled"
)

type Failure string

const (
	FailureUnknownTool Failure = "unknown_tool"
	FailureArguments   Failure = "invalid_arguments"
	FailurePreparation Failure = "preparation_failed"
	FailurePermission  Failure = "permission_denied"
	FailureGuidance    Failure = "guidance_changed"
	FailureOperation   Failure = "operation_failed"
	FailureLaunch      Failure = "launch_failed"
	FailureExit        Failure = "nonzero_exit"
	FailureTimeout     Failure = "timeout"
	FailureIO          Failure = "io_failure"
	FailureCancelled   Failure = "cancelled"
	FailureApproval    Failure = "approval_failed"
)

// Outcome is the authoritative execution result. Content is model-facing and
// may contain secrets. Only status, failure and exit code are diagnostic metadata.
type Outcome struct {
	CallID   string
	Content  string
	Status   Status
	Failure  Failure
	ExitCode *int
	// RejectedBeforeReplace is set by the executor only when a native file
	// operation failed before reaching the final replacement guard.
	RejectedBeforeReplace bool
}

// Operations report execution only. The executor owns authorization,
// cancellation, call correlation and contract-failure outcomes.
func (o Outcome) validOperationResult(capability Capability) bool {
	if o.CallID != "" || o.RejectedBeforeReplace || (capability != CapabilityShell && o.ExitCode != nil) {
		return false
	}
	switch o.Status {
	case StatusSucceeded:
		return o.Failure == "" && (o.ExitCode == nil || *o.ExitCode == 0) &&
			(capability != CapabilityShell || o.ExitCode != nil)
	case StatusFailed:
		switch o.Failure {
		case FailureOperation:
			return true
		case FailureLaunch:
			return capability == CapabilityShell && o.ExitCode == nil
		case FailureExit:
			return capability == CapabilityShell && o.ExitCode != nil && *o.ExitCode != 0
		case FailureTimeout, FailureIO:
			return capability == CapabilityShell
		}
	}
	return false
}

func (o Outcome) IsError() bool { return o.Status != StatusSucceeded }

func (o Outcome) ModelResult() provider.ToolResult {
	return provider.ToolResult{CallID: o.CallID, Content: o.Content, IsError: o.IsError()}
}

func success(content string) Outcome {
	return Outcome{Status: StatusSucceeded, Content: content}
}
