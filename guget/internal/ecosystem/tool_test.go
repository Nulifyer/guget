package ecosystem

import (
	"os/exec"
	"runtime"
	"testing"
	"time"
)

// A tool that exits but leaves a child holding its stdout, as the Gradle
// daemon does on Windows, still finishes with its output and no error.
func TestToolErrAcceptsPipesHeldByADaemon(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses sh; the Gradle oracle covers Windows")
	}
	cmd := exec.Command("sh", "-c", "echo done; sleep 60 &")
	cmd.WaitDelay = 200 * time.Millisecond
	start := time.Now()
	out, err := cmd.Output()
	if err := ToolErr(err); err != nil {
		t.Fatalf("ToolErr = %v", err)
	}
	if string(out) != "done\n" {
		t.Errorf("output = %q", out)
	}
	if took := time.Since(start); took > 30*time.Second {
		t.Errorf("waited %s for the held pipe", took)
	}
	if ToolErr(exec.Command("sh", "-c", "exit 3").Run()) == nil {
		t.Error("ToolErr hid a failed exit")
	}
}
