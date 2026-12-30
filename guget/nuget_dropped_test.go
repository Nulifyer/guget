package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	ui "github.com/nulifyer/guget/internal/ui"
	"github.com/nulifyer/guget/internal/ui/text"
)

// The packages of these tests: C built for net8.0 up to 10.0.0 and for
// net10.0 only since 11.0.0, and the others, which need C of their own
// version, directly or through others.
var (
	built6  = []string{"net6.0", "net8.0", "netstandard2.0"}
	built8  = []string{"net8.0", "netstandard2.0"}
	built10 = []string{"net10.0", "netstandard2.0"}
	builtNS = []string{"netstandard2.0"}

	droppedC = goldenFeedPackage{id: "C", versions: []goldenFeedVersion{feedVersion("9.0.0", built8), feedVersion("10.0.0", built8), feedVersion("11.0.0", built10)}}
	// droppedC6 is C that built for net6.0 up to 8.0.0 too.
	droppedC6 = goldenFeedPackage{id: "C", versions: append([]goldenFeedVersion{feedVersion("8.0.0", built6)}, droppedC.versions...)}
	needsC    = feedLine("B", "C")
	needsB    = feedLine("A", "B")
)

func feedVersion(version string, frameworks []string, deps ...string) goldenFeedVersion {
	v := goldenFeedVersion{version: version, frameworks: frameworks}
	for i := 0; i < len(deps); i += 2 {
		if v.deps == nil {
			v.deps = map[string]string{}
		}
		v.deps[deps[i]] = deps[i+1]
	}
	return v
}

// feedLine is id at 9.0.0, 10.0.0 and 11.0.0, each needing needs at its own
// version.
func feedLine(id string, needs ...string) goldenFeedPackage {
	p := goldenFeedPackage{id: id}
	for _, version := range []string{"9.0.0", "10.0.0", "11.0.0"} {
		var deps []string
		for _, need := range needs {
			deps = append(deps, need, version)
		}
		p.versions = append(p.versions, feedVersion(version, builtNS, deps...))
	}
	return p
}

// droppedProject is a project for frameworks; a ref is "Id" at 9.0.0 or
// "Id 10.0.0", and a link the name of a project beside it.
func droppedProject(frameworks string, refs []string, links ...string) string {
	s := "<Project>\n  <PropertyGroup><TargetFrameworks>" + frameworks + "</TargetFrameworks></PropertyGroup>\n  <ItemGroup>\n"
	for _, ref := range refs {
		id, version, ok := strings.Cut(ref, " ")
		if !ok {
			version = "9.0.0"
		}
		s += `    <PackageReference Include="` + id + `" Version="` + version + "\" />\n"
	}
	for _, link := range links {
		s += `    <ProjectReference Include="../` + link + "/" + link + ".csproj\" />\n"
	}
	return s + "  </ItemGroup>\n</Project>\n"
}

var writtenReference = regexp.MustCompile(`Package(?:Reference|Version) Include="([^"]+)" Version="([^"]+)"`)

// writtenVersions is what files under root declare: "app: A 10.0.0, C 10.0.0 | lib: ...".
func writtenVersions(t *testing.T, root string, files map[string]string) string {
	t.Helper()
	var out []string
	for name := range files {
		data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(name)))
		if err != nil {
			t.Fatal(err)
		}
		var refs []string
		for _, m := range writtenReference.FindAllStringSubmatch(string(data), -1) {
			refs = append(refs, m[1]+" "+m[2])
		}
		if len(refs) > 0 {
			slices.Sort(refs)
			out = append(out, strings.TrimSuffix(filepath.Base(name), filepath.Ext(name))+": "+strings.Join(refs, ", "))
		}
	}
	slices.Sort(out)
	return strings.Join(out, " | ")
}

// pressShown presses Ctrl+U and confirms it.
func pressShown(t *testing.T, m *App, messages chan ui.Event) {
	t.Helper()
	m.selectProjectByKey("")
	m.rebuildPackageRows()
	m.focus = focusPackages
	executeActionCmd(t, m, m.HandleEvent(ctrl('u')))
	executeActionCmd(t, m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'y'})))
	finishActionReload(t, m, messages)
}

// Every update the target policy chooses leaves projects that restore: a
// version that dropped a project's framework is passed over, and so is one
// that needs the passed-over version, through any number of packages, in
// any project the update reaches. update --all and Ctrl+U write the same.
func TestUpdatePassesOverDroppedVersions(t *testing.T) {
	one := func(frameworks string, refs ...string) map[string]string {
		return map[string]string{"app/app.csproj": droppedProject(frameworks, refs)}
	}
	capsB := goldenFeedPackage{id: "U", versions: []goldenFeedVersion{feedVersion("1.0.0", builtNS, "B", "[9.0.0, 11.5.0)")}}
	past := needsC
	past.versions = append(slices.Clone(past.versions), feedVersion("12.0.0", builtNS, "C", "11.0.0"))
	for _, tc := range []struct {
		name  string
		files map[string]string
		feed  []goldenFeedPackage
		want  string
	}{
		{"the dropped version itself", one("net8.0", "C"), []goldenFeedPackage{droppedC}, "app: C 10.0.0"},
		{"a target it builds for", one("net10.0", "C"), []goldenFeedPackage{droppedC}, "app: C 11.0.0"},
		{"one of two targets", one("net8.0;net10.0", "B", "C"), []goldenFeedPackage{needsC, droppedC}, "app: B 10.0.0, C 10.0.0"},
		{"already on a dropped version", one("net8.0", "C 11.0.0"), []goldenFeedPackage{{id: "C", versions: append(slices.Clone(droppedC.versions), feedVersion("11.0.1", built10))}}, "app: C 11.0.1"},
		{"already dropped for one target only", one("net6.0;net8.0", "C"), []goldenFeedPackage{droppedC6}, "app: C 10.0.0"},
		{"already dropped for the only target", one("net6.0", "C"), []goldenFeedPackage{droppedC6}, "app: C 11.0.0"},
		{"already dropped for one target, a chain", one("net6.0;net8.0", "B", "C"), []goldenFeedPackage{needsC, droppedC6}, "app: B 10.0.0, C 10.0.0"},
		{"already dropped for one of the projects sharing a file", map[string]string{
			"shared.props":       "<Project>\n  <ItemGroup>\n    <PackageReference Include=\"C\" Version=\"9.0.0\" />\n  </ItemGroup>\n</Project>\n",
			"six/six.csproj":     "<Project><PropertyGroup><TargetFramework>net6.0</TargetFramework></PropertyGroup><Import Project=\"../shared.props\" /></Project>",
			"eight/eight.csproj": "<Project><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><Import Project=\"../shared.props\" /></Project>",
		}, []goldenFeedPackage{droppedC6}, "shared: C 10.0.0"},
		{"a chain", one("net8.0", "A", "B", "C"), []goldenFeedPackage{needsB, needsC, droppedC}, "app: A 10.0.0, B 10.0.0, C 10.0.0"},
		{"a cycle", one("net8.0", "X", "Y", "C"), []goldenFeedPackage{feedLine("X", "Y"), feedLine("Y", "X", "C"), droppedC}, "app: C 10.0.0, X 10.0.0, Y 10.0.0"},
		{"a cycle nothing holds", one("net10.0", "X", "Y", "C"), []goldenFeedPackage{feedLine("X", "Y"), feedLine("Y", "X", "C"), droppedC}, "app: C 11.0.0, X 11.0.0, Y 11.0.0"},
		{"through a package no project declares", one("net8.0", "A", "C"), []goldenFeedPackage{needsB, needsC, droppedC}, "app: A 10.0.0, C 10.0.0"},
		{"through two of them", one("net8.0", "Z", "C"), []goldenFeedPackage{feedLine("Z", "A"), needsB, needsC, droppedC}, "app: C 10.0.0, Z 10.0.0"},
		{"through one that cannot be read", one("net8.0", "A", "C"), []goldenFeedPackage{needsB, {id: "B", fail: "broken"}, droppedC}, "app: A 11.0.0, C 10.0.0"},
		{"through one no source has", one("net8.0", "A", "C"), []goldenFeedPackage{needsB, droppedC}, "app: A 9.0.0, C 10.0.0"},
		{"beside an upper bound", one("net8.0", "U 1.0.0", "B", "C"), []goldenFeedPackage{capsB, past, droppedC}, "app: B 10.0.0, C 10.0.0, U 1.0.0"},
		{"an upper bound alone", one("net10.0", "U 1.0.0", "B", "C"), []goldenFeedPackage{capsB, past, droppedC}, "app: B 11.0.0, C 11.0.0, U 1.0.0"},
		{"in a library", map[string]string{
			"app/app.csproj": droppedProject("net8.0", []string{"C"}, "lib"),
			"lib/lib.csproj": droppedProject("netstandard2.0", []string{"A", "B"}),
		}, []goldenFeedPackage{needsB, needsC, droppedC}, "app: C 10.0.0 | lib: A 10.0.0, B 10.0.0"},
		{"in a library, unread", map[string]string{
			"app/app.csproj": droppedProject("net8.0", []string{"C"}, "lib"),
			"lib/lib.csproj": droppedProject("netstandard2.0", []string{"A"}),
		}, []goldenFeedPackage{needsB, needsC, droppedC}, "app: C 10.0.0 | lib: A 10.0.0"},
		{"linked projects share one version", map[string]string{
			"tool/tool.csproj": droppedProject("net10.0", []string{"C"}, "lib8", "lib2"),
			"lib8/lib8.csproj": droppedProject("net8.0", []string{"C"}),
			"lib2/lib2.csproj": droppedProject("netstandard2.0", []string{"B"}),
		}, []goldenFeedPackage{needsC, droppedC}, "lib2: B 10.0.0 | lib8: C 10.0.0 | tool: C 10.0.0"},
		{"one central version", map[string]string{
			"Directory.Packages.props": "<Project>\n  <PropertyGroup><ManagePackageVersionsCentrally>true</ManagePackageVersionsCentrally></PropertyGroup>\n  <ItemGroup>\n    <PackageVersion Include=\"B\" Version=\"9.0.0\" />\n    <PackageVersion Include=\"C\" Version=\"9.0.0\" />\n  </ItemGroup>\n</Project>\n",
			"new/new.csproj":           "<Project><PropertyGroup><TargetFramework>net10.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include=\"B\" /><PackageReference Include=\"C\" /></ItemGroup></Project>",
			"old/old.csproj":           "<Project><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include=\"C\" /></ItemGroup></Project>",
		}, []goldenFeedPackage{needsC, droppedC}, "Directory.Packages: B 10.0.0, C 10.0.0"},
	} {
		t.Run(tc.name, bubble(func(t *testing.T) {
			root := linkedCLIRoot(t, tc.files, tc.feed)
			code, stdout, stderr := runHermetic(t, "update", "--all", "--project", root)
			want := ExitSuccess
			if strings.Contains(tc.name, "cannot be read") {
				want = ExitPartial // written without the check, and said so
			}
			if got := writtenVersions(t, root, tc.files); code != want || got != tc.want {
				t.Errorf("update --all: exit %d, wrote %s, want %s\n%s%s", code, got, tc.want, stdout, stderr)
			}
			m, messages, root := newActionTestAppFiles(t, tc.files, tc.feed)
			pressShown(t, m, messages)
			if got := writtenVersions(t, root, tc.files); got != tc.want {
				t.Errorf("ctrl+u: wrote %s, want %s", got, tc.want)
			}
		}))
	}
}

// The stable policy ignores all of it and writes the newest, dropped or
// not. So does a version picked with v, and the status says so.
func TestStablePolicyAndPickTakeDroppedVersions(t *testing.T) {
	files := map[string]string{"app/app.csproj": droppedProject("net8.0", []string{"B", "C"})}
	feed := []goldenFeedPackage{needsC, droppedC}
	root := linkedCLIRoot(t, files, feed)
	runHermetic(t, "update", "--all", "--update-target", "stable", "--project", root)
	if got := writtenVersions(t, root, files); got != "app: B 11.0.0, C 11.0.0" {
		t.Errorf("--update-target stable wrote %s", got)
	}

	m, messages, root := newActionTestAppFiles(t, files, feed)
	m.selectPackageByName("B")
	executeActionCmd(t, m, m.applyEcoVersion(selectedRow(m), "11.0.0", scopeSelected))
	finishActionReload(t, m, messages)
	if got := writtenVersions(t, root, files); got != "app: B 11.0.0, C 9.0.0" {
		t.Errorf("v wrote %s", got)
	}
	m.selectPackageByName("C")
	executeActionCmd(t, m, m.applyEcoVersion(selectedRow(m), "11.0.0", scopeSelected))
	if !strings.Contains(m.ctx.StatusLine+m.lastWriteNotice, "11.0.0 has no net8.0 build") {
		t.Errorf("v says %q", m.ctx.StatusLine)
	}
}

// A list, a dry run and an update each ask once for a package no project
// declares that an update needs, so list and the dry run show what the
// update writes. A plain list asks for nothing.
func TestAnUndeclaredDependencyIsReadOnce(t *testing.T) {
	isolateNuGetUser(t)
	feed := newGoldenFeed(t, []goldenFeedPackage{needsB, needsC, droppedC}, false)
	root := t.TempDir()
	mustWriteFile(t, filepath.Join(root, "app.csproj"), droppedProject("net8.0", []string{"A", "C"}))
	mustWriteFile(t, filepath.Join(root, "NuGet.Config"), `<configuration><packageSources><clear/><add key="local" value="`+feed.indexURL()+`"/></packageSources></configuration>`)

	runHermetic(t, "list", "--project", root)
	if feed.registrationReadsOf("B") != 0 {
		t.Errorf("a plain list read B %d times", feed.registrationReadsOf("B"))
	}
	_, stdout, _ := runHermetic(t, "list", "--outdated", "--project", root, "--format", "json")
	rows := decodeList(t, stdout).Packages
	if len(rows) != 2 || deref(rows[0].UpdateTarget) != "10.0.0" || deref(rows[1].UpdateTarget) != "10.0.0" || feed.registrationReadsOf("B") != 1 {
		t.Errorf("list read B %d times:\n%s", feed.registrationReadsOf("B"), stdout)
	}
	_, stdout, stderr := runHermetic(t, "update", "--all", "--dry-run", "--project", root)
	if strings.Contains(stdout, "11.0.0") || feed.registrationReadsOf("B") != 2 {
		t.Errorf("the list and the dry run read B %d times:\n%s", feed.registrationReadsOf("B"), stdout)
	}
	if want := "A (nuget) stops at 10.0.0 in app.csproj, not 11.0.0: it needs C >=11.0.0, kept at 10.0.0 (app.csproj)"; !strings.Contains(stderr, want) {
		t.Errorf("the dry run does not say %q:\n%s", want, stderr)
	}
	before := feed.registrationReadsOf("B")
	_, _, stderr = runHermetic(t, "update", "A", "--all", "--include-needed", "--project", root)
	if feed.registrationReadsOf("B") != before+1 || !strings.Contains(stderr, "kept at 10.0.0") {
		t.Errorf("update A read B %d times:\n%s", feed.registrationReadsOf("B")-before, stderr)
	}
	if got := writtenVersions(t, root, map[string]string{"app.csproj": ""}); got != "app: A 10.0.0, C 10.0.0" {
		t.Errorf("update A wrote %s", got)
	}

	// It is read, once, also when the target holds nothing back: B could need
	// a version no source has.
	mustWriteFile(t, filepath.Join(root, "app.csproj"), droppedProject("net10.0", []string{"A", "C"}))
	before = feed.registrationReadsOf("B")
	runHermetic(t, "update", "--all", "--project", root)
	if n := feed.registrationReadsOf("B") - before; n != 1 {
		t.Errorf("an update with nothing held back read B %d times", n)
	}
}

// u pressed before the background read has what A needs reads it itself and
// then chooses again; esc meanwhile drops it.
func TestUpdateKeyChecksDependenciesFirst(t *testing.T) {
	feed := []goldenFeedPackage{needsB, needsC, droppedC}
	pressed := func(t *testing.T) (*goldenApp, ui.Effect) {
		gate, release := holdFirst("B") // the background read's
		t.Cleanup(release)
		g, _ := needsApp(t, aNeedsNewerC, feed, needsHeld, gate)
		g.selectPackage("A")
		if to := selectedRow(g.m).eco.Update; to != "11.0.0" {
			t.Fatalf("the list offers A %s", to)
		}
		effect := afterSettle(g.m, g.m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u', Text: "u"})))
		if footer := g.m.renderFooter(); !g.m.readingUpdate || !strings.Contains(footer, "checking dependencies of A") || strings.Contains(footer, "queued") {
			t.Fatalf("u does not check first: %q", footer)
		}
		return g, effect
	}
	bubble(func(t *testing.T) {
		g, effect := pressed(t)
		g.run(effect)
		g.settle()
		if got := askedNeeded(g.m); got != "C 9.0.0 → 10.0.0" {
			t.Errorf("u asks for %q", got)
		}
		g.press("y")
		if got := writtenVersions(t, g.root, aNeedsNewerC); got != "app: A 10.0.0, C 10.0.0" {
			t.Errorf("u wrote %s", got)
		}
	})(t)
	bubble(func(t *testing.T) {
		g, effect := pressed(t)
		g.m.clearActionQueue()
		g.run(effect)
		g.settle()
		if got := writtenVersions(t, g.root, aNeedsNewerC); got != "app: A 9.0.0, C 9.0.0" || g.m.readingUpdate {
			t.Errorf("a dropped u wrote %s", got)
		}
	})(t)
}

// add and the version picker's default leave C where the project declares it:
// 10.0.0 of the others needs a newer one too, though u could move C there.
func TestAddPassesOverDroppedVersions(t *testing.T) {
	files := map[string]string{"app/app.csproj": droppedProject("net8.0", []string{"C"})}
	feed := []goldenFeedPackage{needsB, needsC, droppedC}
	for _, id := range []string{"A", "B"} {
		root := linkedCLIRoot(t, files, feed)
		code, _, stderr := runHermetic(t, "add", id, "--file", filepath.Join(root, "app", "app.csproj"), "--project", root)
		if got := writtenVersions(t, root, files); code != ExitSuccess || got != "app: "+id+" 9.0.0, C 9.0.0" {
			t.Errorf("add %s: exit %d, wrote %s\n%s", id, code, got, stderr)
		}
		if !strings.Contains(stderr, id+" stops at 9.0.0, not 11.0.0: it needs C >=11.0.0, declared as 9.0.0 (app.csproj)") {
			t.Errorf("add %s does not say why:\n%s", id, stderr)
		}
		m, _, _ := newActionTestAppFiles(t, files, feed)
		info, _, err := packageForAdd(t.Context(), newAddRequest(id, "", m.eco.projects[:1]), m.eco.projects)
		if err != nil || info.AddVersion != "9.0.0" {
			t.Errorf("the picker starts at %s of %s: %v", info.AddVersion, id, err)
		}
	}
}

// What the panels say about a dropped version: no status of its own, the
// frameworks it dropped and no others, and never "not supported".
func TestDroppedVersionWording(t *testing.T) {
	detail := func(t *testing.T, frameworks, refs, selected string) (*App, string) {
		m, _, _ := newActionTestAppFiles(t, map[string]string{"app/app.csproj": droppedProject(frameworks, strings.Split(refs, ","))}, []goldenFeedPackage{needsC, droppedC})
		m.selectPackageByName(selected)
		m.refreshDetail()
		return m, strings.Join(strings.Fields(text.Strip(strings.Join(m.detailIssues(m.packages.rows[m.packages.cursor], nil, 80), " "))), " ")
	}
	for _, tc := range []struct{ frameworks, refs, selected, want string }{
		{"net8.0", "C 10.0.0", "C", "11.0.0 has no net8.0 build"},
		{"net8.0;net10.0", "C 10.0.0", "C", "11.0.0 has no net8.0 build"},
		{"net8.0", "C 11.0.0", "C", "11.0.0 has no net8.0 build"},
		{"net8.0", "B,C 10.0.0", "B", "11.0.0 needs C >=11.0.0, kept at 10.0.0"},
	} {
		m, got := detail(t, tc.frameworks, tc.refs, tc.selected)
		if !strings.Contains(got, tc.want) {
			t.Errorf("%s, %s: the panel says %q, want %q", tc.frameworks, tc.refs, got, tc.want)
		}
		for _, never := range []string{"net10.0", "usable", "support", "update first"} {
			if strings.Contains(got, never) {
				t.Errorf("%s, %s: the panel says %q: %q", tc.frameworks, tc.refs, never, got)
			}
		}
		if tc.refs == "C 10.0.0" || tc.refs == "C 11.0.0" {
			if row := m.packages.rows[m.packages.cursor]; row.statusIcon() != "✓" {
				t.Errorf("%s at %s shows %s", tc.frameworks, tc.refs, row.statusIcon())
			}
		}
	}
	m, _ := detail(t, "net8.0", "C 10.0.0", "C")
	afterSettle(m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u', Text: "u"})))
	if want := "Nothing newer for C; 11.0.0 has no net8.0 build"; !strings.Contains(m.ctx.StatusLine, want) {
		t.Errorf("u says %q, want %q", m.ctx.StatusLine, want)
	}
	m, _ = detail(t, "net8.0", "B 10.0.0,C 10.0.0", "B")
	afterSettle(m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u', Text: "u"})))
	if want := "Nothing newer that fits C 10.0.0; v can update B to 11.0.0"; !strings.Contains(m.ctx.StatusLine, want) {
		t.Errorf("u says %q, want %q", m.ctx.StatusLine, want)
	}

	root := linkedCLIRoot(t, map[string]string{"app.csproj": droppedProject("net8.0", []string{"C 11.0.0"})}, []goldenFeedPackage{{id: "C", versions: append(slices.Clone(droppedC.versions), feedVersion("11.0.1", built10))}})
	_, stdout, _ := runHermetic(t, "list", "--metadata", "--format", "json", "--project", root)
	if want := fmt.Sprintf(`"updateTargetCompatibility":%q`, ecosystem.Dropped); !strings.Contains(strings.ReplaceAll(stdout, " ", ""), want) {
		t.Errorf("list does not say %s:\n%s", want, stdout)
	}
}

// When a package the check needs cannot be read, the update goes ahead
// without it and says so: a warning and exit 7 on the CLI, a ▲ status
// and a log line in the TUI. The next u reads it again.
func TestUnreadDependenciesAreReported(t *testing.T) {
	broken := needsC
	broken.fail = "broken"
	files := map[string]string{"app/app.csproj": droppedProject("net8.0", []string{"A", "C"})}
	feed := []goldenFeedPackage{needsB, broken, droppedC}

	root := linkedCLIRoot(t, files, feed)
	code, _, stderr := runHermetic(t, "update", "--all", "--dry-run", "--project", root)
	if code != ExitPartial || !strings.Contains(stderr, "could not read B") || !strings.Contains(stderr, "NU1605") {
		t.Errorf("exit %d:\n%s", code, stderr)
	}
	mustWriteFile(t, filepath.Join(root, "app", "app.csproj"), droppedProject("net8.0", []string{"C"}))
	code, _, stderr = runHermetic(t, "add", "A", "--file", filepath.Join(root, "app", "app.csproj"), "--project", root, "--dry-run")
	if code != ExitPartial || !strings.Contains(stderr, "could not read B") {
		t.Errorf("add: exit %d:\n%s", code, stderr)
	}

	m, messages, root := newActionTestAppFiles(t, files, feed)
	m.selectPackageByName("A")
	effect := afterSettle(m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u', Text: "u"})))
	executeActionCmd(t, m, effect)
	finishActionReload(t, m, messages)
	status := m.ctx.StatusLine + m.lastWriteNotice
	if !strings.Contains(status, "▲") || !strings.Contains(status, "needs not checked: B") {
		t.Errorf("u says %q", status)
	}
	if got := writtenVersions(t, root, files); got != "app: A 11.0.0, C 9.0.0" {
		t.Errorf("u wrote %s", got)
	}
}

// A reference the rule keeps where it is says why, as one it lowers
// does, with and without a package named.
func TestUpdateSaysWhyAReferenceStays(t *testing.T) {
	files := map[string]string{"app/app.csproj": droppedProject("net8.0", []string{"A 10.0.0", "C 10.0.0"})}
	feed := []goldenFeedPackage{needsB, needsC, droppedC}
	for _, tc := range []struct {
		argv []string
		want string
	}{
		{[]string{"update", "--all", "--dry-run"}, "A (nuget) left unchanged in app.csproj: it needs C >=11.0.0, kept at 10.0.0"},
		{[]string{"update", "A", "--all", "--dry-run"}, "app.csproj: nothing newer that fits C 10.0.0; --version 11.0.0 updates A anyway"},
	} {
		root := linkedCLIRoot(t, files, feed)
		code, _, stderr := runHermetic(t, append(tc.argv, "--project", root)...)
		if code != ExitSuccess || !strings.Contains(stderr, tc.want) {
			t.Errorf("%v: exit %d:\n%s", tc.argv, code, stderr)
		}
	}
}

// update --all with packages it could not check is partial, not "no
// outdated packages".
func TestBulkUpdateWithUncheckedPackagesIsPartial(t *testing.T) {
	broken := needsB
	broken.fail = "broken"
	root := linkedCLIRoot(t, map[string]string{"app/app.csproj": droppedProject("net8.0", []string{"A"})}, []goldenFeedPackage{broken})
	for _, dry := range []bool{true, false} {
		argv := []string{"update", "--all", "--project", root, "--format", "json"}
		if dry {
			argv = append(argv, "--dry-run")
		}
		code, stdout, stderr := runHermetic(t, argv...)
		if doc := decodePlan(t, stdout); code != ExitPartial || doc.Status != "partial" || strings.Contains(stderr, "no outdated packages") {
			t.Errorf("dry run %v: exit %d, status %q:\n%s", dry, code, doc.Status, stderr)
		}
	}
}

// update --all leaves a package alone when one of its sources failed, as
// Ctrl+U does: a newer version may be missing. The others still move.
func TestBulkUpdateSkipsPackagesWithAFailedSource(t *testing.T) {
	isolateNuGetUser(t)
	good := newGoldenFeed(t, []goldenFeedPackage{needsB, droppedC}, false)
	broken := needsB
	broken.fail = "broken"
	bad := newGoldenFeed(t, []goldenFeedPackage{broken}, false)
	root := t.TempDir()
	files := map[string]string{"app/app.csproj": droppedProject("net10.0", []string{"A", "C"})}
	for name, content := range files {
		mustWriteFile(t, filepath.Join(root, filepath.FromSlash(name)), content)
	}
	mustWriteFile(t, filepath.Join(root, "NuGet.Config"), `<configuration><packageSources><clear/><add key="good" value="`+good.indexURL()+`"/><add key="bad" value="`+bad.indexURL()+`"/></packageSources></configuration>`)
	code, _, stderr := runHermetic(t, "update", "--all", "--project", root)
	if got := writtenVersions(t, root, files); code != ExitPartial || got != "app: A 9.0.0, C 11.0.0" || !strings.Contains(stderr, "A left unchanged: a source failed") {
		t.Errorf("exit %d, wrote %s:\n%s", code, got, stderr)
	}
}
