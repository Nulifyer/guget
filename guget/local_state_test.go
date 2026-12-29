package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/npm"
	"github.com/nulifyer/guget/internal/model"
	"github.com/nulifyer/guget/internal/updates"
)

// The status row names the first file the projects' load could not read,
// with the path relative to the workspace, and counts the rest.
func TestUnreadableStatusNamesTheFile(t *testing.T) {
	root := t.TempDir()
	m := &App{projectDir: root}
	bad := filepath.Join(root, "badnpm", "package.json")
	one := []string{"no npm projects found", ecosystem.UnreadableWarning(bad, fmt.Errorf("%s: unexpected end of JSON input", bad))}
	if got := m.unreadableStatus(one); got != "▲ Cannot read "+filepath.Join("badnpm", "package.json")+": unexpected end of JSON input" {
		t.Errorf("one file: %q", got)
	}
	two := append(one, ecosystem.UnreadableWarning(filepath.Join(root, "g", "go.mod"), errors.New("bad")))
	if got := m.unreadableStatus(two); !strings.HasPrefix(got, "▲ Cannot read 2 files") || !strings.Contains(got, "badnpm") {
		t.Errorf("two files: %q", got)
	}
	if got := m.unreadableStatus([]string{"no npm projects found"}); got != "" {
		t.Errorf("nothing unreadable: %q", got)
	}
}

// u on a .NET project whose framework static evaluation could not read
// says so, rather than that the project cannot use the newer version.
func TestNotOfferedWhyNamesAnUnknownFramework(t *testing.T) {
	row := func(platforms ...string) *ecoRow {
		p := &ecoProject{project: ecosystem.Project{Ecosystem: ecosystem.NuGet, Platforms: platforms}}
		return &ecoRow{Row: model.Row{Stable: "2.0.0", Offer: updates.Offer{LatestCompat: ecosystem.Unchecked}}, refs: []ecoRef{{project: p}}}
	}
	if got := row().notOfferedWhy(); !strings.Contains(got, frameworkUnknownToken) {
		t.Errorf("no framework: %q", got)
	}
	if got := row("$(MyFrameworks)").notOfferedWhy(); !strings.Contains(got, frameworkUnknownToken) {
		t.Errorf("unevaluated framework: %q", got)
	}
	if row("net8.0").frameworkUnknown() {
		t.Error("net8.0 is a known framework")
	}
}

func TestUnlockedNotesOncePerProject(t *testing.T) {
	project := func(name, lockfile string) *ecoProject {
		return &ecoProject{adapter: npm.New(npm.Options{}), project: ecosystem.Project{Ecosystem: ecosystem.NPM, Name: name, Manifest: "/w/" + name + "/package.json", Lockfile: lockfile}}
	}
	row := func(project, name, version string) cliPackageRow {
		return cliPackageRow{Ecosystem: string(ecosystem.NPM), Project: project, ProjectPath: "/w/" + project + "/package.json", Package: name, AdvisoryVersion: version}
	}
	got := unlockedNotes("/w", []*ecoProject{project("web", ""), project("lib", "/w/lib/bun.lock"), project("api", "/w/api/bun.lock")},
		[]cliPackageRow{row("web", "zod", "3.1.0"), row("web", "react", "18.0.0"), row("web", "zod", "3.1.0"), row("lib", "zod", "3.1.0"), row("api", "zod", "")})
	want := []string{
		"web: no lockfile has zod, react; vulnerabilities are those of the newest version the project allows. Restore it with: guget restore --project /w --file web/package.json",
		"lib: bun.lock lacks zod; vulnerabilities are those of the newest version the project allows. Restore it with: guget restore --project /w --file lib/package.json",
	}
	if !slices.Equal(got, want) {
		t.Errorf("notes = %q", got)
	}
}

// A failed tool is told by the line of its output that says why, not by
// "exit status 1"; a missing tool keeps its own message.
func TestToolLineErrorPrefersTheToolsErrorLine(t *testing.T) {
	exit := exec.Command("false").Run()
	var exitErr *exec.ExitError
	if !errors.As(exit, &exitErr) {
		t.Skip("no false command")
	}
	tail := &outputTail{to: &strings.Builder{}}
	fmt.Fprint(tail, "Restoring...\n/w/App.csproj : error NU1101: Unable to find package Nope\r\nBuild FAILED")
	err := toolLineError(tail.lines(), exit)
	if err == nil || !strings.Contains(err.Error(), "NU1101: Unable to find package Nope") || !errors.Is(err, exit) {
		t.Errorf("err = %v", err)
	}
	missing := fmt.Errorf("npm is not installed or not on PATH: %w", exec.ErrNotFound)
	if got := toolLineError([]string{"noise"}, missing); got != missing {
		t.Errorf("missing tool: %v", got)
	}
}

func TestPlainPathErrors(t *testing.T) {
	missing := &fs.PathError{Op: "stat", Path: "nonexistent", Err: fs.ErrNotExist}
	if got := plainPathError(missing, true).Error(); got != "nonexistent: no such folder" {
		t.Errorf("missing root: %q", got)
	}
	denied := &fs.PathError{Op: "open", Path: "perm/App.csproj", Err: fs.ErrPermission}
	if got := plainPathError(denied, false).Error(); got != "cannot read perm/App.csproj: permission denied" {
		t.Errorf("unreadable file: %q", got)
	}
}

// A project whose import is missing stops the scan with the cause first
// and the project named once.
func TestListNamesAMissingImport(t *testing.T) {
	root := t.TempDir()
	writeCLIProject(t, root, "A", `<Project><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup></Project>`)
	writeCLIProject(t, root, "B", `<Project><Import Project="..\missing\Common.props" /><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup></Project>`)
	code, _, stderr := runCLIForTest(t, "list", "--project", root)
	if code != ExitWorkspace || !strings.Contains(stderr, "cannot read") || !strings.Contains(stderr, "missing import") ||
		!strings.Contains(stderr, "Common.props") || strings.Count(stderr, "B.csproj") != 1 {
		t.Fatalf("code=%d stderr=%s", code, stderr)
	}
}

// A project whose framework is unknown is listed with a warning that names
// the property, and the listing is partial.
func TestListWarnsAboutAnUnknownFramework(t *testing.T) {
	root := t.TempDir()
	writeCLIProject(t, root, "A", `<Project><PropertyGroup><TargetFrameworks>$(MyFrameworks)</TargetFrameworks></PropertyGroup><ItemGroup><PackageReference Include="Lib" Version="1.0.0" /></ItemGroup></Project>`)
	code, _, stderr := runCLIForTest(t, "list", "--project", root)
	if code != ExitPartial || !strings.Contains(stderr, "A.csproj: framework unknown: $(MyFrameworks) is not set") {
		t.Fatalf("code=%d stderr=%s", code, stderr)
	}
}
