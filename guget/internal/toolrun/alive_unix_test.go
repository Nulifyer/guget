//go:build !windows

package toolrun

import "syscall"

func processAlive(pid int) bool { return syscall.Kill(pid, 0) == nil }
