package tool

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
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
	parent, err := os.Lstat(filepath.Dir(resolved))
	if err != nil || !parent.IsDir() {
		return mutationSnapshot{}, errWorkspace
	}
	s := mutationSnapshot{fingerprint: "absent", target: info, parent: parent}
	if info != nil {
		data, err := w.read(ctx, path)
		if err != nil {
			return mutationSnapshot{}, err
		}
		s.fingerprint = fmt.Sprintf("present:%x:%d", sha256.Sum256([]byte(data)), info.Mode().Perm())
	}
	_, latest, err := w.resolve(path, name == "write")
	if err != nil || !sameIdentity(info, latest) || (info != nil && info.Mode() != latest.Mode()) {
		return mutationSnapshot{}, errWorkspace
	}
	currentParent, err := os.Lstat(filepath.Dir(resolved))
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
