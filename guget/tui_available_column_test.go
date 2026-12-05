package main

import (
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ui"
	style "github.com/nulifyer/guget/internal/ui/style"
	text "github.com/nulifyer/guget/internal/ui/text"
)

// With a prerelease reference, Available holds values such as
// "1.2.0-preview.7.26381.103 (2.0.0)": the update target, then a newer
// stable version the project's frameworks cannot use. The column narrows instead of
// disappearing for every row, and never shows a clipped version as whole.
func TestAvailableColumnNarrowsBeforeItHides(t *testing.T) {
	initTheme("auto-dark", false)
	m, _, _ := newActionTestAppFeed(t, `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="A" Version="1.0.0"/><PackageReference Include="B" Version="1.1.0-preview.1"/></ItemGroup></Project>`, []goldenFeedPackage{
		{id: "A", versions: []goldenFeedVersion{{version: "1.0.0"}, {version: "1.1.0"}}},
		{id: "B", versions: []goldenFeedVersion{{version: "1.0.0"}, {version: "1.1.0-preview.1"}, {version: "1.2.0-preview.7.26381.103", frameworks: []string{"net8.0"}}, {version: "2.0.0", frameworks: []string{"net9.0"}}}},
	})
	for _, p := range m.eco.projects {
		p.updateTarget = UpdateTargetCompatible
	}
	m.rebuildPackageRows()
	widest := 0
	for _, row := range m.packages.rows {
		widest = max(widest, style.Width(availableVersionText(row)))
	}
	if b := m.rowByName("B"); b == nil || availableVersionText(*b) != "1.2.0-preview.7.26381.103 (2.0.0)" {
		t.Fatalf("fixture: B's Available is not a prerelease and a stable version")
	}
	wide := m.packageColumns(140)
	if !wide.showAvail || wide.availableW != widest+3 {
		t.Fatalf("wide layout: %+v", wide)
	}
	for _, w := range []int{64, 60, 56, 52} {
		columns := m.packageColumns(w)
		if !columns.showAvail {
			t.Fatalf("width %d hides Available: %+v", w, columns)
		}
		if used := 4 + columns.nameW + columns.currentW + columns.availableW; used > columns.innerW {
			t.Fatalf("width %d allocates %d cells inside %d", w, used, columns.innerW)
		}
		for _, row := range m.packages.rows {
			cell := text.Strip(renderAvailableCell(row, columns.availableW))
			full := availableVersionText(row)
			if style.Width(cell) > columns.availableW-1 {
				t.Fatalf("width %d: %q exceeds its %d cells", w, cell, columns.availableW)
			}
			if cell != full && !strings.HasSuffix(cell, "...") && !strings.HasSuffix(cell, "(...)") {
				t.Fatalf("width %d silently clips %q to %q", w, full, cell)
			}
		}
		frame := text.Strip((&packagePanel{sectionBase: sectionBase{app: m}}).Draw(ui.Rect{W: w, H: 12}))
		for _, line := range strings.Split(frame, "\n") {
			if style.Width(line) > w {
				t.Fatalf("width %d: row is %d cells: %q", w, style.Width(line), line)
			}
		}
	}
	// The stable choice gives way first; the update target stays whole.
	e := *m.rowByName("A").eco
	e.Current, e.Target, e.Update, e.Stable = "11.11.0", "11.12.0", "11.12.0", "12.2.0"
	row := packageRow{name: "A", eco: &e}
	if cell := text.Strip(renderAvailableCell(row, 16)); cell != "11.12.0 (...)" {
		t.Fatalf("collapsed cell = %q", cell)
	}
	if cell := text.Strip(renderAvailableCell(row, 19)); cell != "11.12.0 (12.2.0)" {
		t.Fatalf("full cell = %q", cell)
	}
	// Too narrow for both: Requested goes and Available stays, so the
	// list still says what each package can move to (docs/tui.md).
	narrow := m.packageColumns(40)
	if !narrow.showAvail || !narrow.hideCurrent || narrow.currentW != 0 {
		t.Fatalf("width 40 keeps Requested over Available: %+v", narrow)
	}
	if used := 4 + narrow.nameW + narrow.availableW; used > narrow.innerW {
		t.Fatalf("width 40 allocates %d cells inside %d", used, narrow.innerW)
	}
	frame := text.Strip((&packagePanel{sectionBase: sectionBase{app: m}}).Draw(ui.Rect{W: 40, H: 12}))
	if !strings.Contains(frame, "Available") || strings.Contains(frame, "Requested") {
		t.Fatalf("width 40 header:\n%s", frame)
	}
	if !strings.Contains(frame, "1.1.0") {
		t.Fatalf("width 40 drops A's Available 1.1.0:\n%s", frame)
	}
	// Too narrow for Available's header too: both go.
	if m.packageColumns(30).showAvail {
		t.Fatal("Available shown without room for its header")
	}
}
