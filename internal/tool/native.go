package tool

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/ckyong826/gocode/internal/provider"
)

const maxReadLines = 500
const defaultReadLines = 200
const maxReadBytes = 64 << 10

type nativeTool struct {
	def        provider.ToolDefinition
	capability Capability
	prepare    func(Arguments) (Operation, error)
}

func (t nativeTool) Capability() Capability { return t.capability }

func (t nativeTool) Definition() provider.ToolDefinition { return t.def }
func (t nativeTool) Prepare(a Arguments) (Operation, error) {
	return t.prepare(a)
}

// NewNativeRegistry binds native capabilities to a local workspace.
// Delete is not a separate tool; unrestricted commands require shell approval.
func NewNativeRegistry(root string, cfg ShellConfig) (*Registry, error) {
	return NewNativeRegistryWithGuidance(root, "", cfg)
}

// NewNativeRegistryWithGuidance accepts the trusted global instruction directory.
func NewNativeRegistryWithGuidance(root, home string, cfg ShellConfig) (*Registry, error) {
	w, err := newWorkspace(root)
	if err != nil {
		return nil, err
	}
	shell, err := newShell(w, cfg)
	if err != nil {
		return nil, err
	}
	// Tool definitions are static and do not depend on the provider or model.
	r, err := NewRegistry(
		nativeTool{provider.ToolDefinition{Name: "read", Description: "Read a UTF-8 file by inclusive, 1-based line range (default 200, maximum 500 lines).", ParametersJSON: `{"type":"object","properties":{"path":{"type":"string","minLength":1},"start_line":{"type":"integer","minimum":1},"end_line":{"type":"integer","minimum":1}},"required":["path"],"additionalProperties":false}`}, CapabilityRead, w.prepareRead},
		nativeTool{provider.ToolDefinition{Name: "list", Description: "List a workspace directory (use . for root). Read-only, no approval needed. Prefer over ls, dir or Get-ChildItem.", ParametersJSON: `{"type":"object","properties":{"path":{"type":"string","minLength":1}},"required":["path"],"additionalProperties":false}`}, CapabilityRead, w.prepareList},
		nativeTool{provider.ToolDefinition{Name: "search", Description: "Search workspace text files recursively for a case-sensitive literal, with paths and line numbers. Read-only, bounded; skips hidden entries and node_modules. Use . for root. Prefer over grep, rg or Select-String.", ParametersJSON: `{"type":"object","properties":{"path":{"type":"string","minLength":1},"query":{"type":"string","minLength":1}},"required":["path","query"],"additionalProperties":false}`}, CapabilityRead, w.prepareSearch},
		nativeTool{provider.ToolDefinition{Name: "write", Description: "Create or replace a UTF-8 file in an existing workspace directory.", ParametersJSON: `{"type":"object","properties":{"path":{"type":"string","minLength":1},"content":{"type":"string"}},"required":["path","content"],"additionalProperties":false}`}, CapabilityWrite, w.prepareWrite},
		nativeTool{provider.ToolDefinition{Name: "edit", Description: "Replace one unique exact text occurrence in a workspace file.", ParametersJSON: `{"type":"object","properties":{"path":{"type":"string","minLength":1},"old_text":{"type":"string","minLength":1},"new_text":{"type":"string"}},"required":["path","old_text","new_text"],"additionalProperties":false}`}, CapabilityWrite, w.prepareEdit},
		nativeTool{provider.ToolDefinition{Name: "shell", Description: "Execute a command in the workspace with the configured shell; not sandboxed. Prefer read, list and search for workspace exploration without approval.", ParametersJSON: `{"type":"object","properties":{"command":{"type":"string","minLength":1}},"required":["command"],"additionalProperties":false}`}, CapabilityShell, shell.prepare},
	)
	if err != nil {
		return nil, err
	}
	r.workspace = &w
	r.instructionHome = home
	return r, nil
}

func pathArg(a Arguments) (string, error) {
	path, err := a.RequiredString("path")
	if err != nil {
		return "", err
	}
	if !validPath(path) {
		return "", fmt.Errorf("%w: path must be a workspace-relative slash-separated path", ErrInvalidArguments)
	}
	return path, nil
}

func stringArg(a Arguments, name string) (string, error) {
	raw, ok := a[name]
	var value string
	if !ok || len(raw) == 0 || raw[0] != '"' || json.Unmarshal(raw, &value) != nil {
		return "", fmt.Errorf("%w: %s must be a string", ErrInvalidArguments, name)
	}
	return value, nil
}

func positiveInt(a Arguments, name string, fallback int) (int, error) {
	raw, ok := a[name]
	if !ok {
		return fallback, nil
	}
	var value int
	if json.Unmarshal(raw, &value) != nil || value < 1 {
		return 0, fmt.Errorf("%w: %s must be a positive integer", ErrInvalidArguments, name)
	}
	return value, nil
}

func (w workspace) prepareRead(a Arguments) (Operation, error) {
	if err := a.CheckFields("path", "start_line", "end_line"); err != nil {
		return nil, err
	}
	path, err := pathArg(a)
	if err != nil {
		return nil, err
	}
	start, err := positiveInt(a, "start_line", 1)
	if err != nil {
		return nil, err
	}
	// No accepted text file can contain more than maxFileBytes+1 lines.
	if start > maxFileBytes+1 {
		return nil, fmt.Errorf("%w: start_line exceeds file limit", ErrInvalidArguments)
	}
	end, err := positiveInt(a, "end_line", start+defaultReadLines-1)
	if err != nil {
		return nil, err
	}
	if end < start || end-start >= maxReadLines {
		return nil, fmt.Errorf("%w: invalid line range (maximum 500 lines)", ErrInvalidArguments)
	}
	return func(ctx context.Context) (Outcome, error) {
		content, err := w.read(ctx, path)
		if err != nil {
			return Outcome{}, err
		}
		lines := strings.SplitAfter(content, "\n")
		if lines[len(lines)-1] == "" {
			lines = lines[:len(lines)-1]
		}
		if len(lines) == 0 && start == 1 {
			return success(""), nil
		}
		if start > len(lines) {
			return Outcome{}, errors.New("start_line exceeds file length")
		}
		result := strings.Join(lines[start-1:min(end, len(lines))], "")
		if len(result) > maxReadBytes {
			return Outcome{}, errors.New("read output exceeds 64 KiB; request a smaller range")
		}
		return success(result), nil
	}, nil
}

func (w workspace) prepareWrite(a Arguments) (Operation, error) {
	if err := a.CheckFields("path", "content"); err != nil {
		return nil, err
	}
	path, err := pathArg(a)
	if err != nil {
		return nil, err
	}
	content, err := stringArg(a, "content")
	if err != nil {
		return nil, err
	}
	return func(ctx context.Context) (Outcome, error) {
		if err := w.replace(ctx, path, content, true, nil); err != nil {
			return Outcome{}, err
		}
		return success("file written"), nil
	}, nil
}

func (w workspace) prepareEdit(a Arguments) (Operation, error) {
	if err := a.CheckFields("path", "old_text", "new_text"); err != nil {
		return nil, err
	}
	path, err := pathArg(a)
	if err != nil {
		return nil, err
	}
	old, err := stringArg(a, "old_text")
	if err != nil {
		return nil, err
	}
	if old == "" {
		return nil, fmt.Errorf("%w: old_text must not be empty", ErrInvalidArguments)
	}
	replacement, err := stringArg(a, "new_text")
	if err != nil {
		return nil, err
	}
	return func(ctx context.Context) (Outcome, error) {
		content, err := w.read(ctx, path)
		if err != nil {
			return Outcome{}, err
		}
		index := strings.Index(content, old)
		if index < 0 || strings.Contains(content[index+1:], old) {
			return Outcome{}, errors.New("old_text must match exactly once")
		}
		updated := content[:index] + replacement + content[index+len(old):]
		if err := w.replace(ctx, path, updated, false, &content); err != nil {
			return Outcome{}, err
		}
		return success("file edited"), nil
	}, nil
}
