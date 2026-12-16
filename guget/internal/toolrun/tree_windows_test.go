//go:build windows

package toolrun

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/nulifyer/guget/internal/logging"
)

var isProcessInJob = windows.NewLazySystemDLL("kernel32.dll").NewProc("IsProcessInJob")

// inJob reports whether this process belongs to a job object.
func inJob() bool {
	var result int32
	r, _, _ := isProcessInJob.Call(uintptr(windows.CurrentProcess()), 0, uintptr(unsafe.Pointer(&result)))
	return r != 0 && result != 0
}

var getConsoleProcessList = windows.NewLazySystemDLL("kernel32.dll").NewProc("GetConsoleProcessList")

// sharesTerminal reports whether this process is on the console of the
// process that started it.
func sharesTerminal() bool {
	pids := make([]uint32, 256)
	n, _, _ := getConsoleProcessList.Call(uintptr(unsafe.Pointer(&pids[0])), uintptr(len(pids)))
	return int(n) <= len(pids) && slices.Contains(pids[:n], uint32(os.Getppid()))
}

// setTitle sets the console title, as npm does.
func setTitle(title string) bool {
	p, _ := windows.UTF16PtrFromString(title)
	r, _, _ := setConsoleTitleW.Call(uintptr(unsafe.Pointer(p)))
	return r != 0
}

func consoleTitle() (string, bool) {
	buf := make([]uint16, 1024)
	n, _, _ := getConsoleTitleW.Call(uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	if n == 0 {
		return "", false
	}
	return windows.UTF16ToString(buf[:n]), true
}

// The tool is in its job before it runs a single instruction, so nothing
// it starts can escape a stop.
func TestRunPutsTheToolInItsJobBeforeItRuns(t *testing.T) {
	captureLog(t, logging.LevelNone)
	result := Run(context.Background(), fake("injob"), Options{Capture: true})
	if result.Err != nil {
		t.Fatalf("err %v, output %q", result.Err, result.Output)
	}
	if got := strings.TrimSpace(string(result.Output)); got != "in job true" {
		t.Fatalf("the tool says %q", got)
	}
}

// A tool on guget's console that sets its title leaves it as it was once it ends.
func TestRunPutsBackTheConsoleTitle(t *testing.T) {
	captureLog(t, logging.LevelNone)
	before, ok := consoleTitle()
	if !ok || !setTitle("guget title test") {
		t.Skip("no console")
	}
	t.Cleanup(func() { setTitle(before) })
	result := Run(context.Background(), fake("title"), Options{Output: os.Stderr})
	if result.Err != nil {
		t.Fatalf("err %v", result.Err)
	}
	if title, _ := consoleTitle(); title != "guget title test" {
		t.Fatalf("title %q after the run", title)
	}
}
