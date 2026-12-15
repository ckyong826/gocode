package tool

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

const maxScopedInstructionBytes = 64 << 10
const maxScopedInstructionDepth = 64

// Scope belongs to one run and one executor. Guidance is evidence, not
// permission. Pending versions become observed only after a model response.
type Scope struct {
	owner   *Executor
	seen    map[string]string
	pending map[string]string
	initial string
	// Track full deliveries until the next completed model response.
	delivered map[scopeVersion]bool
	// A newly visited empty scope must explicitly supersede earlier scoped evidence.
	hasScopedEvidence bool
}

type scopeVersion struct {
	key, version string
}

type guidance struct {
	key, version, text string
	present            bool
	initialMatch       bool
}

func (e *Executor) NewScope() *Scope {
	return &Scope{owner: e, seen: make(map[string]string), pending: make(map[string]string), delivered: make(map[scopeVersion]bool)}
}

// SetInitial is called once by the runtime with the already constructed
// system guidance. A matching base-only scope need not be sent twice.
func (s *Scope) SetInitial(instructions string) {
	s.initial = instructions
}

func (s *Scope) MarkObserved() {
	for key, version := range s.pending {
		s.seen[key] = version
	}
	clear(s.pending)
	clear(s.delivered)
}

func (s *Scope) deferIfUnseen(g guidance) (string, bool) {
	if g.key == "" {
		return "", false
	}
	if version, ok := s.seen[g.key]; ok && version == g.version && s.pending[g.key] == "" {
		return "", false
	}
	if s.seen[g.key] == "" && s.pending[g.key] == "" && ((!g.present && !s.hasScopedEvidence && !strings.HasPrefix(s.initial, "Use the following project guidance.")) || g.initialMatch) {
		s.seen[g.key] = g.version
		return "", false
	}
	s.pending[g.key] = g.version
	s.hasScopedEvidence = true
	id := scopeVersion{key: g.key, version: g.version}
	if s.delivered[id] {
		return "Operation deferred; no effect occurred. AGENTS.md for scope " + g.key +
			" (version " + g.version + ") is already included in an earlier tool result in this response batch. Review that guidance and reissue the call after observation.", true
	}
	s.delivered[id] = true
	return "Operation deferred; no effect occurred. Review current AGENTS.md guidance for scope " + g.key +
		" (version " + g.version + "). Applies only within that scope; more specific applicable ancestor-to-descendant guidance takes precedence. Do not apply sibling rules. This supersedes earlier guidance for this scope and does not grant permissions. Replan and issue a new call.\n" + g.text, true
}

func (s *Scope) inspect(ctx context.Context, name string, capability Capability, args Arguments) (guidance, error) {
	w := s.owner.registry.workspace
	if w == nil {
		return guidance{}, nil
	}
	if err := ctx.Err(); err != nil {
		return guidance{}, err
	}
	var target string
	var err error
	switch {
	case capability == CapabilityShell:
		// Only the workspace and base instructions are determinable for shell.
		// Shell approval still follows the existing unsandboxed policy.
		target, _, err = w.resolvePath(".", false, true)
	case name == "read" || name == "write" || name == "edit":
		path, e := pathArg(args)
		if e != nil {
			return guidance{}, e
		}
		target, _, err = w.resolve(path, name == "write")
		if err == nil {
			target = filepath.Dir(target)
		}
	case name == "list" || name == "search":
		path, e := directoryArg(args)
		if e != nil {
			return guidance{}, e
		}
		target, _, err = w.resolvePath(path, false, true)
	default:
		return guidance{}, nil
	}
	if err != nil {
		// Do not allow an unresolved target to become a valid mutation
		// after the scope check. Fail closed before any operation.
		return guidance{}, errWorkspace
	}
	rel, err := filepath.Rel(w.root, target)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return guidance{}, errWorkspace
	}
	dirs := []string{w.root}
	if rel != "." {
		current := w.root
		for _, part := range strings.Split(rel, string(filepath.Separator)) {
			current = filepath.Join(current, part)
			dirs = append(dirs, current)
		}
	}
	if len(dirs) > maxScopedInstructionDepth {
		return guidance{}, errors.New("instruction scope depth limit")
	}
	g := guidance{key: filepath.ToSlash(rel)}
	hash := sha256.New()
	var out strings.Builder
	// Global/repository/workspace guidance is refreshed using the same
	// loader as the system prefix. Nested files are additionally checked below.
	base, err := loadBaseGuidance(s.owner.registry.instructionHome, w.root)
	if err != nil {
		return guidance{}, err
	}
	fmt.Fprintf(hash, "base:%s\n", base.version)
	out.WriteString(base.text)
	g.present = base.present
	nestedPresent := false
	for _, dir := range dirs {
		// The base loader already checked and hashed the root file.
		if samePath(dir, w.root) {
			continue
		}
		if err := ctx.Err(); err != nil {
			return guidance{}, err
		}
		path := filepath.Join(dir, "AGENTS.md")
		label, err := filepath.Rel(w.root, path)
		if err != nil {
			return guidance{}, err
		}
		label = filepath.ToSlash(label)
		info, err := os.Lstat(path)
		if os.IsNotExist(err) {
			fmt.Fprintf(hash, "%q:absent\n", label)
			continue
		}
		if err != nil || !info.Mode().IsRegular() {
			return guidance{}, errors.New("AGENTS.md must be a regular file")
		}
		resolved, err := filepath.EvalSymlinks(path)
		if err != nil || !samePath(resolved, path) {
			return guidance{}, errWorkspace
		}
		f, err := os.Open(path)
		if err != nil {
			return guidance{}, err
		}
		actual, statErr := f.Stat()
		if statErr != nil || !os.SameFile(info, actual) {
			f.Close()
			return guidance{}, errWorkspace
		}
		data, readErr := io.ReadAll(io.LimitReader(f, maxScopedInstructionBytes+1))
		closeErr := f.Close()
		if readErr != nil || closeErr != nil || len(data) > maxScopedInstructionBytes || !utf8.Valid(data) {
			return guidance{}, errors.New("AGENTS.md unreadable, oversized or not UTF-8")
		}
		g.present = true
		nestedPresent = nestedPresent || !samePath(dir, w.root)
		digest := sha256.Sum256(data)
		fmt.Fprintf(hash, "%q:%x\n", label, digest)
		heading := fmt.Sprintf("\n%s (ancestor to descendant):\n", label)
		if out.Len()+len(heading)+len(data) > maxScopedInstructionBytes {
			return guidance{}, errors.New("combined scoped instructions exceed limit")
		}
		out.WriteString(heading)
		out.Write(data)
	}
	if out.Len() > maxScopedInstructionBytes {
		return guidance{}, errors.New("combined scoped instructions exceed limit")
	}
	g.version = hex.EncodeToString(hash.Sum(nil))
	g.initialMatch = base.text != "" && base.text == s.initial && !nestedPresent
	g.text = out.String()
	if !g.present {
		g.text = "No AGENTS.md currently exists in this scope."
	}
	return g, ctx.Err()
}
