package main

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	ui "github.com/nulifyer/guget/internal/ui"
)

// lackingFeed has versions restore cannot use: no source has Ghost, and CmpA
// ends at 2.0.0. What needs either does so itself or through packages no
// project declares.
var lackingFeed = []goldenFeedPackage{
	nugetPackage("G", "1.0.0", "2.0.0"),
	nugetPackage("CmpA", "1.0.0", "2.0.0"),
	nugetPackage("Ghosted", "1.0.0", "2.0.0 Ghost=[1.0.0,)"),
	nugetPackage("Future", "1.0.0", "2.0.0 CmpA=[9.0.0,)"),
	nugetPackage("Between", "1.0.0", "1.5.0", "1.6.0 CmpA=[9.0.0,)", "2.0.0 Ghost=[1.0.0,)"),
	nugetPackage("Deep", "1.0.0", "2.0.0 Mid=[1.0.0,)"),
	nugetPackage("Mid", "1.0.0 Low=[1.0.0,)"),
	nugetPackage("Low", "1.0.0 Ghost=[1.0.0,)"),
	nugetPackage("Bounded", "1.0.0", "2.0.0 CmpA=[1.0.1,2.0.0)"),
	nugetPackage("Beta", "1.0.0", "2.0.0 OnlyBeta=[1.0.0,)"),
	nugetPackage("OnlyBeta", "1.1.0-beta"),
	nugetPackage("Kept", "1.0.0 Ghost=[1.0.0,)", "2.0.0 Ghost=[1.0.0,)"),
}

const (
	lacksGhost  = "needs Ghost >=1.0.0, which no source has (one.csproj)"
	lacksFuture = "needs CmpA >=9.0.0, newest is 2.0.0 (one.csproj)"
)

// A version needing a package no source has, or a version of one that none
// has, cannot be restored: every way to update leaves the package at the
// newest version that can, says why, and list has that version.
func TestUpdatesLeaveAVersionWhoseDependencyIsMissing(t *testing.T) {
	for _, tc := range []struct {
		name, pkg string
		to        string // empty when it stays
		why       string
	}{
		{"no source has it", "Ghosted", "", lacksGhost},
		{"no source has the version", "Future", "", lacksFuture},
		{"an older version does without", "Between", "1.5.0", lacksGhost},
		{"missing deeper in the chain", "Deep", "", lacksGhost},
		{"every version is past the upper bound", "Bounded", "", "needs CmpA >=1.0.1 <2.0.0, newest is 2.0.0 (one.csproj)"},
		{"only prereleases for a stable range", "Beta", "", "needs OnlyBeta >=1.0.0, newest is 1.1.0-beta (one.csproj)"},
		{"the version in use needs it too", "Kept", "2.0.0", ""},
	} {
		for _, beside := range []bool{false, true} {
			name, refs := tc.name+", alone", []string{tc.pkg, "1.0.0"}
			var other []string
			if beside {
				name, refs, other = tc.name+", beside another", append(refs, "G", "1.0.0"), []string{"one.csproj G 2.0.0"}
			}
			t.Run(name, bubble(func(t *testing.T) {
				work := bulkCase{file: "one/one.csproj", feeds: oneFeed(lackingFeed...), files: map[string]string{"one/one.csproj": netProject(refs...)}}
				work.serve(t)
				var own []string
				if tc.to != "" {
					own = []string{"one.csproj " + tc.pkg + " " + tc.to}
				}
				all := slices.Sorted(slices.Values(append(slices.Clone(other), own...)))
				check := func(by string, moves, want []string, said, why string) {
					t.Helper()
					t.Logf("%s moves %q, says:\n%s", by, moves, said)
					if !slices.Equal(moves, want) {
						t.Errorf("%s moves %q, want %q", by, moves, want)
					}
					if strings.Count(said, why) == 0 && why != "" || strings.Contains(said, "could not read") || strings.Contains(said, "not checked") {
						t.Errorf("%s does not say %q alone:\n%s", by, why, said)
					}
				}

				moves, said := work.ctrlUMoves(t)
				check("Ctrl+U", moves, all, said, tc.why)
				moves, said = work.updateMoves(t)
				check("update", moves, all, said, tc.why)

				root := work.write(t)
				before := declaredIn(t, root)
				_, g := work.pressedInOne(t, root, tc.pkg)
				check("u", movedIn(t, root, before, nil), own, g.m.ctx.StatusLine, tc.why)

				root = work.write(t)
				for _, flag := range []string{"--metadata", "--outdated"} {
					_, stdout, _ := runHermetic(t, "list", flag, "--project", root, "--format", "json")
					listed := false
					for _, row := range decodeList(t, stdout).Packages {
						if row.Package != tc.pkg {
							continue
						}
						listed = true
						limit := ""
						if tc.why != "" {
							limit = "dependency"
						}
						if deref(row.UpdateTarget) != tc.to || deref(row.UpdateTargetLimit) != limit {
							t.Errorf("list %s has target %q, limit %q", flag, deref(row.UpdateTarget), deref(row.UpdateTargetLimit))
						}
					}
					if listed != (flag == "--metadata" || tc.to != "") {
						t.Errorf("list %s has the row: %v", flag, listed)
					}
				}
				code, _, stderr := runHermetic(t, "update", tc.pkg, "--project", root, "--file", filepath.Join(root, "one", "one.csproj"))
				check("update PACKAGE", movedIn(t, root, before, nil), own, stderr, tc.why)
				if want := map[bool]ExitCode{true: ExitRefused, false: ExitSuccess}[tc.to == ""]; code != want {
					t.Errorf("update PACKAGE exits %d, want %d", code, want)
				}

				for _, scope := range [][]string{{"--all"}, {"--file", "one/one.csproj"}} {
					root = work.write(t)
					if scope[0] == "--file" {
						scope[1] = filepath.Join(root, "one", "one.csproj")
					}
					code, _, stderr = runHermetic(t, append([]string{"update", tc.pkg, "--version", "2.0.0", "--project", root}, scope...)...)
					check("--version "+scope[0], movedIn(t, root, before, nil), []string{"one.csproj " + tc.pkg + " 2.0.0"}, stderr, tc.why)
					if code != ExitSuccess || strings.Count(stderr, "which no source has")+strings.Count(stderr, "newest is") > 1 {
						t.Errorf("--version exits %d:\n%s", code, stderr)
					}
				}
				root = work.write(t)
				g = newGoldenApp(t, root, 200, 40)
				g.m.focus = focusPackages
				g.selectPackage(tc.pkg)
				g.run(g.m.applyEcoVersion(selectedRow(g.m), "2.0.0", scopeSelected))
				g.settle()
				check("v", movedIn(t, root, before, nil), []string{"one.csproj " + tc.pkg + " 2.0.0"}, g.m.ctx.StatusLine, tc.why)
			}))
		}
	}
}

const twoFeeds = `<configuration><packageSources><clear/><add key="main" value="FEED:main"/><add key="other" value="FEED:other"/></packageSources>%s</configuration>`

// Only sources that all answered show that none has a package, or a version of
// it: what one of them may have is not checked, and is said to be.
func TestAMissingDependencyIsCertainOnlyWhenEverySourceAnswered(t *testing.T) {
	ghost := nugetPackage("Ghost", "1.0.0")
	newA := nugetPackage("CmpA", "9.0.0")
	failing := func(p goldenFeedPackage) goldenFeedPackage { p.fail = "broken"; return p }
	config := func(more string) string { return strings.Replace(twoFeeds, "%s", more, 1) }
	mapped := config(`<packageSourceMapping><packageSource key="main"><package pattern="*"/></packageSource><packageSource key="other"><package pattern="Other.*"/></packageSource></packageSourceMapping>`)
	folder := `<configuration><packageSources><clear/><add key="main" value="FEED:main"/><add key="local" value="./packages"/></packageSources></configuration>`
	for _, tc := range []struct {
		name, pkg, config string
		other             []goldenFeedPackage
		moves             bool
		says              string
	}{
		{"another source has it", "Ghosted", config(""), []goldenFeedPackage{ghost}, true, ""},
		{"another source has the version", "Future", config(""), []goldenFeedPackage{newA}, true, ""},
		{"another source failed", "Ghosted", config(""), []goldenFeedPackage{failing(ghost)}, true, "could not read Ghost to check"},
		{"another source failed for the version", "Future", config(""), []goldenFeedPackage{failing(newA)}, true, "could not read CmpA to check"},
		{"the source that has it is not mapped to it", "Ghosted", mapped, []goldenFeedPackage{ghost}, false, lacksGhost},
		{"the source that has the version is not mapped to it", "Future", mapped, []goldenFeedPackage{newA}, false, lacksFuture},
		{"a folder may have it", "Ghosted", folder, nil, true, "could not read Ghost to check"},
		{"a folder may have the version", "Future", folder, nil, true, "could not read CmpA to check"},
	} {
		t.Run(tc.name, bubble(func(t *testing.T) {
			work := bulkCase{file: "one/one.csproj", feeds: map[string][]goldenFeedPackage{"main": lackingFeed, "other": tc.other},
				files: map[string]string{"NuGet.Config": tc.config, "one/one.csproj": netProject(tc.pkg, "1.0.0")}}
			work.serve(t)
			var want []string
			code := ExitRefused
			if tc.moves {
				want, code = []string{"one.csproj " + tc.pkg + " 2.0.0"}, ExitSuccess
			}
			failed := strings.HasPrefix(tc.says, "could not read")
			if failed {
				code = ExitPartial
			}
			root := work.write(t)
			before := declaredIn(t, root)
			got, _, stderr := runHermetic(t, "update", tc.pkg, "--project", root, "--file", filepath.Join(root, "one", "one.csproj"))
			if moves := movedIn(t, root, before, nil); !slices.Equal(moves, want) || got != code || !strings.Contains(stderr, tc.says) {
				t.Errorf("update PACKAGE moves %q, exits %d, want %q, %d and %q:\n%s", moves, got, want, code, tc.says, stderr)
			}
			if moves, said := work.updateMoves(t); !slices.Equal(moves, want) || !strings.Contains(said, tc.says) {
				t.Errorf("update moves %q:\n%s", moves, said)
			}
			said := tc.says
			if failed {
				said = strings.Replace(strings.TrimSuffix(tc.says, " to check"), "could not read", "needs not checked:", 1)
			}
			if moves, status := work.ctrlUMoves(t); !slices.Equal(moves, want) || !strings.Contains(status, said) {
				t.Errorf("Ctrl+U moves %q:\n%s", moves, status)
			}
		}))
	}
}

// Restore takes a dependency from a project the updated one references, by
// its name, and asks no source for it.
func TestAReferencedProjectIsNoMissingDependency(t *testing.T) {
	work := bulkCase{file: "one/one.csproj", feeds: oneFeed(lackingFeed...), files: map[string]string{
		"Ghost/Ghost.csproj": shapeProject(""),
		"one/one.csproj":     shapeProject(`<ItemGroup><ProjectReference Include="../Ghost/Ghost.csproj"/><PackageReference Include="Ghosted" Version="1.0.0"/></ItemGroup>`),
	}}
	work.serve(t)
	if moves, said := work.updateMoves(t); !slices.Equal(moves, []string{"one.csproj Ghosted 2.0.0"}) || strings.Contains(said, "Ghost ") {
		t.Errorf("update moves %q:\n%s", moves, said)
	}
}

// A row whose new version needs what no source has offers no update, and the
// detail panel says what is missing. u writes nothing.
func TestADetailSaysWhichDependencyIsMissing(t *testing.T) {
	work := bulkCase{file: "one/one.csproj", feeds: oneFeed(lackingFeed...), files: map[string]string{"one/one.csproj": netProject("Ghosted", "1.0.0")}}
	work.serve(t)
	g := newGoldenApp(t, work.write(t), 200, 40)
	g.m.focus = focusPackages
	g.selectPackage("Ghosted")
	if got, detail := selectedRow(g.m).eco.Update, g.detailText("Ghosted"); got != "" || !strings.Contains(detail, lacksGhost) {
		t.Errorf("the row has %q before u:\n%s", got, detail)
	}
	g.run(afterSettle(g.m, g.m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u', Text: "u"}))))
	g.settle()
	if got := versionsIn(t, filepath.Join(g.m.projectDir, "one", "one.csproj")); got != "Ghosted 1.0.0" {
		t.Errorf("u wrote %s", got)
	}
	if got := selectedRow(g.m).eco.Update; got != "" {
		t.Errorf("the row still has %q after u", got)
	}
	if detail := g.detailText("Ghosted"); !strings.Contains(detail, lacksGhost) {
		t.Errorf("the detail panel does not say what is missing:\n%s", detail)
	}
}

// A library's missing dependency is missing in the restore of a project that
// references it too, and is said once. A central pin of a package no source
// has is as missing as the package.
func TestAMissingDependencyOfLinkedProjectsIsSaidOnce(t *testing.T) {
	app := shapeProject(`<ItemGroup><ProjectReference Include="../lib/lib.csproj"/></ItemGroup>`)
	for _, tc := range []struct {
		name, file, why string
		files           map[string]string
	}{
		{"a library", "lib/lib.csproj", "needs Ghost >=1.0.0, which no source has (lib.csproj)",
			map[string]string{"lib/lib.csproj": netProject("Ghosted", "1.0.0"), "app/app.csproj": app}},
		{"a pinned package", "Directory.Packages.props", "needs Ghost >=1.0.0, which no source has (lib.csproj)",
			map[string]string{"lib/lib.csproj": shapeProject(`<ItemGroup><PackageReference Include="Ghosted"/></ItemGroup>`),
				"Directory.Packages.props": strings.Replace(strings.Replace(pinnedCentral, "%s", "", 1), "%s", `<PackageVersion Include="Ghosted" Version="1.0.0"/><PackageVersion Include="Ghost" Version="1.0.0"/>`, 1)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			work := bulkCase{feeds: oneFeed(lackingFeed...), files: tc.files}
			work.serve(t)
			for _, args := range [][]string{{"update", "Ghosted", "--all"}, {"update"}, {"update", "Ghosted", "--all", "--version", "2.0.0"},
				{"update", "Ghosted", "--file", "lib/lib.csproj", "--version", "2.0.0"}} {
				root := work.write(t)
				args = slices.Clone(args)
				picked := slices.Contains(args, "--version")
				if at := slices.Index(args, "--file"); at >= 0 {
					args[at+1] = filepath.Join(root, "lib", "lib.csproj")
				}
				_, _, stderr := runHermetic(t, append(args, "--project", root)...)
				if strings.Count(stderr, "which no source has") != 1 || !strings.Contains(stderr, tc.why) {
					t.Errorf("%q does not say %q once:\n%s", args, tc.why, stderr)
				}
				if got := versionsIn(t, filepath.Join(root, filepath.FromSlash(tc.file))); strings.Contains(got, "Ghosted 2.0.0") != picked {
					t.Errorf("%q leaves %s", args, got)
				}
			}
		})
	}
}

// A picked version is written whether or not what it needs could be read.
func TestAPickedVersionSaysWhatCouldNotBeRead(t *testing.T) {
	work := bulkCase{file: "one/one.csproj", feeds: oneFeed(nugetPackage("Ghosted", "1.0.0", "2.0.0 Ghost=[1.0.0,)"), goldenFeedPackage{id: "Ghost", fail: "broken"}),
		files: map[string]string{"one/one.csproj": netProject("Ghosted", "1.0.0")}}
	work.serve(t)
	root := work.write(t)
	code, _, stderr := runHermetic(t, "update", "Ghosted", "--version", "2.0.0", "--all", "--project", root)
	if got := versionsIn(t, filepath.Join(root, "one", "one.csproj")); code != ExitSuccess || got != "Ghosted 2.0.0" || strings.Count(stderr, "could not read Ghost to check") != 1 {
		t.Errorf("exit %d, %s:\n%s", code, got, stderr)
	}
}
