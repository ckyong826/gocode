package tool

import (
	"errors"
	"testing"
)

func TestV001_DecodeArguments(t *testing.T) {
	args, err := decodeArguments(`{"path":"main.go","start_line":1}`)
	if err != nil || string(args["path"]) != `"main.go"` || string(args["start_line"]) != "1" {
		t.Fatalf("arguments=%v error=%v", args, err)
	}
}

func TestV002_RejectAmbiguousArguments(t *testing.T) {
	for _, raw := range []string{
		"", "null", "[]", "{", "{} {}", `{"path":1,"path":2}`,
		`{"path":1,"p\u0061th":2}`, `{"nested":{"a":1,"a":2}}`,
		"{\"x\":\"\xff\"}",
	} {
		if _, err := decodeArguments(raw); !errors.Is(err, ErrInvalidArguments) {
			t.Errorf("expected invalid arguments, got %v", err)
		}
	}
}

func TestV003_ExactFieldsAndRequiredString(t *testing.T) {
	args, err := decodeArguments(`{"path":"main.go"}`)
	if err != nil {
		t.Fatal(err)
	}
	if err := args.CheckFields("path"); err != nil {
		t.Fatal(err)
	}
	if path, err := args.RequiredString("path"); err != nil || path != "main.go" {
		t.Fatalf("path=%q error=%v", path, err)
	}
	for _, raw := range []string{`{}`, `{"path":null}`, `{"path":1}`, `{"path":""}`} {
		a, err := decodeArguments(raw)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := a.RequiredString("path"); !errors.Is(err, ErrInvalidArguments) {
			t.Fatal("missing or invalid string must be rejected")
		}
	}
	a, err := decodeArguments(`{"Path":"main.go"}`)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.CheckFields("path"); !errors.Is(err, ErrInvalidArguments) {
		t.Fatal("case-insensitive field aliases must not be accepted")
	}
}
