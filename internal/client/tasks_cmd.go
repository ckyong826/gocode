package client

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/ckyong826/gocode/internal/agent"
	"github.com/ckyong826/gocode/internal/contextengine"
	"github.com/ckyong826/gocode/internal/provider"
	sessionstore "github.com/ckyong826/gocode/internal/session"
	"github.com/ckyong826/gocode/internal/session/journal"
	"github.com/ckyong826/gocode/internal/tool"
)

func sessionScope(sessionID string) journal.RecordScope {
	return journal.RecordScope{
		SessionID: sessionID,
		TaskID:    sessionID + "-session",
		AgentID:   sessionID + ":main",
	}
}

func formatResumeDiagnostics(r *contextengine.ResumeState) string {
	if r == nil {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "\nResume & task diagnostics:\n")
	fmt.Fprintf(&b, "  Tasks: %d (snapshot_rebuilt=%v) | Pending compaction schedules: %d\n",
		len(r.Tasks), r.SnapshotRebuilt, len(r.PendingSchedules))
	if r.Budget != nil {
		fmt.Fprintf(&b, "  Root budget: used=%d remaining=%d limit=%d unsettled=%d\n",
			r.Budget.Used, r.Budget.Remaining, r.Budget.Limit, r.Budget.UnsettledCount)
	}
	if len(r.Operations) > 0 {
		counts := make(map[contextengine.OperationClass]int)
		for _, op := range r.Operations {
			counts[op.Class]++
		}
		fmt.Fprintf(&b, "  Operations: total=%d completed=%d failed=%d cancelled=%d no_start=%d unknown_start=%d unknown_legacy=%d unknown_damaged=%d\n",
			len(r.Operations),
			counts[contextengine.ClassCompleted],
			counts[contextengine.ClassFailed],
			counts[contextengine.ClassCancelled],
			counts[contextengine.ClassNoStart],
			counts[contextengine.ClassUnknownStart],
			counts[contextengine.ClassUnknownLegacy],
			counts[contextengine.ClassUnknownDamaged],
		)
	}
	if len(r.ClosedStaleAuths) > 0 {
		fmt.Fprintf(&b, "  Closed stale authorizations: %d\n", len(r.ClosedStaleAuths))
	}
	if len(r.RequiresFreshApproval) > 0 {
		fmt.Fprintf(&b, "  Fresh approval required before retry: %s\n", strings.Join(r.RequiresFreshApproval, ", "))
	}
	if r.NeedsUserPause {
		fmt.Fprintf(&b, "  Paused for reconciliation:\n")
		for _, reason := range r.PauseReasons {
			fmt.Fprintf(&b, "    - %s\n", terminalText(reason))
		}
		fmt.Fprintf(&b, "  Note: %s\n", r.NoExactlyOnceNotice)
	}
	return b.String()
}

func loadSessionResumeDiagnostics(cfg config, p provider.Provider, s *sessionstore.Session) (*contextengine.ResumeState, error) {
	instructions, err := tool.LoadInstructions(cfg.home, cfg.cwd)
	if err != nil {
		return nil, err
	}
	path := agentJournalPath(s.Directory(), s.ID())
	j, err := journal.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer j.Close()
	a, err := newAgent(cfg, p, nil, agent.Limits{})
	if err != nil {
		return nil, err
	}
	scope := sessionScope(s.ID())
	return a.ResumeDiagnostics(agent.ConversationInput{
		SessionID:    scope.SessionID,
		TaskID:       scope.TaskID,
		AgentID:      scope.AgentID,
		Instructions: instructions,
		AgentJournal: j,
	}, nil)
}

func runTasksCommand(cfg config, p provider.Provider, s *sessionstore.Session, arg string) (string, error) {
	sub, rest, _ := strings.Cut(strings.TrimSpace(arg), " ")
	sub = strings.ToLower(strings.TrimSpace(sub))
	rest = strings.TrimSpace(rest)

	path := agentJournalPath(s.Directory(), s.ID())
	j, err := journal.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		j, err = journal.Create(path)
	}
	if err != nil {
		return "", err
	}
	defer j.Close()

	scope := sessionScope(s.ID())
	svc := contextengine.NewTaskService(j, scope)

	switch sub {
	case "", "list":
		instructions, err := tool.LoadInstructions(cfg.home, cfg.cwd)
		if err != nil {
			return "", err
		}
		a, err := newAgent(cfg, p, nil, agent.Limits{})
		if err != nil {
			return "", err
		}
		resume, err := a.ResumeDiagnostics(agent.ConversationInput{
			SessionID:    scope.SessionID,
			TaskID:       scope.TaskID,
			AgentID:      scope.AgentID,
			Instructions: instructions,
			AgentJournal: j,
		}, nil)
		if err != nil {
			return "", err
		}
		var b strings.Builder
		b.WriteString("\nPersistent tasks:\n")
		if len(resume.Tasks) == 0 {
			b.WriteString("  (none) — use /tasks create <objective> to create a persistent task.\n")
		}
		for _, t := range resume.Tasks {
			fmt.Fprintf(&b, "  - %s [%s/%s rev=%d gen=%d verify=%s unresolved_inputs=%d] %s\n",
				terminalText(t.ID), t.Mode, t.Status, t.Revision, t.Generation,
				nonEmptyText(t.Verification.Status, "pending"), len(t.UnresolvedInputIDs), terminalText(t.Objective))
		}
		b.WriteString(formatResumeDiagnostics(resume))
		return b.String(), nil

	case "create":
		if rest == "" {
			return "Usage: /tasks create <objective>", nil
		}
		created, err := svc.Create("", journal.TaskState{Objective: rest})
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("\nCreated persistent task %s (rev=%d): %s\n",
			terminalText(created.ID), created.Revision, terminalText(created.Objective)), nil

	case "show":
		if rest == "" {
			return "Usage: /tasks show <task-id>", nil
		}
		t, ok := svc.Read(rest)
		if !ok {
			return "", fmt.Errorf("task %q not found", rest)
		}
		var b strings.Builder
		fmt.Fprintf(&b, "\nTask %s:\n", terminalText(t.ID))
		fmt.Fprintf(&b, "  Mode: %s | Status: %s | Revision: %d | Generation: %d | InputRev: %d\n",
			t.Mode, t.Status, t.Revision, t.Generation, t.InputRevision)
		fmt.Fprintf(&b, "  Objective: %s\n", terminalText(t.Objective))
		fmt.Fprintf(&b, "  Verification: status=%s reviewed=%v task_rev=%d input_rev=%d\n",
			nonEmptyText(t.Verification.Status, "pending"), t.Verification.ModelReviewed,
			t.Verification.TaskRevision, t.Verification.InputRevision)
		fmt.Fprintf(&b, "  Original inputs: %d | Unresolved inputs: %d | Evidence refs: %d\n",
			len(t.OriginalMsgRefs), len(t.UnresolvedInputIDs), len(t.EvidenceRefs))
		if len(t.WorkItems) > 0 {
			b.WriteString("  Work items:\n")
			for _, wi := range t.WorkItems {
				fmt.Fprintf(&b, "    - [%s] %s: %s\n", wi.Status, terminalText(wi.ID), terminalText(wi.Title))
			}
		}
		if len(t.Conflicts) > 0 {
			b.WriteString("  Conflicts:\n")
			for _, c := range t.Conflicts {
				fmt.Fprintf(&b, "    - [resolved=%v] %s: %s\n", c.Resolved, terminalText(c.ID), terminalText(c.Summary))
			}
		}
		return b.String(), nil

	case "archive":
		if rest == "" {
			return "Usage: /tasks archive <task-id>", nil
		}
		archived, err := svc.Archive(rest)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("\nArchived task %s (rev=%d; %d unresolved input link(s) preserved).\n",
			terminalText(archived.ID), archived.Revision, len(archived.UnresolvedInputIDs)), nil

	case "reopen":
		if rest == "" {
			return "Usage: /tasks reopen <task-id>", nil
		}
		reopened, err := svc.Reopen(rest)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("\nReopened task %s (rev=%d, gen=%d; restored %d original input(s)).\n",
			terminalText(reopened.Task.ID), reopened.Task.Revision, reopened.Task.Generation, len(reopened.OriginalMessages)), nil

	case "close":
		id, reason, _ := strings.Cut(rest, " ")
		if id == "" {
			return "Usage: /tasks close <task-id> [reason]", nil
		}
		closed, err := svc.CloseByUser(id, strings.TrimSpace(reason))
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("\nClosed task %s (rev=%d; originals remain preserved in journal).\n",
			terminalText(closed.ID), closed.Revision), nil

	default:
		return "Usage: /tasks [list | create <objective> | show <id> | archive <id> | reopen <id> | close <id> [reason]]", nil
	}
}

func switchSessionModel(ctx context.Context, currentCfg config, currentProvider provider.Provider, nextCfg config, nextProvider provider.Provider, s *sessionstore.Session) (*contextengine.SwitchReport, error) {
	history := s.History()
	if len(history) == 0 {
		return nil, nil
	}
	instructions, err := tool.LoadInstructions(currentCfg.home, currentCfg.cwd)
	if err != nil {
		return nil, err
	}
	a, err := newAgent(currentCfg, currentProvider, nil, agent.Limits{})
	if err != nil {
		return nil, err
	}
	path := agentJournalPath(s.Directory(), s.ID())
	var j *journal.Journal
	if opened, openErr := journal.Open(path); openErr == nil {
		j = opened
		defer j.Close()
	} else if !errors.Is(openErr, os.ErrNotExist) {
		return nil, openErr
	}
	scope := sessionScope(s.ID())
	return a.ValidateModelSwitch(ctx, agent.ConversationInput{
		History:          history,
		SessionID:        scope.SessionID,
		SummaryTaskID:    scope.TaskID,
		TaskID:           scope.TaskID,
		AgentID:          scope.AgentID,
		Instructions:     instructions,
		MaxContextBytes:  currentCfg.contextBytes,
		MaxContextTokens: currentCfg.contextTokens,
		AgentJournal:     j,
	}, nextProvider, nextCfg.contextTokens)
}

func nonEmptyText(s, fallback string) string {
	if strings.TrimSpace(s) == "" {
		return fallback
	}
	return s
}
