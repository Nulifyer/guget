package main

// Golden frames of every NuGet row state, detail panel, and overlay the
// fixture in nuget_golden_fixture_test.go reaches, recorded from the code as
// it was before NuGet moved behind the ecosystem adapter interface. The app
// loads the workspace through its normal reload and asks a fake feed for
// metadata, so the frames cover the load path as well as the rendering.
//
// Re-record after a deliberate change with
//
//	GUGET_GOLDEN_RECORD=1 go test -run TestNuGetStateFramesGolden .
//
// and review the diff of testdata/nuget-state-frames/.
//
// Normalized: the workspace root becomes <root> and the fake feed's port
// becomes PPPPP. Publication ages are not covered: the feed sends no
// publish dates, because the age text reads the wall clock.

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestNuGetStateFramesGolden(t *testing.T) {
	type frame struct {
		name          string
		width, height int
		hang          bool // Pending.Pkg's metadata never arrives
		steps         func(t *testing.T, g *goldenApp)
	}
	inApp := func(pkg string, keys ...string) func(*testing.T, *goldenApp) {
		return func(_ *testing.T, g *goldenApp) {
			g.selectProject("App.csproj")
			g.selectPackage(pkg)
			g.press(keys...)
		}
	}
	in := func(project, pkg string, keys ...string) func(*testing.T, *goldenApp) {
		return func(_ *testing.T, g *goldenApp) {
			g.selectProject(project)
			if pkg != "" {
				g.selectPackage(pkg)
			}
			g.press(keys...)
		}
	}
	frames := []frame{
		// Rows and their detail panels.
		{name: "loading-140x40", width: 140, height: 40, hang: true, steps: inApp("Pending.Pkg")},
		{name: "error-invalid-metadata-140x40", width: 140, height: 40, steps: inApp("Broken.Pkg")},
		{name: "error-not-found-140x40", width: 140, height: 40, steps: inApp("Missing.Pkg")},
		{name: "vulnerable-140x40", width: 140, height: 40, steps: inApp("Vuln.Pkg")},
		{name: "deprecated-140x40", width: 140, height: 40, steps: inApp("Old.Pkg")},
		{name: "unusable-installed-140x40", width: 140, height: 40, steps: inApp("Fw.Pkg")},
		{name: "exact-pin-140x40", width: 140, height: 40, steps: inApp("Pinned.Pkg")},
		{name: "deps-hoisted-140x40", width: 140, height: 40, steps: inApp("Alpha.Needs")},
		{name: "sorted-by-name-no-hoist-140x40", width: 140, height: 40, steps: inApp("Zeta.Base", "o")},
		{name: "up-to-date-140x40", width: 140, height: 40, steps: inApp("Pending.Pkg")},
		{name: "app-80x24", width: 80, height: 24, steps: inApp("Vuln.Pkg")},
		{name: "long-names-140x40", width: 140, height: 40, steps: in("Web.csproj", "Contoso.Extensions.DependencyInjection.Abstractions")},
		{name: "long-names-80x24", width: 80, height: 24, steps: in("Web.csproj", "Long.Version")},
		{name: "all-projects-diverged-140x40", width: 140, height: 40, steps: in("All Projects", "Shared.Pkg")},
		{name: "all-projects-80x24", width: 80, height: 24, steps: in("All Projects", "Shared.Pkg")},
		{name: "all-projects-loading-140x40", width: 140, height: 40, hang: true, steps: in("All Projects", "Pending.Pkg")},
		{name: "cpm-reference-140x40", width: 140, height: 40, steps: in("Lib.csproj", "Cpm.Pkg")},
		{name: "cpm-global-reference-140x40", width: 140, height: 40, steps: in("Lib.csproj", "Global.Analyzer")},
		{name: "cpm-props-file-140x40", width: 140, height: 40, steps: in("Directory.Packages.props", "Cpm.Pkg")},
		{name: "cpm-props-file-global-140x40", width: 140, height: 40, steps: in("Directory.Packages.props", "Global.Analyzer")},

		// Overlays.
		{name: "version-picker-140x40", width: 140, height: 40, steps: inApp("Shared.Pkg", "v")},
		{name: "version-picker-unusable-140x40", width: 140, height: 40, steps: inApp("Fw.Pkg", "v")},
		{name: "release-notes-nuspec-140x40", width: 140, height: 40, steps: inApp("Vuln.Pkg", "n", "2")},
		{name: "sources-140x40", width: 140, height: 40, steps: inApp("Vuln.Pkg", "s")},
		{name: "dependency-tree-140x40", width: 140, height: 40, steps: inApp("Alpha.Needs", "t")},
		{name: "transitive-tree-140x40", width: 140, height: 40, steps: func(t *testing.T, g *goldenApp) {
			fakeDotnetListPackage(t, "App.csproj", []string{"Alpha.Needs", "Zeta.Base"}, "Golden.Indirect", "3.1.0")
			inApp("Alpha.Needs", "T")(t, g)
		}},
		// A vulnerable transitive package is marked in the tree and listed
		// above it with its fix plan.
		{name: "transitive-vulnerable-tree-140x40", width: 140, height: 40, steps: func(t *testing.T, g *goldenApp) {
			fakeDotnetListPackage(t, "Web.csproj", []string{"Long.Version", "Shared.Pkg"}, "Vuln.Pkg", "1.0.0")
			in("Web.csproj", "Long.Version", "T")(t, g)
		}},
		{name: "search-results-140x40", width: 140, height: 40, steps: inApp("Vuln.Pkg", "/", "text:Golden")},
		{name: "search-add-version-picker-140x40", width: 140, height: 40, steps: inApp("Vuln.Pkg", "/", "text:Golden", "enter")},
		{name: "location-picker-140x40", width: 140, height: 40, steps: inApp("Vuln.Pkg", "/", "text:Golden", "enter", "enter")},
		{name: "project-picker-140x40", width: 140, height: 40, steps: in("All Projects", "Shared.Pkg", "/", "text:Golden", "enter", "enter")},
	}
	for _, f := range frames {
		t.Run(f.name, func(t *testing.T) {
			feed := newGoldenFeed(t, goldenNuGetPackages(), f.hang)
			root := filepath.Join(t.TempDir(), "golden-nuget")
			writeGoldenNuGetWorkspace(t, root, feed.indexURL())
			var settled func(*App) bool
			if f.hang {
				// Every package but Pending.Pkg has answered.
				settled = func(m *App) bool {
					return !m.ctx.Reloading && len(m.projects.items) > 0 &&
						m.ctx.PendingPackages.Len() == 1 && m.ctx.PendingPackages.Contains("Pending.Pkg") &&
						m.ctx.LoadingDone == m.ctx.LoadingTotal-1
				}
			}
			g := newGoldenAppWhen(t, root, f.width, f.height, settled)
			f.steps(t, g)
			assertGolden(t, "nuget-state-frames/"+f.name+".ans", g.frame(), stripFrame)
		})
	}
}

// fakeDotnetListPackage puts a dotnet first on PATH that reports SDK 8 to
// --version and otherwise prints a fixed `dotnet list package --format json
// --include-transitive` report, for T.
func fakeDotnetListPackage(t *testing.T, project string, topLevel []string, transitive, version string) {
	t.Helper()
	dir := t.TempDir()
	var top []string
	for _, id := range topLevel {
		top = append(top, `{"id": "`+id+`", "requestedVersion": "1.0.0", "resolvedVersion": "1.0.0"}`)
	}
	report := `{"version": 1, "parameters": "--include-transitive", "projects": [{"path": "` + project + `", "frameworks": [{"framework": "net8.0",
  "topLevelPackages": [` + strings.Join(top, ", ") + `],
  "transitivePackages": [{"id": "` + transitive + `", "resolvedVersion": "` + version + `"}]}]}]}
`
	mustWriteFile(t, filepath.Join(dir, "report.json"), report)
	if runtime.GOOS == "windows" {
		mustWriteFile(t, filepath.Join(dir, "dotnet.cmd"), "@if \"%1\"==\"--version\" (echo 8.0.100) else (type \"%~dp0report.json\")\r\n")
	} else {
		mustWriteFile(t, filepath.Join(dir, "dotnet"), "#!/bin/sh\nif [ \"$1\" = --version ]; then echo 8.0.100; else cat \"$(dirname \"$0\")/report.json\"; fi\n")
		if err := os.Chmod(filepath.Join(dir, "dotnet"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}
