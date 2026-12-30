package main

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ui"
	text "github.com/nulifyer/guget/internal/ui/text"
)

// From the key press until its save ends, an update's row turns with the
// spinner, so an update that waits for MSBuild shows it has started.
func TestUpdatingRowShowsTheSpinnerAtOnce(t *testing.T) {
	files := map[string]string{
		"App.csproj": `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="A" Version="1.0.0"/></ItemGroup></Project>`,
	}
	m, messages, root := newActionTestAppFiles(t, files, actionTestPackages())
	selectProjectFile(t, m, filepath.Join(root, "App.csproj"))
	m.selectPackageByName("A")
	rowLine := func() string {
		frame := text.Strip((&packagePanel{sectionBase: sectionBase{app: m}}).Draw(ui.Rect{W: 100, H: 12}))
		for _, line := range strings.Split(frame, "\n") {
			if strings.Contains(line, " A ") {
				return line
			}
		}
		t.Fatalf("no row A:\n%s", frame)
		return ""
	}
	spinner := text.Strip(m.ctx.Spinner.View())
	if strings.Contains(rowLine(), spinner) {
		t.Fatal("fixture: the idle row already shows the spinner")
	}
	t.Setenv("PATH", t.TempDir())
	cmd := afterSettle(m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u', Text: "u"})))
	if cmd == nil {
		t.Fatalf("update did not start: %s", m.ctx.StatusLine)
	}
	if line := rowLine(); !strings.Contains(line, spinner) {
		t.Fatalf("the row does not show its update before the save ends: %q", line)
	}
	executeActionCmd(t, m, cmd)
	finishActionReload(t, m, messages)
	if line := rowLine(); strings.Contains(line, spinner) {
		t.Fatalf("the spinner stayed after the update: %q", line)
	}
}
