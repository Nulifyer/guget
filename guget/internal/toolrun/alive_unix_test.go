//go:build !windows

package toolrun

import "syscall"

func processAlive(pid int) bool { return syscall.Kill(pid, 0) == nil }

// inJob and setTitle are the "injob" and "title" fake tools' Windows
// checks; their tests run on Windows only.
func inJob() bool          { return false }
func setTitle(string) bool { return false }
