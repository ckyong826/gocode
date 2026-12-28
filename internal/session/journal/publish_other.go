//go:build !windows

package journal

import "os"

// PublishStaged publishes a closed, synced file without replacing an existing target.
// The caller cleans up the staging path if it still exists.
func PublishStaged(source, target string) error {
	return os.Link(source, target)
}
