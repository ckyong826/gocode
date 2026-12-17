package tool

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/ckyong826/gocode/internal/provider"
)

var (
	ErrInvalidDefinition = errors.New("invalid tool definition")
	ErrDuplicateTool     = errors.New("duplicate tool registration")
)

var toolNamePattern = regexp.MustCompile("^[A-Za-z0-9_-]{1,64}$")

// Registry is an immutable snapshot of registered tools and their advertised
// definitions. Registration order is preserved for deterministic model requests.
// The registry never prepares, authorizes or executes a tool.
type Registry struct {
	byName          map[string]registration
	definitions     []provider.ToolDefinition
	workspace       *workspace
	instructionHome string
}

type registration struct {
	tool       Tool
	capability Capability
}

func NewRegistry(tools ...Tool) (*Registry, error) {
	r := &Registry{byName: make(map[string]registration, len(tools))}
	for i, t := range tools {
		if isNilTool(t) {
			return nil, fmt.Errorf("%w: registration %d is nil", ErrInvalidDefinition, i+1)
		}
		d := t.Definition()
		schema := strings.TrimSpace(d.ParametersJSON)
		if !toolNamePattern.MatchString(d.Name) || strings.TrimSpace(d.Description) == "" ||
			!strings.HasPrefix(schema, "{") || !utf8.ValidString(schema) || !json.Valid([]byte(schema)) {
			return nil, fmt.Errorf("%w: registration %d", ErrInvalidDefinition, i+1)
		}
		if _, exists := r.byName[d.Name]; exists {
			return nil, fmt.Errorf("%w: registration %d", ErrDuplicateTool, i+1)
		}
		capability := t.Capability()
		switch capability {
		case CapabilityRead, CapabilityWrite, CapabilityShell:
		default:
			return nil, fmt.Errorf("%w: registration %d has unsupported capability", ErrInvalidDefinition, i+1)
		}
		r.byName[d.Name] = registration{tool: t, capability: capability}
		r.definitions = append(r.definitions, d)
	}
	return r, nil
}

// Definitions returns a copy, so callers cannot change advertised definitions
// or their order. Schemas are immutable strings.
func (r *Registry) Definitions() []provider.ToolDefinition {
	return slices.Clone(r.definitions)
}

// resolve is package-private: clients execute through Executor only.
func (r *Registry) resolve(name string) (registration, bool) {
	t, ok := r.byName[name]
	return t, ok
}

func isNilTool(t Tool) bool {
	if t == nil {
		return true
	}
	v := reflect.ValueOf(t)
	switch v.Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
		return v.IsNil()
	default:
		return false
	}
}
