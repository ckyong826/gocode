package evaluation

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestE112_DockerArgumentsNoNetworkOrSecrets(t *testing.T) {
	d := Docker{image: "sha256:example", user: "1000:1000"}
	args := d.createArgs("test", "/tmp/workspace", "go test ./...", true)
	for _, want := range []string{"none", "ALL", "no-new-privileges", "never", "type=bind,src=/tmp/workspace,dst=/workspace,readonly", "1000:1000", "GOPROXY=off"} {
		if !slices.Contains(args, want) {
			t.Fatalf("missing isolation option %q", want)
		}
	}
	t.Setenv("DEEPSEEK_API_KEY", "private")
	if strings.Contains(strings.Join(d.command(context.Background(), args...).Env, " "), "private") {
		t.Fatal("credential inherited")
	}
}

func TestE113_SnapshotRejectsUnexpectedEntries(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux snapshot permission policy")
	}
	root, err := workspace(map[string]string{"a.go": "source"})
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(root)
	if _, err := snapshot(root, map[string]string{"a.go": "source"}); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/etc/passwd", filepath.Join(root, "link.go")); err != nil {
		t.Fatal(err)
	}
	if _, err := snapshot(root, nil); err == nil {
		t.Fatal("symlink accepted")
	}
}
