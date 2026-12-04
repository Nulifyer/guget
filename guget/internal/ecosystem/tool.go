package ecosystem

import (
	"errors"
	"os/exec"
	"time"
)

// ToolWaitDelay bounds how long guget waits for a finished tool's output
// pipes to close. A tool that leaves a daemon running can hand the daemon
// those pipes: Gradle does on Windows, where its daemon inherits the
// client's handles and holds them open after the client exits. Without a
// bound, reading the tool's output would never finish. Set it as
// exec.Cmd.WaitDelay on any tool run whose output guget captures.
const ToolWaitDelay = 10 * time.Second

// ToolErr is err from running a tool with ToolWaitDelay, except that a tool
// which exited successfully and left its pipes to a daemon succeeded: its
// own output was complete when it exited.
func ToolErr(err error) error {
	if errors.Is(err, exec.ErrWaitDelay) {
		return nil
	}
	return err
}
