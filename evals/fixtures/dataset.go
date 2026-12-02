// Package fixtures owns the public Phase 1 smoke evaluation dataset.
// The manifest contains grader material and must never enter an agent sandbox.
package fixtures

import (
	"bytes"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"unicode/utf8"
)

//go:embed testdata/cases.json
var manifest []byte

const maxManifestBytes = 1 << 20

type Kind string

const (
	Explanation Kind = "explanation"
	Coding      Kind = "coding"
)

type RequiredTest struct {
	File string `json:"file"`
	Name string `json:"name"`
}

type Case struct {
	ID              string            `json:"id"`
	Kind            Kind              `json:"kind"`
	Prompt          string            `json:"prompt"`
	Workspace       map[string]string `json:"workspace"`
	Rubric          []string          `json:"rubric"`
	AllowedChanges  []string          `json:"allowed_changes"`
	Acceptance      map[string]string `json:"acceptance"`
	Reference       map[string]string `json:"reference"`
	RequiredTest    *RequiredTest     `json:"required_test,omitempty"`
	BaselineFailure string            `json:"baseline_failure,omitempty"`
}

// Snapshot owns an immutable canonical copy of the selected cases. Its
// revision hashes those exact contents, including ordering and grading policy.
type Snapshot struct {
	data     []byte
	revision string
}

func NewSnapshot(cases []Case) (Snapshot, error) {
	data, err := json.Marshal(cases)
	if err != nil {
		return Snapshot{}, err
	}
	if _, err := Decode(bytes.NewReader(data)); err != nil {
		return Snapshot{}, err
	}
	sum := sha256.Sum256(data)
	return Snapshot{data: data, revision: hex.EncodeToString(sum[:])}, nil
}

func (s Snapshot) Revision() string { return s.revision }

func (s Snapshot) Cases() ([]Case, error) {
	return Decode(bytes.NewReader(s.data))
}

func Load() ([]Case, error) { return Decode(bytes.NewReader(manifest)) }

// Decode accepts a bounded, strict manifest. Each call owns its returned maps.
func Decode(r io.Reader) ([]Case, error) {
	data, err := io.ReadAll(io.LimitReader(r, maxManifestBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxManifestBytes || !utf8.Valid(data) {
		return nil, errors.New("invalid manifest size or encoding")
	}
	scan := json.NewDecoder(bytes.NewReader(data))
	if err := uniqueKeys(scan, 0); err != nil {
		return nil, err
	}
	if _, err := scan.Token(); err != io.EOF {
		return nil, errors.New("trailing manifest data")
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var cases []Case
	if err := dec.Decode(&cases); err != nil {
		return nil, err
	}
	if len(cases) == 0 || len(cases) > 100 {
		return nil, errors.New("expected one to 100 cases")
	}
	seen := map[string]bool{}
	for _, c := range cases {
		if !caseID.MatchString(c.ID) || seen[c.ID] {
			return nil, errors.New("invalid or duplicate case ID")
		}
		seen[c.ID] = true
		if err := validate(c); err != nil {
			return nil, fmt.Errorf("%s: %w", c.ID, err)
		}
	}
	return cases, nil
}

// uniqueKeys prevents duplicate JSON keys, including in nested file maps.
func uniqueKeys(d *json.Decoder, depth int) error {
	if depth > 16 {
		return errors.New("manifest nesting limit")
	}
	token, err := d.Token()
	if err != nil {
		return err
	}
	switch token {
	case json.Delim('{'):
		seen := map[string]bool{}
		for d.More() {
			key, err := d.Token()
			name, ok := key.(string)
			if err != nil || !ok || seen[name] {
				return errors.New("invalid or duplicate manifest key")
			}
			seen[name] = true
			if err := uniqueKeys(d, depth+1); err != nil {
				return err
			}
		}
	case json.Delim('['):
		for d.More() {
			if err := uniqueKeys(d, depth+1); err != nil {
				return err
			}
		}
	default:
		return nil
	}
	_, err = d.Token()
	return err
}

// ValidPath deliberately permits only flat, portable ASCII fixture filenames.
// It is a dataset rule, not a filesystem sandbox or safe snapshot collector.
func ValidPath(name string) bool {
	if name == "" || len(name) > 128 || name[0] == '.' || strings.HasSuffix(name, ".") {
		return false
	}
	for _, c := range name {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '.' || c == '_' || c == '-') {
			return false
		}
	}
	stem, _, _ := strings.Cut(strings.ToUpper(name), ".")
	switch stem {
	case "CON", "PRN", "AUX", "NUL":
		return false
	}
	if len(stem) == 4 && (strings.HasPrefix(stem, "COM") || strings.HasPrefix(stem, "LPT")) && stem[3] >= '0' && stem[3] <= '9' {
		return false
	}
	return true
}

var caseID = regexp.MustCompile(`^E[0-9]{2,6}// Package fixtures owns the public Phase 1 smoke evaluation dataset.
// The manifest contains grader material and must never enter an agent sandbox.
package fixtures

import (
	"bytes"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"unicode/utf8"
)

//go:embed testdata/cases.json
var manifest []byte

const maxManifestBytes = 1 << 20

type Kind string

const (
	Explanation Kind = "explanation"
	Coding      Kind = "coding"
)

type RequiredTest struct {
	File string `json:"file"`
	Name string `json:"name"`
}

type Case struct {
	ID              string            `json:"id"`
	Kind            Kind              `json:"kind"`
	Prompt          string            `json:"prompt"`
	Workspace       map[string]string `json:"workspace"`
	Rubric          []string          `json:"rubric"`
	AllowedChanges  []string          `json:"allowed_changes"`
	Acceptance      map[string]string `json:"acceptance"`
	Reference       map[string]string `json:"reference"`
	RequiredTest    *RequiredTest     `json:"required_test,omitempty"`
	BaselineFailure string            `json:"baseline_failure,omitempty"`
}

// Snapshot owns an immutable canonical copy of the selected cases. Its
// revision hashes those exact contents, including ordering and grading policy.
type Snapshot struct {
	data []byte
	revision string
}

func NewSnapshot(cases []Case) (Snapshot, error) {
	data, err := json.Marshal(cases)
	if err != nil {
		return Snapshot{}, err
	}
	if _, err := Decode(bytes.NewReader(data)); err != nil {
		return Snapshot{}, err
	}
	sum := sha256.Sum256(data)
	return Snapshot{data: data, revision: hex.EncodeToString(sum[:])}, nil
}

func (s Snapshot) Revision() string { return s.revision }

func (s Snapshot) Cases() ([]Case, error) {
	return Decode(bytes.NewReader(s.data))
}

func Load() ([]Case, error) { return Decode(bytes.NewReader(manifest)) }

// Decode accepts a bounded, strict manifest. Each call owns its returned maps.
func Decode(r io.Reader) ([]Case, error) {
	data, err := io.ReadAll(io.LimitReader(r, maxManifestBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxManifestBytes || !utf8.Valid(data) {
		return nil, errors.New("invalid manifest size or encoding")
	}
	scan := json.NewDecoder(bytes.NewReader(data))
	if err := uniqueKeys(scan, 0); err != nil {
		return nil, err
	}
	if _, err := scan.Token(); err != io.EOF {
		return nil, errors.New("trailing manifest data")
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var cases []Case
	if err := dec.Decode(&cases); err != nil {
		return nil, err
	}
	if len(cases) == 0 || len(cases) > 100 {
		return nil, errors.New("expected one to 100 cases")
	}
	seen := map[string]bool{}
	for _, c := range cases {
		if !caseID.MatchString(c.ID) || seen[c.ID] {
			return nil, errors.New("invalid or duplicate case ID")
		}
		seen[c.ID] = true
		if err := validate(c); err != nil {
			return nil, fmt.Errorf("%s: %w", c.ID, err)
		}
	}
	return cases, nil
}

// uniqueKeys prevents duplicate JSON keys, including in nested file maps.
func uniqueKeys(d *json.Decoder, depth int) error {
	if depth > 16 {
		return errors.New("manifest nesting limit")
	}
	token, err := d.Token()
	if err != nil {
		return err
	}
	switch token {
	case json.Delim('{'):
		seen := map[string]bool{}
		for d.More() {
			key, err := d.Token()
			name, ok := key.(string)
			if err != nil || !ok || seen[name] {
				return errors.New("invalid or duplicate manifest key")
			}
			seen[name] = true
			if err := uniqueKeys(d, depth+1); err != nil {
				return err
			}
		}
	case json.Delim('['):
		for d.More() {
			if err := uniqueKeys(d, depth+1); err != nil {
				return err
			}
		}
	default:
		return nil
	}
	_, err = d.Token()
	return err
}

// ValidPath deliberately permits only flat, portable ASCII fixture filenames.
// It is a dataset rule, not a filesystem sandbox or safe snapshot collector.
func ValidPath(name string) bool {
	if name == "" || len(name) > 128 || name[0] == '.' || strings.HasSuffix(name, ".") {
		return false
	}
	for _, c := range name {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '.' || c == '_' || c == '-') {
			return false
		}
	}
	stem, _, _ := strings.Cut(strings.ToUpper(name), ".")
	switch stem {
	case "CON", "PRN", "AUX", "NUL":
		return false
	}
	if len(stem) == 4 && (strings.HasPrefix(stem, "COM") || strings.HasPrefix(stem, "LPT")) && stem[3] >= '0' && stem[3] <= '9' {
		return false
	}
	return true
}

)
var testName = regexp.MustCompile(`^Test[A-Za-z0-9_]+// Package fixtures owns the public Phase 1 smoke evaluation dataset.
// The manifest contains grader material and must never enter an agent sandbox.
package fixtures

import (
	"bytes"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"unicode/utf8"
)

//go:embed testdata/cases.json
var manifest []byte

const maxManifestBytes = 1 << 20

type Kind string

const (
	Explanation Kind = "explanation"
	Coding      Kind = "coding"
)

type RequiredTest struct {
	File string `json:"file"`
	Name string `json:"name"`
}

type Case struct {
	ID              string            `json:"id"`
	Kind            Kind              `json:"kind"`
	Prompt          string            `json:"prompt"`
	Workspace       map[string]string `json:"workspace"`
	Rubric          []string          `json:"rubric"`
	AllowedChanges  []string          `json:"allowed_changes"`
	Acceptance      map[string]string `json:"acceptance"`
	Reference       map[string]string `json:"reference"`
	RequiredTest    *RequiredTest     `json:"required_test,omitempty"`
	BaselineFailure string            `json:"baseline_failure,omitempty"`
}

// Snapshot owns an immutable canonical copy of the selected cases. Its
// revision hashes those exact contents, including ordering and grading policy.
type Snapshot struct {
	data []byte
	revision string
}

func NewSnapshot(cases []Case) (Snapshot, error) {
	data, err := json.Marshal(cases)
	if err != nil {
		return Snapshot{}, err
	}
	if _, err := Decode(bytes.NewReader(data)); err != nil {
		return Snapshot{}, err
	}
	sum := sha256.Sum256(data)
	return Snapshot{data: data, revision: hex.EncodeToString(sum[:])}, nil
}

func (s Snapshot) Revision() string { return s.revision }

func (s Snapshot) Cases() ([]Case, error) {
	return Decode(bytes.NewReader(s.data))
}

func Load() ([]Case, error) { return Decode(bytes.NewReader(manifest)) }

// Decode accepts a bounded, strict manifest. Each call owns its returned maps.
func Decode(r io.Reader) ([]Case, error) {
	data, err := io.ReadAll(io.LimitReader(r, maxManifestBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxManifestBytes || !utf8.Valid(data) {
		return nil, errors.New("invalid manifest size or encoding")
	}
	scan := json.NewDecoder(bytes.NewReader(data))
	if err := uniqueKeys(scan, 0); err != nil {
		return nil, err
	}
	if _, err := scan.Token(); err != io.EOF {
		return nil, errors.New("trailing manifest data")
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var cases []Case
	if err := dec.Decode(&cases); err != nil {
		return nil, err
	}
	if len(cases) == 0 || len(cases) > 100 {
		return nil, errors.New("expected one to 100 cases")
	}
	seen := map[string]bool{}
	for _, c := range cases {
		if !caseID.MatchString(c.ID) || seen[c.ID] {
			return nil, errors.New("invalid or duplicate case ID")
		}
		seen[c.ID] = true
		if err := validate(c); err != nil {
			return nil, fmt.Errorf("%s: %w", c.ID, err)
		}
	}
	return cases, nil
}

// uniqueKeys prevents duplicate JSON keys, including in nested file maps.
func uniqueKeys(d *json.Decoder, depth int) error {
	if depth > 16 {
		return errors.New("manifest nesting limit")
	}
	token, err := d.Token()
	if err != nil {
		return err
	}
	switch token {
	case json.Delim('{'):
		seen := map[string]bool{}
		for d.More() {
			key, err := d.Token()
			name, ok := key.(string)
			if err != nil || !ok || seen[name] {
				return errors.New("invalid or duplicate manifest key")
			}
			seen[name] = true
			if err := uniqueKeys(d, depth+1); err != nil {
				return err
			}
		}
	case json.Delim('['):
		for d.More() {
			if err := uniqueKeys(d, depth+1); err != nil {
				return err
			}
		}
	default:
		return nil
	}
	_, err = d.Token()
	return err
}

// ValidPath deliberately permits only flat, portable ASCII fixture filenames.
// It is a dataset rule, not a filesystem sandbox or safe snapshot collector.
func ValidPath(name string) bool {
	if name == "" || len(name) > 128 || name[0] == '.' || strings.HasSuffix(name, ".") {
		return false
	}
	for _, c := range name {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '.' || c == '_' || c == '-') {
			return false
		}
	}
	stem, _, _ := strings.Cut(strings.ToUpper(name), ".")
	switch stem {
	case "CON", "PRN", "AUX", "NUL":
		return false
	}
	if len(stem) == 4 && (strings.HasPrefix(stem, "COM") || strings.HasPrefix(stem, "LPT")) && stem[3] >= '0' && stem[3] <= '9' {
		return false
	}
	return true
}

)

func validate(c Case) error {
	if strings.TrimSpace(c.Prompt) == "" || strings.TrimSpace(c.Workspace["go.mod"]) == "" {
		return errors.New("missing prompt or module")
	}
	names := map[string]string{}
	check := func(name string) error {
		if !ValidPath(name) {
			return errors.New("invalid fixture path")
		}
		key := strings.ToLower(name)
		if previous, ok := names[key]; ok && previous != name {
			return errors.New("case-insensitive path collision")
		}
		names[key] = name
		return nil
	}
	for _, files := range []map[string]string{c.Workspace, c.Acceptance, c.Reference} {
		for name, content := range files {
			if err := check(name); err != nil {
				return err
			}
			if strings.ContainsRune(content, 0) {
				return errors.New("non-text fixture")
			}
		}
	}
	allowed := map[string]bool{}
	for _, name := range c.AllowedChanges {
		if err := check(name); err != nil {
			return err
		}
		if allowed[name] || !strings.HasSuffix(name, ".go") {
			return errors.New("invalid allowed change")
		}
		allowed[name] = true
	}
	for name := range c.Acceptance {
		if _, ok := c.Workspace[name]; ok {
			return errors.New("acceptance exposed in workspace")
		}
		if _, ok := c.Reference[name]; ok || allowed[name] || !strings.HasSuffix(name, "_test.go") {
			return errors.New("acceptance overlaps candidate changes")
		}
	}
	for name := range c.Reference {
		if !allowed[name] {
			return errors.New("reference changes prohibited file")
		}
	}
	switch c.Kind {
	case Explanation:
		if len(c.Rubric) == 0 || len(c.Acceptance)+len(c.Reference)+len(allowed) != 0 || c.RequiredTest != nil || c.BaselineFailure != "" {
			return errors.New("invalid read-only case")
		}
	case Coding:
		if len(c.Acceptance) == 0 || len(c.Reference) == 0 || strings.TrimSpace(c.BaselineFailure) == "" {
			return errors.New("missing coding acceptance, reference or baseline failure")
		}
		if r := c.RequiredTest; r != nil {
			if !allowed[r.File] || !strings.HasSuffix(r.File, "_test.go") || c.Reference[r.File] == "" || !testName.MatchString(r.Name) {
				return errors.New("invalid required regression test")
			}
		}
	default:
		return errors.New("unsupported case kind")
	}
	return nil
}
