package main

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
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
	npmRegistryWith(t, peerDocs{"other": {{"1.0.0", ""}}, "x": {{"1.0.0", ""}, {"2.0.0", ""}}, "y": {{"2.0.0", ""}}})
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

// addsTo picks version of name in /, then every project offered, and returns
// what the log says.
func addsTo(t *testing.T, root, name, version, section string) string {
	t.Helper()
	g := versionsToAdd(t, root, "", name, "")
	captureAppLog(t, g)
	for i, v := range g.m.ecoPicker.info.Versions {
		if v.Version == version {
			g.m.ecoPicker.cursor = i
		}
	}
	g.press("enter")
	g.settle()
	for range 3 {
		if !g.m.ecoChoice.active {
			break
		}
		if g.m.ecoChoice.multi {
			for i := range g.m.ecoChoice.items {
				g.m.ecoChoice.items[i].selected = true
			}
		}
		for i, item := range g.m.ecoChoice.items {
			if item.label == section {
				g.m.ecoChoice.cursor = i
			}
		}
		g.press("enter")
		g.settle()
	}
	return g.logged()
}

// onlyInOne is a registry whose "x" 2.0.0, and whole "y", the project "two"
// does not see.
type onlyInOne struct{ *fakeManager }

func (f onlyInOne) Registries(p ecosystem.Project) []ecosystem.Registry {
	return []ecosystem.Registry{{URL: "https://" + p.Name + ".example/"}}
}

func (f onlyInOne) Search(ctx context.Context, p ecosystem.Project, query string, limit int) ([]ecosystem.SearchResult, error) {
	if p.Name == "two" {
		return nil, nil
	}
	return f.fakeManager.Search(ctx, p, query, limit)
}

func (f onlyInOne) Package(ctx context.Context, p ecosystem.Project, name string) (ecosystem.PackageInfo, error) {
	info, err := f.fakeManager.Package(ctx, p, name)
	if p.Name == "two" {
		if name == "y" {
			return ecosystem.PackageInfo{}, fmt.Errorf("y: %w", ecosystem.ErrPackageNotFound)
		}
		info.Versions = slices.DeleteFunc(slices.Clone(info.Versions), func(v ecosystem.PublishedVersion) bool { return v.Version == "2.0.0" })
	}
	return info, err
}

// A target whose registries lack the version, or the package, is left and
// named with the reason. The others get it, from / on All Projects and add.
func TestAddLeavesATargetWhoseRegistriesLackTheVersion(t *testing.T) {
	versions := []ecosystem.PublishedVersion{{Version: "2.0.0"}, {Version: "1.0.0"}}
	serveAdds(t, func(f *fakeManager) ecosystem.Adapter { return onlyInOne{f} },
		ecosystem.PackageInfo{Name: "x", Versions: versions}, ecosystem.PackageInfo{Name: "y", Versions: versions})
	for _, tc := range []struct{ name, version, reason string }{
		{"x", "2.0.0", "x 2.0.0 is not published in the registries two uses; the newest is 1.0.0"},
		{"y", "2.0.0", "y 2.0.0 is not published in the registries two uses"},
		{"x", "1.0.0", ""},
	} {
		for _, path := range []string{"/", "add"} {
			root := t.TempDir()
			for _, dir := range []string{"one", "two"} {
				mustWriteFile(t, filepath.Join(root, dir, "package.json"), "{\n  \"name\": \""+dir+"\",\n  \"dependencies\": {\n    \"other\": \"1.0.0\"\n  }\n}\n")
			}
			said, want, wantCode := "", "one two", ExitSuccess
			if tc.reason != "" {
				want, wantCode = "one", ExitPartial
			}
			if path == "/" {
				said = addsTo(t, root, tc.name, tc.version, "dependencies")
				if tc.reason != "" && !strings.Contains(said, "1 not added: two: "+tc.reason) {
					t.Errorf("/ of %s %s says %q", tc.name, tc.version, said)
				}
			} else {
				var code ExitCode
				code, _, said = runHermetic(t, "add", tc.name, "--version", tc.version, "--project", root, "--file", "one/package.json", "--file", "two/package.json")
				if code != wantCode || tc.reason != "" && !strings.Contains(said, tc.name+" not added to two/package.json: "+tc.reason) {
					t.Errorf("add %s %s: code %d: %s", tc.name, tc.version, code, said)
				}
			}
			if got := manifestsWith(t, root, `"`+tc.name+`"`, "one", "two"); got != want {
				t.Errorf("%s of %s %s adds to %q, want %q: %s", path, tc.name, tc.version, got, want, said)
			}
		}
	}
}
