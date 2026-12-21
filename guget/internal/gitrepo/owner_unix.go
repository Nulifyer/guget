//go:build !windows

package gitrepo

import (
	"os"
	"syscall"
)

// ownedByCurrentUser follows git's ownership check for safe.directory. Under
// root git compares against SUDO_UID, so root is left to git.
func ownedByCurrentUser(path string) (bool, error) {
	uid := os.Geteuid()
	if uid == 0 {
		return false, nil
	}
	info, err := os.Lstat(path)
	if err != nil {
		return false, err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(st.Uid) == uid, nil
}
