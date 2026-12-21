package main

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ui"
	text "github.com/nulifyer/guget/internal/ui/text"
)

func TestRestoreSummarySaysHowManyProjectsRanAndWhy(t *testing.T) {
	failure := errors.New("exit status 1")
	for _, test := range []struct {
		msg   restoreResultMsg
		want  string
		isErr bool
	}{
		{restoreResultMsg{}, "✓ Restore complete", false},
		{restoreResultMsg{projects: 1, only: "Web.csproj"}, "✓ Restored Web.csproj", false},
		{restoreResultMsg{projects: 3, only: "Web.csproj"}, "✓ Restored 3 projects", false},
		{restoreResultMsg{projects: 3, affected: 2}, "✓ Restored 3 projects (2 affected by package edits)", false},
		{restoreResultMsg{projects: 2, affected: 1, regenerated: 1}, "✓ Restored 2 projects (1 affected by package edits, 1 lock file regenerated)", false},
		{restoreResultMsg{projects: 1, only: "Web.csproj", regenerated: 1}, "✓ Restored Web.csproj (1 lock file regenerated)", false},
		{restoreResultMsg{err: failure}, "✗ Restore failed; l for logs", true},
		{restoreResultMsg{err: failure, projects: 1, failed: 1, only: "Web.csproj"}, "✗ Restore failed for Web.csproj; l for logs", true},
		{restoreResultMsg{err: failure, projects: 3, failed: 2}, "✗ Restore failed for 2 of 3 projects; l for logs", true},
	} {
		if got, isErr := restoreSummary(test.msg); got != test.want || isErr != test.isErr {
			t.Errorf("restoreSummary(%+v) = %q, %v; want %q, %v", test.msg, got, isErr, test.want, test.isErr)
		}
	}
	if restoringStatus(1) != " restoring..." || restoringStatus(3) != " restoring 3 projects..." {
		t.Fatalf("restoring status: %q, %q", restoringStatus(1), restoringStatus(3))
	}

	m, _, _ := newActionTestApp(t, "")
	m.ctx.Restoring, m.restoringProjects = true, 3
	if footer := text.Strip(m.renderFooter()); !strings.Contains(footer, "restoring 3 projects...") {
		t.Fatalf("footer lacks the restore size:\n%s", footer)
	}
	m.HandleEvent(restoreResultMsg{projects: 3, affected: 2})
	if m.ctx.Restoring || m.restoringProjects != 0 || m.ctx.StatusLine != "✓ Restored 3 projects (2 affected by package edits)" || m.ctx.StatusIsErr {
		t.Fatalf("status %q", m.ctx.StatusLine)
	}
}

// A refusal explains what to do instead. The status row cuts its cause
// short, so it has to point at the log panel, and the log panel has to show
// all of it.
func TestRefusedSaveStaysReadable(t *testing.T) {
	initTheme("auto-dark", false)
	m, _, path := newActionTestApp(t, "")
	owner := filepath.Join(filepath.Dir(path), "Directory.Packages.props")
	refusal := fmt.Errorf("package %q is a GlobalPackageReference in %s and applies to every project that imports that file; remove it from that file for all of them", "A", owner)

	m.HandleEvent(ui.ResizeEvent{Width: 100, Height: 30})
	m.HandleEvent(writeResultMsg{err: refusal})
	status := text.Strip(m.ctx.StatusLine)
	// The cut falls before the way forward, which stays whole.
	if !m.ctx.StatusIsErr || !strings.HasPrefix(status, "▲ Save failed (l for logs): ") || strings.Contains(status, filepath.Dir(path)) ||
		!strings.Contains(status, "…; remove it from that file for all of them") {
		t.Fatalf("status %q", status)
	}
	if text.StringWidth(status) > 100 {
		t.Fatalf("status is %d cells", text.StringWidth(status))
	}

	// A short failure needs no pointer to the logs.
	m.HandleEvent(writeResultMsg{err: errors.New("disk full")})
	if m.ctx.StatusLine != "▲ Save failed: disk full" {
		t.Fatalf("short status %q", m.ctx.StatusLine)
	}

	m.ctx.Log = logLines("[INFO] short entry", "[WARN] Save failed: "+refusal.Error())
	m.HandleEvent(ui.KeyPress(ui.Key{Code: 'l'}))
	width := m.log.vp.Width()
	if width <= 0 {
		t.Fatal("log panel has no width")
	}
	logged := strings.Split(text.Strip(m.log.vp.GetContent()), "\n")
	if len(logged) < 3 {
		t.Fatalf("long entry was not wrapped: %q", logged)
	}
	for _, line := range logged {
		if text.StringWidth(line) > width {
			t.Fatalf("log line is %d cells in a %d-cell panel: %q", text.StringWidth(line), width, line)
		}
	}
	if joined := strings.Join(strings.Fields(strings.Join(logged, "")), ""); !strings.Contains(joined, "removeitfromthatfileforallofthem") {
		t.Fatalf("the end of the refusal is not in the log panel: %q", logged)
	}

	// Entries rewrap when the terminal narrows.
	m.HandleEvent(ui.ResizeEvent{Width: 80, Height: 30})
	m.relayout()
	for _, line := range strings.Split(text.Strip(m.log.vp.GetContent()), "\n") {
		if text.StringWidth(line) > m.log.vp.Width() {
			t.Fatalf("log line kept its old width after resize: %q", line)
		}
	}
}

// The note of edits waiting for a restore names the same key as the
// update's own hint: R when another project reads an edited file, such as
// a Directory.Packages.props they share; r for the selected project's own
// file, and on All Projects, where r does what R does.
func TestPendingRestoreNoteNamesTheKeyThatRestoresEveryReader(t *testing.T) {
	files := map[string]string{
		"Directory.Packages.props": `<Project><PropertyGroup><ManagePackageVersionsCentrally>true</ManagePackageVersionsCentrally></PropertyGroup><ItemGroup><PackageVersion Include="A" Version="1.0.0"/></ItemGroup></Project>`,
		"App.csproj":               `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="A"/></ItemGroup></Project>`,
		"Other.csproj":             `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="A"/></ItemGroup></Project>`,
	}
	m, _, root := newActionTestAppFiles(t, files, actionTestPackages())
	selectProjectFile(t, m, filepath.Join(root, "App.csproj"))
	note := func(changed ...string) string {
		m.pendingRestoreChanges = nil
		for _, name := range changed {
			m.pendingRestoreChanges = append(m.pendingRestoreChanges, filepath.Join(root, name))
		}
		return text.Strip(m.pendingRestoreNote())
	}
	if got := note("Directory.Packages.props"); got != "1 edited file not restored · R" {
		t.Errorf("shared props: %q", got)
	}
	if got := note("App.csproj"); got != "1 edited file not restored · r" {
		t.Errorf("the project's own file: %q", got)
	}
	selectAllProjectsForTest(t, m)
	if got := note("Directory.Packages.props"); got != "1 edited file not restored · r" {
		t.Errorf("All Projects: %q", got)
	}
}

// A Ctrl+U run in one project touches it once per update, each time as
// loaded again; its summary names the same key as the reminder.
func TestShownHintCountsAReloadedProjectOnce(t *testing.T) {
	m, _, root := newActionTestAppFiles(t, map[string]string{
		"App.csproj":   `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="A" Version="1.0.0"/></ItemGroup></Project>`,
		"Other.csproj": `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="A" Version="1.0.0"/></ItemGroup></Project>`,
	}, actionTestPackages())
	selectProjectFile(t, m, filepath.Join(root, "App.csproj"))
	p := m.selectedEco()
	reloaded := *p
	if got := m.shownHint(&shownUpdate{touched: []*ecoProject{p, &reloaded}}); got != "; r restores" {
		t.Errorf("one project twice: %q", got)
	}
	var other *ecoProject
	for _, q := range m.eco.projects {
		if q != p {
			other = q
		}
	}
	if got := m.shownHint(&shownUpdate{touched: []*ecoProject{p, other}}); got != "; R restores" {
		t.Errorf("two projects: %q", got)
	}
}

// An edit leaves a .NET project's packages.lock.json behind until a
// restore; the note counts it beside the edited files, for the project's
// own file and for a shared props file alike.
func TestPendingRestoreNoteCountsALockFileBehind(t *testing.T) {
	files := map[string]string{
		"Directory.Packages.props": `<Project><PropertyGroup><ManagePackageVersionsCentrally>true</ManagePackageVersionsCentrally></PropertyGroup><ItemGroup><PackageVersion Include="A" Version="1.0.0"/></ItemGroup></Project>`,
		"App/App.csproj":           `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework><RestorePackagesWithLockFile>true</RestorePackagesWithLockFile></PropertyGroup><ItemGroup><PackageReference Include="A"/></ItemGroup></Project>`,
		"App/packages.lock.json":   `{"version":1,"dependencies":{"net8.0":{"A":{"type":"Direct","requested":"[1.0.0, )","resolved":"1.0.0"}}}}`,
		"Other/Other.csproj":       `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="A"/></ItemGroup></Project>`,
	}
	m, _, root := newActionTestAppFiles(t, files, actionTestPackages())
	selectAllProjectsForTest(t, m)
	note := func(changed ...string) string {
		m.pendingRestoreChanges, m.pendingLocksBehind = nil, nil
		for i := range changed {
			changed[i] = filepath.Join(root, filepath.FromSlash(changed[i]))
		}
		m.notePendingRestore(changed)
		return text.Strip(m.pendingRestoreNote())
	}
	for _, changed := range []string{"App/App.csproj", "Directory.Packages.props"} {
		if got := note(changed); got != "1 edited file not restored, 1 lockfile behind · r" {
			t.Errorf("%s: %q", changed, got)
		}
	}
	if got := note("Other/Other.csproj"); got != "1 edited file not restored · r" {
		t.Errorf("a project without a lock file: %q", got)
	}
	// guget wrote the lock file with the edit: it is neither behind nor
	// an edited file to restore.
	if got := note("App/App.csproj", "App/packages.lock.json"); got != "1 edited file not restored · r" {
		t.Errorf("a lock file written with the edit: %q", got)
	}
	// A later edit guget left the lock file behind for counts it again.
	m.notePendingRestore([]string{filepath.Join(root, "Directory.Packages.props")})
	if got := text.Strip(m.pendingRestoreNote()); got != "2 edited files not restored, 1 lockfile behind · r" {
		t.Errorf("a later edit leaves it behind: %q", got)
	}
}
