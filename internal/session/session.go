// Package session owns the legacy durable session log and its filesystem metadata.
package session

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ckyong826/gocode/internal/protocol"
	"github.com/ckyong826/gocode/internal/provider"
)

const maxSessionBytes = 32 << 20

var sessionID = regexp.MustCompile(`^[a-f0-9]{32}$`)

type sessionRecord struct {
	Version   int                `json:"version"`
	Kind      string             `json:"kind"`
	Time      time.Time          `json:"time"`
	Workspace string             `json:"workspace,omitempty"`
	ID        string             `json:"id,omitempty"`
	Prompt    string             `json:"prompt,omitempty"`
	Messages  []provider.Message `json:"messages,omitempty"`
	Usage     provider.Usage     `json:"usage,omitempty"`
}

// sessionFile is the durable log boundary; tests inject write/sync failures.
type sessionFile interface {
	io.Reader
	io.Writer
	io.Seeker
	Sync() error
	Truncate(int64) error
	Close() error
}

// Session has a single owner. Calls must be serialized, as in the client.
type Session struct {
	id          string
	root        string
	file        sessionFile
	lock        string
	history     []provider.Message
	usage       provider.Usage
	pending     string
	interrupted bool
	broken      bool
	provisional bool // Only a newly created, never-started session may be discarded.
}

func Create(dir, root string) (*Session, error) {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return nil, err
	}
	return openSession(dir, root, hex.EncodeToString(id[:]), true)
}

func Resume(dir, root, id string) (*Session, error) {
	return openSession(dir, root, id, false)
}

// ValidID checks the on-disk session identifier syntax.
func ValidID(id string) bool { return sessionID.MatchString(id) }

func openSession(dir, root, id string, create bool) (*Session, error) {
	if !sessionID.MatchString(id) {
		return nil, errors.New("invalid session ID")
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || !privateMode(info) {
		return nil, errors.New("session directory must be a private directory (Unix permissions 0700)")
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return nil, err
	}
	path := filepath.Join(dir, id+".jsonl")
	lock := path + ".lock"
	l, err := os.OpenFile(lock, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return nil, errors.New("session locked or unavailable; close other client or remove a confirmed stale lock")
	}
	l.Close()
	s := &Session{id: id, root: root, lock: lock, provisional: create}
	ok := false
	defer func() {
		if !ok {
			s.Close()
		}
	}()
	flags := os.O_RDWR
	if create {
		flags |= os.O_CREATE | os.O_EXCL
	} else {
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() || !privateMode(info) {
			return nil, errors.New("session file missing, not regular or not private (Unix permissions 0600)")
		}
	}
	s.file, err = os.OpenFile(path, flags, 0600)
	if err != nil {
		return nil, err
	}
	if create {
		err = s.append(sessionRecord{Kind: "header", Workspace: root, ID: id})
	} else {
		err = s.restore()
	}
	if err != nil {
		return nil, err
	}
	ok = true
	return s, nil
}

// ID, Usage and Interrupted expose the current durable session metadata.
func (s *Session) ID() string            { return s.id }
func (s *Session) Usage() provider.Usage { return s.usage }
func (s *Session) Interrupted() bool     { return s.interrupted }
func (s *Session) IsOpen() bool          { return s.file != nil }

// History returns a detached snapshot of the last completed turns.
func (s *Session) History() []provider.Message {
	return cloneHistory(s.history)
}

func cloneHistory(messages []provider.Message) []provider.Message {
	result := slices.Clone(messages)
	for i := range result {
		result[i].Content = slices.Clone(result[i].Content)
	}
	return result
}

func (s *Session) append(r sessionRecord) error {
	if s.broken || s.file == nil {
		return errors.New("session unavailable")
	}
	r.Version, r.Time = 1, time.Now().UTC()
	if !validSessionRecord(r) {
		return errors.New("invalid session record")
	}
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	offset, err := s.file.Seek(0, io.SeekEnd)
	if err != nil {
		return err
	}
	if offset+int64(len(data)) > maxSessionBytes {
		return errors.New("session size limit reached; use /new")
	}
	n, err := s.file.Write(data)
	if err == nil && n != len(data) {
		err = io.ErrShortWrite
	}
	if err == nil {
		err = s.file.Sync()
	}
	if err != nil {
		// A complete record that was written but not synced must not be
		// mistaken for a committed turn on reopen if repair is possible.
		s.broken = true
		repairErr := s.file.Truncate(offset)
		if repairErr == nil {
			repairErr = s.file.Sync()
		}
		if repairErr != nil {
			return errors.Join(err, fmt.Errorf("session log repair failed; durability uncertain: %w", repairErr))
		}
	}
	return err
}

func (s *Session) Begin(prompt string) error {
	if strings.TrimSpace(prompt) == "" {
		return errors.New("empty session prompt")
	}
	// Once a turn is attempted, the session is no longer disposable, even
	// if its first append fails or the turn is later aborted.
	s.provisional = false
	// A resumed unfinished turn must be closed explicitly before the next one.
	if s.pending != "" {
		if err := s.Abort(); err != nil {
			return err
		}
	}
	if err := s.append(sessionRecord{Kind: "begin", Prompt: prompt}); err != nil {
		return err
	}
	s.pending = prompt
	return nil
}

func (s *Session) Complete(messages []provider.Message, usage provider.Usage) error {
	if !usage.Valid() || s.pending == "" || len(messages) <= len(s.history) ||
		!equalHistory(messages[:len(s.history)], s.history) ||
		!singleTurn(messages[len(s.history):], s.pending) ||
		protocol.ValidateHistory(messages) != nil {
		return errors.New("invalid completed session history")
	}
	delta := messages[len(s.history):]
	if err := s.append(sessionRecord{Kind: "complete", Messages: delta, Usage: usage}); err != nil {
		return err
	}
	s.history, s.usage, s.pending = cloneHistory(messages), usage, ""
	s.interrupted = false
	return nil
}

func singleTurn(messages []provider.Message, prompt string) bool {
	if len(messages) < 2 || !reflect.DeepEqual(messages[0], provider.UserMessage(prompt)) {
		return false
	}
	for _, m := range messages[1:] {
		if m.Role == provider.RoleUser {
			return false
		}
	}
	return true
}

func equalHistory(a, b []provider.Message) bool {
	return len(a) == len(b) && (len(a) == 0 || reflect.DeepEqual(a, b))
}

func (s *Session) Abort() error {
	if s.pending == "" {
		return nil
	}
	s.interrupted = true
	if err := s.append(sessionRecord{Kind: "abort"}); err != nil {
		return err
	}
	s.pending = ""
	return nil
}

func (s *Session) restore() error {
	data, err := io.ReadAll(io.LimitReader(s.file, maxSessionBytes+1))
	if err != nil || len(data) > maxSessionBytes {
		return errors.New("session unreadable or too large")
	}
	end := bytes.LastIndexByte(data, '\n') + 1
	if end == 0 {
		return errors.New("corrupt session header")
	}
	lines := bytes.Split(data[:end-1], []byte{'\n'})
	for i, line := range lines {
		r, err := decodeSessionRecord(line)
		if err != nil {
			return fmt.Errorf("corrupt session record %d", i+1)
		}
		if i == 0 {
			if r.Kind != "header" || r.Workspace != s.root || r.ID != s.id {
				return errors.New("session belongs to a different workspace or has invalid header")
			}
			continue
		}
		switch r.Kind {
		case "begin":
			if strings.TrimSpace(r.Prompt) == "" {
				return errors.New("corrupt session prompt")
			}
			if s.pending != "" {
				s.interrupted = true
			}
			s.pending = r.Prompt
		case "complete":
			history := append(s.history, r.Messages...)
			if s.pending == "" || len(r.Messages) == 0 ||
				!singleTurn(r.Messages, s.pending) || protocol.ValidateHistory(history) != nil {
				return errors.New("corrupt session conversation")
			}
			s.history, s.usage, s.pending = history, r.Usage, ""
			s.interrupted = false
		case "abort":
			if s.pending == "" {
				return errors.New("corrupt session abort")
			}
			s.pending, s.interrupted = "", true
		default:
			return errors.New("corrupt session record kind")
		}
	}
	// Only an unterminated final record can be discarded. Repair before append.
	if end != len(data) {
		if err := s.file.Truncate(int64(end)); err != nil {
			return err
		}
		if err := s.file.Sync(); err != nil {
			return err
		}
		s.interrupted = true
	}
	s.interrupted = s.interrupted || s.pending != ""
	return nil
}

func (s *Session) Close() error {
	var err error
	if s.file != nil {
		err = s.file.Close()
		s.file = nil
	}
	if s.lock != "" {
		err = errors.Join(err, os.Remove(s.lock))
		s.lock = ""
	}
	return err
}

// DiscardNew removes a newly created, unused session before releasing its
// exclusive lock. Never use this on restored or committed sessions.
func (s *Session) DiscardNew() error {
	if !s.provisional || s.broken || s.lock == "" || s.file == nil || s.pending != "" || len(s.history) != 0 {
		return errors.New("cannot discard active or unowned session")
	}
	err := s.file.Close()
	s.file = nil
	if err == nil {
		err = os.Remove(strings.TrimSuffix(s.lock, ".lock"))
	}
	return errors.Join(err, s.Close())
}

// Select latest session for this workspace by file modification time. Inspect
// only the header; resume validates the entire selected session under lock.
type Summary struct {
	ID, Preview string
	Modified    time.Time
}

// List returns bounded session previews in modification order. sanitize is
// supplied by the presentation layer; nil leaves text unchanged.
func List(ctx context.Context, dir, root string, sanitize func(string) string) ([]Summary, error) {
	if sanitize == nil {
		sanitize = func(s string) string { return s }
	}
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var result []Summary
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		id := strings.TrimSuffix(entry.Name(), ".jsonl")
		if !strings.HasSuffix(entry.Name(), ".jsonl") || !sessionID.MatchString(id) || !entry.Type().IsRegular() {
			continue
		}
		info, err := entry.Info()
		if err != nil || !privateMode(info) {
			continue
		}
		f, err := os.Open(filepath.Join(dir, entry.Name()))
		if err != nil {
			continue
		}
		data, err := io.ReadAll(io.LimitReader(f, 16<<10))
		f.Close()
		line, rest, found := bytes.Cut(data, []byte{'\n'})
		r, decodeErr := decodeSessionRecord(line)
		if err != nil || !found || decodeErr != nil || r.Kind != "header" || r.Workspace != root || r.ID != id {
			continue
		}
		summary := Summary{ID: id, Modified: info.ModTime()}
		if first, _, complete := bytes.Cut(rest, []byte{'\n'}); complete {
			if record, err := decodeSessionRecord(first); err == nil && record.Kind == "begin" {
				preview := []rune(strings.Join(strings.Fields(sanitize(record.Prompt)), " "))
				summary.Preview = string(preview[:min(100, len(preview))])
			}
		}
		if name := loadSessionName(dir, id, sanitize); name != "" {
			summary.Preview = name
		}
		result = append(result, summary)
	}
	sort.Slice(result, func(i, j int) bool {
		if result[i].Modified.Equal(result[j].Modified) {
			return result[i].ID < result[j].ID
		}
		return result[i].Modified.After(result[j].Modified)
	})
	return result, nil
}

func Latest(dir, root string) (string, error) {
	sessions, err := List(context.Background(), dir, root, nil)
	if err != nil {
		return "", err
	}
	if len(sessions) == 0 {
		return "", errors.New("no session for this workspace")
	}
	return sessions[0].ID, nil
}

// Unix permission bits do not describe Windows ACLs. Do not claim to validate
// those ACLs here; Windows relies on the user's protected configuration folder.
func privateMode(info os.FileInfo) bool {
	return runtime.GOOS == "windows" || info.Mode().Perm()&0077 == 0
}

func validSessionRecord(r sessionRecord) bool {
	if r.Version != 1 || r.Time.IsZero() || !r.Usage.Valid() {
		return false
	}
	noPayload := len(r.Messages) == 0 && r.Usage == (provider.Usage{})
	switch r.Kind {
	case "header":
		return r.Workspace != "" && sessionID.MatchString(r.ID) && r.Prompt == "" && noPayload
	case "begin":
		return r.Workspace == "" && r.ID == "" && strings.TrimSpace(r.Prompt) != "" && noPayload
	case "complete":
		return r.Workspace == "" && r.ID == "" && r.Prompt == "" && len(r.Messages) > 0
	case "abort":
		return r.Workspace == "" && r.ID == "" && r.Prompt == "" && noPayload
	default:
		return false
	}
}

func decodeSessionRecord(line []byte) (sessionRecord, error) {
	var r sessionRecord
	if !utf8.Valid(line) {
		return r, errors.New("invalid session UTF-8")
	}
	// JSON permits repeated keys; the persisted record contract does not.
	// Check nested objects too, including case aliases recognized by encoding/json.
	keys := json.NewDecoder(bytes.NewReader(line))
	if err := uniqueRecordValue(keys, 0); err != nil {
		return r, err
	}
	d := json.NewDecoder(bytes.NewReader(line))
	d.DisallowUnknownFields()
	if err := d.Decode(&r); err != nil || !validSessionRecord(r) {
		return r, errors.New("invalid session record")
	}
	if _, err := d.Token(); err != io.EOF {
		return r, errors.New("trailing session record data")
	}
	return r, nil
}

func uniqueRecordValue(d *json.Decoder, depth int) error {
	if depth > 64 {
		return errors.New("session record nesting limit")
	}
	token, err := d.Token()
	if err != nil {
		return err
	}
	switch token {
	case json.Delim('{'):
		seen := make(map[string]bool)
		for d.More() {
			key, err := d.Token()
			if err != nil {
				return err
			}
			name, ok := key.(string)
			if !ok || seen[strings.ToLower(name)] {
				return errors.New("duplicate session record field")
			}
			seen[strings.ToLower(name)] = true
			if err := uniqueRecordValue(d, depth+1); err != nil {
				return err
			}
		}
		_, err = d.Token()
	case json.Delim('['):
		for d.More() {
			if err := uniqueRecordValue(d, depth+1); err != nil {
				return err
			}
		}
		_, err = d.Token()
	}
	return err
}

// SaveName persists display metadata for the caller's owned session.
func SaveName(dir, id, name string) error {
	if !ValidID(id) {
		return errors.New("invalid session ID")
	}
	if name == "" || len(name) > 256 || !utf8.ValidString(name) || strings.ContainsAny(name, "\r\n\t") {
		return errors.New("invalid session name")
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || !privateMode(info) {
		return errors.New("session directory must be a private directory (Unix permissions 0700)")
	}
	f, err := os.CreateTemp(dir, ".rename-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, writeErr := f.WriteString(name)
	if err := errors.Join(writeErr, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), filepath.Join(dir, id+".name"))
}

func loadSessionName(dir, id string, sanitize func(string) string) string {
	path := filepath.Join(dir, id+".name")
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || !privateMode(info) || info.Size() > 256 {
		return ""
	}
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, 257))
	if err != nil || len(data) > 256 || !utf8.Valid(data) {
		return ""
	}
	return strings.Join(strings.Fields(sanitize(string(data))), " ")
}
