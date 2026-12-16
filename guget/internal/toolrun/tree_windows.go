//go:build windows

package toolrun

import (
	"os/exec"
	"strconv"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// processTree stops a tool and every process it started. On Windows the
// tool starts suspended, is put in a job object, and only then runs, so
// every process it starts is in the job and stopping terminates the whole
// job. When the job cannot be made, taskkill /T stops the tree by parent
// process instead.
// Unless the tool is given guget's console directly, it gets a hidden one
// of its own: a program that asks on the console (ssh, git) would otherwise
// draw over the TUI and take its keys. There it waits unseen until the run
// is stopped. No console at all (DETACHED_PROCESS) would make it fail at
// once, but every console program the tool starts would open a window.
type processTree struct {
	cmd     *exec.Cmd
	mu      sync.Mutex
	job     windows.Handle
	stopped bool
}

func newProcessTree(cmd *exec.Cmd, noTerminal bool) *processTree {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	// The tool must not start a process before it is in the job: it runs
	// once started resumes it.
	cmd.SysProcAttr.CreationFlags |= windows.CREATE_SUSPENDED
	if noTerminal {
		cmd.SysProcAttr.CreationFlags |= windows.CREATE_NO_WINDOW
	}
	return &processTree{cmd: cmd}
}

// started puts the suspended tool in a new job object and lets it run. It
// runs whether or not the job could be made.
func (t *processTree) started() {
	pid := uint32(t.cmd.Process.Pid)
	defer resumeProcess(pid)
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return
	}
	process, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, pid)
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

// resumeProcess resumes every thread of a process started suspended: its
// main thread, the only one it has. os/exec does not keep the thread's
// handle, so the thread is found by its process.
func resumeProcess(pid uint32) {
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPTHREAD, 0)
	if err != nil {
		return
	}
	defer windows.CloseHandle(snapshot)
	entry := windows.ThreadEntry32{Size: uint32(unsafe.Sizeof(windows.ThreadEntry32{}))}
	for err := windows.Thread32First(snapshot, &entry); err == nil; err = windows.Thread32Next(snapshot, &entry) {
		if entry.OwnerProcessID != pid {
			continue
		}
		thread, err := windows.OpenThread(windows.THREAD_SUSPEND_RESUME, false, entry.ThreadID)
		if err != nil {
			continue
		}
		windows.ResumeThread(thread)
		windows.CloseHandle(thread)
	}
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

// The console's title, as guget's runs found it. A tool can set the title
// of the console it shares with guget (npm does) and leave it set after it
// exits; guget puts back the title from before the first of overlapping
// runs when the last one ends.
var (
	kernel32         = windows.NewLazySystemDLL("kernel32.dll")
	getConsoleTitleW = kernel32.NewProc("GetConsoleTitleW")
	setConsoleTitleW = kernel32.NewProc("SetConsoleTitleW")

	titleMu      sync.Mutex
	titleHolders int
	savedTitle   []uint16
)

// holdConsoleTitle keeps the console title until the returned function
// is called; see savedTitle.
func holdConsoleTitle() (release func()) {
	titleMu.Lock()
	defer titleMu.Unlock()
	if titleHolders == 0 {
		savedTitle = nil
		if getConsoleTitleW.Find() == nil {
			buf := make([]uint16, 1024)
			n, _, _ := getConsoleTitleW.Call(uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
			if n > 0 && int(n) < len(buf) {
				savedTitle = append(buf[:n:n], 0)
			}
		}
	}
	titleHolders++
	var once sync.Once
	return func() {
		once.Do(func() {
			titleMu.Lock()
			defer titleMu.Unlock()
			titleHolders--
			if titleHolders == 0 && savedTitle != nil && setConsoleTitleW.Find() == nil {
				setConsoleTitleW.Call(uintptr(unsafe.Pointer(&savedTitle[0])))
			}
		})
	}
}
