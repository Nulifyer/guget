package main

import (
	"fmt"
	"os"
	"runtime"
	"testing"
	"time"
)

// hangLimit ends a test that would otherwise wait forever. It says nothing
// about speed: a slow machine must never reach it.
const hangLimit = 30 * time.Second

// lateAfter is when a wait is worth a note, though not a failure.
const lateAfter = time.Second

// goroutineStacks is every goroutine's stack, for a wait that did not end.
func goroutineStacks() string {
	buf := make([]byte, 1<<20)
	return string(buf[:runtime.Stack(buf, true)])
}

// noteLate records a wait that ended late, with the stacks taken while it
// was late, in the CI run's summary: go test hides the log of a test that
// passes.
func noteLate(t *testing.T, what string, took time.Duration, stacks string) {
	t.Helper()
	t.Logf("%s took %s", what, took.Round(time.Millisecond))
	path := os.Getenv("GITHUB_STEP_SUMMARY")
	if path == "" {
		return
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintf(f, "%s: %s took %s\n\n```\n%s\n```\n", t.Name(), what, took.Round(time.Millisecond), stacks)
}
