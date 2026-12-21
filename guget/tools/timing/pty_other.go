//go:build !linux

package main

import (
	"context"
	"errors"
	"time"
)

const ptySupported = false

func runTUI(context.Context, string, []string, []string, string) (time.Duration, int, error) {
	return 0, 0, errors.New("the TUI scenario runs on Linux only")
}
