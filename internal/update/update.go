// Package update handles release discovery and explicit installation. It is
// a client concern, never a capability exposed to the agent.
package update

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"time"
)

const latestURL = "https://api.github.com/repos/ckyong826/gocode/releases/latest"
const interval = 24 * time.Hour

var stable = regexp.MustCompile(`^v(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})$`)

func newer(current, latest string) bool {
	a, b := stable.FindStringSubmatch(current), stable.FindStringSubmatch(latest)
	if a == nil || b == nil {
		return false
	}
	for i := 1; i <= 3; i++ {
		x, _ := strconv.Atoi(a[i])
		y, _ := strconv.Atoi(b[i])
		if x != y {
			return y > x
		}
	}
	return false
}

func fetchLatest(ctx context.Context, client *http.Client, url string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "GoCode-release-check")
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("release lookup returned HTTP %d", resp.StatusCode)
	}
	const limit = 1 << 20
	raw, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || len(raw) > limit {
		return "", errors.New("invalid release response")
	}
	var release struct {
		Tag        string `json:"tag_name"`
		Draft      bool   `json:"draft"`
		Prerelease bool   `json:"prerelease"`
	}
	if json.Unmarshal(raw, &release) != nil || release.Draft || release.Prerelease || !stable.MatchString(release.Tag) {
		return "", errors.New("no valid stable release")
	}
	return release.Tag, nil
}

func latest(ctx context.Context) (string, error) {
	client := &http.Client{
		Timeout: 5 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	return fetchLatest(ctx, client, latestURL)
}

type cachedCheck struct {
	Checked time.Time `json:"checked"`
	Latest  string    `json:"latest"`
}

func readCache(path string) cachedCheck {
	var cache cachedCheck
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 4096 {
		return cache
	}
	raw, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(raw, &cache) != nil {
		return cachedCheck{}
	}
	return cache
}

func saveCache(path string, cache cachedCheck) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".update-check-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(cache)
	err = errors.Join(err, f.Close())
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

func notice(ctx context.Context, current, dir string, now time.Time, lookup func(context.Context) (string, error)) string {
	if !stable.MatchString(current) || dir == "" || ctx.Err() != nil {
		return ""
	}
	path := filepath.Join(dir, "update-check.json")
	cache := readCache(path)
	age := now.Sub(cache.Checked)
	if cache.Checked.IsZero() || age < 0 || age >= interval {
		// If private cache storage is unavailable, skip the automatic check.
		if err := os.MkdirAll(dir, 0700); err != nil {
			return ""
		}
		// Reserve the check before contacting the network. A failed lookup
		// is also throttled; concurrent processes may race on this cache.
		cache = cachedCheck{Checked: now}
		if err := saveCache(path, cache); err != nil {
			return ""
		}
		if tag, err := lookup(ctx); err == nil && stable.MatchString(tag) {
			cache.Latest = tag
			_ = saveCache(path, cache)
		}
	}
	if newer(current, cache.Latest) {
		return "GoCode " + cache.Latest + " available. Exit and run gocode update."
	}
	return ""
}

// Notice runs on the client's asynchronous startup command. It does not install.
func Notice(ctx context.Context, current, dir string) string {
	if os.Getenv("GOCODE_NO_UPDATE_CHECK") == "1" {
		return ""
	}
	return notice(ctx, current, dir, time.Now(), latest)
}

func perform(ctx context.Context, current string, lookup func(context.Context) (string, error), install func(context.Context, string) error) (bool, error) {
	if !stable.MatchString(current) {
		return false, errors.New("update is available only in stable release builds")
	}
	tag, err := lookup(ctx)
	if err != nil {
		return false, err
	}
	if !stable.MatchString(tag) {
		return false, errors.New("invalid stable release tag")
	}
	if !newer(current, tag) {
		return false, nil
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if err := install(ctx, tag); err != nil {
		return false, err
	}
	return true, nil
}
