package main

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// addInSection chooses name in / with project, or All Projects, selected,
// then version, every project offered, and section, and returns the status.
func addInSection(t *testing.T, root, project, name, version, section string) string {
	t.Helper()
	g := newGoldenAppWith(t, root, 200, 40, nil, BuiltFlags{NoUpdateCheck: true, NoMouse: true})
	from := g.m.eco.projects[0]
	if project == "" {
		g.selectProject("All Projects")
	} else {
		selectProjectFile(t, g.m, filepath.Join(root, filepath.FromSlash(project)))
		from = g.m.selectedEco()
	}
	g.press("/")
	g.m.search.ecoResults = []ecoSearchResult{{SearchResult: ecosystem.SearchResult{Name: name}, project: from}}
	g.press("enter")
	g.settle()
	if !g.m.ecoPicker.active {
		return g.m.ctx.StatusLine
	}
	at := slices.IndexFunc(g.m.ecoPicker.info.Versions, func(v ecosystem.PublishedVersion) bool { return v.Version == version })
	if at < 0 {
		t.Fatalf("the picker lacks %s: %+v", version, g.m.ecoPicker.info.Versions)
	}
	g.m.ecoPicker.cursor = at
	g.press("enter")
	g.settle()
	for g.m.ecoChoice.active {
		choice := &g.m.ecoChoice
		if choice.multi {
			for i := range choice.items {
				choice.items[i].selected = !choice.items[i].disabled
			}
		} else if choice.cursor = slices.IndexFunc(choice.items, func(item ecoChoiceItem) bool { return item.label == section }); choice.cursor < 0 {
			t.Fatalf("no section %s: %+v", section, choice.items)
		}
		g.press("enter")
		g.settle()
	}
	return g.m.ctx.StatusLine
}

// / with a package the project has in another section does what add --kind
// does: it writes the same manifest, or refuses for the same reason.
func TestAddInAnotherSectionDoesWhatTheCLIDoes(t *testing.T) {
	npm := func(files map[string]string) func(*testing.T, string) {
		return func(t *testing.T, root string) {
			npmRegistryWith(t, peerDocs{"zod": {{"1.0.0", ""}, {"2.0.0", ""}}})
			for name, text := range files {
				mustWriteFile(t, filepath.Join(root, name), text)
			}
		}
	}
	const dev = "{\n  \"name\": \"web\",\n  \"devDependencies\": {\n    \"zod\": \"^1.0.0\"\n  }\n}\n"
	const cargo = "[package]\nname = \"app\"\nversion = \"0.1.0\"\nedition = \"2021\"\n\n[dependencies]\nlog = \"0.4.20\"\n"
	for _, tc := range []struct {
		name, manifest, pkg, version, section string
		write                                 func(*testing.T, string)
		says                                  string
		refused                               bool
	}{
		{"npm", "package.json", "zod", "2.0.0", "dependencies", npm(map[string]string{"package.json": dev}), "✓ Moved zod to dependencies (1 file)", false},
		{"npm, the section that has it", "package.json", "zod", "2.0.0", "devDependencies", npm(map[string]string{"package.json": dev}),
			"package.json already declares zod in devDependencies; change its version instead", true},
		{"yarn 1", "package.json", "zod", "2.0.0", "dependencies", npm(map[string]string{"package.json": dev, "yarn.lock": "# yarn lockfile v1\n\n\nzod@^1.0.0:\n  version \"1.0.0\"\n"}),
			"zod is already in devDependencies; yarn 1 does not move a package between sections; remove it from devDependencies first", true},
		{"cargo adds a second declaration", "Cargo.toml", "log", "0.4.35", "dev-dependencies", func(t *testing.T, root string) {
			useCrateIndex(t, root, "log", "0.4.20", "0.4.35")
			mustWriteFile(t, filepath.Join(root, "Cargo.toml"), cargo)
		}, "✓ Added log 0.4.35 (1 file)", false},
		{"nuget", "App.csproj", "A", "2.0.0", "Directory.Build.props", func(t *testing.T, root string) {
			useNuGetFeed(t, root, "A")
			mustWriteFile(t, filepath.Join(root, "App.csproj"), netProject("A", "1.0.0"))
			mustWriteFile(t, filepath.Join(root, "Directory.Build.props"), "<Project><ItemGroup /></Project>")
		}, "already references A", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolateNuGetUser(t)
			isolateEcosystemHome(t)
			resetEcosystemsAfter(t)
			tui, cli := t.TempDir(), t.TempDir()
			tc.write(t, tui)
			before := readFile(t, filepath.Join(tui, tc.manifest))
			status := addInSection(t, tui, tc.manifest, tc.pkg, tc.version, tc.section)
			tc.write(t, cli)
			code, _, stderr := runHermetic(t, "add", tc.pkg, "--version", tc.version, "--kind", tc.section, "--project", cli)

			got, want := readFile(t, filepath.Join(tui, tc.manifest)), readFile(t, filepath.Join(cli, tc.manifest))
			if got != want {
				t.Errorf("/ writes\n%s\nadd writes\n%s", got, want)
			}
			if !strings.Contains(status, tc.says) || (got == before) != tc.refused {
				t.Errorf("status %q, want %q; manifest:\n%s", status, tc.says, got)
			}
			if tc.refused != (code == ExitRefused) || tc.refused && !strings.Contains(stderr, tc.says) {
				t.Errorf("add: code %d: %s", code, stderr)
			}
		})
	}
}

// A project with one place for packages says at once that it has it.
func TestAddRefusesAtOnceWithoutAnotherSection(t *testing.T) {
	isolateNuGetUser(t)
	isolateEcosystemHome(t)
	resetEcosystemsAfter(t)
	root := t.TempDir()
	t.Setenv("PIP_INDEX_URL", serveIdna(t, "3.4"))
	mustWriteFile(t, filepath.Join(root, "requirements.txt"), "idna==3.4\n")
	if status := addInSection(t, root, "requirements.txt", "idna", "", ""); status != "▲ idna is in project" {
		t.Errorf("status %q", status)
	}
}

// From All Projects, a project that has the package can be chosen too, and
// the package moves there.
func TestAddFromAllProjectsMovesThePackage(t *testing.T) {
	isolateNuGetUser(t)
	isolateEcosystemHome(t)
	resetEcosystemsAfter(t)
	npmRegistryWith(t, peerDocs{"zod": {{"1.0.0", ""}, {"2.0.0", ""}}, "x": {{"1.0.0", ""}}})
	root := t.TempDir()
	mustWriteFile(t, filepath.Join(root, "api", "package.json"), packageJSON("api", `"devDependencies": {"zod": "^1.0.0"}`))
	mustWriteFile(t, filepath.Join(root, "web", "package.json"), packageJSON("web", `"dependencies": {"x": "^1.0.0"}`))
	if status := addInSection(t, root, "", "zod", "2.0.0", "dependencies"); !strings.Contains(status, "✓ Added zod 2.0.0 (2 files)") {
		t.Errorf("status %q", status)
	}
	api, web := readFile(t, filepath.Join(root, "api", "package.json")), readFile(t, filepath.Join(root, "web", "package.json"))
	if strings.Contains(api, "devDependencies") && strings.Contains(api, "^1.0.0") || !strings.Contains(api, `"dependencies":{`) || !strings.Contains(api, `"zod":"^2.0.0"`) || !strings.Contains(web, `"zod": "^2.0.0"`) {
		t.Errorf("api:\n%s\nweb:\n%s", api, web)
	}
}
