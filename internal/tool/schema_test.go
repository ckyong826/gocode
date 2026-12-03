package tool

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"
)

func TestNativeSchemaConformance(t *testing.T) {
	r, err := NewNativeRegistry(t.TempDir(), ShellConfig{})
	if err != nil {
		t.Fatal(err)
	}
	valid := map[string]string{
		"read":   `{"path":"a.txt","start_line":1,"end_line":2}`,
		"list":   `{"path":"."}`,
		"search": `{"path":".","query":"main"}`,
		"write":  `{"path":"a.txt","content":""}`,
		"edit":   `{"path":"a.txt","old_text":"a","new_text":""}`,
		"shell":  `{"command":"echo ok"}`,
	}
	if len(r.Definitions()) != len(valid) {
		t.Fatal("every tool needs a conformance fixture")
	}
	for _, def := range r.Definitions() {
		t.Run(def.Name, func(t *testing.T) {
			var schema struct {
				Type       string
				Properties map[string]struct {
					Type      string
					Minimum   *int
					MinLength *int
				}
				Required             []string
				AdditionalProperties *bool
			}
			if err := json.Unmarshal([]byte(def.ParametersJSON), &schema); err != nil {
				t.Fatal(err)
			}
			if schema.Type != "object" || schema.AdditionalProperties == nil || *schema.AdditionalProperties {
				t.Fatal("schema must declare a closed object")
			}
			args, err := decodeArguments(valid[def.Name])
			if err != nil || len(args) != len(schema.Properties) {
				t.Fatalf("fixture and advertised fields differ: %v", err)
			}
			entry, ok := r.resolve(def.Name)
			if !ok {
				t.Fatal("missing registration")
			}
			if _, err := entry.tool.Prepare(args); err != nil {
				t.Fatalf("advertised valid arguments rejected: %v", err)
			}
			for key, property := range schema.Properties {
				value, ok := args[key]
				if !ok {
					t.Fatalf("missing fixture field %s", key)
				}
				switch property.Type {
				case "string":
					args[key] = json.RawMessage("1")
				case "integer":
					args[key] = json.RawMessage(`"wrong"`)
				default:
					t.Fatalf("uncovered property type %s", property.Type)
				}
				if _, err := entry.tool.Prepare(args); err == nil {
					t.Errorf("wrong type accepted for %s", key)
				}
				args[key] = json.RawMessage("null")
				if _, err := entry.tool.Prepare(args); err == nil {
					t.Errorf("null accepted for %s", key)
				}
				if property.Minimum != nil {
					args[key] = json.RawMessage(strconv.Itoa(*property.Minimum - 1))
					if _, err := entry.tool.Prepare(args); err == nil {
						t.Errorf("below minimum accepted for %s", key)
					}
					args[key] = json.RawMessage(strconv.Itoa(*property.Minimum))
					if _, err := entry.tool.Prepare(args); err != nil {
						t.Errorf("minimum rejected for %s: %v", key, err)
					}
				}
				if property.MinLength != nil && *property.MinLength > 0 {
					tooShort, _ := json.Marshal(strings.Repeat("a", *property.MinLength-1))
					args[key] = tooShort
					if _, err := entry.tool.Prepare(args); err == nil {
						t.Errorf("below minLength accepted for %s", key)
					}
					atMinimum, _ := json.Marshal(strings.Repeat("a", *property.MinLength))
					args[key] = atMinimum
					if _, err := entry.tool.Prepare(args); err != nil {
						t.Errorf("minLength rejected for %s: %v", key, err)
					}
				}
				args[key] = value
				delete(args, key)
				required := false
				for _, name := range schema.Required {
					required = required || name == key
				}
				if _, err := entry.tool.Prepare(args); (err != nil) != required {
					t.Errorf("required-field mismatch for %s: %v", key, err)
				}
				args[key] = value
			}
			args["unknown"] = json.RawMessage("true")
			if _, err := entry.tool.Prepare(args); err == nil {
				t.Fatal("undeclared field accepted")
			}
		})
	}
}

func TestNativeArgumentConstraints(t *testing.T) {
	r, err := NewNativeRegistry(t.TempDir(), ShellConfig{})
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name, raw string
	}{
		{"read", `{"path":"../outside"}`},
		{"read", `{"path":"a.txt","start_line":2,"end_line":1}`},
		{"read", `{"path":"a.txt","start_line":1,"end_line":501}`},
		{"read", `{"path":"a.txt","start_line":1.5}`},
		{"write", `{"path":" " ,"content":"ok"}`},
		{"edit", `{"path":"a.txt","old_text":"","new_text":"ok"}`},
		{"shell", `{"command":"   "}`},
	} {
		t.Run(tt.name+"/"+tt.raw, func(t *testing.T) {
			args, err := decodeArguments(tt.raw)
			if err != nil {
				t.Fatal(err)
			}
			entry, ok := r.resolve(tt.name)
			if !ok {
				t.Fatal("missing tool")
			}
			if _, err := entry.tool.Prepare(args); err == nil {
				t.Fatal("invalid native arguments accepted")
			}
		})
	}
}
