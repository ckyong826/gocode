package journal

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"

	"github.com/ckyong826/gocode/internal/protocol"
	"github.com/ckyong826/gocode/internal/provider"
	"github.com/ckyong826/gocode/internal/session"
)

const migrationMapVersion = 1

type migrationMap struct {
	Version     int    `json:"version"`
	SourceV1ID  string `json:"source_v1_id"`
	V2SessionID string `json:"v2_session_id"`
	AgentID     string `json:"agent_id"`
	Interrupted bool   `json:"interrupted"`
}

// MigrationResult reports the validated v2 destination published for a legacy
// v1 session. The original v1 file is never modified and remains usable.
type MigrationResult struct {
	SourceV1ID     string
	V2SessionID    string
	AgentID        string
	RecordsWritten int
	Interrupted    bool
	AlreadyMapped  bool
}

// MigrateV1ToV2 copies a legacy v1 session into a separate v2 journal under
// owner-aware locking, using deterministic IDs so retries are idempotent.
// Unknown mapping versions fail closed, and legacy interrupted turns are
// recorded as uncertain recovery facts.
func MigrateV1ToV2(v1Dir, v2Dir, workspaceRoot, v1SessionID string, limits Limits) (*MigrationResult, error) {
	if !session.ValidID(v1SessionID) {
		return nil, errors.New("invalid legacy v1 session ID")
	}
	if limits == (Limits{}) {
		limits = DefaultLimits()
	}
	if err := limits.Validate(); err != nil {
		return nil, err
	}
	if err := ensurePrivateDir(v2Dir); err != nil {
		return nil, err
	}

	mapPath := filepath.Join(v2Dir, v1SessionID+".v2map")
	if existing, ok, err := readMigrationMap(mapPath); err != nil {
		return nil, err
	} else if ok {
		// Validate the published target before returning an idempotent hit.
		check, err := Open(Options{
			Dir:       v2Dir,
			Workspace: workspaceRoot,
			SessionID: existing.V2SessionID,
			AgentID:   existing.AgentID,
			Limits:    limits,
		})
		if err != nil {
			return nil, fmt.Errorf("validate migrated v2 target: %w", err)
		}
		count := len(check.ordered)
		if err := check.Close(); err != nil {
			return nil, err
		}
		return &MigrationResult{
			SourceV1ID:     existing.SourceV1ID,
			V2SessionID:    existing.V2SessionID,
			AgentID:        existing.AgentID,
			RecordsWritten: count,
			Interrupted:    existing.Interrupted,
			AlreadyMapped:  true,
		}, nil
	}

	// Acquire the v1 owner-aware lock via session.Resume. We never mutate s.
	legacy, err := session.Resume(v1Dir, workspaceRoot, v1SessionID)
	if err != nil {
		return nil, fmt.Errorf("open legacy v1 session: %w", err)
	}
	history := legacy.History()
	usage := legacy.Usage()
	interrupted := legacy.Interrupted()
	if err := legacy.Close(); err != nil {
		return nil, err
	}

	v2SessionID := deterministicID("s2", v1SessionID, "session")
	agentID := deterministicID("ag", v1SessionID, "root")

	// If a prior attempt crashed before publishing the mapping, clean the
	// unpublished destination so a retry starts cleanly with deterministic IDs.
	destDir := filepath.Join(v2Dir, v2SessionID)
	if err := os.RemoveAll(destDir); err != nil {
		return nil, err
	}

	j, err := Open(Options{
		Dir:        v2Dir,
		Workspace:  workspaceRoot,
		SessionID:  v2SessionID,
		AgentID:    agentID,
		SourceV1ID: v1SessionID,
		Limits:     limits,
	})
	if err != nil {
		return nil, err
	}

	written := 1 // header
	for i, msg := range history {
		recID := deterministicID("rec", v1SessionID, fmt.Sprintf("msg-%d", i))
		switch msg.Role {
		case provider.RoleUser:
			if len(msg.Content) > 0 {
				j.mu.Lock()
				_, err = j.appendLocked(Record{
					RecordID: recID,
					Kind:     KindUserInput,
					Origin:   protocol.OriginUser,
					Prompt:   msg.Content[0].Text,
				})
				j.mu.Unlock()
			}
		case provider.RoleAssistant:
			cloned := protocol.CloneMessages([]provider.Message{msg})[0]
			finish := provider.FinishStop
			for _, b := range cloned.Content {
				if b.Kind == provider.ContentToolCall {
					finish = provider.FinishToolCalls
					break
				}
			}
			recUsage := provider.Usage{}
			if i == len(history)-1 {
				recUsage = usage
			}
			j.mu.Lock()
			_, err = j.appendLocked(Record{
				RecordID:     recID,
				Kind:         KindAssistantResponse,
				Origin:       protocol.OriginModel,
				Message:      &cloned,
				FinishReason: finish,
				Usage:        recUsage,
			})
			j.mu.Unlock()
		case provider.RoleTool:
			if len(msg.Content) > 0 {
				opID := deterministicID("op", v1SessionID, fmt.Sprintf("tool-%d", i))
				j.mu.Lock()
				_, err = j.appendLocked(Record{
					RecordID:    recID,
					OperationID: opID,
					Kind:        KindOperationOutcome,
					Origin:      protocol.OriginTool,
					State:       StateSucceeded,
					Reason:      "migrated from v1 completed history",
				})
				j.mu.Unlock()
			}
		}
		if err != nil {
			_ = j.Close()
			return nil, err
		}
		written++
	}

	if interrupted {
		recID := deterministicID("rec", v1SessionID, "interrupted")
		j.mu.Lock()
		_, err = j.appendLocked(Record{
			RecordID:  recID,
			Kind:      KindRecovery,
			Origin:    protocol.OriginLocal,
			Reason:    "legacy v1 session had an interrupted turn; external effects uncertain",
			Uncertain: true,
		})
		j.mu.Unlock()
		if err != nil {
			_ = j.Close()
			return nil, err
		}
		written++
	}

	if err := j.Close(); err != nil {
		return nil, err
	}

	// Reopen and validate before publishing the atomic mapping.
	verify, err := Open(Options{
		Dir:       v2Dir,
		Workspace: workspaceRoot,
		SessionID: v2SessionID,
		AgentID:   agentID,
		Limits:    limits,
	})
	if err != nil {
		return nil, fmt.Errorf("reopen migrated v2 journal: %w", err)
	}
	if err := verify.Close(); err != nil {
		return nil, err
	}

	if err := writeMigrationMapAtomic(mapPath, migrationMap{
		Version:     migrationMapVersion,
		SourceV1ID:  v1SessionID,
		V2SessionID: v2SessionID,
		AgentID:     agentID,
		Interrupted: interrupted,
	}); err != nil {
		return nil, err
	}

	return &MigrationResult{
		SourceV1ID:     v1SessionID,
		V2SessionID:    v2SessionID,
		AgentID:        agentID,
		RecordsWritten: written,
		Interrupted:    interrupted,
	}, nil
}

func deterministicID(prefix, seed, label string) string {
	sum := sha256.Sum256([]byte(seed + ":" + label))
	return prefix + "-" + hex.EncodeToString(sum[:12])
}

func readMigrationMap(path string) (migrationMap, bool, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return migrationMap{}, false, nil
	}
	if err != nil {
		return migrationMap{}, false, err
	}
	var m migrationMap
	if err := json.Unmarshal(data, &m); err != nil {
		return migrationMap{}, false, errors.Join(ErrCorruptJournal, err)
	}
	if m.Version != migrationMapVersion {
		return migrationMap{}, false, ErrUnsupportedVersion
	}
	if !ValidID(m.V2SessionID) || !ValidID(m.AgentID) {
		return migrationMap{}, false, ErrCorruptJournal
	}
	return m, true, nil
}

func writeMigrationMapAtomic(dst string, m migrationMap) error {
	raw, err := json.Marshal(m)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(dst), ".v2map-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	if err := os.Chmod(tmpPath, 0600); err != nil && runtime.GOOS != "windows" {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Rename(tmpPath, dst); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}
