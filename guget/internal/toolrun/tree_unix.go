//go:build !windows

package toolrun

import (
	"os/exec"
	"sync"
	"syscall"
	"time"
)

// processTree stops a tool and every process it started. On Unix the tool
// runs in a session, and so a process group, of its own: one signal
// reaches all of them, SIGTERM first, so the tool can clean up, then
// SIGKILL after killGrace. A process that left the group (setsid, as a
// daemon does) is not reached and keeps running.
// The new session has no terminal, so a program that asks on /dev/tty
// rather than standard input (ssh, git, sudo) fails at once. In guget's
// session it would draw over the TUI, take its keys, or stop for good as a
// background process that reads the terminal.
// A tool given guget's terminal directly stays in the terminal's group, so
// it can still use the terminal and the user's Ctrl+C reaches it; stopping
// it kills the tool alone.
type processTree struct {
	cmd     *exec.Cmd
	group   bool
	mu      sync.Mutex
	stopped bool
	killer  *time.Timer
}

func newProcessTree(cmd *exec.Cmd, noTerminal bool) *processTree {
	if noTerminal {
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	}
	return &processTree{cmd: cmd, group: noTerminal}
}

func (t *processTree) started() {}

// stop is exec.Cmd.Cancel: it runs when the run's context ends. quit
// shortens the grace before the kill, for guget quitting.
func (t *processTree) stop(quit bool) error {
	if !t.group {
		return t.cmd.Process.Kill()
	}
	pid := t.cmd.Process.Pid
	t.mu.Lock()
	defer t.mu.Unlock()
	t.stopped = true
	if err := syscall.Kill(-pid, syscall.SIGTERM); err != nil {
		return t.cmd.Process.Kill()
	}
	grace := killGrace
	if quit {
		grace = quitGrace
	}
	t.killer = time.AfterFunc(grace, func() { syscall.Kill(-pid, syscall.SIGKILL) })
	return nil
}

// release runs after the tool exits. A stopped tool's children may outlive
// it; they are killed now.
func (t *processTree) release() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.killer != nil {
		t.killer.Stop()
	}
	if t.stopped && t.cmd.Process != nil {
		syscall.Kill(-t.cmd.Process.Pid, syscall.SIGKILL)
	}
}

// holdConsoleTitle does nothing outside Windows: a tool there sets a
// terminal's title only through its output, which guget reads.
func holdConsoleTitle() (release func()) { return func() {} }
