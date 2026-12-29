package main

import (
	"fmt"
	"path/filepath"
	"testing"
	"time"
)

// manyProjectsApp is an app on count projects of 41 packages each.
func manyProjectsApp(t *testing.T, count int) (*App, string) {
	t.Helper()
	return manyProjectsAppWith(t, count, actionTestPackages())
}

// manyProjectsAppWith is manyProjectsApp with packages on the feed.
func manyProjectsAppWith(t *testing.T, count int, packages []goldenFeedPackage) (*App, string) {
	t.Helper()
	body := `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="A" Version="1.0.0"/>`
	for i := range 40 {
		body += fmt.Sprintf(`<PackageReference Include="P%d" Version="1.0.0"/>`, i)
	}
	files := map[string]string{}
	for i := range count {
		files[fmt.Sprintf("p%d/p%d.csproj", i, i)] = body + `</ItemGroup></Project>`
	}
	m, _, root := newActionTestAppFiles(t, files, packages)
	return m, root
}

// timedProjects is how many projects a test that logs times loads: 300, or 30
// under the race detector, whose times say nothing. There 300 projects are so
// much work that a slow machine reaches limits meant for a hang or a silent
// registry: settle's, and the 30 s list gives its metadata.
func timedProjects() int {
	if underRace {
		return 30
	}
	return 300
}

// The detail panel settles the selected row's update once, and again when the
// selection or the rows change.
func TestDetailSettlesARowOnce(t *testing.T) {
	m, root := manyProjectsApp(t, 3)
	selectProjectFile(t, m, filepath.Join(root, "p1", "p1.csproj"))
	m.selectPackageByName("A")
	m.refreshDetail()
	first := m.detailUpdates[""]
	if first == nil || len(first.edited) != 1 {
		t.Fatalf("settled %+v", first)
	}
	m.refreshDetail()
	if m.detailUpdates[""] != first {
		t.Error("a second draw settled again")
	}
	m.rebuildPackageRows()
	if m.detailUpdates != nil {
		t.Error("new rows kept the settlement")
	}
	m.selectPackageByName("A")
	m.refreshDetail()
	if again := m.detailUpdates[""]; again == nil || again == first {
		t.Error("new rows did not settle again")
	}
	row := m.detailRow
	m.selectPackageByName("P1")
	m.refreshDetail()
	if name := m.packages.rows[m.packages.cursor].name; name != "P1" {
		t.Fatalf("on %s", name)
	}
	m.settleDetail(selectedRow(m).eco, "") // P1 has no update to draw
	if m.detailRow == row {
		t.Error("another row kept the settlement")
	}
}

// Logs what a draw of the detail panel costs in a workspace of 300 projects
// (go test -v -run TestDetailDrawTimes): "first" after new rows or a move of
// the selection, "again" otherwise. Under the race detector it is
// timedProjects.
func TestDetailDrawTimes(t *testing.T) {
	if testing.Short() {
		t.Skip("loads 300 projects")
	}
	m, root := manyProjectsApp(t, timedProjects())
	const draws = 20
	for _, view := range []string{"one project", "all projects"} {
		if view == "one project" {
			selectProjectFile(t, m, filepath.Join(root, "p3", "p3.csproj"))
		} else {
			m.selectProjectByKey("")
			m.rebuildPackageRows()
		}
		m.selectPackageByName("A")
		row := selectedRow(m)
		took := func(draw func()) time.Duration {
			start := time.Now()
			for range draws {
				draw()
			}
			return time.Since(start) / draws
		}
		first := took(func() { m.detailRow = nil; m.renderDetail(row) })
		again := took(func() { m.renderDetail(row) })
		settle := took(func() { m.detailRow = nil; m.settleDetail(row.eco, "") })
		t.Logf("%s: first draw %v, of it settling %v; drawn again %v", view, first, settle, again)
	}
}
