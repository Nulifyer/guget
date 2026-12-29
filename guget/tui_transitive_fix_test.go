package main

import (
	"io/fs"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/remediation"
	ui "github.com/nulifyer/guget/internal/ui"
	text "github.com/nulifyer/guget/internal/ui/text"
)

// treeFiles are the files under root, by path.
func treeFiles(t *testing.T, root string) map[string]string {
	t.Helper()
	files := map[string]string{}
	if err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			files[path] = readText(t, path)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return files
}

// changedFiles are the files of after that before lacks or has otherwise,
// and those only before has, as "".
func changedFiles(before, after map[string]string) map[string]string {
	out := map[string]string{}
	for path, data := range after {
		if old, ok := before[path]; !ok || old != data {
			out[path] = data
		}
	}
	for path := range before {
		if _, ok := after[path]; !ok {
			out[path] = ""
		}
	}
	return out
}

// putBack makes root hold files again.
func putBack(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for path := range changedFiles(files, treeFiles(t, root)) {
		if data, ok := files[path]; ok {
			mustWriteFile(t, path, data)
		} else if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
}

// openFixGraph opens T on project ("All Projects" for every one) with the
// cursor on its first vulnerable package.
func openFixGraph(t *testing.T, root, project string) *goldenApp {
	t.Helper()
	noDotnet(t)
	g := newGoldenApp(t, root, 140, 40)
	g.selectProject(project)
	g.press("T", "n")
	if gv := g.m.depTree.gv; gv == nil || gv.cursor < 0 {
		t.Fatalf("no vulnerable package in the graph:\n%s", text.Strip(g.frame()))
	}
	return g
}

const (
	expressPinsQs = `{"dist-tags":{"latest":"4.17.1"},"versions":{"4.17.1":{"dependencies":{"qs":"6.7.0"}}}}`
	qsVersions    = `{"dist-tags":{"latest":"6.7.3"},"versions":{"6.7.0":{},"6.7.3":{}}}`
)

// npmDist is a packument version with a tarball, which guget needs to write
// package-lock.json itself; rest is more JSON of it.
func npmDist(name, version, rest string) string {
	return `"` + version + `":{"name":"` + name + `","version":"` + version + `","dist":{"tarball":"http://registry.test/` + name + `/-/` + name + `-` + version + `.tgz","integrity":"sha512-` + version + `"}` + rest + `}`
}

// u in T and update PACKAGE write the same bytes, and the question lists the
// rows the command's plan has. Nothing is written before the answer.
func TestGraphFixWritesWhatUpdateWrites(t *testing.T) {
	npm := func(packuments map[string]string, express, qs string) func(*testing.T) string {
		return func(t *testing.T) string {
			t.Setenv("HOME", t.TempDir())
			srv, _ := transitiveRegistry(t, packuments, qsAdvisory)
			return transitiveWorkspace(t, srv.URL, express, qs)
		}
	}
	nuget := func(cpm, pinning, two bool) func(*testing.T) string {
		return func(t *testing.T) string {
			root, _ := nugetFixWorkspace(t, nugetFixFeed(t).indexURL(), cpm, pinning)
			if two {
				other := writeCLIProject(t, root, "Other", `<Project><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="Top" Version="1.0.0" /></ItemGroup></Project>`)
				writeAssetsFile(t, other, assetsTarget{framework: "net8.0", refs: map[string]string{"Top": "1.0.0"},
					libraries: map[string]map[string]string{"Top/1.0.0": {"Leaf": "[1.0.0, 2.0.0)"}, "Leaf/1.0.0": nil}})
			}
			return root
		}
	}
	for _, c := range []struct {
		name      string
		workspace func(*testing.T) string
		// project is the graph's, and file what --file names for it.
		project, file, pkg string
		files              []string
		status             string
	}{
		{"npm lockfile move", npm(map[string]string{
			"express": `{"dist-tags":{"latest":"4.17.1"},"versions":{` + npmDist("express", "4.17.1", `,"dependencies":{"qs":"^6.7.0"}`) + `}}`,
			"qs":      `{"dist-tags":{"latest":"6.13.0"},"versions":{` + npmDist("qs", "6.7.0", "") + `,` + npmDist("qs", "6.7.3", "") + `,` + npmDist("qs", "6.13.0", "") + `}}`,
		}, "^4.17.0", "^6.7.0"), "web", "web/package.json", "qs", []string{"web/package-lock.json"}, "✓ Fixed qs: move qs 6.7.0 → 6.13.0 in the lockfile (1 file)"},
		{"npm parent", npm(map[string]string{
			"express": `{"dist-tags":{"latest":"4.21.2"},"versions":{"4.17.1":{"dependencies":{"qs":"6.7.0"}},"4.21.2":{"dependencies":{"qs":"6.7.3"}}}}`,
			"qs":      qsVersions,
		}, "4.17.1", "6.7.0"), "All Projects", "", "qs", []string{"web/package.json"}, "✓ Fixed qs: update express 4.17.1 → 4.21.2 (1 file)"},
		{"npm override", npm(map[string]string{"express": expressPinsQs, "qs": qsVersions},
			"^4.17.0", "6.7.0"), "web", "web/package.json", "qs", []string{"web/package.json"}, "✓ Fixed qs: override qs 6.7.0 → 6.7.3 (1 file)"},
		{"npm override and its lockfile", npm(map[string]string{
			"express": `{"dist-tags":{"latest":"4.17.1"},"versions":{` + npmDist("express", "4.17.1", `,"dependencies":{"qs":"6.7.0"}`) + `}}`,
			"qs":      `{"dist-tags":{"latest":"6.7.3"},"versions":{` + npmDist("qs", "6.7.0", "") + `,` + npmDist("qs", "6.7.3", "") + `}}`,
		}, "^4.17.0", "6.7.0"), "web", "web/package.json", "qs", []string{"web/package-lock.json", "web/package.json"}, "✓ Fixed qs: override qs 6.7.0 → 6.7.3 (2 files)"},
		{"NuGet reference", nuget(false, false, false), "App.csproj", "App/App.csproj", "Leaf", []string{"App/App.csproj"}, "✓ Fixed Leaf: override Leaf 1.0.0 → 1.2.0 (1 file); r restores"},
		{"NuGet central version", nuget(true, false, false), "App.csproj", "App/App.csproj", "Leaf", []string{"App/App.csproj", "Directory.Packages.props"}, "(2 files); r restores"},
		{"NuGet central pin", nuget(true, true, false), "App.csproj", "App/App.csproj", "Leaf", []string{"Directory.Packages.props"}, "(1 file); r restores"},
		{"NuGet in two projects", nuget(false, false, true), "All Projects", "", "Leaf", []string{"App/App.csproj", "Other/Other.csproj"}, "(2 files); r restores"},
		{"NuGet in one of two projects", nuget(false, false, true), "Other.csproj", "Other/Other.csproj", "Leaf", []string{"Other/Other.csproj"}, "(1 file); r restores"},
	} {
		t.Run(c.name, func(t *testing.T) {
			resetEcosystemsAfter(t)
			root := c.workspace(t)
			before := treeFiles(t, root)
			args := []string{"update", c.pkg, "--project", root, "--format", "json"}
			if c.file != "" {
				args = append(args, "--file", c.file)
			}
			code, stdout, stderr := runHermetic(t, args...)
			if code != ExitSuccess {
				t.Fatalf("update: code %d: %s", code, stderr)
			}
			want := changedFiles(before, treeFiles(t, root))
			var names []string
			for path := range want {
				names = append(names, filepath.ToSlash(strings.TrimPrefix(path, root+string(filepath.Separator))))
			}
			slices.Sort(names)
			if !slices.Equal(names, c.files) {
				t.Fatalf("update wrote %q, want %q", names, c.files)
			}
			putBack(t, root, before)

			g := openFixGraph(t, root, c.project)
			g.press("u")
			q := &g.m.confirmUpdate
			if !q.active || q.focus != 0 {
				t.Fatalf("no question with Cancel focused; status %q", g.statusRow())
			}
			frame := text.Strip(g.frame())
			for _, change := range decodePlan(t, stdout).Changes {
				if !slices.ContainsFunc(strings.Split(frame, "\n"), func(line string) bool {
					return strings.Contains(line, strings.TrimPrefix(change.Operation, "fix: ")) && strings.Contains(line, change.Package) &&
						strings.Contains(line, " → "+change.Version) && strings.Contains(line, g.m.relativePath(change.Path))
				}) {
					t.Errorf("the question lacks %+v:\n%s", change, frame)
				}
			}
			for _, file := range c.files {
				if !strings.Contains(frame, file) {
					t.Errorf("the question lacks %s:\n%s", file, frame)
				}
			}
			// Enter presses Cancel, and esc closes the question only.
			g.press("enter")
			if q.active || !g.m.depTree.active {
				t.Fatalf("after enter: question %v, graph %v", q.active, g.m.depTree.active)
			}
			g.press("u", "esc")
			if q.active || !g.m.depTree.active || len(changedFiles(before, treeFiles(t, root))) != 0 {
				t.Fatalf("after esc: question %v, graph %v, wrote %v", q.active, g.m.depTree.active, changedFiles(before, treeFiles(t, root)))
			}
			g.press("u", "y")
			got := changedFiles(before, treeFiles(t, root))
			for path := range want {
				if got[path] != want[path] {
					t.Errorf("%s: T wrote\n%s\nupdate wrote\n%s", path, got[path], want[path])
				}
			}
			if len(got) != len(want) {
				t.Errorf("T wrote %d files, update %d", len(got), len(want))
			}
			if status := g.statusRow(); !strings.Contains(status, c.status) {
				t.Errorf("status %q, want %q", status, c.status)
			}
			// The graph is read again with the cursor on the package.
			if gv := g.m.depTree.gv; !g.m.depTree.active || gv == nil || g.m.depTree.refresh.name != "" || gv.cursor >= 0 && gv.nodes[gv.cursor].name != c.pkg {
				t.Errorf("the graph was not read again:\n%s", text.Strip(g.frame()))
			} else if gv.vulnerable != 0 && slices.Contains(c.files, "web/package-lock.json") {
				// Other fixes show in the graph after a restore.
				t.Errorf("%d still vulnerable after the fix:\n%s", gv.vulnerable, text.Strip(g.frame()))
			}
		})
	}
}

// On All Projects, u fixes the package under the cursor in its own
// ecosystem, as update --ecosystem does; a package of the same name in
// another one is left alone, even one a project declares. The hint names
// the ecosystem only where the name is in several.
func TestGraphFixStaysInItsEcosystem(t *testing.T) {
	for _, c := range []struct{ name, nuget, references, command string }{
		{"transitive in both", "qs", `<PackageReference Include="Top" Version="1.0.0" />`, "guget update qs --ecosystem npm"},
		{"declared in the other", "qs", `<PackageReference Include="Top" Version="1.0.0" /><PackageReference Include="qs" Version="1.0.0" />`, "guget update qs --ecosystem npm"},
		{"in one only", "Leaf", `<PackageReference Include="Top" Version="1.0.0" />`, "guget update qs"},
	} {
		t.Run(c.name, func(t *testing.T) {
			resetEcosystemsAfter(t)
			t.Setenv("HOME", t.TempDir())
			srv, _ := transitiveRegistry(t, map[string]string{
				"express": `{"dist-tags":{"latest":"4.17.1"},"versions":{` + npmDist("express", "4.17.1", `,"dependencies":{"qs":"6.7.0"}`) + `}}`,
				"qs":      `{"dist-tags":{"latest":"6.7.3"},"versions":{` + npmDist("qs", "6.7.0", "") + `,` + npmDist("qs", "6.7.3", "") + `}}`,
			}, qsAdvisory)
			net8 := []string{"net8.0"}
			feed := newGoldenFeed(t, []goldenFeedPackage{
				{id: "Top", versions: []goldenFeedVersion{{version: "1.0.0", frameworks: net8, deps: map[string]string{c.nuget: "[1.0.0, 2.0.0)"}}}},
				{id: c.nuget, versions: []goldenFeedVersion{{version: "1.0.0", frameworks: net8, vulnerable: 3}, {version: "1.2.0", frameworks: net8}}},
			}, false)
			root, app := nugetFixWorkspace(t, feed.indexURL(), false, false)
			mustWriteFile(t, app, `<Project><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup>`+c.references+`</ItemGroup></Project>`)
			refs := map[string]string{"Top": "1.0.0"}
			if strings.Contains(c.references, `"qs"`) {
				refs["qs"] = "1.0.0"
			}
			writeAssetsFile(t, app, assetsTarget{framework: "net8.0", refs: refs,
				libraries: map[string]map[string]string{"Top/1.0.0": {c.nuget: "[1.0.0, 2.0.0)"}, c.nuget + "/1.0.0": nil}})
			web := transitiveWorkspace(t, srv.URL, "^4.17.0", "6.7.0")
			for path, data := range treeFiles(t, web) {
				mustWriteFile(t, filepath.Join(root, strings.TrimPrefix(path, web)), data)
			}

			before := treeFiles(t, root)
			if code, _, stderr := runHermetic(t, "update", "qs", "--project", root, "--ecosystem", "npm"); code != ExitSuccess {
				t.Fatalf("update: code %d: %s", code, stderr)
			}
			want := changedFiles(before, treeFiles(t, root))
			files := []string{filepath.Join(root, "web", "package-lock.json"), filepath.Join(root, "web", "package.json")}
			if got := slices.Sorted(maps.Keys(want)); !slices.Equal(got, files) {
				t.Fatalf("update wrote %q", got)
			}
			putBack(t, root, before)

			g := openFixGraph(t, root, "All Projects")
			gv := g.m.depTree.gv
			for range gv.vulnerable {
				if gv.nodes[gv.cursor].ecosystem != "npm" {
					g.press("n")
				}
			}
			var hint string
			for line := range strings.Lines(text.Strip(g.frame())) {
				if _, after, ok := strings.Cut(line, "← u fixes · "); ok {
					hint = strings.TrimSpace(strings.Trim(strings.TrimSpace(after), "│"))
				}
			}
			if hint != c.command {
				t.Errorf("hint %q, want %q:\n%s", hint, c.command, text.Strip(g.frame()))
			}
			g.press("u")
			var asked []string
			for _, change := range g.m.confirmUpdate.changes {
				asked = append(asked, change.path)
			}
			slices.Sort(asked)
			if !slices.Equal(asked, []string{"web/package-lock.json", "web/package.json"}) {
				t.Errorf("the question lists %q; status %q", asked, g.statusRow())
			}
			g.press("y")
			if got := changedFiles(before, treeFiles(t, root)); !maps.Equal(got, want) {
				t.Errorf("T wrote\n%q\nupdate wrote\n%q", got, want)
			}
			if gv := g.m.depTree.gv; gv == nil || gv.cursor < 0 || gv.nodes[gv.cursor].name != "qs" || gv.nodes[gv.cursor].ecosystem != "npm" {
				t.Errorf("the cursor left the package fixed:\n%s", text.Strip(g.frame()))
			}
		})
	}
}

// The fix is in the history as other edits that run no command are, and
// reading the graph again adds no second T entry.
func TestGraphFixIsInTheHistory(t *testing.T) {
	g, _ := newTransitiveHistoryApp(t, true)
	g.press("T", "n", "u", "y")
	if log := g.logged(); strings.Count(log, "Saved: Fixed Vuln.One: override Vuln.One 1.0.0 → 1.1.0") != 1 {
		t.Fatalf("history:\n%s", log)
	}
	treeAction(t, g)
}

// Where the package manager can make no fix, u writes nothing and the status
// row gives the CLI's reason.
func TestGraphFixRefusals(t *testing.T) {
	t.Run("no feed of a consumer has it", func(t *testing.T) {
		root, app := nugetFixWorkspace(t, nugetFixFeed(t).indexURL(), true, true)
		other := writeCLIProject(t, root, "Other", `<Project><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="Top" /></ItemGroup></Project>`)
		mustWriteFile(t, filepath.Join(filepath.Dir(other), "NuGet.Config"), `<configuration><packageSources><clear/><add key="other" value="`+nugetFixFeed(t, "1.0.0").indexURL()+`"/></packageSources></configuration>`)
		before := treeFiles(t, root)
		const reason = "Leaf 1.2.0 is not available from the NuGet sources of Other.csproj"
		if code, _, stderr := runHermetic(t, "update", "Leaf", "--project", root, "--file", app); code != ExitRefused || !strings.Contains(stderr, reason) {
			t.Fatalf("update: code %d: %s", code, stderr)
		}
		g := openFixGraph(t, root, "App.csproj")
		captureAppLog(t, g)
		g.press("u")
		if g.m.confirmUpdate.active || !strings.Contains(g.statusRow(), "Not fixed") || !strings.Contains(g.logged(), reason) {
			t.Errorf("status %q, log:\n%s", g.statusRow(), g.logged())
		}
		if strings.Contains(text.Strip(g.frame()), "u fix") {
			t.Errorf("u is offered:\n%s", text.Strip(g.frame()))
		}
		if wrote := changedFiles(before, treeFiles(t, root)); len(wrote) != 0 {
			t.Errorf("wrote %v", wrote)
		}
	})
	t.Run("a shared central version", func(t *testing.T) {
		root, _ := nugetFixWorkspace(t, nugetFixFeed(t).indexURL(), true, false)
		mustWriteFile(t, filepath.Join(root, "Directory.Packages.props"), `<Project><PropertyGroup><ManagePackageVersionsCentrally>true</ManagePackageVersionsCentrally></PropertyGroup>`+
			`<ItemGroup><PackageVersion Include="Top" Version="1.0.0" /><PackageVersion Include="Leaf" Version="1.0.0" /></ItemGroup></Project>`)
		writeCLIProject(t, root, "Other", `<Project><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="Leaf" /></ItemGroup></Project>`)
		g := openFixGraph(t, root, "App.csproj")
		captureAppLog(t, g)
		g.press("u")
		if g.m.confirmUpdate.active || !strings.Contains(g.logged(), "Leaf 1.0.0 in App.csproj: update Leaf to 1.2.0 in Directory.Packages.props (u or v on its row)") {
			t.Errorf("status %q, log:\n%s", g.statusRow(), g.logged())
		}
		// On All Projects, update Leaf moves Other.csproj's declaration.
		g = openFixGraph(t, root, "All Projects")
		g.press("u")
		if g.m.confirmUpdate.active || !strings.Contains(g.statusRow(), "Not fixed: Leaf is declared: its row in the package list moves it") {
			t.Errorf("status %q", g.statusRow())
		}
	})
	t.Run("nothing to fix", func(t *testing.T) {
		t.Setenv("HOME", t.TempDir())
		resetEcosystemsAfter(t)
		srv, _ := transitiveRegistry(t, map[string]string{"express": expressPinsQs, "qs": qsVersions}, `{}`)
		root := transitiveWorkspace(t, srv.URL, "^4.17.0", "6.7.0")
		g := newGoldenApp(t, root, 140, 40)
		for _, c := range []struct{ project, find, want string }{
			{"web", "qs", "Not fixed: qs: no known vulnerability"},
			{"web", "express", "Not fixed: express is declared: its row in the package list moves it"},
			{"All Projects", "web", "Not fixed: web is a project"},
		} {
			g.selectProject(c.project)
			g.press("T", "/", "text:"+c.find, "enter", "u")
			if g.m.confirmUpdate.active || !strings.Contains(g.statusRow(), c.want) {
				t.Errorf("%s: status %q, want %q", c.find, g.statusRow(), c.want)
			}
			g.press("esc")
		}
	})
	t.Run("a failed registry", func(t *testing.T) {
		t.Setenv("HOME", t.TempDir())
		resetEcosystemsAfter(t)
		srv := serveHTTP(http.NotFoundHandler())
		t.Cleanup(srv.Close)
		root := transitiveWorkspace(t, srv.URL, "^4.17.0", "6.7.0")
		_, _, stderr := runHermetic(t, "update", "qs", "--project", root, "--file", "web/package.json")
		g := newGoldenApp(t, root, 140, 40)
		captureAppLog(t, g)
		g.selectProject("web")
		g.press("T", "/", "text:qs", "enter", "u")
		const reason = "qs 6.7.0 in web: no registry answered: "
		if g.m.confirmUpdate.active || !strings.Contains(stderr, reason) || !strings.Contains(g.logged(), reason) {
			t.Errorf("status %q; update said %q", g.statusRow(), stderr)
		}
	})
	t.Run("still checking, and an unread graph", func(t *testing.T) {
		root, _ := nugetFixWorkspace(t, nugetFixFeed(t).indexURL(), false, false)
		g := openFixGraph(t, root, "App.csproj")
		s := &g.m.depTree
		s.pending = true
		g.press("u")
		if !strings.Contains(g.statusRow(), "Not fixed: still checking vulnerabilities") {
			t.Errorf("status %q", g.statusRow())
		}
		s.pending = false
		s.gv.nodes[s.gv.cursor].unread = "no source has Gone"
		g.press("u")
		if !strings.Contains(g.statusRow(), "no source has Gone") {
			t.Errorf("status %q", g.statusRow())
		}
	})
}

// A plan that arrives after the cursor moved or the graph closed asks
// nothing; a second u on the same package while it is planned starts no
// other.
func TestGraphFixDropsAStalePlan(t *testing.T) {
	root, _ := nugetFixWorkspace(t, nugetFixFeed(t).indexURL(), false, false)
	for _, away := range []string{"h", "esc"} {
		g := openFixGraph(t, root, "App.csproj")
		plan := g.m.HandleEvent(ui.KeyPress(goldenKey("u")))
		if plan == nil || !strings.Contains(text.Strip(g.frame()), "planning fix") {
			t.Fatalf("no plan started:\n%s", text.Strip(g.frame()))
		}
		id := g.m.depTree.fixing.id
		if g.m.HandleEvent(ui.KeyPress(goldenKey("u"))); g.m.depTree.fixing.id != id {
			t.Error("a second u planned again")
		}
		answer := plan()
		g.press(away)
		g.handle(answer)
		g.settle()
		if g.m.confirmUpdate.active {
			t.Errorf("%s: a stale plan asked", away)
		}
	}
}

// A move guget cannot write waits for r as an update's does, and is still
// waiting after a reload, though no project declares the package.
func TestGraphFixMoveWaitsForRestore(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	resetEcosystemsAfter(t)
	srv, _ := transitiveRegistry(t, map[string]string{
		"express": `{"dist-tags":{"latest":"4.17.1"},"versions":{"4.17.1":{"dependencies":{"qs":"^6.7.0"}}}}`,
		"qs":      qsVersions,
	}, qsAdvisory)
	root := transitiveWorkspace(t, srv.URL, "^4.17.0", "^6.7.0")
	before := treeFiles(t, root)
	g := openFixGraph(t, root, "web")
	g.press("u")
	if frame := text.Strip(g.frame()); !strings.Contains(frame, "qs 6.7.0 → 6.7.3 on r") {
		t.Errorf("the question does not say the move waits:\n%s", frame)
	}
	g.press("y")
	if !strings.Contains(g.statusRow(), "qs 6.7.3 waits for r") || len(changedFiles(before, treeFiles(t, root))) != 0 {
		t.Errorf("status %q", g.statusRow())
	}
	g.press("esc", "ctrl+r")
	if moves := g.m.eco.moves; len(moves) != 1 || moves[0].name != "qs" {
		t.Errorf("moves after a reload: %+v", moves)
	}
}

// Every change is in the question on a small screen too: the file on a line
// of its own, and the rest a scroll away.
func TestGraphFixQuestionScrolls(t *testing.T) {
	m := newMouseTestApp()
	m.ctx.Width, m.ctx.Height = 60, 20
	m.confirmUpdate = newConfirmUpdate(m, "qs", "", nil, nil)
	s := &m.confirmUpdate
	s.title, s.button, s.baseWidth = "Fix qs?", "Fix", 100
	for _, name := range []string{"alpha", "beta", "gamma", "delta", "epsilon", "zeta"} {
		s.changes = append(s.changes, fixChange{operation: "override", move: name + " 1.0.0 → 2.0.0", path: "a/rather/long/folder/for/one/project/" + name + ".json"})
	}
	seen := text.Strip(s.Render())
	if s.hidden == 0 || strings.Contains(seen, "zeta.json") {
		t.Fatalf("nothing is hidden:\n%s", seen)
	}
	for range s.hidden {
		s.HandleKey(ui.KeyPress(goldenKey("down")))
	}
	if last := text.Strip(s.Render()); !strings.Contains(last, "zeta.json") || !strings.Contains(last, "Cancel") {
		t.Errorf("scrolled to the end:\n%s", last)
	}
}

// The hint names a step only where u makes one.
func TestGraphFixableNeedsAUsableStep(t *testing.T) {
	gv := projectGraphView(chainGraph(3), "shared")
	gv.setVulnerable(map[int]bool{4: true}, map[int][]graphFix{4: {{finding: ecoTransitiveFinding{name: "shared", steps: []remediation.Step{{Refused: "no"}}}}}})
	if gv.fixable() {
		t.Error("a refused fix is offered")
	}
}
