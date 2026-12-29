package main

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// A pinned range with no form Guget can write past stays inside itself in
// update --include-pinned, as it does without the flag. The package's other
// projects move, one warning counts such ranges, and the run succeeds. An
// update of the package alone past the range is refused, as before.
func TestIncludePinnedKeepsARangeItCannotRewrite(t *testing.T) {
	versions := map[string]ecosystem.Assessment{"a": listing("2.0.0", "1.5.0", "1.0.0"), "b": listing("2.0.0", "1.0.0")}
	for _, tc := range []struct {
		bulkCase
		// alone is the package with nothing newer inside its range.
		alone string
	}{
		{bulkCase{name: "NuGet", feeds: oneFeed(packageA, nugetPackage("B", "1.0.0", "2.0.0")), files: map[string]string{
			"one/one.csproj": netProject("A", "[1.0.0,2.0.0)", "B", "[1.0.0,2.0.0)"), "two/two.csproj": netProject("A", "1.0.0", "B", "1.0.0")},
			moves: []string{"one.csproj A [1.5.0,2.0.0)", "two.csproj A 2.0.0", "two.csproj B 2.0.0"}}, "B"},
		{bulkCase{name: "npm", npm: peerDocs{"a": {{"1.0.0", ""}, {"1.5.0", ""}, {"2.0.0", ""}}, "b": npmTwoMajors}, files: map[string]string{
			"one/package.json": packageJSON("one", `"dependencies":{"a":">=1.0.0 <2.0.0","b":">=1.0.0 <2.0.0"}`), "two/package.json": packageJSON("two", `"dependencies":{"a":"1.0.0","b":"1.0.0"}`)},
			moves: []string{"two a 2.0.0", "two b 2.0.0"}}, "b"},
		{bulkCase{name: "Cargo", answers: versions, files: map[string]string{
			"one/Cargo.toml": crate("one", `a = ">=1.0.0, <2.0.0"`, `b = ">=1.0.0, <2.0.0"`), "two/Cargo.toml": crate("two", `a = "1.0.0"`, `b = "1.0.0"`)},
			moves: []string{"two a 2.0.0", "two b 2.0.0"}}, "b"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.serve(t)
			run := func(args ...string) (ExitCode, []string, string) {
				root := tc.write(t)
				before := declaredIn(t, root)
				code, _, stderr := runHermetic(t, append(args, "--project", root, "--format", "json")...)
				return code, slices.DeleteFunc(movedIn(t, root, before, nil), func(m string) bool { return tc.feeds != nil && !strings.Contains(m, ".csproj") }), stderr
			}
			if code, plain, stderr := run("update"); code != ExitSuccess || !slices.Equal(plain, tc.moves) {
				t.Errorf("without the flag: exit %d, moves %q, want %q\n%s", code, plain, tc.moves, stderr)
			}
			const kept = "2 pinned range(s) kept: Guget cannot rewrite the range of "
			code, got, stderr := run("update", "--include-pinned")
			if code != ExitSuccess || !slices.Equal(got, tc.moves) || strings.Count(stderr, kept) != 1 || strings.Contains(stderr, "edit refused") {
				t.Errorf("with the flag: exit %d, moves %q, want %q and one %q\n%s", code, got, tc.moves, kept, stderr)
			}
			file := "one/" + map[string]string{"NuGet": "one.csproj", "npm": "package.json", "Cargo": "Cargo.toml"}[tc.name]
			if code, got, stderr := run("update", tc.alone, "--file", filepath.FromSlash(file), "--include-pinned"); code != ExitRefused || len(got) > 0 || !strings.Contains(stderr, "a range Guget cannot rewrite; edit "+file+" by hand") {
				t.Errorf("the package alone: exit %d, moves %q\n%s", code, got, stderr)
			}
		})
	}
}

// bothSay runs tc through Ctrl+U and update and gives what each said.
func bothSay(t *testing.T, tc bulkCase) map[string]string {
	t.Helper()
	tc.serve(t)
	pressed, tui := tc.ctrlUMoves(t)
	written, cli := tc.updateMoves(t)
	if !slices.Equal(pressed, written) {
		t.Errorf("Ctrl+U moves %q, update %q", pressed, written)
	}
	return map[string]string{"Ctrl+U": tui, "update": cli}
}

// saysOnce checks that said has each of want on one line, and no other line
// with about.
func saysOnce(t *testing.T, by, said, about string, want ...string) {
	t.Helper()
	for _, text := range want {
		if strings.Count(said, text) != 1 {
			t.Errorf("%s says %q %d times:\n%s", by, text, strings.Count(said, text), said)
		}
	}
	if got := strings.Count(said, about); got != len(want) {
		t.Errorf("%s has %d lines with %q, want %d:\n%s", by, got, about, len(want), said)
	}
}

// What a bulk update leaves because Guget cannot edit it is said once for each
// reason, with its packages.
func TestBulkUpdateSaysWhyRowsAreReadOnly(t *testing.T) {
	const about = "read-only declaration(s) of"
	five := []string{`a = "1.0.0"`, `b = "1.0.0"`, `c = "1.0.0"`, `d = "1.0.0"`, `e = "1.0.0"`}
	newer := listing("2.0.0", "1.0.0")
	undecided := shapeProject(`<PropertyGroup><V>1.0.0</V><V Condition="'$(Configuration)' == 'X'">1.5.0</V></PropertyGroup><ItemGroup><PackageReference Include="A" Version="$(V)"/><PackageReference Include="B" Version="1.0.0"/></ItemGroup>`)
	computed := shapeProject(`<PropertyGroup><Zero>0</Zero></PropertyGroup><ItemGroup><PackageReference Include="A" Version="1.0.$(Zero)"/><PackageReference Include="B" Version="1.0.0"/></ItemGroup>`)
	for _, tc := range []struct {
		bulkCase
		want []string
	}{
		{bulkCase{name: "one reason, five packages", files: map[string]string{"one/Cargo.toml": crate("one", append(five, `z = "1.0.0"`)...), "two/Cargo.toml": crate("two", five[0])},
			answers:  map[string]ecosystem.Assessment{"a": newer, "b": newer, "c": newer, "d": newer, "e": newer, "z": newer},
			readOnly: []string{"one a", "one b", "one c", "one d", "one e", "two a"}},
			[]string{"6 outdated read-only declaration(s) of a, b, c and 2 more left unchanged: a script sets it"}},
		{bulkCase{name: "nothing else to update", files: map[string]string{"one/Cargo.toml": crate("one", five[0])},
			answers: map[string]ecosystem.Assessment{"a": newer}, readOnly: []string{"one a"}},
			[]string{"1 outdated read-only declaration(s) of a left unchanged: a script sets it"}},
		{bulkCase{name: "a reason for each project", feeds: oneFeed(packageA, packageB), files: map[string]string{"one/one.csproj": computed, "two/two.csproj": computed}},
			[]string{`1 outdated read-only declaration(s) of A left unchanged: the version of A in one.csproj is not written in any file guget can edit: "1.0.$(Zero)" in one.csproj is computed`, `1 outdated read-only declaration(s) of A left unchanged: the version of A in two.csproj is not written in any file guget can edit: "1.0.$(Zero)" in two.csproj is computed`}},
		{bulkCase{name: "a version Guget cannot tell", feeds: oneFeed(packageA, packageB), files: map[string]string{"one/one.csproj": undecided}},
			[]string{"1 read-only declaration(s) of A not checked: $(V) has 2 definitions in one.csproj, and guget cannot tell which applies"}},
	} {
		t.Run(tc.name, bubble(func(t *testing.T) {
			for by, said := range bothSay(t, tc.bulkCase) {
				saysOnce(t, by, said, about, tc.want...)
			}
		}))
	}
}

// A package several projects keep for one reason is said once, with the first
// project and how many others.
func TestBulkUpdateGroupsWhatProjectsHoldBack(t *testing.T) {
	four := func(file string, content func(name string) string) map[string]string {
		files := map[string]string{}
		for _, name := range []string{"p1", "p2", "p3", "p4"} {
			files[name+"/"+strings.ReplaceAll(file, "NAME", name)] = content(name)
		}
		return files
	}
	nuget := func(refs ...string) map[string]string {
		return four("NAME.csproj", func(string) string { return netProject(refs...) })
	}
	needsSub := nuget("Auto", "1.0.0", "Sub", "[1.0.0]")
	needsSub["p4/p4.csproj"] = netProject("Auto", "1.0.0", "Sub", "[1.1.0]")
	linked := map[string]string{"app/app.csproj": linkedNeedsProject([]string{"p1", "p2", "p3"}, "A [1.5.0]")}
	for _, name := range []string{"p1", "p2", "p3"} {
		linked[name+"/"+name+".csproj"] = linkedNeedsProject(nil, "A 1.5.0")
	}
	// Something else moves; TestBulkUpdateThatMovesNothingSaysWhy has the rest.
	moves := nugetPackage("Z", "1.0.0", "2.0.0")
	needsSub["z/z.csproj"], linked["z/z.csproj"] = netProject("Z", "1.0.0"), netProject("Z", "1.0.0")
	for _, tc := range []struct {
		bulkCase
		// about is in every line on it, and tui and cli are the lines.
		about    string
		tui, cli []string
	}{
		{bulkCase{name: "a package a pin keeps from what it needs", files: needsSub,
			feeds: oneFeed(nugetPackage("Auto", "1.0.0", "2.0.0 Sub=[2.0.0,)"), nugetPackage("Sub", "1.0.0", "1.1.0", "2.0.0"), moves)},
			"Update Sub first",
			[]string{"Auto stays in p1.csproj and 2 other projects: Update Sub first: [1.0.0] -> >=2.0.0 (p1.csproj)", "Auto stays in p4.csproj: Update Sub first: [1.1.0] -> >=2.0.0 (p4.csproj)"},
			[]string{"Auto (nuget) left unchanged in p1.csproj and 2 other projects: Update Sub first: [1.0.0] -> >=2.0.0 (p1.csproj)", "Auto (nuget) left unchanged in p4.csproj: Update Sub first: [1.1.0] -> >=2.0.0 (p4.csproj)"}},
		{bulkCase{name: "the same for npm, whose manifests share a name", npm: peerDocs{"plugin": {{"1.0.0", ""}, {"2.0.0", `"host":"^2.0.0"`}}, "host": npmTwoMajors, "z": npmTwoMajors},
			files: four("package.json", func(name string) string {
				return packageJSON(name, `"dependencies":{"plugin":"^1.0.0","host":"~1.0.0","z":"^1.0.0"}`)
			})}, "Update host first",
			[]string{"plugin stays in p1 and 3 other projects: Update host first: ~1.0.0 -> ^2.0.0 in p1"},
			[]string{"plugin (npm) left unchanged in p1 and 3 other projects: Update host first: ~1.0.0 -> ^2.0.0 in p1"}},
		{bulkCase{name: "a lower version fits", files: nuget("Auto", "1.0.0", "Sub", "[1.0.0]"), feeds: autoNeedsSub}, "stops at 1.5.0 in",
			[]string{"Auto stops at 1.5.0 in p1.csproj and 3 other projects, not 2.0.0: Update Sub first: [1.0.0] -> >=2.0.0 (p1.csproj)"},
			[]string{"Auto (nuget) stops at 1.5.0 in p1.csproj and 3 other projects, not 2.0.0: Update Sub first: [1.0.0] -> >=2.0.0 (p1.csproj)"}},
		{bulkCase{name: "a package another one caps", files: nuget("Auto", "1.0.0", "Sub", "1.0.0"),
			feeds: oneFeed(nugetPackage("Auto", "1.0.0 Sub=[1.0.0,2.0.0)"), nugetPackage("Sub", "1.0.0", "1.5.0", "2.0.0"))}, "stops at 1.5.0",
			[]string{"Sub stops at 1.5.0 in p1.csproj and 3 other projects, not 2.0.0: Auto 1.0.0 allows Sub < 2.0.0 only (p1.csproj)"},
			[]string{"Sub (nuget) stops at 1.5.0 in p1.csproj and 3 other projects, not 2.0.0: Auto 1.0.0 allows Sub < 2.0.0 only (p1.csproj)"}},
		{bulkCase{name: "projects a pinned one builds on", feeds: oneFeed(packageA, moves), files: linked}, "app.csproj pins A",
			[]string{"A: p1.csproj and 2 other projects stay at 1.5.0: app.csproj pins A to [1.5.0]"},
			[]string{"A: p1.csproj and 2 other projects stay at 1.5.0: app.csproj pins A to [1.5.0]"}},
		{bulkCase{name: "linked projects that need a package", feeds: oneFeed(linkedNeedsFeed()...), file: "Lib/Lib.csproj", files: map[string]string{"Lib/Lib.csproj": linkedNeedsProject(nil, "Top 1.0.0"),
			"a/a.csproj": linkedNeedsProject([]string{"Lib"}, "Base 1.0.0"), "b/b.csproj": linkedNeedsProject([]string{"Lib"}, "Base 1.0.0")}}, "needs >=2.0.0",
			[]string{"Top: Base 1.0.0 in a.csproj and 1 other project needs >=2.0.0"},
			[]string{"Top: Base 1.0.0 in a.csproj and 1 other project needs >=2.0.0"}},
	} {
		t.Run(tc.name, bubble(func(t *testing.T) {
			said := bothSay(t, tc.bulkCase)
			// The status line and the entry's last line say the last case too.
			lines := slices.DeleteFunc(strings.Split(said["Ctrl+U"], "\n"), func(line string) bool { return strings.Contains(line, "; r restores") })
			saysOnce(t, "Ctrl+U", strings.Join(lines, "\n"), tc.about, tc.tui...)
			saysOnce(t, "update", said["update"], tc.about, tc.cli...)
		}))
	}
}

// A bulk update that moves nothing says why each package stays, grouped as in
// one that moves something.
func TestBulkUpdateThatMovesNothingSaysWhy(t *testing.T) {
	three := func(refs ...string) map[string]string {
		return map[string]string{"p1/p1.csproj": netProject(refs...), "p2/p2.csproj": netProject(refs...), "p3/p3.csproj": netProject(refs...)}
	}
	auto := nugetPackage("Auto", "1.0.0", "2.0.0 Sub=[2.0.0,)")
	linked := map[string]string{"app/app.csproj": linkedNeedsProject([]string{"p1", "p2"}, "A [1.5.0]"), "p1/p1.csproj": linkedNeedsProject(nil, "A 1.5.0"), "p2/p2.csproj": linkedNeedsProject(nil, "A 1.5.0")}
	for _, tc := range []struct {
		bulkCase
		// about is in every line on it, and tui and cli are the lines.
		about    string
		tui, cli []string
	}{
		{bulkCase{name: "a pin keeps what it needs", files: three("Auto", "1.0.0", "Sub", "[1.0.0]"), feeds: oneFeed(auto, nugetPackage("Sub", "1.0.0", "2.0.0"))}, "Update Sub first",
			[]string{"Auto stays in p1.csproj and 2 other projects: Update Sub first: [1.0.0] -> >=2.0.0 (p1.csproj)"},
			[]string{"Auto (nuget) left unchanged in p1.csproj and 2 other projects: Update Sub first: [1.0.0] -> >=2.0.0 (p1.csproj)"}},
		{bulkCase{name: "another package allows nothing newer", files: three("Auto", "1.0.0", "Sub", "1.0.0"),
			feeds: oneFeed(nugetPackage("Auto", "1.0.0 Sub=[1.0.0,2.0.0)"), nugetPackage("Sub", "1.0.0", "2.0.0"))}, "allows Sub",
			[]string{"Sub stays in p1.csproj and 2 other projects: Auto 1.0.0 allows Sub < 2.0.0 only (p1.csproj)"},
			[]string{"Sub (nuget) left unchanged in p1.csproj and 2 other projects: Auto 1.0.0 allows Sub < 2.0.0 only (p1.csproj)"}},
		{bulkCase{name: "a linked project pins it", files: linked, feeds: oneFeed(packageA)}, "app.csproj pins A",
			[]string{"A: p1.csproj and 1 other project stay at 1.5.0: app.csproj pins A to [1.5.0]"},
			[]string{"A: p1.csproj and 1 other project stay at 1.5.0: app.csproj pins A to [1.5.0]"}},
		{bulkCase{name: "a definition with nothing newer in common", files: sharedInOne, answers: noneShared}, "shares its version with",
			[]string{"g:a stays in app: it shares its version with g:b, and no newer version fits both", "g:b stays in app: it shares its version with g:a, and no newer version fits both"},
			[]string{"g:a (maven) left unchanged in app: it shares its version with g:b, and no newer version fits both", "g:b (maven) left unchanged in app: it shares its version with g:a, and no newer version fits both"}},
	} {
		t.Run(tc.name, bubble(func(t *testing.T) {
			said := bothSay(t, tc.bulkCase)
			if !strings.Contains(said["Ctrl+U"], "Nothing shown to update") || !strings.Contains(said["update"], "no outdated packages") {
				t.Errorf("something moves:\n%s\n%s", said["Ctrl+U"], said["update"])
			}
			saysOnce(t, "Ctrl+U", said["Ctrl+U"], tc.about, tc.tui...)
			saysOnce(t, "update", said["update"], tc.about, tc.cli...)
		}))
	}
}

// The log names the first linked projects that stay lower, and how many more.
func TestCtrlUCapsTheLinkedProjectsItNames(t *testing.T) {
	files := map[string]string{"lib/lib.csproj": linkedNeedsProject(nil, "A 1.0.0")}
	for _, name := range []string{"p1", "p2", "p3", "p4", "p5"} {
		files[name+"/"+name+".csproj"] = linkedNeedsProject([]string{"lib"}, "A 1.0.0")
	}
	tc := bulkCase{files: files, feeds: oneFeed(packageA), file: "lib/lib.csproj"}
	tc.serve(t)
	_, said := tc.ctrlUMoves(t)
	saysOnce(t, "Ctrl+U", said, "linked projects stay lower: ", "linked projects stay lower: p1.csproj, p2.csproj, p3.csproj and 2 more\n")
}

// U counts as already newer what stays without a reason it names, here new and
// app. lib, which a linked project stops at a lower version, still moves.
func TestUCountsOnlyWhatStays(t *testing.T) {
	tc := bulkCase{feeds: oneFeed(packageA), files: map[string]string{
		"app/app.csproj": linkedNeedsProject([]string{"lib", "low"}, "A [1.5.0,1.6.0)"),
		"lib/lib.csproj": linkedNeedsProject(nil, "A 1.0.0"), "low/low.csproj": linkedNeedsProject(nil, "A 1.5.0"),
		"new/new.csproj": linkedNeedsProject(nil, "A 2.0.0"), "old/old.csproj": linkedNeedsProject(nil, "A 1.0.0")}}
	tc.serve(t)
	root := tc.write(t)
	g := newGoldenApp(t, root, 240, 40)
	g.selectProject("All Projects")
	g.m.focus = focusPackages
	g.selectPackage("A")
	g.press("U")
	g.settle()
	status := g.m.ctx.StatusLine
	for _, want := range []string{"lib.csproj stops at 1.5.0", "low.csproj stays at 1.5.0", "; 2 already newer;"} {
		if !strings.Contains(status, want) {
			t.Errorf("the status lacks %q: %s", want, status)
		}
	}
}
