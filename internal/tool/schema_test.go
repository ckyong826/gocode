package tool

import (
	"encoding/json"
	"testing"
)

func TestNativeSchemaConformance(t *testing.T) {
	r, err := NewNativeRegistry(t.TempDir(), ShellConfig{})
	if err != nil {
		t.Fatal(err)
	}
	valid := map[string]string{
		"read":  `{"path":"a.txt","start_line":1,"end_line":2}`,
		"write": `{"path":"a.txt","content":""}`,
		"edit":  `{"path":"a.txt","old_text":"a","new_text":""}`,
		"shell": `{"command":"echo ok"}`,
	}
	if len(r.Definitions()) != len(valid) {
		t.Fatal("every tool needs a conformance fixture")
	}
	for _, def := range r.Definitions() {
		t.Run(def.Name, func(t *testing.T) {
			var schema struct {
				Type                 string
				Properties           map[string]struct{ Type string }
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
