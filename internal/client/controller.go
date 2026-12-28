package client

import (
	"context"
	"sync/atomic"

	"github.com/ckyong826/gocode/internal/agent"
	"github.com/ckyong826/gocode/internal/provider"
	"github.com/ckyong826/gocode/internal/tool"
)

const eventQueueCapacity = 16

// One worker owns the agent for this run. The client owns consumption and
// cancellation. Events are bounded and lossless while the run is active;
// cancellation can drop undelivered events. The terminal result is separate
// from the event queue, so a cancelled worker can exit even if nobody drains it.
type runHandle struct {
	events        chan clientEvent
	done          chan struct{}
	cancel        context.CancelFunc
	result        runResult // written once, before closing done
	finishJournal func(agent.EventType, error) error
}

type clientEvent struct {
	agent    agent.AgentEvent
	approval *approvalRequest
}

type runResult struct {
	Status       agent.EventType
	Err          error
	Conversation agent.ConversationResult
}

type approvalRequest struct {
	Call     provider.ToolCall
	guidance string
	ctx      context.Context
	reason   string
	reply    chan bool
	answered atomic.Bool
}

// Respond queues at most one decision for this exact request. It never blocks
// the UI. An accepted response does not guarantee execution: the executor
// checks cancellation again before performing the side effect.
func (r *approvalRequest) Respond(allow bool) bool {
	if r.ctx.Err() != nil || !r.answered.CompareAndSwap(false, true) {
		return false
	}
	select {
	case <-r.ctx.Done():
		return false
	case r.reply <- allow:
		return true
	}
}

func startRun(ctx context.Context, cfg config, p provider.Provider, interactive bool) (*runHandle, error) {
	return startRunWithLimits(ctx, cfg, p, interactive, agent.Limits{})
}

func startRunWithLimits(ctx context.Context, cfg config, p provider.Provider, interactive bool, limits agent.Limits) (*runHandle, error) {
	runCtx, cancel := context.WithCancel(ctx)
	run := &runHandle{
		events: make(chan clientEvent, eventQueueCapacity),
		done:   make(chan struct{}),
		cancel: cancel,
	}
	var approve tool.Approver
	if interactive {
		approve = run.approve
	}
	a, err := newAgent(cfg, p, approve, limits)
	if err != nil {
		cancel()
		return nil, err
	}

	go func() {
		defer close(run.done)
		defer close(run.events)
		defer cancel()
		run.result.Conversation, run.result.Err = a.RunConversationWithEvents(runCtx, agent.ConversationInput{
			History: cfg.history, SessionID: cfg.sessionID, Instructions: cfg.instructions, Prompt: cfg.prompt, MaxContextBytes: cfg.contextBytes, MaxContextTokens: cfg.contextTokens,
			TaskID: cfg.taskID, AgentID: cfg.agentID, BudgetJournal: cfg.budgetJournal, AgentJournal: cfg.agentJournal,
			SummaryTaskID: cfg.sessionID + "-session",
		}, func(eventCtx context.Context, e agent.AgentEvent) {
			switch e.Type {
			case agent.RunCompleted, agent.RunFailed, agent.RunCancelled, agent.RunLimitReached:
				run.result.Status = e.Type
			default:
				run.send(eventCtx, clientEvent{agent: e})
			}
		})
	}()
	return run, nil
}

func (r *runHandle) send(ctx context.Context, e clientEvent) bool {
	if ctx.Err() != nil {
		return false
	}
	select {
	case <-ctx.Done():
		return false
	case r.events <- e:
		return true
	}
}

func (r *runHandle) approve(ctx context.Context, call provider.ToolCall) (bool, error) {
	requestCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	request := &approvalRequest{Call: call, guidance: tool.ApprovalScope(ctx), ctx: requestCtx, reply: make(chan bool, 1)}
	if !r.send(requestCtx, clientEvent{approval: request}) {
		return false, requestCtx.Err()
	}
	select {
	case <-requestCtx.Done():
		return false, requestCtx.Err()
	case allow := <-request.reply:
		if !allow && request.reason != "" {
			return false, tool.DenialReason(request.reason)
		}
		return allow, requestCtx.Err()
	}
}

func (r *runHandle) Cancel() { r.cancel() }

// Wait can be repeated. Clients must consume events or cancel before waiting,
// otherwise bounded backpressure can intentionally block the active worker.
func (r *runHandle) Wait() runResult {
	<-r.done
	return r.result
}
