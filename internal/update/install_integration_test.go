package update

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// CI supplies real versioned artifacts. Normal unit tests need no artifacts,
// network access beyond loopback, credentials, or changes to the user's install.
func TestStableUpdateIntegration(t *testing.T) {
	old, assets := os.Getenv("GOCODE_TEST_STABLE_INSTALLED"), os.Getenv("GOCODE_TEST_STABLE_NEW")
	if old == "" || assets == "" {
		t.Skip("stable release fixtures are supplied by the packaging job")
	}
	if runtime.GOARCH != "amd64" || (runtime.GOOS != "linux" && runtime.GOOS != "windows") {
		t.Skip("unsupported native release target")
	}
	home := t.TempDir()
	dest := filepath.Join(home, ".local", "bin")
	exeName := "gocode"
	if runtime.GOOS == "windows" {
		dest = filepath.Join(home, "GoCode", "bin")
		exeName += ".exe"
	}
	if err := os.MkdirAll(dest, 0700); err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(dest, exeName)
	original, err := os.ReadFile(old)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exe, original, 0700); err != nil {
		t.Fatal(err)
	}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Error("release discovery leaked credentials")
		}
		fmt.Fprint(w, `{"tag_name":"v0.2.0","draft":false,"prerelease":false}`)
	}))
	defer s.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	lookup := func(ctx context.Context) (string, error) {
		return fetchLatest(ctx, s.Client(), s.URL)
	}
	install := func(directory string) func(context.Context, string) error {
		return func(ctx context.Context, tag string) error {
			return installReleaseAt(ctx, tag, exe, home, home, os.Getenv("SystemRoot"), directory, os.Stdout, os.Stderr)
		}
	}
	bad := t.TempDir()
	entries, err := os.ReadDir(assets)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		data, err := os.ReadFile(filepath.Join(assets, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if strings.HasSuffix(entry.Name(), ".sha256") {
			data = []byte("invalid checksum\n")
		}
		if err := os.WriteFile(filepath.Join(bad, entry.Name()), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if changed, err := perform(ctx, "v0.1.0", lookup, install(bad)); err == nil || changed {
		t.Fatal("corrupt stable release was accepted")
	}
	after, err := os.ReadFile(exe)
	if err != nil || !bytes.Equal(original, after) {
		t.Fatal("failed upgrade modified the old installation")
	}
	if changed, err := perform(ctx, "v0.1.0", lookup, install(assets)); err != nil || !changed {
		t.Fatalf("stable update failed: changed=%v, err=%v", changed, err)
	}
	identity, err := exec.CommandContext(ctx, exe, "--version").CombinedOutput()
	if err != nil || !strings.HasPrefix(string(identity), "gocode v0.2.0 (commit ") {
		t.Fatalf("installed version: %s (%v)", identity, err)
	}
}
