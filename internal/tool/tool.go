// Package tool defines the native tool contract and registration boundary.
package tool

import (
	"context"

	"github.com/ckyong826/gocode/internal/provider"
)

// Operation is a prepared tool action. Only the execution pipeline may invoke
// it, after permission approval and a fresh cancellation check.
type Operation func(ctx context.Context) (string, error)

// Tool is a trusted implementation registered by the harness, not the model.
// Prepare validates the arguments and binds them to an operation. It must not
// perform the requested side effect. Authorization belongs to the execution
// pipeline, not to Prepare or the registry. Native filesystem actions must
// enforce workspace boundaries at execution time as well.
type Tool interface {
	Definition() provider.ToolDefinition
	Prepare(argumentsJSON string) (Operation, error)
}
