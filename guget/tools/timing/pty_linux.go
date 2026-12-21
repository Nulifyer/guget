package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

const ptySupported = true

// runTUI runs guget's TUI in a pseudo-terminal of 160×45 and waits for it
// to quit, which GUGET_TIMING_TUI_EXIT=loaded makes it do once loaded.
// What it draws is kept in screen.txt.
func runTUI(ctx context.Context, bin string, argv, env []string, dir string) (time.Duration, int, error) {
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY|syscall.O_CLOEXEC, 0)
	if err != nil {
		return 0, 0, err
	}
	defer master.Close()
	fd := int(master.Fd())
	if err := unix.IoctlSetPointerInt(fd, unix.TIOCSPTLCK, 0); err != nil {
		return 0, 0, fmt.Errorf("unlock pty: %w", err)
	}
	n, err := unix.IoctlGetUint32(fd, unix.TIOCGPTN)
	if err != nil {
		return 0, 0, fmt.Errorf("pty number: %w", err)
	}
	slave, err := os.OpenFile(fmt.Sprintf("/dev/pts/%d", n), os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		return 0, 0, err
	}
	defer slave.Close()
	if err := unix.IoctlSetWinsize(int(slave.Fd()), unix.TIOCSWINSZ, &unix.Winsize{Row: 45, Col: 160}); err != nil {
		return 0, 0, fmt.Errorf("pty size: %w", err)
	}
	screen, err := os.Create(filepath.Join(dir, "screen.txt"))
	if err != nil {
		return 0, 0, err
	}
	defer screen.Close()
	drained := make(chan struct{})
	go func() {
		io.Copy(screen, master)
		close(drained)
	}()

	cmd := exec.CommandContext(ctx, bin, argv...)
	cmd.Env, cmd.Dir = env, dir
	cmd.Stdin, cmd.Stdout, cmd.Stderr = slave, slave, slave
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
	start := time.Now()
	err = cmd.Run()
	took := time.Since(start)
	slave.Close()
	select {
	case <-drained:
	case <-time.After(time.Second):
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		if ctx.Err() != nil {
			return took, -1, fmt.Errorf("the TUI did not quit within the limit (%v); see %s", took.Round(time.Millisecond), screen.Name())
		}
		return took, exit.ExitCode(), nil
	}
	return took, 0, err
}
