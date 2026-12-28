package journal

import (
	"strings"
	"testing"
)

func TestDecodeRecord(t *testing.T) {
	const line = `{"format_version":2,"sequence":1,"record_id":"r1","session_id":"s1","task_id":"t1","agent_id":"a1","operation_id":"op1","kind":"start","start":{"tool":"write","target":"notes.txt"}}`
	for _, tc := range []struct {
		name, line string
		wantErr    bool
	}{
		{"valid with trailing whitespace", line + " \r\n", false},
		{"unknown field", strings.Replace(line, `"sequence":1`, `"sequence":1,"sequnce":1`, 1), true},
		{"duplicate case alias", strings.Replace(line, `"sequence":1`, `"sequence":1,"Sequence":2`, 1), true},
		{"unknown payload field", strings.Replace(line, `"tool":"write"`, `"tool":"write","unexpected":true`, 1), true},
		{"extra JSON value", line + " {}", true},
		{"trailing junk", line + " junk", true},
		{"unsupported version", strings.Replace(line, `"format_version":2`, `"format_version":99`, 1), true},
		{"unknown kind", strings.Replace(line, `"kind":"start"`, `"kind":"unexpected"`, 1), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, err := DecodeRecord([]byte(tc.line))
			if (err != nil) != tc.wantErr {
				t.Fatalf("DecodeRecord() = %v, want error: %v", err, tc.wantErr)
			}
			if !tc.wantErr && r.RecordID != "r1" {
				t.Fatalf("record ID = %q, want r1", r.RecordID)
			}
		})
	}
}

func TestValidateRecord(t *testing.T) {
	for _, tc := range []struct {
		name    string
		version int
		kind    RecordKind
		start   *Start
		outcome *Outcome
		wantErr bool
	}{
		{"start", 2, KindStart, &Start{Tool: "write", Target: "notes.txt"}, nil, false},
		{"changed", 2, KindOutcome, nil, &Outcome{Effect: EffectChanged, Success: true}, false},
		{"no change", 2, KindOutcome, nil, &Outcome{Effect: EffectNoChange}, false},
		{"unknown", 2, KindOutcome, nil, &Outcome{Effect: EffectUnknown}, false},
		{"empty effect", 2, KindOutcome, nil, &Outcome{}, true},
		{"unrecognized effect", 2, KindOutcome, nil, &Outcome{Effect: "maybe"}, true},
		{"both payloads", 2, KindStart, &Start{}, &Outcome{Effect: EffectUnknown}, true},
		{"missing start", 2, KindStart, nil, nil, true},
		{"missing outcome", 2, KindOutcome, nil, nil, true},
		{"legacy version", 1, KindOutcome, nil, &Outcome{Effect: EffectUnknown}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := Record{
				FormatVersion: tc.version,
				Sequence:      1,
				RecordID:      "r1",
				SessionID:     "s1",
				TaskID:        "t1",
				AgentID:       "a1",
				OperationID:   "op1",
				Kind:          tc.kind,
				Start:         tc.start,
				Outcome:       tc.outcome,
			}
			if err := ValidateRecord(r); (err != nil) != tc.wantErr {
				t.Fatalf("ValidateRecord() = %v, want error: %v", err, tc.wantErr)
			}
		})
	}
}

func TestValidateAcceptedInput(t *testing.T) {
	base := Record{
		FormatVersion: 2, Sequence: 1, RecordID: "r1", SessionID: "s1",
		TaskID: "t1", AgentID: "a1", Kind: KindAcceptedInput,
		Input: &Input{Text: "Hello"},
	}
	for _, tc := range []struct {
		name   string
		change func(*Record)
	}{
		{"missing input", func(r *Record) { r.Input = nil }},
		{"empty text", func(r *Record) { r.Input = &Input{} }},
		{"invalid UTF-8", func(r *Record) { r.Input = &Input{Text: "\xff"} }},
		{"operation ID", func(r *Record) { r.OperationID = "op1" }},
		{"extra payload", func(r *Record) { r.Start = &Start{} }},
		{"input on operation", func(r *Record) {
			r.Kind, r.OperationID, r.Intent = KindIntent, "op1", &Intent{Tool: "write"}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := base
			tc.change(&r)
			if err := ValidateRecord(r); err == nil {
				t.Fatal("invalid input record was accepted")
			}
		})
	}
}

func TestValidateIntentRecord(t *testing.T) {
	r := Record{
		FormatVersion: 2, Sequence: 1, RecordID: "r1", SessionID: "s1",
		TaskID: "t1", AgentID: "a1", OperationID: "op1", Kind: KindIntent,
		Intent: &Intent{Tool: "write", Target: "notes.txt"},
	}
	if err := ValidateRecord(r); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		change func(*Record)
	}{
		{"missing intent", func(r *Record) { r.Intent = nil }},
		{"missing tool", func(r *Record) { r.Intent = &Intent{Target: "notes.txt"} }},
		{"extra start", func(r *Record) { r.Start = &Start{Tool: "write"} }},
		{"extra intent", func(r *Record) {
			r.Kind, r.Outcome = KindOutcome, &Outcome{Effect: EffectUnknown}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			invalid := r
			tc.change(&invalid)
			if err := ValidateRecord(invalid); err == nil {
				t.Fatal("invalid intent record was accepted")
			}
		})
	}
}
