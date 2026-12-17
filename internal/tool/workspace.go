package tool

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

const maxFileBytes = 1 << 20

var errWorkspace = errors.New("workspace path is invalid or inaccessible")

// workspace rejects traversal, links and non-regular files. Go 1.23 path
// checks are not race-proof against concurrent hostile filesystem mutation.
// This is a native-tool boundary, not an OS sandbox.
type workspace struct {
	root string
}

func newWorkspace(root string) (workspace, error) {
	if root == "" {
		return workspace{}, errWorkspace
	}
	absolute, err := filepath.Abs(root)
	if err != nil {
		return workspace{}, errWorkspace
	}
	resolved, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return workspace{}, errWorkspace
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.IsDir() {
		return workspace{}, errWorkspace
	}
	return workspace{root: resolved}, nil
}

func validPath(name string) bool {
	if name == "." || !fs.ValidPath(name) || strings.ContainsAny(name, "\\:\x00") {
		return false
	}
	for _, part := range strings.Split(name, "/") {
		if strings.TrimRight(part, ". ") != part || strings.ContainsAny(part, "<>|\"?*") {
			return false
		}
		base := strings.ToUpper(strings.TrimSpace(strings.SplitN(part, ".", 2)[0]))
		if base == "CON" || base == "PRN" || base == "AUX" || base == "NUL" || base == "CONIN$" || base == "CONOUT$" ||
			((strings.HasPrefix(base, "COM") || strings.HasPrefix(base, "LPT")) && strings.Contains("123456789¹²³", strings.TrimPrefix(strings.TrimPrefix(base, "COM"), "LPT")) && len([]rune(base)) == 4) {
			return false
		}
	}
	_, err := filepath.Localize(name)
	return err == nil
}

// resolve checks every existing component, including junctions detected by
// EvalSymlinks. Missing final files are allowed only for write. Parent
// directories must already exist. The root is rechecked on each access.
func (w workspace) resolve(name string, create bool) (string, fs.FileInfo, error) {
	return w.resolvePath(name, create, false)
}

func (w workspace) resolvePath(name string, create, directory bool) (string, fs.FileInfo, error) {
	if !(directory && name == ".") && !validPath(name) {
		return "", nil, errWorkspace
	}
	root, err := filepath.EvalSymlinks(w.root)
	if err != nil || !samePath(root, w.root) {
		return "", nil, errWorkspace
	}
	if name == "." && directory {
		info, err := os.Lstat(root)
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return "", nil, errWorkspace
		}
		return root, info, nil
	}
	current := w.root
	parts := strings.Split(name, "/")
	for i, part := range parts {
		current = filepath.Join(current, part)
		last := i == len(parts)-1
		info, err := os.Lstat(current)
		if errors.Is(err, fs.ErrNotExist) && last && create {
			return current, nil, nil
		}
		if err != nil || info.Mode()&os.ModeSymlink != 0 {
			return "", nil, errWorkspace
		}
		resolved, err := filepath.EvalSymlinks(current)
		if err != nil || !samePath(resolved, current) {
			return "", nil, errWorkspace
		}
		if last {
			if (directory && !info.IsDir()) || (!directory && !info.Mode().IsRegular()) {
				return "", nil, errWorkspace
			}
			return current, info, nil
		}
		if !info.IsDir() {
			return "", nil, errWorkspace
		}
	}
	return "", nil, errWorkspace
}

func samePath(a, b string) bool {
	rel, err := filepath.Rel(a, b)
	return err == nil && rel == "."
}

func (w workspace) read(ctx context.Context, name string) (string, error) {
	content, _, err := w.readBounded(ctx, name, maxFileBytes+1)
	return content, err
}

// readBounded accounts for every byte consumed, even if the file is rejected.
// A limit at or below maxFileBytes cannot distinguish EOF from a cut-off
// file when exhausted, so conservatively reject that file.
func (w workspace) readBounded(ctx context.Context, name string, budget int) (string, int, error) {
	path, expected, err := w.resolve(name, false)
	if err != nil {
		return "", 0, err
	}
	if err := ctx.Err(); err != nil {
		return "", 0, err
	}
	f, err := os.Open(path)
	if err != nil {
		return "", 0, errWorkspace
	}
	defer f.Close()
	actual, err := f.Stat()
	if err != nil || !actual.Mode().IsRegular() || !os.SameFile(expected, actual) {
		return "", 0, errWorkspace
	}
	limit := min(budget, maxFileBytes+1)
	data, err := io.ReadAll(io.LimitReader(f, int64(limit)))
	n := len(data)
	if err != nil {
		return "", n, errors.New("cannot read file")
	}
	if n == limit && limit <= maxFileBytes {
		return "", n, errors.New("search byte budget exhausted")
	}
	if n > maxFileBytes || !utf8.Valid(data) || strings.ContainsRune(string(data), 0) {
		return "", n, errors.New("file exceeds text size limit or is not UTF-8 text")
	}
	return string(data), n, ctx.Err()
}

// Replace rather than truncate: this avoids mutating another hard link to the
// destination inode. Recheck the target before replacement. Rename behavior
// is platform-dependent; no atomicity or rollback guarantee is advertised.
func (w workspace) replace(ctx context.Context, name, content string, create bool, expected *string) error {
	path, info, err := w.resolve(name, create)
	if err != nil {
		return err
	}
	if len(content) > maxFileBytes || !utf8.ValidString(content) || strings.ContainsRune(content, 0) {
		return errors.New("content exceeds text size limit or is not UTF-8 text")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".gocode-*")
	if err != nil {
		return errors.New("cannot create temporary file")
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	defer f.Close()
	if info != nil {
		if err := f.Chmod(info.Mode().Perm()); err != nil {
			return errors.New("cannot preserve file permissions")
		}
	}
	if _, err := io.WriteString(f, content); err != nil {
		return errors.New("cannot write file")
	}
	if err := f.Close(); err != nil {
		return errors.New("cannot close temporary file")
	}
	_, latest, err := w.resolve(name, create)
	if err != nil || (info == nil) != (latest == nil) || (info != nil && !os.SameFile(info, latest)) {
		return errWorkspace
	}
	if expected != nil {
		current, err := w.read(ctx, name)
		if err != nil || current != *expected {
			return errors.New("file changed during edit")
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if guard, ok := ctx.Value(mutationCommitKey{}).(func(context.Context) error); ok {
		if err := guard(ctx); err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return errors.New("cannot replace file")
	}
	return nil
}
