package evaluation

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"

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

func (g *SpendGate) reserve(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if g.Provider == nil || g.CapMicros <= 0 || g.PerRequestMicros <= 0 ||
		g.PerRequestMicros > g.CapMicros-g.ReservedMicros {
		return ErrSpendLimit
	}
	g.ReservedMicros += g.PerRequestMicros
	g.Requests++
	return nil
}

func (g *SpendGate) Stream(ctx context.Context, req provider.CompletionRequest) (provider.Stream, error) {
	if err := g.reserve(ctx); err != nil {
		return nil, err
	}
	return g.Provider.Stream(ctx, req)
}

// Preserve the underlying adapter's exact preparation and model capabilities.
// The spending reservation happens only at dispatch, not diagnostic preflight.
func (g *SpendGate) Capabilities() provider.Capabilities {
	if p, ok := g.Provider.(provider.CapabilityProvider); ok {
		caps := p.Capabilities()
		// This wrapper does not expose a separately reserved remote counter.
		caps.CanCount = false
		return caps
	}
	return provider.Capabilities{}
}

type spendPrepared struct {
	gate  *SpendGate
	bytes int
	inner provider.Prepared
	send  func(context.Context) (provider.Stream, error)
	sent  bool
}

func (p *spendPrepared) WireBytes() int { return p.bytes }
func (p *spendPrepared) AddedInputBytes(previous provider.Prepared) (int, bool) {
	old, ok := previous.(*spendPrepared)
	if !ok || old.gate != p.gate {
		return 0, false
	}
	if current, ok := p.inner.(provider.AppendOnlyPrepared); ok && old.inner != nil {
		return current.AddedInputBytes(old.inner)
	}
	return 0, false
}
func (p *spendPrepared) Send(ctx context.Context) (provider.Stream, error) {
	if p.sent {
		return nil, errors.New("prepared evaluation request already dispatched")
	}
	p.sent = true
	if err := p.gate.reserve(ctx); err != nil {
		return nil, err
	}
	return p.send(ctx)
}

func (g *SpendGate) Prepare(req provider.CompletionRequest) (provider.Prepared, error) {
	if g.Provider == nil {
		return nil, ErrSpendLimit
	}
	if p, ok := g.Provider.(provider.PreparingProvider); ok {
		prepared, err := p.Prepare(req)
		if err != nil {
			return nil, err
		}
		if prepared == nil {
			return nil, errors.New("evaluation adapter returned no prepared request")
		}
		return &spendPrepared{gate: g, bytes: prepared.WireBytes(), inner: prepared, send: prepared.Send}, nil
	}
	// Legacy scripted adapters have no wire format; freeze a normalized copy.
	data, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	var frozen provider.CompletionRequest
	if err := json.Unmarshal(data, &frozen); err != nil {
		return nil, err
	}
	p := g.Provider
	return &spendPrepared{gate: g, bytes: len(data), send: func(ctx context.Context) (provider.Stream, error) {
		return p.Stream(ctx, frozen)
	}}, nil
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
			Timeout: ShellTimeout,
			Run: func(shellCtx context.Context, command string, stdout, stderr io.Writer) (int, error) {
				exit, runErr := d.execute(shellCtx, root, command, task.ReadOnly, stdout, stderr)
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
		if task.ReadOnly {
			mode = tool.ModeDefault
		}
		var approve tool.Approver
		if task.ReadOnly {
			// Shell may list/inspect files on a read-only mount.
			approve = func(_ context.Context, c provider.ToolCall) (bool, error) {
				return c.Name == "shell", nil
			}
		}
		executor, err := tool.NewExecutor(reg, mode, approve)
		if err != nil {
			return candidate, err
		}
		a, err := agent.NewWithTools(p, executor, agent.Limits{MaxModelTurns: ModelTurnLimit, MaxToolCalls: task.ToolLimit, MaxRuntime: task.Runtime})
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
		if task.ReadOnly && len(conversation.Messages) != 0 {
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
