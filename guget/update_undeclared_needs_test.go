package main

import (
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// unmetNeedFeed is listNuGetFeed, where D 2.0.0 needs E, which needs an A no
// source has. Nothing is in the way of G. H 1.5.0 needs E too, and L keeps
// what shares its version at 1.5.0.
var unmetNeedFeed = func() []goldenFeedPackage {
	at := func(version string, deps ...string) goldenFeedVersion {
		v := goldenFeedVersion{version: version, frameworks: []string{"netstandard2.0"}, deps: map[string]string{}}
		for _, dep := range deps {
			v.deps[dep] = "[1.0.0, )"
		}
		return v
	}
	return append(slices.Clone(listNuGetFeed),
		goldenFeedPackage{id: "G", versions: []goldenFeedVersion{at("1.0.0"), at("2.0.0")}},
		goldenFeedPackage{id: "H", versions: []goldenFeedVersion{at("1.0.0"), at("1.5.0", "E"), at("2.0.0")}},
		goldenFeedPackage{id: "L", versions: []goldenFeedVersion{at("1.0.0"), at("1.5.0")}})
}()

// unmetNeedCases are workspaces in which the version stays would get cannot be
// restored.
var unmetNeedCases = []struct {
	stays string
	bulkCase
}{
	{"D", bulkCase{name: "the needed package moves in the same run",
		files: map[string]string{"one/one.csproj": netProject("D", "1.0.0", "A", "1.0.0", "G", "1.0.0")},
		moves: []string{"one.csproj A 2.0.0", "one.csproj G 2.0.0"}}},
	{"D", bulkCase{name: "the needed package is at its newest version",
		files: map[string]string{"one/one.csproj": netProject("D", "1.0.0", "A", "2.0.0", "G", "1.0.0")},
		moves: []string{"one.csproj G 2.0.0"}}},
	{"D", bulkCase{name: "every other package is at its newest version",
		files: map[string]string{"one/one.csproj": netProject("D", "1.0.0", "A", "2.0.0")}}},
	{"D", bulkCase{name: "the needed package is a linked project's",
		files: map[string]string{"lib/lib.csproj": netProject("D", "1.0.0"),
			"app/app.csproj": shapeProject(`<ItemGroup><ProjectReference Include="../lib/lib.csproj"/><PackageReference Include="A" Version="1.0.0"/><PackageReference Include="G" Version="1.0.0"/></ItemGroup>`)},
		moves: []string{"app.csproj A 2.0.0", "app.csproj G 2.0.0"}}},
	{"H", bulkCase{name: "a package on its property lowers it to a version with the need",
		files: map[string]string{"Directory.Build.props": vProperty,
			"one/one.csproj": netProject("H", "$(V)", "L", "$(V)", "A", "1.0.0", "G", "1.0.0")},
		moves: []string{"one.csproj A 2.0.0", "one.csproj G 2.0.0"}}},
	{"A", bulkCase{name: "a package on its property in a project outside the run", file: "one/one.csproj",
		files: map[string]string{"Directory.Build.props": vProperty,
			"one/one.csproj": netProject("A", "$(V)", "G", "1.0.0"),
			"two/two.csproj": netProject("D", "$(V)", "A", "2.0.0")},
		moves: []string{"one.csproj G 2.0.0"}}},
}

const vProperty = `<Project><PropertyGroup><V>1.0.0</V></PropertyGroup></Project>`

// A bulk update leaves a package whose newer version needs, through one
// nothing declares, a version no source has, as update PACKAGE does. The rest
// moves, and a second run changes nothing.
func TestBulkUpdatesLeaveWhatCannotRestore(t *testing.T) {
	for _, tc := range unmetNeedCases {
		t.Run(tc.name, func(t *testing.T) {
			tc.feeds = map[string][]goldenFeedPackage{"feed": unmetNeedFeed}
			tc.serve(t)
			keyed, said := tc.ctrlUMoves(t)
			if !slices.Equal(keyed, tc.moves) {
				t.Errorf("Ctrl+U moves %q, want %q\n%s", keyed, tc.moves, said)
			}
			commanded, warned := tc.updateMoves(t)
			if !slices.Equal(commanded, tc.moves) {
				t.Errorf("update moves %q, want %q\n%s", commanded, tc.moves, warned)
			}
			for by, text := range map[string]string{"Ctrl+U": said, "update": warned} {
				if by == "Ctrl+U" && len(tc.moves) == 0 {
					continue // it counts what it skips
				}
				if !strings.Contains(text, "A") || !strings.Contains(text, "9.0.0") {
					t.Errorf("%s does not say what D needs: %s", by, text)
				}
			}
			root := tc.write(t)
			scope := []string{"--all"}
			if tc.file != "" {
				scope = []string{"--file", filepath.Join(root, filepath.FromSlash(tc.file))}
			}
			if code, _, stderr := runHermetic(t, append([]string{"update", tc.stays, "--project", root}, scope...)...); code != ExitRefused || !strings.Contains(stderr, "9.0.0") {
				t.Errorf("update %s: exit %d: %s", tc.stays, code, stderr)
			}

			// The second run starts from what the first one wrote.
			if code, _, stderr := runHermetic(t, append([]string{"update", "--project", root}, scope...)...); code != ExitSuccess {
				t.Fatalf("exit %d: %s", code, stderr)
			}
			again := tc.bulkCase
			again.files, again.feeds = maps.Clone(tc.files), nil
			for name := range tc.files {
				again.files[name] = readFile(t, filepath.Join(root, filepath.FromSlash(name)))
			}
			if moves, _ := again.ctrlUMoves(t); len(moves) > 0 {
				t.Errorf("a second Ctrl+U moves %q", moves)
			}
			if moves, _ := again.updateMoves(t); len(moves) > 0 {
				t.Errorf("a second update moves %q", moves)
			}
		})
	}
}
