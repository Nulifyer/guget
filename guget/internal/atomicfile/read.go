package atomicfile

import (
	"github.com/nulifyer/guget/internal/timing"
	"io"
	"os"
	"time"
)

// ReadFile reads the file at path the way os.ReadFile does, but never fails
// because WriteFile is replacing it at the same moment.
//
// On Windows the rename that replaces a file holds it open for deletion
// while it runs, and a reader that opens it without sharing deletion, as
// os.ReadFile does, fails with a sharing violation: a manifest guget saves
// while the file watcher or a lockfile job reads it. ReadFile opens the
// file sharing reading, writing and deletion (OpenShared), so a
// replacement does not fail this read, and a Buffered one is not refused
// while the read holds the file either; the read sees the old contents or
// the new ones whole.
func ReadFile(path string) ([]byte, error) {
	sp := timing.Begin(timing.Disk, "read", path)
	defer sp.End()
	file, err := OpenShared(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return io.ReadAll(file)
}

// OpenShared opens path for reading without keeping a replacement or a
// deletion from going ahead while it is open. A sharing violation, from
// another program that holds the file exclusively for a moment, is tried
// again for a short while.
func OpenShared(path string) (*os.File, error) {
	for attempt := 1; ; attempt++ {
		file, err := openShared(path)
		if err == nil || !sharingViolation(err) || attempt == openAttempts {
			return file, err
		}
		time.Sleep(openRetryDelay)
	}
}

const (
	openAttempts   = 20
	openRetryDelay = 5 * time.Millisecond
)
