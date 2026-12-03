package main

import (
	"bytes"
	"context"
	"path/filepath"
	"runtime/debug"
	"strings"
	"testing"
)

func TestReleaseVersionWithoutConfiguration(t *testing.T) {
	t.Setenv("GOCODE_HOME", filepath.Join(t.TempDir(), "missing"))
	t.Setenv("OPENAI_API_KEY", "")
	t.Setenv("DEEPSEEK_API_KEY", "")
	var out, diagnostics bytes.Buffer
	if code := run(context.Background(), []string{"--version"}, &out, &diagnostics); code != 0 {
		t.Fatalf("version failed: %d %s", code, diagnostics.String())
	}
	if !strings.HasPrefix(out.String(), "gocode ") || !strings.Contains(out.String(), releaseVersion) || diagnostics.Len() != 0 {
		t.Fatalf("unexpected version output: %q %q", out.String(), diagnostics.String())
	}
}

func TestReleaseVersionIncludesBuildIdentity(t *testing.T) {
	info := &debug.BuildInfo{Settings: []debug.BuildSetting{
		{Key: "vcs.revision", Value: "abc123"},
		{Key: "vcs.modified", Value: "true"},
	}}
	got := versionText("v0.1.0-dev", info)
	if got != "gocode v0.1.0-dev (commit abc123, dirty)" {
		t.Fatalf("unexpected build identity: %s", got)
	}
	if got := versionText("dev", nil); got != "gocode dev (commit unknown)" {
		t.Fatalf("missing build identity misrepresented: %s", got)
	}
}

func TestDevelopmentUpdateRequiresStableBuild(t *testing.T) {
	var out, diagnostics bytes.Buffer
	if releaseVersion != "dev" {
		t.Skip("source-build test")
	}
	if code := run(context.Background(), []string{"update"}, &out, &diagnostics); code != 1 || !strings.Contains(diagnostics.String(), "stable release") {
		t.Fatalf("development update: %d %s", code, diagnostics.String())
	}
	diagnostics.Reset()
	if code := run(context.Background(), []string{"update", "extra"}, &out, &diagnostics); code != 2 {
		t.Fatalf("update accepted unexpected argument: %d", code)
	}
}
