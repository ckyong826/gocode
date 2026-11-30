package tool

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"unicode/utf8"
)

var ErrInvalidArguments = errors.New("invalid tool arguments")

// Limit the input passed to native tool preparation. Streaming response
// accumulation needs its own independent bound in the agent.
const maxArgumentBytes = 1 << 20
const maxArgumentDepth = 64

// Arguments contains parsed, exact-case JSON fields. Tools validate their
// own required fields, types and constraints before preparing an operation.
type Arguments map[string]json.RawMessage

func decodeArguments(raw string) (Arguments, error) {
	if len(raw) > maxArgumentBytes || !utf8.ValidString(raw) {
		return nil, ErrInvalidArguments
	}
	d := json.NewDecoder(strings.NewReader(raw))
	d.UseNumber()
	t, err := d.Token()
	if err != nil || t != json.Delim('{') {
		return nil, ErrInvalidArguments
	}
	args := make(Arguments)
	for d.More() {
		token, err := d.Token()
		if err != nil {
			return nil, ErrInvalidArguments
		}
		key, ok := token.(string)
		if !ok {
			return nil, ErrInvalidArguments
		}
		if _, exists := args[key]; exists {
			return nil, fmt.Errorf("%w: duplicate field", ErrInvalidArguments)
		}
		var value json.RawMessage
		if err := d.Decode(&value); err != nil {
			return nil, ErrInvalidArguments
		}
		if len(value) > 0 && (value[0] == '{' || value[0] == '[') {
			nested := json.NewDecoder(bytes.NewReader(value))
			nested.UseNumber()
			if err := validateValue(nested, 1); err != nil {
				return nil, err
			}
		}
		args[key] = value
	}
	t, err = d.Token()
	if err != nil || t != json.Delim('}') {
		return nil, ErrInvalidArguments
	}
	if _, err := d.Token(); err != io.EOF {
		return nil, ErrInvalidArguments
	}
	return args, nil
}

// Validate nested objects too, so duplicate keys cannot hide in structured
// arguments. The JSON decoder has already checked syntax.
func validateValue(d *json.Decoder, depth int) error {
	if depth > maxArgumentDepth {
		return fmt.Errorf("%w: nesting limit exceeded", ErrInvalidArguments)
	}
	t, err := d.Token()
	if err != nil {
		return ErrInvalidArguments
	}
	switch t {
	case json.Delim('{'):
		seen := make(map[string]bool)
		for d.More() {
			key, err := d.Token()
			if err != nil {
				return ErrInvalidArguments
			}
			name, ok := key.(string)
			if !ok || seen[name] {
				return fmt.Errorf("%w: duplicate field", ErrInvalidArguments)
			}
			seen[name] = true
			if err := validateValue(d, depth+1); err != nil {
				return err
			}
		}
		if end, err := d.Token(); err != nil || end != json.Delim('}') {
			return ErrInvalidArguments
		}
	case json.Delim('['):
		for d.More() {
			if err := validateValue(d, depth+1); err != nil {
				return err
			}
		}
		if end, err := d.Token(); err != nil || end != json.Delim(']') {
			return ErrInvalidArguments
		}
	}
	return nil
}

// CheckFields rejects all keys not explicitly accepted by this tool.
// Do not echo unknown model-provided field names into diagnostics.
func (a Arguments) CheckFields(allowed ...string) error {
	for key := range a {
		if !slices.Contains(allowed, key) {
			return fmt.Errorf("%w: unexpected field", ErrInvalidArguments)
		}
	}
	return nil
}

// RequiredString requires a nonblank JSON string. Tools that intentionally
// accept an empty string (such as file content) must validate separately.
func (a Arguments) RequiredString(name string) (string, error) {
	var value string
	if raw, ok := a[name]; !ok || json.Unmarshal(raw, &value) != nil || strings.TrimSpace(value) == "" {
		return "", fmt.Errorf("%w: %s must be a nonblank string", ErrInvalidArguments, name)
	}
	return value, nil
}
