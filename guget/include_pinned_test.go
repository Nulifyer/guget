package main

import (
	"slices"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	ui "github.com/nulifyer/guget/internal/ui"
	text "github.com/nulifyer/guget/internal/ui/text"
)

// --include-pinned moves every pin and hold in scope past itself in its own
// form, the same with a package named and without one.

var pinnedForms = []singleCase{
	{pkg: "a", bulkCase: bulkCase{name: "npm tilde, x-range, peer and caret", files: map[string]string{
		"one/package.json": packageJSON("one", `"dependencies":{"a":"~1.0.0"}`), "two/package.json": packageJSON("two", `"dependencies":{"a":"1.x"}`),
		"three/package.json": packageJSON("three", `"dependencies":{"a":"^1.0.0"},"peerDependencies":{"a":"~1.0.0"}`)},
		npm: peerVersions, moves: []string{"one a ~2.0.0", "three a ^2.0.0", "three a ~2.0.0", "two a 2.x"}}},
	{pkg: "a", bulkCase: bulkCase{name: "Cargo pin, tilde and a bounded range", files: map[string]string{
		"one/Cargo.toml": crate("one", `a = "=1.0.0"`), "two/Cargo.toml": crate("two", `a = "~1.0.0"`), "three/Cargo.toml": crate("three", `a = ">=1.0.0, <1.1.0"`)},
		answers: insideTilde, moves: []string{"one a =2.0.0", "two a ~2.0.0"}}},
	{pkg: "a", bulkCase: bulkCase{name: "Python compatible release and a locked wildcard", files: map[string]string{
		"one/requirements.txt": "a~=1.0.0\n",
		"two/pyproject.toml":   "[project]\nname = \"two\"\nversion = \"1\"\nrequires-python = \">=3.10\"\ndependencies = [\"a==1.0.*\"]\n",
		"two/uv.lock": "version = 1\nrevision = 3\nrequires-python = \">=3.10\"\n\n[[package]]\nname = \"a\"\nversion = \"1.0.4\"\nsource = { registry = \"https://pypi.org/simple\" }\n\n" +
			"[[package]]\nname = \"two\"\nversion = \"1\"\nsource = { virtual = \".\" }\ndependencies = [{ name = \"a\" }]\n\n[package.metadata]\nrequires-dist = [{ name = \"a\", specifier = \"==1.0.*\" }]\n"},
		answers: insideTilde, moves: []string{"one a ~=2.0.0", "two a ==2.0.*"}}},
	{pkg: "g:a", bulkCase: bulkCase{name: "Gradle prefix beside a version", files: map[string]string{
		"one/build.gradle": "plugins { id 'java' }\ndependencies { implementation 'g:a:1.0.+' }\n", "two/build.gradle": "plugins { id 'java' }\ndependencies { implementation 'g:a:1.0.0' }\n"},
		answers: map[string]ecosystem.Assessment{"g:a": insideTilde["a"]}, moves: []string{"one g:a 2.0.+", "two g:a 2.0.0"}}},
	{pkg: "A", bulkCase: bulkCase{name: "NuGet float and pin beside a version", feeds: oneFeed(nugetPackage("A", "1.0.0", "1.0.5", "2.1.0")), files: map[string]string{
		"one/one.csproj": netProject("A", "1.0.*"), "two/two.csproj": netProject("A", "[1.0.0]"), "three/three.csproj": netProject("A", "1.0.0")},
		moves: []string{"one.csproj A 2.1.*", "three.csproj A 2.1.0", "two.csproj A [2.1.0]"}}},
	{pkg: "host", bulkCase: bulkCase{name: "a hold another package caps", npm: hostCapped, files: map[string]string{
		"web/package.json": packageJSON("web", `"dependencies":{"host":"~1.0.0","plugin":"^1.0.0"}`)},
		moves: []string{"web host ~1.5.0"}}},
}

func TestIncludePinnedIsTheSameForOneAndForAll(t *testing.T) {
	for _, tc := range pinnedForms {
		t.Run(tc.name, func(t *testing.T) {
			tc.serve(t)
			for _, args := range [][]string{{"update"}, {"update", tc.pkg}} {
				root := tc.write(t)
				before := declaredIn(t, root)
				code, _, stderr := runHermetic(t, append(args, "--include-pinned", "--project", root)...)
				if got := movedIn(t, root, before, nil); code != ExitSuccess || !slices.Equal(got, tc.moves) {
					t.Errorf("%v: exit %d, moved %q, want %q\n%s", args, code, got, tc.moves, stderr)
				}
			}
		})
	}
}

// The question about a pin lists the held ranges beside it, one line each, and
// yes moves them all, as the flag does.
func TestPinQuestionListsEveryHold(t *testing.T) {
	tc := bulkCase{answers: insideTilde, files: map[string]string{"one/Cargo.toml": crate("one", `a = "=1.0.0"`), "two/Cargo.toml": crate("two", `a = "~1.0.0"`)}}
	want := []string{"one a =2.0.0", "two a ~2.0.0"}
	tc.serve(t)
	root := tc.write(t)
	before := declaredIn(t, root)
	g := newGoldenAppWith(t, root, 120, 40, nil, BuiltFlags{NoUpdateCheck: true, NoMouse: true})
	g.selectProject("All Projects")
	g.m.focus = focusPackages
	g.selectPackage("a")
	g.press("U")
	if !g.m.confirmUpdate.active || len(g.m.confirmUpdate.pins) != 2 {
		t.Fatalf("U asks about %+v: %q", g.m.confirmUpdate.pins, g.m.ctx.StatusLine)
	}
	if box := text.Strip(g.m.confirmUpdate.Render()); !strings.Contains(box, "=1.0.0") || !strings.Contains(box, "~1.0.0") {
		t.Errorf("question:\n%s", box)
	}
	g.handle(ui.KeyPress(ui.Key{Code: 'y', Text: "y"}))
	g.settle()
	if got := movedIn(t, root, before, nil); !slices.Equal(got, want) {
		t.Errorf("yes moved %q, want %q: %s", got, want, g.m.ctx.StatusLine)
	}

	root = tc.write(t)
	code, stdout, _ := runHermetic(t, "update", "a", "--project", root, "--format", "json")
	if got := neededText(decodePlan(t, stdout).AlsoUpdates); code != ExitRefused || got != "a 1.0.0 > 2.0.0 pinned, a 1.0.0 > 2.0.0 pinned" {
		t.Errorf("update a: exit %d, asks about %s", code, got)
	}
	code, _, stderr := runCLIWith(t, answerOnTerminal(t, "y\n"), "update", "a", "--project", root)
	if got := movedIn(t, root, before, nil); code != ExitSuccess || !slices.Equal(got, want) || !strings.Contains(stderr, "Move these 2 pins?") {
		t.Errorf("y: exit %d, moved %q\n%s", code, got, stderr)
	}
}
