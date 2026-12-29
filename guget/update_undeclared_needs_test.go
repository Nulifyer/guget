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
		t.Run(tc.name, bubble(func(t *testing.T) {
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
		}))
	}
}

// A read that fails for one package leaves the others checked: D, lowered from
// 2.0.0 by what E needs, is not written at 1.5.0 before what that needs in turn
// is read. F goes ahead without what could not be read, which is said.
func TestAFailedReadStillChecksALoweredVersion(t *testing.T) {
	broken := goldenFeedPackage{id: "Bad", fail: "broken"}
	needsA := func(id string) goldenFeedPackage { return nugetPackage(id, "1.0.0 A=[9.0.0,)") }
	feed := func(d ...string) map[string][]goldenFeedPackage {
		return oneFeed(nugetPackage("A", "1.0.0"), broken, needsA("E"), needsA("Mid"), nugetPackage("F", "1.0.0", "2.0.0 Bad=[1.0.0,)"), nugetPackage("D", d...))
	}
	for _, tc := range []struct {
		bulkCase
		single bool
	}{
		{bulkCase{name: "another package's read fails", feeds: feed("1.0.0", "1.5.0 Mid=[1.0.0,)", "2.0.0 E=[1.0.0,)"),
			files: map[string]string{"one/one.csproj": netProject("A", "1.0.0", "D", "1.0.0", "F", "1.0.0")}, moves: []string{"one.csproj F 2.0.0"}}, false},
		{bulkCase{name: "its own read fails in part", file: "one/one.csproj", feeds: feed("1.0.0", "1.5.0 Mid=[1.0.0,)", "2.0.0 E=[1.0.0,) Bad=[1.0.0,)"),
			files: map[string]string{"one/one.csproj": netProject("A", "1.0.0", "D", "1.0.0")}}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.serve(t)
			var pressed, commanded, said string
			if tc.single {
				root := tc.write(t)
				before := declaredIn(t, root)
				_, g := tc.pressedInOne(t, root, "D")
				pressed = strings.Join(movedIn(t, root, before, nil), ", ")
				if status := g.m.ctx.StatusLine; !strings.Contains(status, "Update A first") {
					t.Errorf("u says %q", status)
				}
				root = tc.write(t)
				_, _, said = runHermetic(t, "update", "D", "--project", root, "--file", filepath.Join(root, "one", "one.csproj"))
				commanded = strings.Join(movedIn(t, root, before, nil), ", ")
			} else {
				keyed, status := tc.ctrlUMoves(t)
				if !strings.Contains(status, "needs not checked: Bad") {
					t.Errorf("Ctrl+U does not say what was not read:\n%s", status)
				}
				var moves []string
				moves, said = tc.updateMoves(t)
				pressed, commanded = strings.Join(keyed, ", "), strings.Join(moves, ", ")
			}
			if want := strings.Join(tc.moves, ", "); pressed != want || commanded != want {
				t.Errorf("the key moves %q, the command %q, want %q", pressed, commanded, want)
			}
			if want := map[bool]string{true: "Update A first", false: "could not read Bad"}[tc.single]; strings.Count(said, want) != 1 {
				t.Errorf("the command does not say %q once:\n%s", want, said)
			}
		})
	}
}
