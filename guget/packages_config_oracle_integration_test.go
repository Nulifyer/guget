//go:build integration

package main

import (
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"testing"
)

// monoImage runs nuget.exe.
const monoImage = "docker.io/library/mono:6.12"

const packagesConfigSolution = `
Microsoft Visual Studio Solution File, Format Version 12.00
# Visual Studio 15
Project("{FAE04EC0-301F-11D3-BF4B-00C04F79EFBC}") = "App", "DIR\App.csproj", "{3D9F5F0B-0B6A-4B4C-9C43-0B3C8A6D1C11}"
EndProject
Global
	GlobalSection(SolutionConfigurationPlatforms) = preSolution
		Debug|Any CPU = Debug|Any CPU
	EndGlobalSection
	GlobalSection(ProjectConfigurationPlatforms) = postSolution
		{3D9F5F0B-0B6A-4B4C-9C43-0B3C8A6D1C11}.Debug|Any CPU.ActiveCfg = Debug|Any CPU
		{3D9F5F0B-0B6A-4B4C-9C43-0B3C8A6D1C11}.Debug|Any CPU.Build.0 = Debug|Any CPU
	EndGlobalSection
EndGlobal
`

// TestRecordPackagesConfigCases runs nuget.exe restore and nuget.exe update
// under Mono (monoImage, through podman, without a network) on each case of
// packagesConfigUpdates, and records the project file and packages.config it
// leaves. Set GUGET_ORACLE_RECORD=1 and GUGET_NUGET_EXE to a nuget.exe to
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
			dir := "App"
			if c.dir != "" {
				dir = c.dir
			}
			mustWriteFile(t, filepath.Join(root, "S.sln"), strings.Replace(packagesConfigSolution, "DIR", strings.ReplaceAll(path.Clean(dir), "/", `\`), 1))
			script := `mono /nuget.exe restore S.sln -NonInteractive && mono /nuget.exe update S.sln -NonInteractive "$@"`
			args := append([]string{"run", "--rm", "--pull=never", "--network=none", "-v", root + ":/work:Z", "-v", feed + ":/feed:ro,z", "-v", nugetExe + ":/nuget.exe:ro,z", "-w", "/work", monoImage, "sh", "-c", script, "sh"}, c.nuget...)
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
