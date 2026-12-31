package main

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ui"
	"github.com/nulifyer/guget/internal/ui/text"
)

// The TUI and the CLI are given the same workspace, and should do and say the
// same of it.

// A source that failed for a project outside the update, which shares the
// version, is said by both. The update goes ahead without a question.
func TestBothSayASourceFailedForAProjectSharingTheVersion(t *testing.T) {
	bubble(func(t *testing.T) {
		tc := singleCase{pkg: "a", bulkCase: bulkCase{files: cargoWorkspace, file: "one/Cargo.toml",
			answers: map[string]ecosystem.Assessment{"two a": unanswered(listing("2.0.0", "1.0.0")), "a": listing("2.0.0", "1.0.0")}}}
		tc.serve(t)
		pressed, commanded := tc.pressed(t), tc.commanded(t)
		if want := []string{"one a 2.0.0", "root a 2.0.0", "two a 2.0.0"}; !slices.Equal(pressed.moves, want) || !slices.Equal(commanded.moves, want) || pressed.failed {
			t.Errorf("u moved %q, asked %t; update moved %q; want %q", pressed.moves, pressed.failed, commanded.moves, want)
		}
		if status, _, _ := strings.Cut(pressed.said, "\n"); !strings.HasPrefix(status, "▲") || !strings.Contains(status, "corp.example/ did not answer") && !strings.Contains(status, "corp.example/ failed") {
			t.Errorf("u says %q", status)
		}
		if !commanded.failed || !strings.Contains(commanded.said, "metadata for a may be incomplete: connection refused") {
			t.Errorf("update says %q", commanded.said)
		}
	})(t)
}

// Projects whose sources share no version each get their own newest one.
func TestSingleUpdatesOfProjectsWhoseSourcesShareNoVersion(t *testing.T) {
	apart := map[string]ecosystem.Assessment{"one a": listing("2.0.0", "1.0.0"), "two a": listing("1.6.0", "1.5.0")}
	files := cratesOf("1.0.0", "1.5.0")
	moves := []string{"one a 2.0.0", "two a 1.6.0"}
	testSingleCases(t, []singleCase{
		{pkg: "a", all: true, bulkCase: bulkCase{name: "U", files: files, answers: apart, moves: moves}},
		{pkg: "a", bulkCase: bulkCase{name: "u on All Projects", files: files, answers: apart, moves: moves}},
		{pkg: "a", all: true, bulkCase: bulkCase{name: "U from one project", files: files, answers: apart, file: "one/Cargo.toml", moves: moves}},
		{pkg: "a", bulkCase: bulkCase{name: "nothing newer", files: cratesOf("2.0.0", "1.6.0"), answers: apart}},
		{pkg: "a", pinned: true, bulkCase: bulkCase{name: "one pinned", files: cratesOf("=1.0.0", "1.5.0"), answers: apart, moves: []string{"one a =2.0.0", "two a 1.6.0"}}},
	}, nil)
}

// u says whose sources keep a central version, as U and update PACKAGE do.
func TestUSaysWhoseSourcesKeepACentralVersion(t *testing.T) {
	files := map[string]string{"one/NuGet.Config": nugetConfig, "two/NuGet.Config": strings.ReplaceAll(nugetConfig, "FEED:feed", "FEED:old"),
		"NuGet.Config": "<configuration/>", "Directory.Packages.props": strings.Replace(nugetCentral, "1.0.0", "1.5.0", 1),
		"one/one.csproj": shapeProject(shapeCentralReference), "two/two.csproj": shapeProject(shapeCentralReference)}
	const why = "A stays in one.csproj, not 2.0.0: it shares its version with two.csproj"
	testSingleCases(t, []singleCase{
		{pkg: "A", says: why, bulkCase: bulkCase{name: "one project", files: files, file: "one/one.csproj"}},
		{pkg: "A", says: why, bulkCase: bulkCase{name: "All Projects", files: files}},
	}, (*singleCase).serveNuGet)
}

// The detail panel says what u says of a package with nothing to write, and
// the row has the marker for it.
func TestRowAndPanelSayWhatUSaysWhenNothingIsWritten(t *testing.T) {
	central := map[string]string{"one/NuGet.Config": nugetConfig, "two/NuGet.Config": strings.ReplaceAll(nugetConfig, "FEED:feed", "FEED:old"),
		"NuGet.Config": "<configuration/>", "Directory.Packages.props": strings.Replace(nugetCentral, "1.0.0", "1.5.0", 1),
		"one/one.csproj": shapeProject(shapeCentralReference), "two/two.csproj": shapeProject(shapeCentralReference)}
	apart := func(one ecosystem.Assessment) map[string]ecosystem.Assessment {
		return map[string]ecosystem.Assessment{"one a": one, "two a": listing("1.6.0", "1.5.0")}
	}
	all := func(a ecosystem.Assessment) map[string]ecosystem.Assessment {
		return map[string]ecosystem.Assessment{"a": a}
	}
	unlisted := listing("2.0.0", "1.0.0")
	for i := range unlisted.Versions {
		unlisted.Versions[i].Unlisted = true
	}
	inherited := map[string]string{"Cargo.toml": "[workspace]\nmembers = [\"one\", \"two\"]\n\n[workspace.dependencies]\na = \"1.0.0\"\n",
		"one/Cargo.toml": crate("one", "a = { workspace = true }"), "two/Cargo.toml": crate("two", "a = { workspace = true }")}
	const kept, current = "stays in one.csproj, not 2.0.0: it shares its version with two.csproj", "up to date"
	const keptIn = "stays in one, not 2.0.0: it shares its version with two"
	const noVersion, gone = "no source lists a version", "a 9.0.0 is not listed by any source"
	for _, tc := range []struct {
		bulkCase
		row, available string
		panel, u, cli  string // cli is "" when update PACKAGE says only that nothing changes
		code           ExitCode
	}{
		{bulkCase{name: "central version, the project it is kept in", files: central, file: "one/one.csproj"}, "⇑", "(2.0.0)", kept, kept, kept, ExitSuccess},
		{bulkCase{name: "central version, All Projects", files: central}, "⇑", "(2.0.0)", kept, kept, kept, ExitSuccess},
		{bulkCase{name: "central version, the project whose sources lack the newer one", files: central, file: "two/two.csproj"}, "✓", "1.5.0", current, current, "", ExitSuccess},
		{bulkCase{name: "inherited version of another ecosystem", files: inherited, answers: map[string]ecosystem.Assessment{"a": listing("2.0.0", "1.0.0"), "two a": listing("1.0.0")}},
			"⇑", "(2.0.0)", keptIn, keptIn, keptIn, ExitRefused},
		{bulkCase{name: "inherited version, sources that share none", files: inherited, answers: map[string]ecosystem.Assessment{"a": listing("2.0.0", "1.0.0"), "two a": listing("1.6.0", "1.5.0")}},
			"⇑", "- (2.0.0)", keptIn, keptIn, keptIn, ExitRefused},
		{bulkCase{name: "sources that share no version", files: cratesOf("2.0.0", "1.6.0"), answers: apart(listing("2.0.0", "1.0.0"))}, "✓", "2.0.0", current, current, "", ExitSuccess},
		{bulkCase{name: "no version listed", files: cratesOf("1.0.0"), answers: all(listing())}, "?", "-", "? " + noVersion, noVersion + " of a", "warning: " + noVersion + " of a", ExitSuccess},
		{bulkCase{name: "no version listed for any project", files: cratesOf("1.0.0", "1.6.0"), answers: all(listing())}, "?", "-", "? " + noVersion, noVersion + " of a", "warning: " + noVersion + " of a", ExitSuccess},
		{bulkCase{name: "no version listed for one project", files: cratesOf("1.0.0", "1.6.0"), answers: apart(listing())}, "?", "1.6.0", "? one: " + noVersion, "one: " + noVersion + " of a", "one: " + noVersion + " of a", ExitSuccess},
		{bulkCase{name: "only unlisted versions", files: cratesOf("1.0.0"), answers: all(unlisted)}, "?", "-", "? only unlisted versions", "a has only unlisted versions", "a has only unlisted versions", ExitSuccess},
		{bulkCase{name: "unlisted version", files: cratesOf("9.0.0"), answers: all(listing("2.0.0", "1.0.0"))}, "?", "-", "? 9.0.0 not listed", gone + "; v picks a version", gone, ExitSuccess},
		{bulkCase{name: "unlisted version, sources that share none", files: cratesOf("9.0.0", "1.6.0"), answers: apart(listing("2.0.0", "1.0.0"))}, "?", "1.6.0", "? 9.0.0 not listed", gone + "; v picks a version", gone, ExitSuccess},
		{bulkCase{name: "version only its own project's sources list", files: cratesOf("1.0.0", "2.0.0"), answers: map[string]ecosystem.Assessment{"one a": listing("1.0.0"), "two a": listing("2.0.0", "1.0.0")}},
			"✓", "2.0.0", current, current, "", ExitSuccess},
		{bulkCase{name: "held, sources that share none", files: cratesOf("~1.0.0", "1.6.0"), answers: apart(listing("2.0.0", "1.0.0"))}, "⇑", "1.6.0 (2.0.0)", "v 2.0.0 major past pin",
			"one: nothing newer within ~1.0.0; v there can update a to 2.0.0", "one: nothing newer within ~1.0.0; --include-pinned --version 2.0.0 updates a anyway", ExitSuccess},
		{bulkCase{name: "held, no version listed for the other", files: cratesOf("1.0.0", "~1.5.0"), answers: map[string]ecosystem.Assessment{"one a": listing(), "two a": listing("2.0.0", "1.5.0")}}, "⇑", "1.5.0 (2.0.0)", "? one: " + noVersion,
			"two: nothing newer within ~1.5.0; v there can update a to 2.0.0", "one: " + noVersion + " of a", ExitSuccess},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pkg := "a"
			if tc.files["Directory.Packages.props"] != "" {
				pkg = "A"
				single := singleCase{bulkCase: tc.bulkCase}
				single.serveNuGet(t)
				tc.bulkCase = single.bulkCase
			} else {
				tc.serve(t)
			}
			root := tc.write(t)
			args := []string{"update", pkg, "--project", root}
			g := newGoldenApp(t, root, 200, 40)
			if tc.file == "" {
				g.selectProject("All Projects")
			} else {
				manifest := filepath.Join(root, filepath.FromSlash(tc.file))
				args = append(args, "--file", manifest)
				selectProjectFile(t, g.m, manifest)
			}
			g.m.focus = focusPackages
			g.selectPackage(pkg)
			g.handle(ui.ResizeEvent{Width: 200, Height: 40}) // the selection above is no event
			g.settle()
			row := selectedRow(g.m)
			if got := availableText(&row.eco.Row); row.statusIcon() != tc.row || got != tc.available {
				t.Errorf("the row shows %s %s, want %s %s", row.statusIcon(), got, tc.row, tc.available)
			}
			panel := strings.Join(strings.Fields(text.Strip(g.m.renderEcoDetail(row))), " ")
			if !strings.Contains(panel, tc.panel) || strings.Contains(panel, current) != (tc.panel == current) {
				t.Errorf("the panel says %q, want %q", panel, tc.panel)
			}
			g.press("u")
			g.settle()
			if said := g.m.ctx.StatusLine; !strings.Contains(said, tc.u) || strings.Contains(said, current) != (tc.u == current) {
				t.Errorf("u says %q, want %q", said, tc.u)
			}
			code, _, said := runHermetic(t, args...)
			if code != tc.code || !strings.Contains(said, tc.cli) || tc.cli == "" && !strings.Contains(said, "no changes needed") {
				t.Errorf("update exits %d and says %q, want %d and %q", code, said, tc.code, tc.cli)
			}
		})
	}
}

// A row nothing can edit shows its newer version as one no key writes.
func TestAReadOnlyRowShowsThatItStays(t *testing.T) {
	bubble(func(t *testing.T) {
		tc := bulkCase{files: cratesOf("1.0.0", "1.0.0"), readOnly: []string{"one a"}, answers: map[string]ecosystem.Assessment{"a": listing("2.0.0", "1.0.0")}}
		tc.serve(t)
		root := tc.write(t)
		g := newGoldenApp(t, root, 200, 40)
		for _, c := range []struct {
			file, marker, available string
			ro                      bool
		}{{"one/Cargo.toml", "⇑", "(2.0.0)", true}, {"two/Cargo.toml", "↑", "2.0.0", false}, {"", "↑", "2.0.0", false}} {
			if c.file == "" {
				g.selectProject("All Projects")
			} else {
				selectProjectFile(t, g.m, filepath.Join(root, filepath.FromSlash(c.file)))
			}
			g.m.focus = focusPackages
			g.selectPackage("a")
			g.settle()
			row := selectedRow(g.m)
			_, tag := requestedText(&row.eco.Row)
			if got := availableText(&row.eco.Row); got != c.available || row.statusIcon() != c.marker || (tag == "ro") != c.ro {
				t.Errorf("%q: %s %s %s, want %s %s", c.file, row.statusIcon(), got, tag, c.marker, c.available)
			}
			target, stable := availableParts(&row.eco.Row)
			if shown := strings.TrimSpace(text.Strip(target + " " + stable)); shown != c.available {
				t.Errorf("%q shows %q, want %q", c.file, shown, c.available)
			}
		}
		_, stdout, _ := runHermetic(t, "update", "--dry-run", "--project", root)
		if !strings.Contains(stdout, "two") {
			t.Errorf("update: %s", stdout)
		}
	})(t)
}

// What Ctrl+U counts as skipped has a true label, for each reason update
// warns of.
func TestSkippedCountsNameLimitsAndMissingDependencies(t *testing.T) {
	for _, c := range []struct {
		tc            bulkCase
		skipped, says string
	}{
		{bulkCase{name: "a limit", files: hostInWeb, npm: peerDocs{"host": {{"1.0.0", ""}, {"2.0.0", ""}}, "plugin": hostCapped["plugin"]}},
			"1 capped by another package", "allows host ^1.0.0 only"},
		{bulkCase{name: "a dependency's upper limit", files: map[string]string{"one/one.csproj": netProject("Sub", "1.0.0", "Auto", "1.0.0")},
			feeds: oneFeed(nugetPackage("Sub", "1.0.0", "2.0.0"), nugetPackage("Auto", "1.0.0 Sub=[1.0.0,2.0.0)"))},
			"1 capped by another package", "Auto 1.0.0 allows Sub < 2.0.0 only"},
		{bulkCase{name: "a dependency no source has", files: map[string]string{"one/one.csproj": netProject("X", "1.0.0")},
			feeds: oneFeed(nugetPackage("X", "1.0.0", "2.0.0 Gone=[1.0.0,)"))},
			"1 needs a dependency no source has", "Gone"},
	} {
		t.Run(c.tc.name, func(t *testing.T) {
			c.tc.serve(t)
			moves, said := c.tc.ctrlUMoves(t)
			if status, _, _ := strings.Cut(said, "\n"); len(moves) > 0 || !strings.HasSuffix(status, "skipped: "+c.skipped) {
				t.Errorf("ctrl+u moved %q and says %q, want %q", moves, status, c.skipped)
			}
			if moves, said := c.tc.updateMoves(t); len(moves) > 0 || !strings.Contains(said, c.says) {
				t.Errorf("update moved %q and says %q, want %q", moves, said, c.says)
			}
		})
	}
}

// / from All Projects checks the version in every project chosen, as add does.
func TestAddFromAllProjectsChecksEveryTarget(t *testing.T) {
	files := map[string]string{"one/one.csproj": netProject("Y", "3.0.0"), "two/two.csproj": netProject("Y", "2.1.0"), "zed/zed.csproj": netProject("Y", "1.0.0")}
	const wrote = "one: X 2.0.0, Y 3.0.0 | two: X 2.0.0, Y 2.1.0 | zed: X 2.0.0, Y 1.0.0"
	for _, path := range []string{"/", "add"} {
		root := linkedCLIRoot(t, files, downgradeFeed)
		said := ""
		if path == "/" {
			said = addsTo(t, root, "X", "2.0.0", "PackageReference")
		} else {
			args := []string{"add", "X", "--version", "2.0.0", "--project", root}
			for _, name := range []string{"one", "two", "zed"} {
				args = append(args, "--file", filepath.Join(root, name, name+".csproj"))
			}
			_, _, said = runHermetic(t, args...)
		}
		if got := writtenVersions(t, root, files); got != wrote {
			t.Errorf("%s wrote %s", path, got)
		}
		for _, why := range []string{"declared as 2.1.0 (two.csproj)", "declared as 1.0.0 (zed.csproj)"} {
			if !strings.Contains(strings.Join(strings.Fields(said), " "), "X 2.0.0: it needs Y >=3.0.0, "+why) {
				t.Errorf("%s does not say %q:\n%s", path, why, said)
			}
		}
	}
}

// A POM takes no package whose name has no group, nor a Go module one with no
// host: neither is offered for npm's.
func TestAddOffersNoProjectThatCannotTakeTheName(t *testing.T) {
	bubble(func(t *testing.T) {
		serveAdds(t, nil, ecosystem.PackageInfo{Name: "zod", Versions: []ecosystem.PublishedVersion{{Version: "1.0.0"}}})
		write := func(dirs ...string) string {
			root := t.TempDir()
			mustWriteFile(t, filepath.Join(root, "pom.xml"), pom(""))
			mustWriteFile(t, filepath.Join(root, "srv", "go.mod"), "module example.com/srv\n\ngo 1.21\n")
			for _, dir := range dirs {
				mustWriteFile(t, filepath.Join(root, dir, "package.json"), "{\n  \"name\": \""+dir+"\",\n  \"dependencies\": {\n    \"other\": \"1.0.0\"\n  }\n}\n")
			}
			return root
		}
		root := write("web")
		if code, _, stderr := runHermetic(t, "add", "zod", "--project", root); code != ExitSuccess || manifestsWith(t, root, "zod", "web") != "web" {
			t.Errorf("one npm project: code %d: %s", code, stderr)
		}
		root = write("api", "web")
		if code, _, stderr := runHermetic(t, "add", "zod", "--project", root); code != ExitRefused || strings.Contains(stderr, "pom.xml") || strings.Contains(stderr, "go.mod") || !strings.Contains(stderr, "api/package.json, web/package.json") {
			t.Errorf("two npm projects: code %d: %s", code, stderr)
		}
		if code, _, stderr := runHermetic(t, "add", "zod", "--ecosystem", "maven", "--project", root); code == ExitSuccess || strings.Contains(stderr, "no project here") {
			t.Errorf("--ecosystem maven: code %d: %s", code, stderr)
		}
		g := resultToAdd(t, root, "", "zod", "")
		var offered []string
		for _, item := range g.m.ecoChoice.items {
			offered = append(offered, filepath.ToSlash(item.note))
		}
		if want := []string{"api/package.json", "web/package.json"}; !g.m.ecoChoice.multi || !slices.Equal(offered, want) {
			t.Errorf("/ offers %q, want %q", offered, want)
		}
	})(t)
}

// The reminder of what waits for a restore counts the projects lockfilesBehind
// lists for the same edit, until their restore ends.
func TestPendingRestoreNoteCountsEveryEcosystem(t *testing.T) {
	bubble(func(t *testing.T) {
		tc := bulkCase{files: map[string]string{"api/package.json": packageJSON("api", `"dependencies":{"a":"^1.0.0"}`), "web/package.json": packageJSON("web", `"dependencies":{"a":"^1.0.0"}`)},
			npm: peerDocs{"a": {{"1.0.0", ""}, {"2.0.0", ""}}}}
		tc.serve(t)
		root := tc.write(t)
		_, stdout, _ := runHermetic(t, "update", "a", "--dry-run", "--project", root, "--format", "json")
		if behind := decodePlan(t, stdout).LockfilesBehind; len(behind) != 2 {
			t.Fatalf("update leaves %+v", behind)
		}
		g := newGoldenApp(t, root, 200, 40)
		api, web := filepath.Join(root, "api", "package.json"), filepath.Join(root, "web", "package.json")
		selectProjectFile(t, g.m, api)
		g.m.focus = focusPackages
		g.selectPackage("a")
		note := func(want string) {
			t.Helper()
			if got := text.Strip(g.m.pendingRestoreNote()); got != want {
				t.Errorf("the note is %q, want %q", got, want)
			}
		}
		note("")
		g.press("u")
		g.settle()
		note("1 edited file not restored · r")
		selectProjectFile(t, g.m, web)
		note("1 edited file not restored · R")
		g.m.focus = focusPackages
		g.selectPackage("a")
		g.press("u")
		g.settle()
		note("2 edited files not restored · R")
		g.handle(lockfilesRefreshedMsg{runs: 1, done: 1, restores: 1, updated: []string{api}})
		note("1 edited file not restored · r")
		g.handle(lockfilesRefreshedMsg{runs: 1, failed: 1, failedManifests: []string{web}})
		note("1 edited file not restored · r")
		g.handle(lockfilesRefreshedMsg{runs: 1, done: 1, restores: 1, updated: []string{web}})
		note("")
	})(t)
}

// A lockfile left to the restore counts beside the edited file, as
// lockfilesBehind names it, and a restore of the project ends both.
func TestPendingRestoreNoteCountsALockfileOutsideNuGet(t *testing.T) {
	bubble(func(t *testing.T) {
		tc := bulkCase{files: map[string]string{"api/package.json": packageJSON("api", `"dependencies":{"a":"^1.0.0"}`), "api/bun.lockb": "binary"},
			npm: peerDocs{"a": {{"1.0.0", ""}, {"2.0.0", ""}}}}
		tc.serve(t)
		root := tc.write(t)
		_, stdout, _ := runHermetic(t, "update", "a", "--dry-run", "--project", root, "--format", "json")
		if behind := decodePlan(t, stdout).LockfilesBehind; len(behind) != 1 || filepath.Base(behind[0].Lockfile) != "bun.lockb" {
			t.Fatalf("update leaves %+v", behind)
		}
		g := newGoldenApp(t, root, 200, 40)
		g.selectProject("All Projects")
		g.m.focus = focusPackages
		g.run(afterSettle(g.m, g.m.HandleEvent(ctrl('u'))))
		g.settle()
		g.handle(ui.KeyPress(ui.Key{Code: 'y'}))
		g.pumpUntil("the run", hangLimit, func() bool { return g.m.shown == nil })
		if got := text.Strip(g.m.pendingRestoreNote()); got != "1 edited file not restored, 1 lockfile behind · r" {
			t.Errorf("the note is %q", got)
		}
		g.handle(lockfilesRefreshedMsg{runs: 1, done: 1, restores: 1, updated: []string{filepath.Join(root, "api", "package.json")}})
		if got := g.m.pendingRestoreNote(); got != "" {
			t.Errorf("after the restore the note is %q", got)
		}
	})(t)
}
