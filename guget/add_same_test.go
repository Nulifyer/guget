package main

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// / and add are given the same workspace and registries, and should add the
// same version to the same projects.

// serveAdds answers for npm with packages, by name, through both interfaces.
func serveAdds(t *testing.T, wrap func(*fakeManager) ecosystem.Adapter, packages ...ecosystem.PackageInfo) {
	t.Helper()
	isolateNuGetUser(t)
	isolateEcosystemHome(t)
	resetEcosystemsAfter(t)
	npmRegistryWith(t, nil)
	useFakeManagers(t, func(a ecosystem.Adapter) ecosystem.Adapter {
		if a.ID() != ecosystem.NPM {
			return a
		}
		fake := &fakeManager{Adapter: a, search: map[string][]ecosystem.SearchResult{}, packages: map[string]ecosystem.PackageInfo{}}
		for _, info := range packages {
			fake.search[info.Name] = []ecosystem.SearchResult{{Name: info.Name}}
			fake.packages[info.Name] = info
		}
		if wrap != nil {
			return wrap(fake)
		}
		return fake
	})
}

// versionsToAdd opens the version picker of / for name, with project, or All
// Projects, selected.
func versionsToAdd(t *testing.T, root, project, name, policy string) *goldenApp {
	t.Helper()
	g := newGoldenAppWith(t, root, 200, 40, nil, BuiltFlags{NoUpdateCheck: true, NoMouse: true, UpdateTarget: policy})
	if project == "" {
		g.selectProject("All Projects")
	} else {
		selectProjectFile(t, g.m, filepath.Join(root, filepath.FromSlash(project)))
	}
	g.press("/")
	g.m.search.lastQuery = name
	g.run(g.m.search.doSearchCmd(name))
	g.settle()
	g.press("enter")
	g.settle()
	if !g.m.ecoPicker.active {
		t.Fatalf("no version picker for %s: %v %s", name, g.m.search.err, g.m.ctx.StatusLine)
	}
	return g
}

// The version picker of / starts on the version add writes without
// --version, whatever the update target. Neither takes a deprecated version
// while another one fits.
func TestThePickerStartsOnTheVersionAddWrites(t *testing.T) {
	serveAdds(t, nil,
		ecosystem.PackageInfo{Name: "mixed", Versions: []ecosystem.PublishedVersion{
			{Version: "3.0.0-rc.1", Prerelease: true}, {Version: "2.1.0", Deprecated: "broken"}, {Version: "2.0.0", Compat: ecosystem.Incompatible}, {Version: "1.0.0"}}},
		ecosystem.PackageInfo{Name: "gone", Versions: []ecosystem.PublishedVersion{{Version: "2.0.0", Deprecated: "moved"}, {Version: "1.0.0", Deprecated: "moved"}}},
	)
	for _, tc := range []struct{ name, policy, want string }{
		{"mixed", "compatible-stable", "1.0.0"},
		{"mixed", "compatible", "3.0.0-rc.1"},
		{"mixed", "stable", "2.0.0"},
		{"gone", "compatible-stable", "2.0.0"},
		{"gone", "compatible", "2.0.0"},
		{"gone", "stable", "2.0.0"},
	} {
		root := t.TempDir()
		mustWriteFile(t, filepath.Join(root, "web", "package.json"), packageJSON("web", `"dependencies": {}`))
		code, stdout, stderr := runHermetic(t, "add", tc.name, "--update-target", tc.policy, "--project", root, "--dry-run", "--format", "json")
		written := ""
		if plan := decodePlan(t, stdout); code == ExitSuccess && len(plan.Changes) == 1 {
			written = plan.Changes[0].Version
		}
		picker := versionsToAdd(t, root, "web/package.json", tc.name, tc.policy).m.ecoPicker
		if starts := picker.info.Versions[picker.cursor].Version; written != tc.want || starts != tc.want {
			t.Errorf("%s under %s: add writes %q, the picker starts on %s, want %s: %s", tc.name, tc.policy, written, starts, tc.want, strings.TrimSpace(stderr))
		}
	}
}
