//go:build windows

package edit

import (
	"errors"
	"fmt"
	"os"

	"github.com/nulifyer/guget/internal/atomicfile"
	"golang.org/x/sys/windows"
)

// ownerFileIdentity is path's file ID and its number of hard links. It
// opens path sharing it with a replacement: another save renaming over it at
// that moment neither fails this open nor is held up.
func ownerFileIdentity(path string) (string, uint64, error) {
	file, err := atomicfile.OpenShared(path)
	if err != nil {
		return "", 0, err
	}
	defer file.Close()
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(windows.Handle(file.Fd()), &info); err != nil {
		return "", 0, err
	}
	return fmt.Sprintf("file:%d:%d:%d", info.VolumeSerialNumber, info.FileIndexHigh, info.FileIndexLow), uint64(info.NumberOfLinks), nil
}

func tryLockOwner(file *os.File) (bool, error) {
	err := windows.LockFileEx(windows.Handle(file.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &windows.Overlapped{})
	if errors.Is(err, windows.ERROR_LOCK_VIOLATION) || errors.Is(err, windows.ERROR_IO_PENDING) {
		return false, nil
	}
	return err == nil, err
}

func unlockOwner(file *os.File) error {
	return windows.UnlockFileEx(windows.Handle(file.Fd()), 0, 1, 0, &windows.Overlapped{})
}
