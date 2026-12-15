package client

import (
	"context"
	"time"

	sessionstore "github.com/ckyong826/gocode/internal/session"
)

// The client owns presentation and sequencing; the session package owns
// durable history, locking and filesystem operations.
type session = sessionstore.Session

type sessionSummary struct {
	id, preview string
	modified    time.Time
}

func createSession(dir, root string) (*session, error) {
	return sessionstore.Create(dir, root)
}

func resumeSession(dir, root, id string) (*session, error) {
	return sessionstore.Resume(dir, root, id)
}

func listSessions(ctx context.Context, dir, root string) ([]sessionSummary, error) {
	summaries, err := sessionstore.List(ctx, dir, root, terminalText)
	if err != nil {
		return nil, err
	}
	var result []sessionSummary
	for _, s := range summaries {
		result = append(result, sessionSummary{id: s.ID, preview: s.Preview, modified: s.Modified})
	}
	return result, nil
}

func latestSession(dir, root string) (string, error) {
	return sessionstore.Latest(dir, root)
}

func saveSessionName(dir, id, name string) error {
	return sessionstore.SaveName(dir, id, name)
}

func validSessionID(id string) bool {
	return sessionstore.ValidID(id)
}
