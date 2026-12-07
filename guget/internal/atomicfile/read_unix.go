//go:build !windows

package atomicfile

import "os"

// A rename never conflicts with an open file outside Windows.
func openShared(path string) (*os.File, error) { return os.Open(path) }

func sharingViolation(error) bool { return false }
