package tool

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

type mutationSnapshot struct {
	fingerprint string
	target      os.FileInfo
	parent      os.FileInfo
}

func sameIdentity(a, b os.FileInfo) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return os.SameFile(a, b)
}

func (s mutationSnapshot) matches(other mutationSnapshot) bool {
	return s.fingerprint == other.fingerprint &&
		sameIdentity(s.target, other.target) && sameIdentity(s.parent, other.parent)
}

// Capture identity from an open handle, not lazy path-backed stat metadata.
// In particular, Windows path-based FileInfo may resolve file IDs later.
func stableInfo(path string) (os.FileInfo, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return f.Stat()
}

// Bind native approval to content, existence, permissions and file identities.
func (e *Executor) mutationPrecondition(ctx context.Context, name string, args Arguments) (mutationSnapshot, error) {
	w := e.registry.workspace
	if w == nil || (name != "write" && name != "edit") {
		return mutationSnapshot{}, nil
	}
	path, err := pathArg(args)
	if err != nil {
		return mutationSnapshot{}, err
	}
	resolved, info, err := w.resolve(path, name == "write")
	if err != nil {
		return mutationSnapshot{}, err
	}
	parent, err := stableInfo(filepath.Dir(resolved))
	if err != nil || !parent.IsDir() {
		return mutationSnapshot{}, errWorkspace
	}
	s := mutationSnapshot{fingerprint: "absent", target: info, parent: parent}
	if info != nil {
		f, err := os.Open(resolved)
		if err != nil {
			return mutationSnapshot{}, errWorkspace
		}
		defer f.Close()
		actual, err := f.Stat()
		if err != nil || !actual.Mode().IsRegular() || !sameIdentity(info, actual) {
			return mutationSnapshot{}, errWorkspace
		}
		data, err := io.ReadAll(io.LimitReader(f, maxFileBytes+1))
		if err != nil || len(data) > maxFileBytes || !utf8.Valid(data) || strings.ContainsRune(string(data), 0) {
			return mutationSnapshot{}, errWorkspace
		}
		s.target = actual
		s.fingerprint = fmt.Sprintf("present:%x:%d", sha256.Sum256(data), actual.Mode().Perm())
	}
	_, latest, err := w.resolve(path, name == "write")
	if err != nil || !sameIdentity(s.target, latest) || (s.target != nil && s.target.Mode() != latest.Mode()) {
		return mutationSnapshot{}, errWorkspace
	}
	currentParent, err := stableInfo(filepath.Dir(resolved))
	if err != nil || !sameIdentity(parent, currentParent) {
		return mutationSnapshot{}, errWorkspace
	}
	return s, ctx.Err()
}

type mutationCommitKey struct{}

type staleGuidanceError struct {
	message string
}

func (e *staleGuidanceError) Error() string { return e.message }
