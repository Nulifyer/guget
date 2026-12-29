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
