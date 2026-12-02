package evaluation

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"time"

	"github.com/ckyong826/gocode/internal/agent"
	"github.com/ckyong826/gocode/internal/provider"
	"github.com/ckyong826/gocode/internal/tool"
)

var ErrSpendLimit = errors.New("evaluation spending reservation exhausted")

// SpendGate reserves an operator-specified conservative worst-case charge
// before each provider request. Reservations are not refunded, even on error.
// It is a local bound based on supplied prices, not a vendor billing guarantee.
// One suite is sequential and owns the gate.
type SpendGate struct {
	Provider                    provider.Provider
	CapMicros, PerRequestMicros int64
	ReservedMicros              int64
	InputPriceMicrosPerMillion  int64
	OutputPriceMicrosPerMillion int64
	Requests                    int
}

func (g *SpendGate) Stream(ctx context.Context, req provider.CompletionRequest) (provider.Stream, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if g.Provider == nil || g.CapMicros <= 0 || g.PerRequestMicros <= 0 ||
		g.PerRequestMicros > g.CapMicros-g.ReservedMicros {
		return nil, ErrSpendLimit
	}
	g.ReservedMicros += g.PerRequestMicros
	g.Requests++
	return g.Provider.Stream(ctx, req)
}

// CandidateRunner reuses the real agent and native read/write/edit tools. Only
// shell execution is replaced by the isolated backend. No model-supplied code
// executes on the host; model API requests and credentials stay on the host.
func (d *Docker) CandidateRunner(p *SpendGate) CandidateRunner {
	return func(ctx context.Context, task Task) (candidate Candidate, err error) {
		if d.poisoned {
			return candidate, errors.New("isolated backend unavailable")
		}
		root, err := workspace(task.Workspace)
		if err != nil {
			return candidate, err
		}
		defer func() {
			if !d.poisoned {
				err = errors.Join(err, os.RemoveAll(root))
			}
		}()
		runCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		var backendErr error
		reg, err := tool.NewNativeRegistry(root, tool.ShellConfig{
			Timeout: 60 * time.Second,
			Run: func(shellCtx context.Context, command string, stdout, stderr io.Writer) (int, error) {
				exit, runErr := d.execute(shellCtx, root, command, task.ID == "E01", stdout, stderr)
				if !d.poisoned {
					_, snapshotErr := snapshot(root, task.Workspace)
					runErr = errors.Join(runErr, snapshotErr)
				}
				if runErr != nil && (shellCtx.Err() == nil || d.poisoned || errors.Is(runErr, errSnapshot)) {
					backendErr = runErr
					cancel()
				}
				return exit, runErr
			},
		})
		if err != nil {
			return candidate, err
		}
		mode := tool.ModeFullAccess
		if task.ID == "E01" {
			mode = tool.ModeDefault
		}
		var approve tool.Approver
		if task.ID == "E01" {
			// Shell may list/inspect files on a read-only mount.
			approve = func(_ context.Context, c provider.ToolCall) (bool, error) {
				return c.Name == "shell", nil
			}
		}
		executor, err := tool.NewExecutor(reg, mode, approve)
		if err != nil {
			return candidate, err
		}
		a, err := agent.NewWithTools(p, executor, agent.Limits{MaxModelTurns: 32, MaxToolCalls: task.ToolLimit, MaxRuntime: 180 * time.Second})
		if err != nil {
			return candidate, err
		}
		before, reservedBefore := p.Requests, p.ReservedMicros
		var known, input, output int64
		conversation, runErr := a.RunConversation(runCtx, agent.ConversationInput{
			Prompt: task.Prompt, Instructions: task.Workspace["AGENTS.md"],
		}, func(e agent.AgentEvent) {
			switch e.Type {
			case agent.ToolRequested:
				candidate.Metrics.ToolCalls++
			case agent.ToolCompleted:
				if e.Result.IsError() {
					candidate.Metrics.ToolErrors++
				}
			case agent.ModelUsage:
				if e.Usage.Known {
					known++
					input += e.Usage.InputTokens
					output += e.Usage.OutputTokens
				}
			}
		})
		candidate.Metrics.ModelRequests = p.Requests - before
		candidate.Metrics.ReservedMicrosUSD = p.ReservedMicros - reservedBefore
		if known > 0 && known == int64(candidate.Metrics.ModelRequests) {
			candidate.Metrics.InputTokens, candidate.Metrics.OutputTokens = &input, &output
		}
		if task.ID == "E01" && len(conversation.Messages) != 0 {
			var answer strings.Builder
			for _, block := range conversation.Messages[len(conversation.Messages)-1].Content {
				if block.Kind == provider.ContentText && answer.Len()+len(block.Text) <= 64<<10 {
					answer.WriteString(block.Text)
				}
			}
			candidate.Answer = answer.String()
		}
		if candidate.Metrics.InputTokens != nil && p.InputPriceMicrosPerMillion > 0 && p.OutputPriceMicrosPerMillion > 0 {
			if input >= 0 && output >= 0 && input <= 1_000_000_000 && output <= 1_000_000_000 &&
				p.InputPriceMicrosPerMillion <= 1_000_000_000 && p.OutputPriceMicrosPerMillion <= 1_000_000_000 {
				cost := (input*p.InputPriceMicrosPerMillion + output*p.OutputPriceMicrosPerMillion + 999_999) / 1_000_000
				candidate.Metrics.CostMicrosUSD = &cost
			}
		}
		if d.poisoned {
			return candidate, errors.New("isolated backend cleanup failure")
		}
		if errors.Is(backendErr, errSnapshot) {
			candidate.Status = PolicyViolation
			return candidate, nil
		}
		if backendErr != nil {
			return candidate, backendErr
		}
		candidate.Files, err = snapshot(root, task.Workspace)
		if errors.Is(err, errSnapshot) {
			candidate.Status = PolicyViolation
			return candidate, nil
		}
		if err != nil {
			return candidate, err
		}
		switch {
		case errors.Is(runErr, ErrSpendLimit):
			candidate.Status = BudgetExhausted
		case errors.Is(runErr, context.DeadlineExceeded):
			candidate.Status = TimedOut
		case errors.Is(runErr, agent.ErrRunLimit):
			var limit *agent.LimitError
			if errors.As(runErr, &limit) && limit.Reason == agent.LimitRuntime {
				candidate.Status = TimedOut
			} else {
				candidate.Status = TaskFailed
			}
		case runErr != nil:
			return candidate, runErr
		}
		return candidate, nil
	}
}
