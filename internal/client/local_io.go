package client

import (
	"context"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/ckyong826/gocode/internal/provider"
	sessionstore "github.com/ckyong826/gocode/internal/session"
)

type localIOKind uint8

const (
	ioPrepare localIOKind = iota
	ioSave
	ioSwitch
	ioList
	ioRename
	ioConfigure
	ioCompact
	ioContext
	ioTasks
)

// The task has exclusive session ownership until done closes. The update loop
// never reads mutable session state during that interval. No task mutates UI.
type localIO struct {
	kind   localIOKind
	done   chan struct{}
	cancel context.CancelFunc
	result localIOResult
}

type localIOResult struct {
	run           *runHandle
	cfg           *config
	provider      provider.Provider
	session       *sessionstore.Session
	sessions      []sessionstore.Summary
	prompt        string
	runResult     runResult
	contextBytes  int
	contextTokens int
	contextLimit  int
	info          string
	err           error
	fatal         bool
}

type localIOFinished struct{ task *localIO }

func (m *terminalModel) startIO(kind localIOKind, work func(context.Context) localIOResult) tea.Cmd {
	ctx, cancel := context.WithCancel(m.ctx)
	task := &localIO{kind: kind, done: make(chan struct{}), cancel: cancel}
	m.io = task
	go func() {
		defer close(task.done)
		task.result = work(ctx)
	}()
	return func() tea.Msg {
		<-task.done
		return localIOFinished{task: task}
	}
}

func (m *terminalModel) finishIO(task *localIO) tea.Cmd {
	result := task.result
	m.io = nil
	if task.kind != ioPrepare || result.run == nil {
		task.cancel()
	}
	switch task.kind {
	case ioPrepare:
		if result.run != nil {
			run := result.run
			// Keep the preparation context alive for the worker; release it
			// when cancellation or normal completion returns ownership.
			cancelRun := run.cancel
			run.cancel = func() {
				cancelRun()
				task.cancel()
			}
			m.run = run
			m.clearApproval()
			m.appendEntry(entryUser, result.prompt)
			m.activity = "Connecting"
			if m.cancelling || m.quitting {
				run.Cancel()
				m.activity = "Cancelling"
			}
			return tea.Batch(receiveEvent(run), tickSpinner(run))
		}
	case ioSave:
		m.run.Cancel()
		m.run = nil
		m.clearApproval()
		m.contextBytes, m.usage = result.contextBytes, m.session.Usage()
		m.transcript.interruptTools()
		m.appendLog("[" + string(result.runResult.Status) + "]")
		if result.err != nil {
			m.appendLog("Alt+↑ recalls the prompt. Review any tool changes before retrying.")
		}
	case ioRename:
		if result.err == nil {
			m.appendLog("Session renamed")
		}
	case ioList:
		if !m.cancelling && !m.quitting && result.err == nil {
			m.picker = &sessionPicker{sessions: result.sessions}
		}
	case ioConfigure:
		if result.cfg != nil {
			m.cfg, m.p = *result.cfg, result.provider
			if result.session != nil {
				m.session = result.session
				m.restoreView()
			}
			m.contextBytes = result.contextBytes
			m.appendLog("Configuration updated. Environment overrides apply on the next launch. No connection test was made.")
		}
	case ioSwitch:
		if result.session != nil {
			m.session = result.session
			m.restoreView()
			m.contextBytes = result.contextBytes
			if result.info != "" {
				m.appendLog(result.info)
			}
		}
	case ioCompact, ioContext, ioTasks:
		if result.contextBytes > 0 {
			m.contextBytes = result.contextBytes
		}
		if result.contextLimit > 0 {
			m.contextTokens, m.contextLimit = result.contextTokens, result.contextLimit
		}
		if result.info != "" {
			m.appendLog(result.info)
		}
	}
	if result.err != nil {
		m.appendLog(result.err.Error())
	}
	m.activity = ""
	m.cancelling = false
	if result.fatal {
		m.err = result.err
		return tea.Quit
	}
	if m.quitting {
		return tea.Quit
	}
	return nil
}
