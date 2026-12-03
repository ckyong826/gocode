package client

import (
	"reflect"
	"testing"
)

func TestSplitEditorCommand(t *testing.T) {
	for _, tc := range []struct {
		command string
		want    []string
	}{
		{`code --wait --profile "Go Dev"`, []string{"code", "--wait", "--profile", "Go Dev"}},
		{`"C:\Program Files\Editor\editor.exe" --wait ""`, []string{`C:\Program Files\Editor\editor.exe`, "--wait", ""}},
		{`editor 'a b' --flag="one two"`, []string{"editor", "a b", "--flag=one two"}},
	} {
		got, err := splitEditorCommand(tc.command)
		if err != nil || !reflect.DeepEqual(got, tc.want) {
			t.Fatalf("%q: got %q, want %q; %v", tc.command, got, tc.want, err)
		}
	}
	for _, command := range []string{"", "   ", `"" --wait`, `editor "unclosed`} {
		if _, err := splitEditorCommand(command); err == nil {
			t.Fatalf("accepted malformed editor command %q", command)
		}
	}
}
