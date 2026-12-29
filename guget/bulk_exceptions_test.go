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
			if code, got, stderr := run("update", tc.alone, "--file", filepath.FromSlash(file), "--include-pinned"); code != ExitRefused || len(got) > 0 || !strings.Contains(stderr, "a range Guget cannot rewrite") {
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
	} {
		t.Run(tc.name, func(t *testing.T) {
			for by, said := range bothSay(t, tc.bulkCase) {
				saysOnce(t, by, said, about, tc.want...)
			}
		})
	}
}
