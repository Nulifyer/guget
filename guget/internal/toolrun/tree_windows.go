//go:build windows

package toolrun

import (
	"os/exec"
	"strconv"
	"sync"

	"golang.org/x/sys/windows"
)

// processTree stops a tool and every process it started. On Windows the
// tool is put in a job object as soon as it starts; the processes it starts
// join the job, and stopping terminates the whole job. When the job cannot
// be made, taskkill /T stops the tree by parent process instead.
type processTree struct {
	cmd     *exec.Cmd
	mu      sync.Mutex
	job     windows.Handle
	stopped bool
}

func newProcessTree(cmd *exec.Cmd, _ bool) *processTree {
	return &processTree{cmd: cmd}
}

// started puts the running tool in a new job object.
func (t *processTree) started() {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return
	}
	process, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(t.cmd.Process.Pid))
	if err != nil {
		windows.CloseHandle(job)
		return
	}
	defer windows.CloseHandle(process)
	if err := windows.AssignProcessToJobObject(job, process); err != nil {
		windows.CloseHandle(job)
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.stopped {
		// Stopped while the job was being made.
		windows.TerminateJobObject(job, 1)
	}
	t.job = job
}

// stop is exec.Cmd.Cancel: it runs when the run's context ends. Windows
// terminates the job at once, so quitting needs nothing faster.
func (t *processTree) stop(bool) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.stopped = true
	if t.job != 0 && windows.TerminateJobObject(t.job, 1) == nil {
		return nil
	}
	kill := exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(t.cmd.Process.Pid))
	if kill.Run() == nil {
		return nil
	}
	return t.cmd.Process.Kill()
}

// release runs after the tool exits. A stopped tool's children may outlive
// it; they are terminated with the job. A tool that finished leaves its
// processes alone, such as Gradle's daemon.
func (t *processTree) release() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.job == 0 {
		return
	}
	if t.stopped {
		windows.TerminateJobObject(t.job, 1)
	}
	windows.CloseHandle(t.job)
	t.job = 0
}
