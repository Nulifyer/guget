//go:build !windows

package edit

import (
	"errors"
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

// ownerFileIdentity is path's file ID and its number of hard links.
func ownerFileIdentity(path string) (string, uint64, error) {
	var info unix.Stat_t
	if err := unix.Stat(path, &info); err != nil {
		return "", 0, err
	}
	return fmt.Sprintf("file:%d:%d", info.Dev, info.Ino), uint64(info.Nlink), nil
}

func tryLockOwner(file *os.File) (bool, error) {
	err := unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB)
	if errors.Is(err, unix.EWOULDBLOCK) || errors.Is(err, unix.EAGAIN) {
		return false, nil
	}
	return err == nil, err
}

func unlockOwner(file *os.File) error {
	return unix.Flock(int(file.Fd()), unix.LOCK_UN)
}
