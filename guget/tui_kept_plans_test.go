package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ui"
)

// countingDotnetOnPath puts a dotnet first on PATH that prints output and
// counts its runs; the function returns the count so far.
func countingDotnetOnPath(t *testing.T, output string) func() int {
	t.Helper()
	dir := t.TempDir()
	mustWriteFile(t, filepath.Join(dir, "output.txt"), output)
	if runtime.GOOS == "windows" {
		mustWriteFile(t, filepath.Join(dir, "dotnet.cmd"), "@echo run>>\"%~dp0runs.txt\"\r\n@type \"%~dp0output.txt\"\r\n")
	} else {
		mustWriteFile(t, filepath.Join(dir, "dotnet"), "#!/bin/sh\necho run >> \"$(dirname \"$0\")/runs.txt\"\ncat \"$(dirname \"$0\")/output.txt\"\n")
		if err := os.Chmod(filepath.Join(dir, "dotnet"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return func() int {
		data, _ := os.ReadFile(filepath.Join(dir, "runs.txt"))
		return strings.Count(string(data), "run")
	}
}

// Holding u on an update MSBuild evaluation refuses evaluates the project
// once, not once per press, until the files may have changed.
func TestRefusedUpdateAgainDoesNotEvaluateAgain(t *testing.T) {
	// A version from a property keeps the update on MSBuild evaluation,
	// which reports it read-only, as in bitwarden's test projects.
	project := `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework><AVersion>1.0.0</AVersion></PropertyGroup>` +
		`<ItemGroup><PackageReference Include="A" Version="$(AVersion)"/></ItemGroup></Project>`
	m, messages, root := newActionTestAppFiles(t, map[string]string{"App.csproj": project}, actionTestPackages())
	path := filepath.Join(root, "App.csproj")
	owner, _ := json.Marshal(path)
	runs := countingDotnetOnPath(t, `{"Properties":{"TargetFramework":"net8.0"},"Items":{"PackageReference":[{"Identity":"A","Version":"1.0.0","DefiningProjectFullPath":`+string(owner)+`}]}}`)
	selectProjectFile(t, m, path)
	m.selectPackageByName("A")
	press := func() {
		t.Helper()
		cmd := m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u', Text: "u"}))
		if cmd == nil {
			t.Fatalf("update did not start: %s", m.ctx.StatusLine)
		}
		executeActionCmd(t, m, cmd)
		if !strings.Contains(m.ctx.StatusLine, "Not updated") {
			t.Fatalf("the update was not refused (%d dotnet runs): %s", runs(), m.ctx.StatusLine)
		}
	}
	press()
	press()
	if got := runs(); got != 1 {
		t.Fatalf("dotnet ran %d times for two presses", got)
	}
	// A reload, as after any change on disk, evaluates again.
	m.requestReload(reloadRequestedMsg{reason: manualReloadReason})
	finishActionReload(t, m, messages)
	m.selectPackageByName("A")
	press()
	if got := runs(); got != 2 {
		t.Fatalf("dotnet ran %d times after a reload", got)
	}
	if readFile(t, path) != project {
		t.Fatal("a refused update changed the project")
	}
}
