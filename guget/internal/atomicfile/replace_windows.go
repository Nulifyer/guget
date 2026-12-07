//go:build windows

package atomicfile

import (
	"errors"
	"unsafe"

	"golang.org/x/sys/windows"
)

func replaceFile(source, destination string, durability Durability) error {
	sourcePtr, err := windows.UTF16PtrFromString(source)
	if err != nil {
		return err
	}
	destinationPtr, err := windows.UTF16PtrFromString(destination)
	if err != nil {
		return err
	}
	err = windows.MoveFileEx(sourcePtr, destinationPtr, moveFlags(durability))
	if err == nil || durability != Buffered || !errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		return err
	}
	// MoveFileEx refuses to replace a file another handle holds open, even
	// one that shares deletion, as ReadFile's does: a save would fail while
	// the file watcher reads the manifest. A POSIX rename replaces it, and
	// the reader keeps the old contents. A Flushed write does not take
	// this way, as MOVEFILE_WRITE_THROUGH has no equivalent here; it tries
	// again instead.
	if posixRename(source, destination) == nil {
		return nil
	}
	return err
}

// moveFlags makes a Flushed rename durable before MoveFileEx returns.
func moveFlags(durability Durability) uint32 {
	flags := uint32(windows.MOVEFILE_REPLACE_EXISTING)
	if durability == Flushed {
		flags |= windows.MOVEFILE_WRITE_THROUGH
	}
	return flags
}

// fileRenameInfo is FILE_RENAME_INFO with its Flags member, as
// FileRenameInfoEx takes it; FileName runs past the struct.
type fileRenameInfo struct {
	Flags          uint32
	RootDirectory  windows.Handle
	FileNameLength uint32
	FileName       [1]uint16
}

const (
	fileRenameFlagReplaceIfExists = 0x1
	fileRenameFlagPOSIXSemantics  = 0x2
)

// posixRename renames source over destination with POSIX semantics
// (Windows 10 1809 and later, NTFS): destination is replaced even while
// other handles that share deletion hold it open.
func posixRename(source, destination string) error {
	sourcePtr, err := windows.UTF16PtrFromString(verbatimPath(source))
	if err != nil {
		return err
	}
	handle, err := windows.CreateFile(sourcePtr, windows.DELETE|windows.SYNCHRONIZE,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(handle)
	name, err := windows.UTF16FromString(verbatimPath(destination))
	if err != nil {
		return err
	}
	size := unsafe.Offsetof(fileRenameInfo{}.FileName) + uintptr(len(name))*2
	buffer := make([]uint64, (size+7)/8)
	info := (*fileRenameInfo)(unsafe.Pointer(&buffer[0]))
	info.Flags = fileRenameFlagReplaceIfExists | fileRenameFlagPOSIXSemantics
	info.FileNameLength = uint32(len(name)-1) * 2
	copy(unsafe.Slice(&info.FileName[0], len(name)), name)
	return windows.SetFileInformationByHandle(handle, windows.FileRenameInfoEx, (*byte)(unsafe.Pointer(&buffer[0])), uint32(size))
}
