package main

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/osv"
	"github.com/nulifyer/guget/internal/ecosystem/pypi"
	ui "github.com/nulifyer/guget/internal/ui"
	text "github.com/nulifyer/guget/internal/ui/text"
)

// saysAfter checks what an update of everything moves in Ctrl+U and update, and
// that both say note once, or name no limit when it is empty.
func (tc bulkCase) saysAfter(t *testing.T, note string) {
	t.Helper()
	for by, run := range map[string]func(*testing.T) ([]string, string){"ctrl+u": tc.ctrlUMoves, "update": tc.updateMoves} {
		moves, said := run(t)
		if !slices.Equal(moves, tc.moves) {
			t.Errorf("%s moves %q, want %q", by, moves, tc.moves)
		}
		if n := strings.Count(said, note); note != "" && n != 1 || strings.Count(said, " allows ") != min(1, len(note)) {
			t.Errorf("%s: want %q once:\n%s", by, note, said)
		}
	}
}

// A package another one limits stays for what that one allows once the update is
// made, at the version the update leaves it at.
func TestALimitIsThatOfTheVersionTheUpdateWrites(t *testing.T) {
	both := map[string]string{"one/one.csproj": netProject("Auto", "1.0.0", "Sub", "1.0.0")}
	linked := map[string]string{"lib/lib.csproj": netProject("Sub", "1.0.0"),
		"app/app.csproj": shapeProject(`<ItemGroup><ProjectReference Include="../lib/lib.csproj"/><PackageReference Include="Auto" Version="1.0.0"/></ItemGroup>`)}
	auto := func(versions ...string) goldenFeedPackage {
		return nugetPackage("Auto", append([]string{"1.0.0 Sub=[1.0.0,2.0.0)"}, versions...)...)
	}
	for _, c := range []struct {
		bulkCase
		note string
	}{
		{bulkCase{name: "every version allows the same", files: both, feeds: oneFeed(auto("1.6.0 Sub=[1.0.0,2.0.0)"), nugetPackage("Sub", "1.0.0", "1.5.0", "2.0.0")),
			moves: []string{"one.csproj Auto 1.6.0", "one.csproj Sub 1.5.0"}}, "in one.csproj, not 2.0.0: Auto 1.6.0 allows Sub < 2.0.0 only (one.csproj)"},
		{bulkCase{name: "nothing newer fits", files: both, feeds: oneFeed(auto("1.6.0 Sub=[1.0.0,2.0.0)"), nugetPackage("Sub", "1.0.0", "2.0.0")),
			moves: []string{"one.csproj Auto 1.6.0"}}, "in one.csproj: Auto 1.6.0 allows Sub < 2.0.0 only (one.csproj)"},
		{bulkCase{name: "the new version allows more", files: both, feeds: oneFeed(auto("1.6.0 Sub=[1.0.0,3.0.0)"), nugetPackage("Sub", "1.0.0", "2.5.0", "3.0.0")),
			moves: []string{"one.csproj Auto 1.6.0", "one.csproj Sub 2.5.0"}}, "in one.csproj, not 3.0.0: Auto 1.6.0 allows Sub < 3.0.0 only (one.csproj)"},
		{bulkCase{name: "under stable", policy: "stable", files: both, feeds: oneFeed(auto("1.6.0 Sub=[1.0.0,3.0.0)"), nugetPackage("Sub", "1.0.0", "3.0.0")),
			moves: []string{"one.csproj Auto 1.6.0"}}, "in one.csproj: Auto 1.6.0 allows Sub < 3.0.0 only (one.csproj)"},
		{bulkCase{name: "in a linked project", files: linked, feeds: oneFeed(auto("1.6.0 Sub=[1.0.0,2.0.0)"), nugetPackage("Sub", "1.0.0", "1.5.0", "2.0.0")),
			moves: []string{"app.csproj Auto 1.6.0", "lib.csproj Sub 1.5.0"}}, "in lib.csproj, not 2.0.0: Auto 1.6.0 allows Sub < 2.0.0 only (app.csproj)"},
		{bulkCase{name: "the package that limits it stays", files: both, feeds: oneFeed(auto(), nugetPackage("Sub", "1.0.0", "1.5.0", "2.0.0")),
			moves: []string{"one.csproj Sub 1.5.0"}}, "in one.csproj, not 2.0.0: Auto 1.0.0 allows Sub < 2.0.0 only (one.csproj)"},
		// A prerelease lifts no limit of a stable version, but the update writes one.
		{bulkCase{name: "a prerelease lifts it", policy: "compatible", files: both, feeds: oneFeed(auto("2.0.0-beta Sub=[1.0.0,)"), nugetPackage("Sub", "1.0.0", "1.5.0", "2.0.0")),
			moves: []string{"one.csproj Auto 2.0.0-beta", "one.csproj Sub 2.0.0"}}, ""},
		{bulkCase{name: "a prerelease allows more", policy: "compatible", files: both, feeds: oneFeed(auto("2.0.0-beta Sub=[1.0.0,3.0.0)"), nugetPackage("Sub", "1.0.0", "1.5.0", "2.5.0", "3.0.0")),
			moves: []string{"one.csproj Auto 2.0.0-beta", "one.csproj Sub 2.5.0"}}, "in one.csproj, not 3.0.0: Auto 2.0.0-beta allows Sub < 3.0.0 only (one.csproj)"},
	} {
		t.Run(c.name, bubble(func(t *testing.T) {
			c.serve(t)
			c.saysAfter(t, c.note)
		}))
	}
}

// An update of one project that also moves a linked project's Auto, as both take
// it from one entry, has nothing to say of what that one allowed before.
func TestALiftedLimitOfALinkedProjectIsNotPassed(t *testing.T) {
	bubble(func(t *testing.T) {
		tc := bulkCase{file: "lib/lib.csproj", policy: "compatible",
			feeds: oneFeed(nugetPackage("Auto", "1.0.0 Sub=[1.0.0,2.0.0)", "2.0.0-beta Sub=[1.0.0,)"), nugetPackage("Sub", "1.0.0", "1.5.0", "2.0.0")),
			files: map[string]string{
				"Directory.Packages.props": `<Project><PropertyGroup><ManagePackageVersionsCentrally>true</ManagePackageVersionsCentrally></PropertyGroup><ItemGroup><PackageVersion Include="Auto" Version="1.0.0"/><PackageVersion Include="Sub" Version="1.0.0"/></ItemGroup></Project>`,
				"lib/lib.csproj":           shapeProject(`<ItemGroup><PackageReference Include="Auto"/><PackageReference Include="Sub"/></ItemGroup>`),
				"app/app.csproj":           shapeProject(`<ItemGroup><ProjectReference Include="../lib/lib.csproj"/><PackageReference Include="Auto"/></ItemGroup>`)},
			moves: []string{"Directory.Packages.props Auto 2.0.0-beta", "Directory.Packages.props Sub 2.0.0"}}
		tc.serve(t)
		tc.saysAfter(t, "")
	})(t)
}

// An update of one package that takes the one limiting it along names that one
// at its new version too: in the note, in JSON, and in the detail panel.
func TestAnUpdateOfOnePackageNamesTheLimitItLeaves(t *testing.T) {
	bubble(func(t *testing.T) {
		tc := bulkCase{files: map[string]string{"one/one.csproj": netProject("Auto", "1.0.0", "Sub", "1.0.0")},
			feeds: oneFeed(nugetPackage("Auto", "1.0.0 Sub=[1.0.0,2.0.0)", "1.6.0 Sub=[1.0.0,3.0.0)"), nugetPackage("Sub", "1.0.0", "2.5.0", "3.0.0"))}
		tc.serve(t)
		const limit = "Auto 1.6.0 allows Sub < 3.0.0"
		want := "Sub stops at 2.5.0 in one.csproj, not 3.0.0: " + limit + " only (one.csproj)"
		root := tc.write(t)
		for _, extra := range [][]string{{"--dry-run"}, nil} {
			code, stdout, stderr := runHermetic(t, append([]string{"update", "Sub", "--include-needed", "--project", root, "--format", "json"}, extra...)...)
			if doc := decodePlan(t, stdout); code != ExitSuccess || !slices.Contains(doc.Warnings, want) || strings.Count(stderr, want) != 1 {
				t.Errorf("%q: code %d, warnings %q\n%s", extra, code, doc.Warnings, stderr)
			}
		}
		g := newGoldenApp(t, tc.write(t), 200, 40)
		captureAppLog(t, g)
		g.selectProject("All Projects")
		g.m.focus = focusPackages
		g.selectPackage("Sub")
		g.settle()
		g.pumpUntil("the settled row", hangLimit, func() bool { return len(selectedRow(g.m).eco.Limits) > 0 && len(g.m.packages.settled.known) > 0 })
		if detail := text.Strip(g.m.renderEcoDetail(selectedRow(g.m))); !strings.Contains(detail, "! "+limit) || strings.Contains(detail, "Auto 1.0.0 allows") {
			t.Errorf("the panel says:\n%s", detail)
		}
		g.press("u")
		g.settle()
		g.handle(ui.KeyPress(ui.Key{Code: 'y'}))
		g.settle()
		if said := g.logged(); !strings.Contains(said, want) {
			t.Errorf("u says:\n%s", said)
		}
	})(t)
}

// pythonProject is a project of tool that declares and has locked what declared
// says, by name: its requirement and locked version. index answers for PyPI.
func pythonProject(t *testing.T, tool string, index requiringPyPI, declared map[string][2]string) map[string]string {
	t.Helper()
	isolateNuGetUser(t)
	isolateEcosystemHome(t)
	resetEcosystemsAfter(t)
	useFakeManagers(t, func(a ecosystem.Adapter) ecosystem.Adapter {
		if a.ID() == ecosystem.PyPI {
			return pypi.New(pypi.Options{HTTP: index, OSV: osv.New(osv.Options{HTTP: index})})
		}
		return a
	})
	var names, specs, roots []string
	for name := range declared {
		names = append(names, name)
	}
	slices.Sort(names)
	lock := map[string]string{"uv": "version = 1\n", "poetry": "# This file is automatically @generated by Poetry 2.1.1 and should not be changed by hand.\n", "pdm": "[metadata]\ngroups = [\"default\"]\n"}[tool]
	for _, name := range names {
		spec, version := declared[name][0], declared[name][1]
		specs, roots = append(specs, `"`+name+spec+`"`), append(roots, `{ name = "`+name+`" }`)
		lock += "\n[[package]]\nname = \"" + name + "\"\nversion = \"" + version + "\"\n"
		requires := index.requires[name+" "+version]
		switch tool {
		case "uv":
			lock += "source = { registry = \"https://pypi.org/simple\" }\n"
			for _, r := range requires {
				lock += "dependencies = [{ name = \"" + r[:strings.IndexAny(r, "<>=")] + "\" }]\n"
			}
		case "poetry":
			for _, r := range requires {
				at := strings.IndexAny(r, "<>=")
				lock += "\n[package.dependencies]\n" + r[:at] + " = \"" + r[at:] + "\"\n"
			}
		case "pdm":
			quoted, err := json.Marshal(requires)
			if err != nil {
				t.Fatal(err)
			}
			if len(requires) > 0 {
				lock += "dependencies = " + string(quoted) + "\n"
			}
		}
	}
	if tool == "uv" {
		lock += "\n[[package]]\nname = \"app\"\nversion = \"1.0\"\nsource = { virtual = \".\" }\ndependencies = [" + strings.Join(roots, ", ") + "]\n"
	}
	manifest := "[project]\nname = \"app\"\nversion = \"1.0\"\nrequires-python = \">=3.10\"\ndependencies = [" + strings.Join(specs, ", ") + "]\n"
	if tool != "uv" {
		manifest += "\n[tool." + tool + "]\n"
	}
	return map[string]string{"app/pyproject.toml": manifest, "app/" + tool + ".lock": lock}
}

// The same holds for uv, Poetry and PDM, whose lockfile resolves the project as
// a whole.
func TestAPythonLimitIsThatOfTheVersionTheUpdateWrites(t *testing.T) {
	theme := func(rest map[string]string, docutils ...string) requiringPyPI {
		index := requiringPyPI{versions: map[string][]string{"theme": {"3.0.2"}, "docutils": docutils}, requires: map[string][]string{"theme 3.0.2": {"docutils<0.22"}}}
		for version, requires := range rest {
			index.versions["theme"] = append(index.versions["theme"], version)
			index.requires["theme "+version] = []string{"docutils" + requires}
		}
		return index
	}
	wide := map[string][2]string{"theme": {">=3.0", "3.0.2"}, "docutils": {">=0.20", "0.21.2"}}
	held := map[string][2]string{"theme": {"~=3.0.2", "3.0.2"}, "docutils": {">=0.20", "0.21.2"}}
	for _, tool := range []string{"uv", "poetry", "pdm"} {
		for _, c := range []struct {
			name, policy string
			index        requiringPyPI
			declared     map[string][2]string
			to, note     string
		}{
			{"every version allows the same", "", theme(map[string]string{"3.1.0": "<0.22"}, "0.21.2", "0.21.5", "0.22"), wide, "0.21.5", "in app, not 0.22: theme 3.1.0 allows docutils <0.22 only (pyproject.toml)"},
			{"nothing newer fits", "", theme(map[string]string{"3.1.0": "<0.22"}, "0.21.2", "0.22"), wide, "", "in app: theme 3.1.0 allows docutils <0.22 only (pyproject.toml)"},
			{"the new version allows more", "", theme(map[string]string{"3.1.0": "<0.23"}, "0.21.2", "0.22", "0.23"), wide, "0.22", "in app, not 0.23: theme 3.1.0 allows docutils <0.23 only (pyproject.toml)"},
			{"under stable", "stable", theme(map[string]string{"3.1.0": "<0.23"}, "0.21.2", "0.23"), wide, "", "in app: theme 3.1.0 allows docutils <0.23 only (pyproject.toml)"},
			{"a hold stops below the newest", "", theme(map[string]string{"3.0.5": "<0.21.9", "4.0.0": "<0.22"}, "0.21.2", "0.21.5", "0.22"), held, "0.21.5", "in app, not 0.22: theme 3.0.5 allows docutils <0.21.9 only (pyproject.toml)"},
			{"a version inside the hold lifts it", "", theme(map[string]string{"3.0.5": "<1", "4.0.0": "<0.22"}, "0.21.2", "0.21.5", "0.22"), held, "0.22", ""},
			{"a prerelease lifts it", "compatible", theme(map[string]string{"4.0b1": "<1"}, "0.21.2", "0.21.5", "0.22"), wide, "0.22", ""},
		} {
			t.Run(tool+", "+c.name, bubble(func(t *testing.T) {
				tc := bulkCase{files: pythonProject(t, tool, c.index, c.declared), policy: c.policy}
				for by, run := range map[string]func(*testing.T) ([]string, string){"ctrl+u": tc.ctrlUMoves, "update": tc.updateMoves} {
					moves, said := run(t)
					if n := strings.Count(said, c.note); c.note != "" && n != 1 || strings.Count(said, " allows ") != min(1, len(c.note)) {
						t.Errorf("%s: want %q once:\n%s", by, c.note, said)
					}
					var to string
					for _, move := range moves {
						// A lockfile alone moves, or the range as well.
						for _, form := range []string{"waits docutils ", "app docutils >="} {
							if version, ok := strings.CutPrefix(move, form); ok {
								to = version
							}
						}
					}
					if to != c.to {
						t.Errorf("%s moves %q, want docutils to %q\n%s", by, moves, c.to, said)
					}
				}
			}))
		}
	}
}

// --include-pinned takes click past its range, so flask is not held to what the
// old range allows.
func TestARangeTheUpdateMovesPastLimitsNothing(t *testing.T) {
	for _, tool := range []string{"uv", "poetry", "pdm"} {
		t.Run(tool, func(t *testing.T) {
			index := requiringPyPI{versions: map[string][]string{"flask": {"2.2.5", "3.0.3"}, "click": {"8.0.4", "8.1.7"}},
				requires: map[string][]string{"flask 2.2.5": {"click>=8.0"}, "flask 3.0.3": {"click>=8.1.3"}}}
			files := pythonProject(t, tool, index, map[string][2]string{"flask": {">=2.2", "2.2.5"}, "click": {"~=8.0.4", "8.0.4"}})
			for _, c := range []struct {
				args []string
				want bool
			}{{nil, false}, {[]string{"--include-pinned"}, true}} {
				root := bulkCase{files: files}.write(t)
				code, stdout, stderr := runHermetic(t, append([]string{"update", "--dry-run", "--project", root, "--format", "json"}, c.args...)...)
				if moved := strings.Contains(stdout, `"3.0.3"`); code != ExitSuccess || moved != c.want || strings.Contains(stderr, "allows flask") == c.want {
					t.Errorf("%q: code %d, flask moves %v, want %v\n%s\n%s", c.args, code, moved, c.want, stdout, stderr)
				}
			}
		})
	}
}
