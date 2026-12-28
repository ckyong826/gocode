package journal

import (
	"os"

	"golang.org/x/sys/windows"
)

// PublishStaged publishes a closed, synced file on the same volume without
// replacing a competing writer's destination. The source may be consumed.
func PublishStaged(source, target string) error {
	from, err := windows.UTF16PtrFromString(source)
	if err != nil {
		return err
	}
	to, err := windows.UTF16PtrFromString(target)
	if err != nil {
		return err
	}
	// Hard links are unavailable on some Windows filesystems and sandboxes.
	if err := windows.MoveFileEx(from, to, windows.MOVEFILE_WRITE_THROUGH); err != nil {
		return &os.LinkError{Op: "publish", Old: source, New: target, Err: err}
	}
	return nil
}
