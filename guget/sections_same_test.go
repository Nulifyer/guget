package main

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	ui "github.com/nulifyer/guget/internal/ui"
)

// sectionCase is one project that has "a" in two sections. Its specs differ, so
// a move of either one shows.
type sectionCase struct {
	bulkCase
	kinds [2]string
	// pkg is the package, as the ecosystem writes it.
	pkg string
}

var sectionCases = []sectionCase{
	{pkg: "a", kinds: [2]string{"dependencies", "devDependencies"}, bulkCase: bulkCase{name: "npm", file: "one/package.json",
		files: map[string]string{"one/package.json": packageJSON("one", `"dependencies":{"a":"^1.0.0"},"devDependencies":{"a":"1.0.0"}`)},
		npm:   peerDocs{"a": {{"1.0.0", ""}, {"2.0.0", ""}}},
		moves: []string{"one a 2.0.0", "one a ^2.0.0"}}},
	{pkg: "a", kinds: [2]string{"dependencies", "devDependencies"}, bulkCase: bulkCase{name: "npm, one section behind", file: "one/package.json",
		files: map[string]string{"one/package.json": packageJSON("one", `"dependencies":{"a":"^2.0.0"},"devDependencies":{"a":"1.0.0"}`)},
		npm:   peerDocs{"a": {{"1.0.0", ""}, {"2.0.0", ""}}},
		moves: []string{"one a 2.0.0"}}},
	{pkg: "a", kinds: [2]string{"dependencies", "dev-dependencies"}, bulkCase: bulkCase{name: "Cargo", file: "one/Cargo.toml",
		files:   map[string]string{"one/Cargo.toml": crate("one", `a = "1.0.0"`) + "\n[dev-dependencies]\na = \"^1.0.0\"\n"},
		answers: map[string]ecosystem.Assessment{"a": listing("2.0.0", "1.0.0")},
		moves:   []string{"one a 2.0.0", "one a ^2.0.0"}}},
	{pkg: "a", kinds: [2]string{"dependencies", "dev"}, bulkCase: bulkCase{name: "Python", file: "one/pyproject.toml",
		files:   map[string]string{"one/pyproject.toml": "[project]\nname = \"one\"\nversion = \"1\"\ndependencies = [\"a==1.0\"]\n\n[dependency-groups]\ndev = [\"a>=1.0\"]\n"},
		answers: map[string]ecosystem.Assessment{"a": listing("2.0", "1.0")},
		moves:   []string{"one a ==2.0", "one a >=2.0"}}},
	{pkg: "g:a", kinds: [2]string{"implementation", "testImplementation"}, bulkCase: bulkCase{name: "Gradle", file: "one/build.gradle",
		files:   map[string]string{"one/settings.gradle": "rootProject.name = 'one'\n", "one/build.gradle": "plugins { id 'java' }\n\ndependencies {\n    implementation 'g:a:1.0.0'\n    testImplementation 'g:a:1.0.1'\n}\n"},
		answers: map[string]ecosystem.Assessment{"g:a": listing("2.0.0", "1.0.1", "1.0.0")},
		moves:   []string{"one g:a 2.0.0"}}},
}

// specs are the specs of c's package in kind and in its other section.
func (c sectionCase) specs(root, kind string) (own, other string) {
	adapters, file := cliEcosystemAdapters(), filepath.Join(root, filepath.FromSlash(c.file))
	load := loadEcosystemProjects(root, adapters, []string{file}, nil, false)
	for _, projects := range load.projects {
		for _, p := range projects {
			for _, d := range p.Dependencies {
				if d.Name != c.pkg {
					continue
				}
				if d.Kind == kind {
					own = d.EffectiveSpec
				} else {
					other = d.EffectiveSpec
				}
			}
		}
	}
	return own, other
}

// inSection opens c's project in the TUI with the cursor on the row of kind.
func (c sectionCase) inSection(t *testing.T, root, kind string) *goldenApp {
	t.Helper()
	g := newGoldenAppWith(t, root, 200, 40, nil, BuiltFlags{NoUpdateCheck: true, NoMouse: true})
	selectProjectFile(t, g.m, filepath.Join(root, filepath.FromSlash(c.file)))
	g.m.focus = focusPackages
	at := slices.IndexFunc(g.m.packages.rows, func(r packageRow) bool { return r.eco != nil && r.name == c.pkg && r.eco.Dep.Kind == kind })
	if at < 0 {
		t.Fatalf("no row of %s in %s", c.pkg, kind)
	}
	g.m.packages.cursor = at
	return g
}

// u on either section's row updates the package in every section of the
// project, as update does.
func TestUpdateCoversEverySectionOfAProject(t *testing.T) {
	for _, tc := range sectionCases {
		t.Run(tc.name, bubble(func(t *testing.T) {
			tc.serve(t)
			for _, path := range []string{"update", tc.kinds[0], tc.kinds[1]} {
				root := tc.write(t)
				before, said := declaredIn(t, root), ""
				if path == "update" {
					_, _, said = runHermetic(t, "update", tc.pkg, "--file", tc.file, "--project", root)
				} else {
					g := tc.inSection(t, root, path)
					g.run(afterSettle(g.m, g.m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u', Text: "u"}))))
					g.settle()
					said = g.m.ctx.StatusLine
				}
				if got := movedIn(t, root, before, nil); !slices.Equal(got, tc.moves) {
					t.Errorf("%s moved %q, want %q: %s", path, got, tc.moves, said)
				}
			}
		}))
	}
}

// Each section moves as its own range allows, and its row shows its own target.
func TestUpdateKeepsAHeldSectionInsideItsRange(t *testing.T) {
	testSingleCases(t, []singleCase{
		{pkg: "a", flagged: []string{"one a ^2.0.0", "one a ~2.0.0"}, bulkCase: bulkCase{name: "npm package in two sections, one held with a newer one inside", file: "one/package.json",
			files: map[string]string{"one/package.json": packageJSON("one", `"dependencies":{"a":"^1.0.0"},"devDependencies":{"a":"~1.0.0"}`)},
			npm:   peerDocs{"a": {{"1.0.0", ""}, {"1.0.5", ""}, {"2.0.0", ""}}},
			moves: []string{"one a ^2.0.0", "one a ~1.0.5"}}},
	}, nil)
}

// --kind takes one section, as add's does: update leaves the others, and
// remove takes what d on that section's row takes.
func TestKindChoosesTheSection(t *testing.T) {
	for _, tc := range sectionCases {
		t.Run(tc.name, bubble(func(t *testing.T) {
			tc.serve(t)
			for _, kind := range tc.kinds {
				root := tc.write(t)
				_, before := tc.specs(root, kind)
				code, _, stderr := runHermetic(t, "update", tc.pkg, "--kind", strings.ToUpper(kind), "--file", tc.file, "--project", root)
				if own, other := tc.specs(root, kind); code != ExitSuccess || !strings.Contains(own, "2.0") || other != before {
					t.Errorf("update --kind %s: code %d, %q and %q: %s", kind, code, own, other, stderr)
				}
			}
		}))
	}
	for _, tc := range sectionCases {
		t.Run("remove "+tc.name, bubble(func(t *testing.T) {
			for i, kind := range tc.kinds {
				root := tc.write(t)
				_, before := tc.specs(root, kind)
				_, _, said := runHermetic(t, "remove", tc.pkg, "--kind", kind, "--project", root)
				if own, other := tc.specs(root, kind); own != "" || other != before {
					t.Errorf("remove --kind %s leaves %q and %q: %s", kind, own, other, said)
				}
				if tc.npm == nil {
					continue
				}
				tc.serve(t)
				root = tc.write(t)
				g := tc.inSection(t, root, kind)
				g.m.ctx.Saving = i == 1 // d waits for the save, then finds its row again
				g.handleKey("d")
				if i == 1 {
					g.m.ctx.Saving = false
					g.run(g.m.runQueuedActions())
				}
				g.press("y")
				g.settle()
				if own, other := tc.specs(root, kind); own != "" || other != before {
					t.Errorf("d in %s leaves %q and %q: %s", kind, own, other, g.m.ctx.StatusLine)
				}
			}
		}))
	}
}

// remove of a package in several sections of a project asks, as for several
// projects. Where nobody can answer it exits 4 and names them. A dry run
// plans what yes writes.
func TestRemoveAsksAboutSeveralSections(t *testing.T) {
	tc := sectionCases[0]
	has := func(root string) string { return manifestsWith(t, root, `"a"`, "one") }
	refused := "a is in 2 sections of one/package.json (dependencies, devDependencies); pass "
	root := tc.write(t)
	for _, scope := range [][]string{nil, {"--file", tc.file}} {
		args := append([]string{"remove", "a", "--project", root}, scope...)
		how := "--all to remove it from all of them, or --kind to choose"
		if scope != nil {
			how = "--kind for each one to remove it from"
		}
		code, stdout, stderr := runHermetic(t, append(args, "--format", "json")...)
		doc := decodePlan(t, stdout)
		if code != ExitRefused || !strings.Contains(stderr, "edit refused: "+refused+how) || has(root) != "one" {
			t.Errorf("%v: code %d: %s", args, code, stderr)
		}
		if len(doc.RemovesFromSections) != 1 || doc.RemovesFromSections[0].Path != "one/package.json" || strings.Join(doc.RemovesFromSections[0].Sections, " ") != "dependencies devDependencies" {
			t.Errorf("removesFromSections %+v", doc.RemovesFromSections)
		}
		code, stdout, stderr = runHermetic(t, append(args, "--dry-run", "--format", "json")...)
		if doc := decodePlan(t, stdout); code != ExitSuccess || len(doc.Changes) != 2 || !strings.Contains(stderr, refused+how) || has(root) != "one" {
			t.Errorf("%v --dry-run: code %d, %+v: %s", args, code, doc.Changes, stderr)
		}
	}
	code, _, stderr := runCLIWith(t, answerOnTerminal(t, "n\n"), "remove", "a", "--project", root)
	if want := "a is in 2 sections of one/package.json:\n  dependencies\n  devDependencies\nRemove it from all 2? [y/N] "; code != ExitRefused || !strings.Contains(stderr, want) || has(root) != "one" {
		t.Errorf("no: code %d: %s", code, stderr)
	}
	for _, yes := range []func() ExitCode{
		func() ExitCode {
			code, _, _ := runCLIWith(t, answerOnTerminal(t, "y\n"), "remove", "a", "--project", root)
			return code
		},
		func() ExitCode { code, _, _ := runHermetic(t, "remove", "a", "--all", "--project", root); return code },
		func() ExitCode {
			code, _, _ := runHermetic(t, "remove", "a", "--kind", "dependencies", "--kind", "devDependencies", "--file", tc.file, "--project", root)
			return code
		},
	} {
		root = tc.write(t)
		if code := yes(); code != ExitSuccess || has(root) != "" {
			t.Errorf("yes: code %d, left in %q", code, has(root))
		}
	}
	two := tc
	two.files = map[string]string{"one/package.json": tc.files["one/package.json"], "two/package.json": packageJSON("two", `"dependencies":{"a":"^1.0.0"}`)}
	root = two.write(t)
	for _, c := range []struct{ args, says string }{
		{"remove a", "a is in 2 projects (one/package.json: dependencies, devDependencies; two/package.json); pass --all to remove it from all of them, or --file or --kind to choose"},
		{"remove a --file two --kind devDependencies", "a is not declared in devDependencies; it is in dependencies"},
		{"update a --file one --file two --kind devDependencies", "a is not declared in two/package.json: devDependencies"},
	} {
		if code, _, stderr := runHermetic(t, append(strings.Fields(c.args), "--project", root, "--format", "json")...); code != ExitRefused || !strings.Contains(stderr, c.says+"\n") {
			t.Errorf("%s: code %d: %s", c.args, code, stderr)
		}
	}
	root = tc.write(t)
	for _, verb := range []string{"update", "remove"} {
		code, _, stderr := runHermetic(t, verb, "a", "--kind", "peerDependencies", "--project", root)
		if code != ExitRefused || !strings.Contains(stderr, "a is not declared in peerDependencies; it is in dependencies, devDependencies") {
			t.Errorf("%s of a section without it: code %d: %s", verb, code, stderr)
		}
	}
}
