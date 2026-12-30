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
	"path/filepath"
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
	// vulnerableWeb opens Web.csproj's Long.Version with a restored graph
	// in which Shared.Pkg brings the vulnerable Vuln.Pkg, then presses keys.
	vulnerableWeb := func(keys ...string) func(*testing.T, *goldenApp) {
		return func(t *testing.T, g *goldenApp) {
			// The override adds a reference, which MSBuild evaluation of
			// Web.csproj must place.
			fakeDotnetMSBuild(t, `{"Properties":{"TargetFramework":"net8.0","TargetFrameworks":""},"Items":{}}`)
			writeAssetsFile(t, filepath.Join(g.root, "src", "Web", "Web.csproj"), assetsTarget{
				framework: "net8.0",
				refs:      map[string]string{"Contoso.Extensions.DependencyInjection.Abstractions": "8.0.0", "Long.Version": "10.0.0-preview.7.25380.108", "Shared.Pkg": "1.1.0"},
				libraries: map[string]map[string]string{
					"Contoso.Extensions.DependencyInjection.Abstractions/8.0.0": nil,
					"Long.Version/10.0.0-preview.7.25380.108":                   nil,
					"Shared.Pkg/1.1.0": {"Vuln.Pkg": "1.0.0"},
					"Vuln.Pkg/1.0.0":   nil,
				},
			})
			in("Web.csproj", "Long.Version", keys...)(t, g)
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
		// T reads the restored graph from obj/project.assets.json and
		// draws it: columns from left to right, the cursor's lines lit.
		{name: "transitive-graph-140x40", width: 140, height: 40, steps: func(t *testing.T, g *goldenApp) {
			noDotnet(t)
			writeAssetsFile(t, filepath.Join(g.root, "src", "App", "App.csproj"), goldenAppAssets())
			inApp("Alpha.Needs", "T")(t, g)
		}},
		// On All Projects the projects are the roots; a project whose
		// graph cannot be read is counted.
		{name: "all-projects-graph-140x40", width: 140, height: 40, steps: func(t *testing.T, g *goldenApp) {
			noDotnet(t)
			writeAssetsFile(t, filepath.Join(g.root, "src", "App", "App.csproj"), goldenAppAssets())
			in("All Projects", "Shared.Pkg", "T")(t, g)
		}},
		// The graph marks the vulnerable package and counts it.
		{name: "transitive-vulnerable-graph-140x40", width: 140, height: 40, steps: vulnerableWeb("T")},
		// n goes to it and shows its fix plan, which guget update makes.
		{name: "transitive-vulnerable-plan-140x40", width: 140, height: 40, steps: vulnerableWeb("T", "n")},
		{name: "search-results-140x40", width: 140, height: 40, steps: inApp("Vuln.Pkg", "/", "text:Golden")},
		{name: "search-add-version-picker-140x40", width: 140, height: 40, steps: inApp("Vuln.Pkg", "/", "text:Golden", "enter")},
		{name: "location-picker-140x40", width: 140, height: 40, steps: inApp("Vuln.Pkg", "/", "text:Golden", "enter", "enter")},
		// On All Projects the projects come before the version.
		{name: "project-picker-140x40", width: 140, height: 40, steps: in("All Projects", "Shared.Pkg", "/", "text:Golden", "enter")},
		{name: "all-projects-add-version-picker-140x40", width: 140, height: 40, steps: in("All Projects", "Shared.Pkg", "/", "text:Golden", "enter", "a", "enter")},
	}
	for _, f := range frames {
		t.Run(f.name, bubble(func(t *testing.T) {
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
		}))
	}
}

// goldenAppAssets is App.csproj's restore: every reference it declares,
// with Alpha.Needs bringing in Zeta.Base and Golden.Indirect.
func goldenAppAssets() assetsTarget {
	refs := map[string]string{
		"Alpha.Needs": "1.0.0", "Broken.Pkg": "1.0.0", "Fw.Pkg": "2.0.0", "Missing.Pkg": "1.0.0", "Old.Pkg": "1.0.0",
		"Pending.Pkg": "1.0.0", "Pinned.Pkg": "[1.0.0]", "Shared.Pkg": "1.0.0", "Vuln.Pkg": "1.0.0", "Zeta.Base": "1.0.0",
	}
	libraries := map[string]map[string]string{"Golden.Indirect/3.1.0": nil}
	for name, version := range refs {
		libraries[name+"/"+strings.Trim(version, "[]")] = nil
	}
	libraries["Alpha.Needs/1.0.0"] = map[string]string{"Zeta.Base": "1.0.0", "Golden.Indirect": "3.1.0"}
	return assetsTarget{framework: "net8.0", refs: refs, libraries: libraries}
}
