//go:build !windows

package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem/nuget"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
)

// A dotnet restore that never finishes is stopped at the tool-timeout
// limit, the project is reported failed with the reason, and the next
// project still runs.
func TestRestoreProjectsStopsADotnetPastTheToolTimeout(t *testing.T) {
	bin := t.TempDir()
	script := "#!/bin/sh\ncase \"$2\" in *Slow*) echo restoring; sleep 60;; esac\nexit 0\n"
	if err := os.WriteFile(filepath.Join(bin, "dotnet"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	dir := t.TempDir()
	slow := &msbuild.ParsedProject{FilePath: filepath.Join(dir, "Slow.csproj"), FileName: "Slow.csproj"}
	fast := &msbuild.ParsedProject{FilePath: filepath.Join(dir, "Fast.csproj"), FileName: "Fast.csproj"}
	var stderr bytes.Buffer
	runtime := cliRuntime{stdout: &bytes.Buffer{}, stderr: &stderr, toolTimeout: 300 * time.Millisecond}
	start := time.Now()
	rows, code := runtime.restoreProjects(context.Background(), nuget.PlanRestore(nil, []*msbuild.ParsedProject{slow, fast}, nil), false)
	if took := time.Since(start); took > 20*time.Second {
		t.Fatalf("restore took %s", took)
	}
	status := map[string]restoreRow{}
	for _, row := range rows {
		status[row.Project] = row
	}
	failed, done := status["Slow.csproj"], status["Fast.csproj"]
	if code != ExitRestore || len(rows) != 2 || failed.Status != "failed" || done.Status != "succeeded" {
		t.Fatalf("code %d rows %+v", code, rows)
	}
	if failed.Error == nil || !strings.Contains(*failed.Error, "tool-timeout") || !strings.Contains(stderr.String(), "restoring") {
		t.Fatalf("error %v, stderr %q", failed.Error, stderr.String())
	}
}
