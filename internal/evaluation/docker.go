package evaluation

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ckyong826/gocode/evals/fixtures"
)

var imageID = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
var containerID = regexp.MustCompile(`^[0-9a-f]{64}$`)
var errSnapshot = errors.New("candidate snapshot violates file policy")

// Docker runs only on a trusted local Linux daemon. Candidate code gets no
// credentials, no network and no host mounts other than its fresh workspace.
// Container isolation is not a defense against a compromised kernel/daemon.
type Docker struct {
	path, image, user string
	poisoned          bool
}

func NewDocker(image string) (*Docker, error) {
	if runtime.GOOS != "linux" || os.Getuid() <= 0 || !imageID.MatchString(image) {
		return nil, errors.New("evaluation requires non-root Linux and a pinned local Docker image ID")
	}
	path, err := exec.LookPath("docker")
	if err != nil {
		return nil, errors.New("Docker CLI unavailable")
	}
	path, err = filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	return &Docker{path: path, image: image, user: fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid())}, nil
}

func (d *Docker) command(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, d.path, append([]string{"--host", "unix:///var/run/docker.sock"}, args...)...)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME")}
	cmd.WaitDelay = time.Second
	return cmd
}

func (d *Docker) createArgs(name, root, command string, readonly bool) []string {
	mount := "type=bind,src=" + root + ",dst=/workspace"
	if readonly {
		mount += ",readonly"
	}
	return []string{"create", "--name", name, "--pull", "never", "--network", "none",
		"--read-only", "--cap-drop", "ALL", "--security-opt", "no-new-privileges",
		"--pids-limit", "128", "--ulimit", "fsize=67108864:67108864", "--memory", "768m", "--cpus", "1", "--user", d.user,
		"--tmpfs", "/tmp:rw,nosuid,nodev,exec,size=512m", "--mount", mount, "--workdir", "/workspace",
		"--env", "HOME=/tmp", "--env", "GOCACHE=/tmp/go-cache", "--env", "GOPATH=/tmp/go",
		"--env", "GOPROXY=off", "--env", "GOSUMDB=off", "--env", "GOTOOLCHAIN=local",
		"--env", "GOMAXPROCS=2", "--env", "GOWORK=off", "--env", "GOFLAGS=", "--env", "CGO_ENABLED=0",
		"--entrypoint", "/bin/bash", d.image, "-c", command}
}

func (d *Docker) remove(name string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	out, err := d.command(ctx, "rm", "-f", name).CombinedOutput()
	if err != nil && !strings.Contains(string(out), "No such container") {
		return errors.New("isolated container cleanup failed")
	}
	return nil
}

// create before start so the exact owned container is known on cancellation.
// Cleanup is completed before returning; a failed cleanup is infrastructure failure.
func (d *Docker) execute(ctx context.Context, root, command string, readonly bool, stdout, stderr io.Writer) (exit int, err error) {
	if d.poisoned {
		return -1, errors.New("isolation backend unavailable after cleanup failure")
	}
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return -1, err
	}
	name := "gocode-eval-" + hex.EncodeToString(nonce[:])
	defer func() {
		if cleanup := d.remove(name); cleanup != nil {
			d.poisoned = true
			err = errors.Join(err, cleanup)
		}
	}()
	if strings.ContainsAny(root, ",\r\n") {
		return -1, errors.New("unsupported workspace mount path")
	}
	createCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	out, err := d.command(createCtx, d.createArgs(name, root, command, readonly)...).Output()
	if err != nil || !containerID.MatchString(strings.TrimSpace(string(out))) {
		d.poisoned = true
		return -1, errors.New("isolated container creation failed")
	}
	id := strings.TrimSpace(string(out))
	if err := ctx.Err(); err != nil {
		return -1, err
	}
	cmd := d.command(ctx, "start", "-a", id)
	cmd.Stdout, cmd.Stderr = stdout, stderr
	startErr := cmd.Run()
	if ctx.Err() != nil {
		return -1, ctx.Err()
	}
	out, err = d.command(ctx, "inspect", "--format", "{{.State.Status}} {{.State.ExitCode}}", id).Output()
	parts := strings.Fields(string(out))
	if err != nil || len(parts) != 2 || parts[0] != "exited" {
		return -1, errors.New("container did not exit cleanly")
	}
	exit, err = strconv.Atoi(parts[1])
	if err != nil || exit < 0 || exit > 255 || (startErr != nil && exit == 0) {
		return -1, errors.New("invalid container exit status")
	}
	return exit, nil
}

const maxSnapshotBytes = 2 << 20

func workspace(files map[string]string) (string, error) {
	root, err := os.MkdirTemp("", "gocode-eval-")
	if err != nil {
		return "", err
	}
	for name, text := range files {
		if !fixtures.ValidPath(name) || len(text) > maxSnapshotBytes || !utf8.ValidString(text) || strings.ContainsRune(text, 0) {
			os.RemoveAll(root)
			return "", errSnapshot
		}
		if err := os.WriteFile(filepath.Join(root, name), []byte(text), 0600); err != nil {
			os.RemoveAll(root)
			return "", err
		}
	}
	return root, nil
}

// Collect only after all candidate processes have been stopped. Reject rather
// than ignore directories, special files, links, oversized or non-text data.
func snapshot(root string, original map[string]string) (map[string]string, error) {
	info, err := os.Lstat(root)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
		return nil, errSnapshot
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	if len(entries) > 64 {
		return nil, errSnapshot
	}
	files := make(map[string]string, len(entries))
	var seen []os.FileInfo
	total := int64(0)
	for _, entry := range entries {
		name := entry.Name()
		info, err := entry.Info()
		if err != nil || !fixtures.ValidPath(name) || !info.Mode().IsRegular() ||
			info.Mode()&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0 {
			return nil, errSnapshot
		}
		if _, existed := original[name]; existed && info.Mode().Perm() != 0600 {
			return nil, errSnapshot
		}
		for _, other := range seen {
			if os.SameFile(info, other) {
				return nil, errSnapshot
			}
		}
		seen = append(seen, info)
		total += info.Size()
		if total > maxSnapshotBytes {
			return nil, errSnapshot
		}
		data, err := os.ReadFile(filepath.Join(root, name))
		if err != nil {
			return nil, err
		}
		if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
			return nil, errSnapshot
		}
		files[name] = string(data)
	}
	return files, nil
}
