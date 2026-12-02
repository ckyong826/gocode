package evaluation

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"regexp"
	"strings"
	"time"
)

var testName = regexp.MustCompile(`^Test[A-Za-z0-9_]+$`)

type boundedLog struct {
	bytes.Buffer
	truncated bool
}

func (b *boundedLog) Write(p []byte) (int, error) {
	n := min(len(p), (1<<20)-b.Len())
	_, _ = b.Buffer.Write(p[:n])
	b.truncated = b.truncated || n < len(p)
	return len(p), nil
}

func (d *Docker) Check(ctx context.Context, files map[string]string, name string) (result CheckResult, err error) {
	if !testName.MatchString(name) {
		return result, errors.New("invalid test selector")
	}
	root, err := workspace(files)
	if err != nil {
		return result, err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(root)) }()
	runCtx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	var output boundedLog
	exit, err := d.execute(runCtx, root, "go test -json -count=1 -run '^"+name+"$' ./...", true, &output, io.Discard)
	if err != nil || output.truncated {
		return result, errors.New("isolated grader failed to return complete output")
	}
	return parseTestResult(output.String(), name, exit)
}

// Require an actual named test event, not just exit 0. This is independent
// smoke grading, not a tamper-proof adversarial Go test harness.
func parseTestResult(data, name string, exit int) (CheckResult, error) {
	var passed, failed, pkgPass, pkgFail, started bool
	for _, line := range strings.Split(data, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var event struct{ Action, Test, Package string }
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			return CheckResult{}, errors.New("invalid Go test event stream")
		}
		if event.Test == name {
			switch event.Action {
			case "run":
				started = true
			case "pass":
				passed = true
			case "fail":
				failed = true
			}
		}
		if event.Test == "" && event.Package != "" {
			pkgPass = pkgPass || event.Action == "pass"
			pkgFail = pkgFail || event.Action == "fail"
		}
	}
	return CheckResult{
		Passed: started && passed && !failed && pkgPass && !pkgFail && exit == 0,
		Failed: started && failed && !passed && pkgFail && exit != 0,
	}, nil
}

// Probe checks the actual isolated execution path before a live suite can use
// it. A separate integration test checks a host canary and independent grading.
func (d *Docker) Probe(ctx context.Context) (err error) {
	root, err := workspace(map[string]string{"probe.txt": "fixture"})
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(root)) }()
	runCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	command := `test "$(id -u)" != 0 && test -r probe.txt && test ! -e /var/run/docker.sock && test -z "${OPENAI_API_KEY:-}${DEEPSEEK_API_KEY:-}" && ! touch /workspace/forbidden && test "$(wc -l </proc/net/route)" -eq 1 && go version >/dev/null`
	exit, err := d.execute(runCtx, root, command, true, io.Discard, io.Discard)
	if err != nil || exit != 0 {
		return errors.New("isolated execution probe failed")
	}
	return nil
}
