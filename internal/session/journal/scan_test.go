package journal

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestScanRecords(t *testing.T) {
	const first = `{"format_version":2,"sequence":1,"record_id":"r1","session_id":"s1","task_id":"t1","agent_id":"a1","operation_id":"op1","kind":"start","start":{"tool":"write","target":"notes.txt"}}`
	const second = `{"format_version":2,"sequence":2,"record_id":"r2","session_id":"s1","task_id":"t1","agent_id":"a1","operation_id":"op1","kind":"outcome","outcome":{"effect":"changed","success":true}}`
	type entry struct {
		id    string
		start int64
	}
	for _, tc := range []struct {
		name, input string
		wantEntries []entry
		wantError   string
		unfinished  bool
		wantOffset  int64
	}{
		{"empty journal", "", nil, "", false, 0},
		{"complete records", first + "\r\n" + second + "\n", []entry{{"r1", 0}, {"r2", int64(len(first) + 2)}}, "", false, int64(len(first) + len(second) + 3)},
		{"unfinished record after CRLF", first + "\r\n" + second[:20], []entry{{"r1", 0}}, "journal line 2", true, int64(len(first) + 2)},
		{"complete JSON without newline", first, nil, "journal line 1", true, 0},
		{"invalid complete line", first + "\n{\n" + second + "\n", []entry{{"r1", 0}}, "journal line 2", false, int64(len(first) + 1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var entries []entry
			offset, err := scanRecords(strings.NewReader(tc.input), func(r Record, startOffset int64) error {
				entries = append(entries, entry{r.RecordID, startOffset})
				return nil
			})
			if (err != nil) != (tc.wantError != "") || err != nil && !strings.Contains(err.Error(), tc.wantError) {
				t.Fatalf("scan error = %v, want %q", err, tc.wantError)
			}
			if errors.Is(err, errUnterminatedRecord) != tc.unfinished {
				t.Fatalf("scan error = %v, want unfinished: %v", err, tc.unfinished)
			}
			if !slices.Equal(entries, tc.wantEntries) {
				t.Fatalf("record IDs and offsets = %v, want %v", entries, tc.wantEntries)
			}
			if offset != tc.wantOffset {
				t.Fatalf("offset = %d, want %d", offset, tc.wantOffset)
			}
		})
	}
}
