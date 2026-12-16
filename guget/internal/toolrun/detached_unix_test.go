//go:build !windows

package toolrun

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/nulifyer/guget/internal/logging"
)

// startDetached is the "detached" fake tool: its child leaves the process
// group and holds the tool's output open.
func startDetached() int {
	child := exec.Command(os.Args[0])
	child.Env = append(os.Environ(), "GUGET_TOOLRUN_FAKE=hang")
	child.Stdout, child.Stderr = os.Stdout, os.Stderr
	child.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := child.Start(); err != nil {
		fmt.Println("error", err)
		return 1
	}
	fmt.Printf("child %d\n", child.Process.Pid)
	time.Sleep(time.Hour)
	return 0
}

// sharesTerminal reports whether this process is in the session, and so on
// the terminal, of the process that started it.
func sharesTerminal() bool {
	own, err := unix.Getsid(0)
	parent, parentErr := unix.Getsid(os.Getppid())
	return err == nil && parentErr == nil && own == parent
}

// A stopped run ends once the tool has exited, though a process the tool
// left running still holds its output open: esc reports the stop, and
// quitting is not held up for the pipes' time limit.
func TestRunStopReturnsWhileADetachedProcessHoldsTheOutput(t *testing.T) {
	for _, test := range []struct {
		name  string
		quit  bool
		limit time.Duration
	}{
		{"esc", false, killGrace + 2*time.Second},
		{"quit", true, quitGrace + 2*time.Second},
	} {
		t.Run(test.name, func(t *testing.T) {
			captureLog(t, logging.LevelNone)
			quitting, quit := context.WithCancel(context.Background())
			defer quit()
			ctx, cancel := context.WithCancel(WithQuit(quitting, quitting))
			defer cancel()
			reader, writer := io.Pipe()
			pids := make(chan int, 1)
			go func() {
				var seen string
				buf := make([]byte, 256)
				for {
					n, err := reader.Read(buf)
					seen += string(buf[:n])
					if i := strings.Index(seen, "child "); i >= 0 {
						if end := strings.IndexByte(seen[i:], '\n'); end > 0 {
							pid, _ := strconv.Atoi(seen[i+len("child ") : i+end])
							pids <- pid
							io.Copy(io.Discard, reader)
							return
						}
					}
					if err != nil {
						pids <- 0
						return
					}
				}
			}()
			done := make(chan Result, 1)
			go func() { done <- Run(ctx, fake("detached"), Options{Output: writer}) }()
			var pid int
			select {
			case pid = <-pids:
			case <-time.After(10 * time.Second):
				t.Fatal("the fake tool did not start its child")
			}
			if pid == 0 {
				t.Fatal("no child process ID")
			}
			t.Cleanup(func() { syscall.Kill(pid, syscall.SIGKILL) })
			stopped := time.Now()
			if test.quit {
				quit()
			} else {
				cancel()
			}
			select {
			case result := <-done:
				if !result.Stopped() {
					t.Fatalf("err %v", result.Err)
				}
				if took := time.Since(stopped); took > test.limit {
					t.Fatalf("the stop took %s, past %s", took, test.limit)
				}
			case <-time.After(waitDelay):
				t.Fatalf("Run waited for the output the detached process holds")
			}
			writer.Close()
		})
	}
}
