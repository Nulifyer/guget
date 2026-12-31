//go:build integration

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// monoImage runs nuget.exe.
const monoImage = "docker.io/library/mono:6.12"

// TestRecordPackagesConfigCases runs nuget.exe restore and nuget.exe update
// under Mono (monoImage, through podman, without a network) on each case of
// packagesConfigUpdates, and records the project file and packages.config it
// leaves. A case with steps runs edit.cs instead. Set GUGET_ORACLE_RECORD=1 and GUGET_NUGET_EXE to a nuget.exe to
// record; TestPackagesConfigUpdates compares guget with what was recorded.
// The files there are from nuget.exe 8.0.1.
func TestRecordPackagesConfigCases(t *testing.T) {
	nugetExe := os.Getenv("GUGET_NUGET_EXE")
	if os.Getenv("GUGET_ORACLE_RECORD") == "" || nugetExe == "" {
		t.Skip("set GUGET_ORACLE_RECORD=1 and GUGET_NUGET_EXE to record nuget.exe's edits")
	}
	if _, err := exec.LookPath("podman"); err != nil {
		t.Skip("podman is not installed")
	}
	packages := packagesConfigCases(t)
	feed := t.TempDir()
	for _, p := range packages.Packages {
		data, err := packages.nupkg(p)
		if err != nil {
			t.Fatal(err)
		}
		mustWriteFile(t, filepath.Join(feed, p.ID+"."+p.Version+".nupkg"), string(data))
	}
	only := os.Getenv("GUGET_ORACLE_ONLY")
	for _, c := range packagesConfigUpdates {
		if !strings.Contains(c.name, only) {
			continue
		}
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			project, config := c.write(t, root, "/feed")
			script := `mono /nuget.exe restore S.sln -NonInteractive && mono /nuget.exe update S.sln -NonInteractive "$@"`
			steps := c.nuget
			if len(c.steps) > 0 {
				script = `mono /nuget.exe restore S.sln -NonInteractive && cd /oracle && mcs -out:/tmp/edit.exe edit.cs && mono /tmp/edit.exe /work/App/App.csproj /work/packages /feed "$@"`
				steps = strings.Fields(strings.Join(c.steps, " "))
			}
			oracle, err := filepath.Abs("testdata/packages-config/edit.cs")
			if err != nil {
				t.Fatal(err)
			}
			args := append([]string{"run", "--rm", "--pull=never", "--network=none", "-v", oracle + ":/oracle/edit.cs:ro,z", "-v", root + ":/work:Z", "-v", feed + ":/feed:ro,z", "-v", nugetExe + ":/nuget.exe:ro,z", "-w", "/work", monoImage, "sh", "-c", script, "sh"}, steps...)
			if out, err := exec.Command("podman", args...).CombinedOutput(); err != nil {
				t.Fatalf("nuget.exe: %v\n%s", err, out)
			}
			if !c.whole {
				mustWriteFile(t, c.fixture("nuget", "App.csproj"), readText(t, project))
				mustWriteFile(t, c.fixture("nuget", "packages.config"), readText(t, config))
				return
			}
			if err := os.RemoveAll(c.fixture("nuget", "")); err != nil {
				t.Fatal(err)
			}
			for name, text := range folderFiles(t, filepath.Dir(project)) {
				mustWriteFile(t, c.fixture("nuget", name), text)
			}
		})
	}
}
