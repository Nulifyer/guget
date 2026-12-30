package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/cargo"
	"github.com/nulifyer/guget/internal/ecosystem/pypi"
	"github.com/nulifyer/guget/internal/ui"
	text "github.com/nulifyer/guget/internal/ui/text"
)

// A range narrowed on purpose (~5.4.2, 18.x, ~=1.4.2, an upper bound) is a
// hold, which the UI calls pinned: u stays inside it without a question,
// one row going past it asks with Cancel focused and keeps the hold's form,
// and the bulk updates move inside holds and leave the rest, counting them.

// holdWorkspace is one npm project with holds of each kind beside a caret,
// npm's default, which is no hold.
func holdWorkspace() (map[string]string, map[string]ecosystem.Assessment) {
	files := map[string]string{
		"web/package.json": `{
  "name": "web",
  "dependencies": {
    "typescript": "~5.4.2",
    "react": "^18.2.0",
    "react-dom": "18.x",
    "vite": "~5.4.2",
    "prettier": ">=3.0.0 <3.3.0"
  }
}
`,
	}
	assessments := map[string]ecosystem.Assessment{
		"typescript": {Versions: npmVersions("7.0.2", "5.4.5", "5.4.2")},
		"react":      {Versions: npmVersions("19.3.1", "18.3.1", "18.2.0")},
		"react-dom":  {Versions: npmVersions("19.3.1", "18.3.1", "18.2.0")},
		"vite":       {Versions: npmVersions("7.0.2", "5.4.2")},
		"prettier":   {Versions: npmVersions("3.6.0", "3.2.5", "3.0.0")},
	}
	return files, assessments
}

func webManifest(t *testing.T, root string) string {
	t.Helper()
	return readFile(t, filepath.Join(root, "web", "package.json"))
}

func TestUStaysInsideAnNpmTildeHold(t *testing.T) {
	files, assessments := holdWorkspace()
	m, root := newEcoTestApp(t, files, assessments)
	pressU(t, m, "typescript")
	if data := webManifest(t, root); !strings.Contains(data, `"typescript": "~5.4.5"`) {
		t.Errorf("package.json:\n%s", data)
	}
}

// A caret is npm's default, no hold: u crosses the major and asks nothing.
func TestUCrossesACaretWithoutAQuestion(t *testing.T) {
	files, assessments := holdWorkspace()
	m, root := newEcoTestApp(t, files, assessments)
	pressU(t, m, "react")
	if data := webManifest(t, root); !strings.Contains(data, `"react": "^19.3.1"`) {
		t.Errorf("package.json:\n%s", data)
	}
}

// With nothing newer inside the hold, u offers the version past it, which
// the row tags pin; it asks with Cancel focused, enter leaves the hold, and
// yes rewrites it in its own form.
func TestUAsksPastAHoldWithNothingNewerInside(t *testing.T) {
	files, assessments := holdWorkspace()
	m, root := newEcoTestApp(t, files, assessments)
	m.packages.cursor = rowNamed(t, m, "vite")
	if got := currentVersionText(m.packages.rows[m.packages.cursor]); got != "~5.4.2 pin" {
		t.Errorf("Requested shows %q", got)
	}
	if effect := afterSettle(m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u'}))); effect != nil || !m.confirmUpdate.active {
		t.Fatalf("u past the hold did not ask: %q", m.ctx.StatusLine)
	}
	question := strings.Join(strings.Fields(text.Strip(m.confirmUpdate.Render())), " ")
	if !strings.Contains(question, "~5.4.2") || !strings.Contains(question, "7.0.2") || !strings.Contains(question, "▸ Cancel ◂") {
		t.Errorf("question:\n%s", question)
	}
	if effect := m.HandleEvent(ui.KeyPress(ui.Key{Code: ui.KeyEnter})); effect != nil || m.confirmUpdate.active {
		t.Fatal("enter on the question did not cancel")
	}
	if data := webManifest(t, root); !strings.Contains(data, `"vite": "~5.4.2"`) {
		t.Fatalf("Cancel moved the hold:\n%s", data)
	}
	afterSettle(m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u'})))
	effect := m.HandleEvent(ui.KeyPress(ui.Key{Code: 'y'}))
	if effect == nil {
		t.Fatalf("yes did nothing: %q", m.ctx.StatusLine)
	}
	if result, ok := effect().(writeResultMsg); !ok || result.err != nil || result.written != 1 {
		t.Fatalf("result %+v", result)
	}
	if data := webManifest(t, root); !strings.Contains(data, `"vite": "~7.0.2"`) {
		t.Errorf("package.json:\n%s", data)
	}
}

// A version picked with v past the hold asks, even where u would move
// inside it.
func TestPickingAVersionPastAHoldAsks(t *testing.T) {
	files, assessments := holdWorkspace()
	m, root := newEcoTestApp(t, files, assessments)
	m.packages.cursor = rowNamed(t, m, "typescript")
	if effect := afterSettle(m, m.applyEcoVersion(selectedRow(m), "7.0.2", scopeSelected)); effect != nil || !m.confirmUpdate.active {
		t.Fatalf("v past the hold did not ask: %q", m.ctx.StatusLine)
	}
	effect := m.HandleEvent(ui.KeyPress(ui.Key{Code: 'y'}))
	if effect == nil {
		t.Fatalf("yes did nothing: %q", m.ctx.StatusLine)
	}
	effect()
	if data := webManifest(t, root); !strings.Contains(data, `"typescript": "~7.0.2"`) {
		t.Errorf("package.json:\n%s", data)
	}
}

// 18.x already allows 18.3.1, and with no lockfile there is nothing inside
// to move; u asks to go past it and keeps the x-range.
func TestUOnAnXRangeWithoutALockfileAsksPastIt(t *testing.T) {
	files, assessments := holdWorkspace()
	m, root := newEcoTestApp(t, files, assessments)
	m.packages.cursor = rowNamed(t, m, "react-dom")
	if effect := afterSettle(m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u'}))); effect != nil || !m.confirmUpdate.active {
		t.Fatalf("u did not ask: %q", m.ctx.StatusLine)
	}
	effect := m.HandleEvent(ui.KeyPress(ui.Key{Code: 'y'}))
	if effect == nil {
		t.Fatalf("yes did nothing: %q", m.ctx.StatusLine)
	}
	effect()
	if data := webManifest(t, root); !strings.Contains(data, `"react-dom": "19.x"`) {
		t.Errorf("package.json:\n%s", data)
	}
}

// An explicitly bounded range is not rewritten: going past it is refused,
// with no question, and the status says to edit it by hand.
func TestGoingPastABoundedRangeIsRefused(t *testing.T) {
	files, assessments := holdWorkspace()
	m, root := newEcoTestApp(t, files, assessments)
	m.packages.cursor = rowNamed(t, m, "prettier")
	for key, press := range map[string]func() ui.Effect{
		"u": func() ui.Effect { return afterSettle(m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u'}))) },
		"v": func() ui.Effect { return afterSettle(m, m.applyEcoVersion(selectedRow(m), "3.6.0", scopeSelected)) },
	} {
		m.ctx.StatusLine = ""
		if effect := press(); effect != nil || m.confirmUpdate.active {
			t.Fatalf("%s past >=3.0.0 <3.3.0 went ahead: %q", key, m.ctx.StatusLine)
		}
		if !strings.Contains(m.ctx.StatusLine, "by hand") {
			t.Errorf("%s status %q", key, m.ctx.StatusLine)
		}
	}
	if data := webManifest(t, root); !strings.Contains(data, `"prettier": ">=3.0.0 <3.3.0"`) {
		t.Errorf("package.json:\n%s", data)
	}
}

// Ctrl+U moves inside holds, crosses the caret, and leaves the holds with
// nothing newer inside, with no question about them, counting them as
// pinned.
func TestCtrlUMovesInsideHoldsAndCountsTheRest(t *testing.T) {
	files, assessments := holdWorkspace()
	m, root := newEcoTestApp(t, files, assessments)
	m.send = nil
	afterSettle(m, m.HandleEvent(ctrl('u')))
	if !m.confirmShown.active {
		t.Fatalf("ctrl+u did not ask: %q", m.ctx.StatusLine)
	}
	if plan := m.confirmShown.plan; len(plan.rows) != 2 || plan.pinned != 3 {
		t.Fatalf("ctrl+u plan: %d rows, %d pinned", len(plan.rows), plan.pinned)
	}
	executeActionCmd(t, m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'y'})))
	if m.confirmUpdate.active {
		t.Fatal("ctrl+u asked about a pin")
	}
	data := webManifest(t, root)
	for _, want := range []string{`"typescript": "~5.4.5"`, `"react": "^19.3.1"`, `"react-dom": "18.x"`, `"vite": "~5.4.2"`, `"prettier": ">=3.0.0 <3.3.0"`} {
		if !strings.Contains(data, want) {
			t.Errorf("ctrl+u: package.json lacks %s:\n%s", want, data)
		}
	}
	if !strings.Contains(m.ctx.StatusLine, "3 pinned") {
		t.Errorf("ctrl+u status %q", m.ctx.StatusLine)
	}
}

// A Cargo ~ hold that already allows u's target moves Cargo.lock alone.
func TestUOnACargoTildeHoldMovesTheLockfileOnly(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("CARGO_HOME", t.TempDir())
	root := t.TempDir()
	manifest := strings.Replace(moveManifest, `serde = "1.0.190"`, `serde = "~1.0.190"`, 1)
	mustWriteFile(t, filepath.Join(root, "Cargo.toml"), manifest)
	mustWriteFile(t, filepath.Join(root, "Cargo.lock"), moveLock)
	m, _, _ := newActionTestApp(t, "")
	a := cargo.New(cargo.Options{Home: t.TempDir(), Env: func(string) string { return "" }})
	projects, warnings := a.Load(root, []string{filepath.Join(root, "Cargo.toml")})
	if len(projects) != 1 || !projects[0].Dependencies[0].Held {
		t.Fatalf("projects %+v, warnings %v", projects, warnings)
	}
	// serde 2.0.0 is usable, but past the hold.
	p := &ecoProject{adapter: a, project: projects[0],
		assessments: []ecosystem.Assessment{{Versions: published(a.Versioning(), "2.0.0", "1.0.200", "1.0.193", "1.0.190")}}}
	m.eco.projects = []*ecoProject{p}
	m.refreshProjectItems()
	m.selectProjectByKey(ecoProjectKey(p))
	m.rebuildPackageRows()
	m.focus = focusPackages
	effect := afterSettle(m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u'})))
	if effect == nil || m.confirmUpdate.active {
		t.Fatalf("u: question %v, status %q", m.confirmUpdate.active, m.ctx.StatusLine)
	}
	written, ok := effect().(writeResultMsg)
	if !ok || written.err != nil || written.written != 0 || len(written.moves) != 1 {
		t.Fatalf("write result = %+v", written)
	}
	if data, _ := os.ReadFile(filepath.Join(root, "Cargo.toml")); string(data) != manifest {
		t.Errorf("Cargo.toml changed:\n%s", data)
	}
}

// Python's ~= stays inside its release series, and an upper bound keeps
// its bound and raises its floor; a version picked past either asks.
func TestUStaysInsidePythonHolds(t *testing.T) {
	files := map[string]string{"svc/requirements.txt": "attrs~=1.4.2\nclick>=1.2,<2\n"}
	v := pypi.Versioning{}
	assessments := map[string]ecosystem.Assessment{
		"attrs": {Versions: published(v, "2.1.0", "1.4.9", "1.4.2")},
		"click": {Versions: published(v, "2.3.0", "1.9.0", "1.2.0")},
	}
	for name, want := range map[string]string{"attrs": "attrs~=1.4.9\nclick>=1.2,<2\n", "click": "attrs~=1.4.2\nclick>=1.9.0,<2\n"} {
		m, root := newEcoTestApp(t, files, assessments)
		pressU(t, m, name)
		if data := readFile(t, filepath.Join(root, "svc", "requirements.txt")); data != want {
			t.Errorf("u on %s:\n%s", name, data)
		}
	}
	m, _ := newEcoTestApp(t, files, assessments)
	m.packages.cursor = rowNamed(t, m, "attrs")
	if effect := afterSettle(m, m.applyEcoVersion(selectedRow(m), "2.1.0", scopeSelected)); effect != nil || !m.confirmUpdate.active {
		t.Fatalf("v past ~= did not ask: %q", m.ctx.StatusLine)
	}
}

// A NuGet float moves past its hold only after a question, and keeps its
// form. A bounded range, whose lowest version restore takes, raises its
// lower bound with u; going past it is refused with the reason.
func TestNuGetHoldsAskOrRefuse(t *testing.T) {
	m, messages, path := newActionTestAppFeed(t, netProject("A", "1.*", "B", "[1.0.0,2.0.0)"), []goldenFeedPackage{registrationPackage("A"), registrationPackage("B")})
	m.selectPackageByName("A")
	if effect := afterSettle(m, m.applyEcoVersion(selectedRow(m), "2.0.0", scopeSelected)); effect != nil || !m.confirmUpdate.active {
		t.Fatalf("v past 1.* did not ask: %q", m.ctx.StatusLine)
	}
	m.HandleEvent(ui.KeyPress(ui.Key{Code: ui.KeyRight}))
	executeActionCmd(t, m, m.HandleEvent(ui.KeyPress(ui.Key{Code: ui.KeyEnter})))
	finishActionReload(t, m, messages)
	if data := readFile(t, path); !strings.Contains(data, `Include="A" Version="2.*"`) {
		t.Fatalf("project:\n%s", data)
	}

	m.selectPackageByName("B")
	if effect := afterSettle(m, m.applyEcoVersion(selectedRow(m), "2.0.0", scopeSelected)); effect != nil || m.confirmUpdate.active {
		t.Fatalf("v past [1.0.0,2.0.0) went ahead: %q", m.ctx.StatusLine)
	}
	if !strings.Contains(m.ctx.StatusLine, "by hand") {
		t.Errorf("status %q", m.ctx.StatusLine)
	}
	m.selectPackageByName("B")
	cmd := afterSettle(m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u'})))
	if m.confirmUpdate.active {
		t.Fatal("u inside the range asked")
	}
	executeActionCmd(t, m, cmd)
	finishActionReload(t, m, messages)
	if data := readFile(t, path); !strings.Contains(data, `Include="B" Version="[1.5.0,2.0.0)"`) {
		t.Errorf("u inside the range:\n%s", data)
	}
}

// The CLI: update --all moves inside holds; --file past a hold exits 4;
// --version inside it is fine; --include-pinned rewrites past it; list's
// JSON says which ranges hold.
func TestCLIRespectsHolds(t *testing.T) {
	root := npmCLIWorkspace(t)
	code, stdout, stderr := runHermetic(t, "update", "--all", "--project", root, "--dry-run", "--format", "json")
	if code != ExitSuccess || !strings.Contains(planSummary(decodePlan(t, stdout)), "update version chalk 4.1.2") {
		t.Fatalf("--all: code %d, plan %s, stderr %s", code, stdout, stderr)
	}
	file := []string{"update", "chalk", "--project", root, "--file", "web/package.json"}
	code, _, stderr = runHermetic(t, append(file, "--version", "6.0.1")...)
	if code != ExitRefused || !strings.Contains(stderr, "pinned at \"~4.1.0\"") || !strings.Contains(stderr, "--include-pinned") {
		t.Fatalf("past the hold: code %d: %s", code, stderr)
	}
	if data := readFile(t, filepath.Join(root, "web", "package.json")); !strings.Contains(data, `"chalk": "~4.1.0"`) {
		t.Fatalf("a refused update wrote:\n%s", data)
	}
	if code, _, stderr = runHermetic(t, append(file, "--version", "4.1.2")...); code != ExitSuccess {
		t.Fatalf("inside the hold: code %d: %s", code, stderr)
	}
	if code, _, stderr = runHermetic(t, append(file, "--version", "6.0.1", "--include-pinned")...); code != ExitSuccess {
		t.Fatalf("--include-pinned: code %d: %s", code, stderr)
	}
	if data := readFile(t, filepath.Join(root, "web", "package.json")); !strings.Contains(data, `"chalk": "~6.0.1"`) {
		t.Errorf("package.json:\n%s", data)
	}

	code, stdout, stderr = runHermetic(t, "list", "--project", root, "--format", "json")
	if code != ExitSuccess {
		t.Fatalf("list: code %d: %s", code, stderr)
	}
	var listed struct {
		Packages []struct {
			Package string `json:"package"`
			Held    *bool  `json:"held"`
		} `json:"packages"`
	}
	if err := json.Unmarshal([]byte(stdout), &listed); err != nil {
		t.Fatal(err)
	}
	held := map[string]bool{}
	for _, p := range listed.Packages {
		if p.Held == nil {
			t.Fatalf("%s has no held field", p.Package)
		}
		held[p.Package] = *p.Held
	}
	if !held["chalk"] || held["lodash"] || held["react"] {
		t.Errorf("held = %v", held)
	}
}

// With nothing newer inside the hold, u's version is past it: a dry run of
// update PACKAGE lists it and names the flag, with --all as with --file, update without a package
// skips it as pinned and counts it, and --include-pinned moves it.
func TestCLIHoldWithNothingNewerInside(t *testing.T) {
	root := npmCLIWorkspace(t)
	mustWriteFile(t, filepath.Join(root, "web", "package.json"), `{"name":"web","dependencies":{"chalk":"~4.1.2"}}`)
	run := func(args ...string) (ExitCode, string, string) {
		return runHermetic(t, append(args, "--project", root, "--dry-run", "--format", "json")...)
	}
	for _, args := range [][]string{{"update", "chalk", "--all"}, {"update", "chalk", "--all", "--latest"}} {
		code, stdout, stderr := run(args...)
		if got := neededText(decodePlan(t, stdout).AlsoUpdates); code != ExitSuccess || got != "chalk 4.1.2 > 6.0.1 pinned" || !strings.Contains(stderr, "pass --include-pinned") {
			t.Errorf("%v: code %d, lists %s: %s", args, code, got, stderr)
		}
	}
	if code, _, stderr := run("update", "chalk", "--file", "web/package.json"); code != ExitSuccess || !strings.Contains(stderr, `chalk is pinned at "~4.1.2"`) {
		t.Errorf("--file: code %d: %s", code, stderr)
	}
	if code, _, stderr := runHermetic(t, "update", "chalk", "--file", "web/package.json", "--project", root); code != ExitRefused || !strings.Contains(stderr, `chalk is pinned at "~4.1.2"`) {
		t.Errorf("the run: code %d: %s", code, stderr)
	}
	code, stdout, stderr := run("update", "--all")
	if code != ExitSuccess || strings.Contains(stdout, "chalk") || !strings.Contains(stderr, "1 outdated pinned range(s) left unchanged") {
		t.Errorf("update --all: code %d, plan %s: %s", code, planSummary(decodePlan(t, stdout)), stderr)
	}
	code, stdout, stderr = run("update", "--all", "--include-pinned")
	if got := planSummary(decodePlan(t, stdout)); code != ExitSuccess || !strings.Contains(got, "update version chalk 6.0.1") {
		t.Errorf("--include-pinned: code %d, plan %s: %s", code, got, stderr)
	}
	code, stdout, stderr = run("update", "chalk", "--file", "web/package.json", "--include-pinned")
	if got := planSummary(decodePlan(t, stdout)); code != ExitSuccess || got != "package.json update version chalk 6.0.1" {
		t.Errorf("--file --include-pinned: code %d, plan %s: %s", code, got, stderr)
	}
}

// A NuGet hold with nothing newer inside, as an npm one: update --all
// leaves it and counts it, and --include-pinned moves it past itself in its
// own form, with --all and with --file.
func TestCLINuGetHoldWithNothingNewerInside(t *testing.T) {
	isolateNuGetUser(t)
	feed := newGoldenFeed(t, []goldenFeedPackage{registrationPackage("A")}, false)
	root := t.TempDir()
	path := filepath.Join(root, "App.csproj")
	mustWriteFile(t, path, `<Project><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="A" Version="1.*"/></ItemGroup></Project>`)
	mustWriteFile(t, filepath.Join(root, "NuGet.Config"), `<configuration><packageSources><clear/><add key="local" value="`+feed.indexURL()+`"/></packageSources></configuration>`)
	code, stdout, stderr := runHermetic(t, "update", "--all", "--project", root, "--dry-run", "--format", "json")
	if got := planSummary(decodePlan(t, stdout)); code != ExitSuccess || strings.Contains(got, "update version") || !strings.Contains(stderr, "1 outdated pinned range(s) left unchanged") {
		t.Fatalf("update --all: code %d, plan %s: %s", code, got, stderr)
	}
	code, stdout, stderr = runHermetic(t, "update", "A", "--all", "--latest", "--project", root, "--dry-run", "--format", "json")
	if got := planSummary(decodePlan(t, stdout)); code != ExitSuccess || got != "App.csproj update version A 2.0.0" || !strings.Contains(stderr, "--include-pinned") {
		t.Errorf("update A --all: code %d, plan %s: %s", code, got, stderr)
	}
	if code, _, stderr = runHermetic(t, "update", "A", "--file", "App.csproj", "--latest", "--project", root, "--format", "json"); code != ExitRefused || !strings.Contains(stderr, "--include-pinned") {
		t.Errorf("update A --file: code %d: %s", code, stderr)
	}
	for _, args := range [][]string{{"update", "--all"}, {"update", "A", "--file", "App.csproj"}} {
		code, stdout, stderr = runHermetic(t, append(args, "--include-pinned", "--project", root, "--format", "json")...)
		if code != ExitSuccess {
			t.Fatalf("%v --include-pinned: code %d: %s %s", args, code, stdout, stderr)
		}
		if data := readFile(t, path); !strings.Contains(data, `Include="A" Version="2.*"`) {
			t.Fatalf("%v --include-pinned wrote:\n%s", args, data)
		}
		mustWriteFile(t, path, `<Project><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="A" Version="1.*"/></ItemGroup></Project>`)
	}
}

// A float admits an older version already and restores the newest it matches:
// no flag writes the older one, and the refusal says so.
func TestCLINuGetVersionInsideAFloatIsRefused(t *testing.T) {
	isolateNuGetUser(t)
	feed := newGoldenFeed(t, []goldenFeedPackage{nugetPackage("A", "1.0.0", "1.2.0", "1.5.0", "2.0.0")}, false)
	root := t.TempDir()
	path := writeCLIProject(t, root, "App", netProject("A", "1.*"))
	before := readFile(t, path)
	mustWriteFile(t, filepath.Join(root, "NuGet.Config"), `<configuration><packageSources><clear/><add key="local" value="`+feed.indexURL()+`"/></packageSources></configuration>`)
	writeAssetsFile(t, path, assetsTarget{framework: "net8.0", refs: map[string]string{"A": "1.5.0"}, libraries: map[string]map[string]string{"A/1.5.0": nil}})
	for _, flags := range [][]string{nil, {"--include-pinned"}} {
		code, _, stderr := runHermetic(t, append([]string{"update", "A", "--version", "1.2.0", "--project", root}, flags...)...)
		if code != ExitRefused || !strings.Contains(stderr, `A is pinned at "1.*", a float that takes the newest version it matches; edit App.csproj by hand to use 1.2.0`) || readFile(t, path) != before {
			t.Errorf("%v: code %d: %s", flags, code, stderr)
		}
	}
}

// A NuGet range with an upper bound has no form to move past it:
// --include-pinned moves inside it, and an update of every package says what it
// passed over.
func TestCLINuGetBoundedRangeSaysWhatItPassesOver(t *testing.T) {
	isolateNuGetUser(t)
	feed := newGoldenFeed(t, []goldenFeedPackage{registrationPackage("A")}, false)
	root := t.TempDir()
	mustWriteFile(t, filepath.Join(root, "App.csproj"), `<Project><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="A" Version="[1.0.0,2.0.0)"/></ItemGroup></Project>`)
	mustWriteFile(t, filepath.Join(root, "NuGet.Config"), `<configuration><packageSources><clear/><add key="local" value="`+feed.indexURL()+`"/></packageSources></configuration>`)
	for _, args := range [][]string{{"update", "A", "--all"}, {"update", "--all"}} {
		code, stdout, stderr := runHermetic(t, append(args, "--include-pinned", "--project", root, "--dry-run", "--format", "json")...)
		if got := planSummary(decodePlan(t, stdout)); code != ExitSuccess || got != "App.csproj update version A 1.5.0" {
			t.Errorf("%v: code %d, plan %s: %s", args, code, got, stderr)
		}
		// The run says what it passes over. One package moves as far as its
		// range goes, as u does.
		if len(args) == 2 && !strings.Contains(stderr, "cannot rewrite") {
			t.Errorf("%v: %s", args, stderr)
		}
	}
	code, _, stderr := runHermetic(t, "update", "A", "--all", "--include-pinned", "--project", root)
	if got := readFile(t, filepath.Join(root, "App.csproj")); code != ExitSuccess || !strings.Contains(got, `Version="[1.5.0,2.0.0)"`) {
		t.Errorf("code %d: %s\n%s", code, stderr, got)
	}
}

// A float of the release with prereleases, "1.0.*-*", holds like "1.0.*":
// update --all leaves it, and list's JSON says it holds. The TUI's u stays
// inside it too, and a version picked past it keeps its form.
func TestNuGetPrereleaseFloatIsAHold(t *testing.T) {
	isolateNuGetUser(t)
	feed := newGoldenFeed(t, []goldenFeedPackage{registrationPackage("A")}, false)
	root := t.TempDir()
	path := filepath.Join(root, "App.csproj")
	mustWriteFile(t, path, `<Project><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="A" Version="1.0.*-*"/></ItemGroup></Project>`)
	mustWriteFile(t, filepath.Join(root, "NuGet.Config"), `<configuration><packageSources><clear/><add key="local" value="`+feed.indexURL()+`"/></packageSources></configuration>`)
	code, stdout, stderr := runHermetic(t, "update", "A", "--all", "--project", root, "--dry-run", "--format", "json")
	if got := decodePlan(t, stdout).AlsoUpdates; code != ExitSuccess || len(got) != 1 || !got[0].Pinned {
		t.Fatalf("update A --all: code %d, asks for %+v: %s", code, got, stderr)
	}
	// list exits 7 here: the test has no dotnet to evaluate the project.
	if _, stdout, stderr = runHermetic(t, "list", "--project", root, "--format", "json"); !strings.Contains(stdout, `"held": true`) {
		t.Fatalf("list: %s %s", stdout, stderr)
	}

	m, messages, _ := newActionTestAppFeed(t, netProject("A", "1.0.*-*"), []goldenFeedPackage{registrationPackage("A")})
	m.selectPackageByName("A")
	if effect := afterSettle(m, m.applyEcoVersion(selectedRow(m), "2.0.0", scopeSelected)); effect != nil || !m.confirmUpdate.active {
		t.Fatalf("v past 1.0.*-* did not ask: %q", m.ctx.StatusLine)
	}
	m.HandleEvent(ui.KeyPress(ui.Key{Code: ui.KeyRight}))
	executeActionCmd(t, m, m.HandleEvent(ui.KeyPress(ui.Key{Code: ui.KeyEnter})))
	finishActionReload(t, m, messages)
	if data := readFile(t, m.eco.projects[0].project.Manifest); !strings.Contains(data, `Include="A" Version="2.0.*-*"`) {
		t.Fatalf("project:\n%s", data)
	}
}
