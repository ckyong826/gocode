package update

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestStableVersionComparison(t *testing.T) {
	for _, tc := range []struct {
		current, latest string
		want            bool
	}{
		{"v0.1.9", "v0.1.10", true},
		{"v1.0.0", "v0.99.0", false},
		{"v1.0.0", "v1.0.0", false},
		{"v0.1.0", "v0.2.0-rc.1", false},
		{"dev", "v1.0.0", false},
		{"v0.1.0-dev", "v1.0.0", false},
		{"v0.1.0", "v01.2.0", false},
	} {
		if got := newer(tc.current, tc.latest); got != tc.want {
			t.Fatalf("%s -> %s: %v", tc.current, tc.latest, got)
		}
	}
}

func TestNoticeCachesSuccessAndFailure(t *testing.T) {
	now := time.Now()
	calls := 0
	dir := t.TempDir()
	latest := func(context.Context) (string, error) {
		calls++
		return "v0.2.0", nil
	}
	for _, at := range []time.Time{now, now.Add(time.Hour)} {
		if got := notice(context.Background(), "v0.1.0", dir, at, latest); !strings.Contains(got, "v0.2.0") {
			t.Fatal("missing notice:", got)
		}
	}
	if calls != 1 {
		t.Fatal("repeated network check")
	}
	fail := func(context.Context) (string, error) {
		calls++
		return "", errors.New("offline")
	}
	for _, at := range []time.Time{now.Add(25 * time.Hour), now.Add(26 * time.Hour)} {
		if got := notice(context.Background(), "v0.1.0", dir, at, fail); got != "" {
			t.Fatal("unexpected notice:", got)
		}
	}
	if calls != 2 {
		t.Fatal("failure was not rate limited")
	}
}

func TestLatestRejectsDraftAndPrerelease(t *testing.T) {
	for _, body := range []string{
		`{"tag_name":"v0.2.0","draft":true}`,
		`{"tag_name":"v0.2.0","prerelease":true}`,
		`{"tag_name":"v0.2.0-rc.1"}`,
		`{"tag_name":"../../bad"}`,
	} {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "" {
				t.Error("unexpected authorization")
			}
			_, _ = w.Write([]byte(body))
		}))
		_, err := fetchLatest(context.Background(), s.Client(), s.URL)
		s.Close()
		if err == nil {
			t.Fatalf("accepted %s", body)
		}
	}
}

func TestExplicitUpdateDecision(t *testing.T) {
	calls := 0
	install := func(context.Context, string) error {
		calls++
		return nil
	}
	latest := func(context.Context) (string, error) { return "v0.2.0", nil }
	if _, err := perform(context.Background(), "dev", latest, install); err == nil || calls != 0 {
		t.Fatal("development build allowed update")
	}
	if changed, err := perform(context.Background(), "v0.2.0", latest, install); err != nil || changed || calls != 0 {
		t.Fatal("reinstalled same version")
	}
	if changed, err := perform(context.Background(), "v0.1.0", latest, install); err != nil || !changed || calls != 1 {
		t.Fatal("update did not call installer")
	}
}

func TestInvalidCacheAndDevBuild(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "update-check.json"), []byte("invalid"), 0600); err != nil {
		t.Fatal(err)
	}
	if got := notice(context.Background(), "v0.1.0", dir, time.Now(), func(context.Context) (string, error) {
		return "v0.2.0", nil
	}); !strings.Contains(got, "v0.2.0") {
		t.Fatal("invalid cache prevented check:", got)
	}
	if got := notice(context.Background(), "dev", dir, time.Now(), func(context.Context) (string, error) {
		t.Fatal("dev must never check network")
		return "", nil
	}); got != "" {
		t.Fatal(got)
	}
}

func TestExplicitUpdateFailureAndOptOut(t *testing.T) {
	t.Setenv("GOCODE_NO_UPDATE_CHECK", "1")
	dir := t.TempDir()
	if got := Notice(context.Background(), "v0.1.0", dir); got != "" {
		t.Fatal(got)
	}
	if _, err := os.Stat(filepath.Join(dir, "update-check.json")); !os.IsNotExist(err) {
		t.Fatal("disabled check wrote cache")
	}
	want := errors.New("installer failure")
	changed, err := perform(context.Background(), "v0.1.0", func(context.Context) (string, error) {
		return "v0.2.0", nil
	}, func(context.Context, string) error { return want })
	if changed || !errors.Is(err, want) {
		t.Fatal("failed update reported success")
	}
}
