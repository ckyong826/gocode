package tool

import (
	"context"
	"crypto/sha256"
	"fmt"
)

// For native write/edit, bind approval to a bounded content snapshot and
// existence state. The operation still enforces its own path checks.
func (e *Executor) mutationPrecondition(ctx context.Context, name string, args Arguments) (string, error) {
	w := e.registry.workspace
	if w == nil || (name != "write" && name != "edit") {
		return "", nil
	}
	path, err := pathArg(args)
	if err != nil {
		return "", err
	}
	_, info, err := w.resolve(path, name == "write")
	if err != nil {
		return "", err
	}
	if info == nil {
		return "absent", nil
	}
	data, err := w.read(ctx, path)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("present:%x:%d", sha256.Sum256([]byte(data)), info.Mode().Perm()), nil
}
