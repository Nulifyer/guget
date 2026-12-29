package main

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/libman"
	"github.com/nulifyer/guget/internal/ecosystem/nuget"
	"github.com/nulifyer/guget/internal/ecosystem/pypi"
)

// listedPyPI and listedLibMan are the real adapters with registries that
// list the versions given for each package; "!" marks one the project's
// platform cannot use.
type listedPyPI struct {
	*pypi.Adapter
	versions map[string][]string
}

func (a *listedPyPI) Assess(_ context.Context, projects []ecosystem.Project, emit func(project, dep int, assessment ecosystem.Assessment)) {
	emitListed(a, a.versions, projects, emit)
}

type listedLibMan struct {
	*libman.Adapter
	versions map[string][]string
}

func (a *listedLibMan) Assess(_ context.Context, projects []ecosystem.Project, emit func(project, dep int, assessment ecosystem.Assessment)) {
	emitListed(a, a.versions, projects, emit)
}

func emitListed(a ecosystem.Adapter, versions map[string][]string, projects []ecosystem.Project, emit func(project, dep int, assessment ecosystem.Assessment)) {
	for i, p := range projects {
		for j, dep := range p.Dependencies {
			var list []ecosystem.PublishedVersion
			for _, version := range versions[dep.Name] {
				version, unusable := strings.CutPrefix(version, "!")
				pv := published(a.Versioning(), version)[0]
				if unusable {
					pv.Compat = ecosystem.Incompatible
				}
				list = append(list, pv)
			}
			emit(i, j, ecosystem.Assessment{Versions: list})
		}
	}
}

// lockedWorkspace holds two uv projects, py and other, that lock flask
// 2.2.5 and idna 3.0 inside their ranges and pin pyyaml 5.4, a LibMan
// project, and uv and libman recording on PATH.
func lockedWorkspace(t *testing.T) (root, calls string) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	resetEcosystemsAfter(t)
	versions := map[string][]string{"flask": {"3.0.3", "2.2.5"}, "idna": {"3.7", "3.0"}, "pyyaml": {"6.0.3", "5.4"}, "jquery": {"3.7.1", "3.6.0"}}
	useFakeManagers(t, func(a ecosystem.Adapter) ecosystem.Adapter {
		switch a := a.(type) {
		case *pypi.Adapter:
			return &listedPyPI{a, versions}
		case *libman.Adapter:
			return &listedLibMan{a, versions}
		}
		return a
	})
	root = t.TempDir()
	for _, name := range []string{"py", "other"} {
		mustWriteFile(t, filepath.Join(root, name, "pyproject.toml"),
			"[project]\nname = \""+name+"\"\nversion = \"1.0\"\ndependencies = [\n    \"flask>=2.0\",\n    \"idna>=3.0\",\n    \"pyyaml==5.4\",\n]\n")
		lock := "version = 1\n"
		for _, pkg := range [][2]string{{"flask", "2.2.5"}, {"idna", "3.0"}, {"pyyaml", "5.4"}} {
			lock += "\n[[package]]\nname = \"" + pkg[0] + "\"\nversion = \"" + pkg[1] + "\"\nsource = { registry = \"https://pypi.org/simple\" }\n"
		}
		lock += "\n[[package]]\nname = \"" + name + "\"\nversion = \"1.0\"\nsource = { virtual = \".\" }\ndependencies = [\n    { name = \"flask\" },\n    { name = \"idna\" },\n    { name = \"pyyaml\" },\n]\n"
		mustWriteFile(t, filepath.Join(root, name, "uv.lock"), lock)
	}
	mustWriteFile(t, filepath.Join(root, "site", "libman.json"), `{"version": "1.0", "defaultProvider": "cdnjs", "libraries": [{"library": "jquery@3.6.0", "destination": "wwwroot/lib/jquery"}]}`)
	calls = filepath.Join(t.TempDir(), "calls")
	installFakeTool(t, "uv", "record")
	installFakeTool(t, "libman", "record")
	t.Setenv("GUGET_FAKE_TOOL_LOG", calls)
	return root, calls
}

// changeOf is the plan row of package name in the folder dir, as
// "operation version".
func changeOf(doc planDocument, root, dir, name string) string {
	for _, row := range doc.Changes {
		if row.Package == name && filepath.Dir(row.Path) == filepath.Join(root, dir) {
			return row.Operation + " " + row.Version
		}
	}
	return ""
}

// uv refuses a move that another requirement rules out. The run's other
// changes still reach uv.lock, and the result says what stayed. Only the
// --file target is restored.
func TestUpdateWithoutPackageSurvivesARefusedMove(t *testing.T) {
	root, calls := lockedWorkspace(t)
	t.Setenv("GUGET_FAKE_TOOL_REFUSE", "flask==3.0.3")
	// The run updates py only, and restores it only.
	code, stdout, stderr := runHermetic(t, "update", "--file", "py/pyproject.toml", "--project", root, "--restore", "--format", "json")
	if code != ExitSuccess {
		t.Fatalf("code %d: %s", code, stderr)
	}
	runs := runsIn(t, calls)
	if len(runs) != 2 || slices.ContainsFunc(runs, func(run string) bool { return !strings.HasPrefix(run, "py: uv sync") }) ||
		!strings.Contains(runs[0], "idna==3.7") || !strings.Contains(runs[1], "flask<=3.0.3") || !strings.Contains(runs[1], "idna<=3.7") {
		t.Errorf("runs = %q", runs)
	}
	doc := decodePlan(t, stdout)
	if got := changeOf(doc, root, "py", "flask"); got != "unchanged 2.2.5" {
		t.Errorf("flask: %q", got)
	}
	if !slices.ContainsFunc(doc.Warnings, func(w string) bool {
		return strings.Contains(w, "flask stays at 2.2.5") && strings.Contains(w, "3.0.3")
	}) {
		t.Errorf("warnings = %q", doc.Warnings)
	}
	if doc.Restore != "succeeded" || len(doc.LockfilesBehind) != 0 {
		t.Errorf("restore %q, behind %+v", doc.Restore, doc.LockfilesBehind)
	}
	if strings.Contains(stderr, "no files changed") {
		t.Errorf("stderr contradicts the change:\n%s", stderr)
	}
}

// An update that names the package fails when the version cannot be
// reached: exit 0 would say it was. The declaration has it, the lockfile not.
func TestUpdateOfARefusedMoveFails(t *testing.T) {
	root, _ := lockedWorkspace(t)
	t.Setenv("GUGET_FAKE_TOOL_REFUSE", "flask==3.0.3")
	index := servePython(t, map[string][][2]string{"flask": {{"2.2.5", ""}, {"3.0.3", ""}}, "idna": {{"3.0", ""}, {"3.7", ""}}, "pyyaml": {{"5.4", ""}, {"6.0.3", ""}}}) + "/simple"
	t.Setenv("UV_INDEX_URL", index)
	lockfile := filepath.Join(root, "py", "uv.lock")
	mustWriteFile(t, lockfile, strings.ReplaceAll(readFile(t, lockfile), "https://pypi.org/simple", index))
	code, stdout, stderr := runHermetic(t, "update", "flask", "--version", "3.0.3", "--file", "py/pyproject.toml", "--project", root, "--restore", "--format", "json")
	doc := decodePlan(t, stdout)
	if code != ExitRestore || doc.Error == nil || !strings.Contains(*doc.Error, "flask stays at 2.2.5") || lockRow(doc, "flask") != "" || !slices.ContainsFunc(doc.Changes, func(row nuget.PlanRow) bool { return row.Operation == "unchanged" && row.Version == "2.2.5" }) || len(doc.Changed) != 1 || filepath.Base(doc.Changed[0]) != "pyproject.toml" {
		t.Errorf("code %d, doc %+v: %s", code, doc, stderr)
	}
}

// Cargo moves one crate per run: the refused one is left out, and the next
// commands still run.
func TestCargoRestoreGoesOnWithoutARefusedMove(t *testing.T) {
	resetEcosystemsAfter(t)
	root, calls := cargoMoveWorkspace(t, "record")
	t.Setenv("GUGET_FAKE_TOOL_REFUSE", "--precise")
	code, stdout, stderr := runHermetic(t, "update", "serde", "--project", root, "--file", "Cargo.toml", "--version", "1.0.200", "--restore", "--format", "json")
	if code != ExitRestore {
		t.Errorf("code %d: %s", code, stderr)
	}
	if runs := recordedCalls(t, calls); len(runs) != 4 || !strings.HasSuffix(runs[3], "cargo fetch") {
		t.Errorf("runs = %q", runs)
	}
	if doc := decodePlan(t, stdout); doc.Error == nil || !strings.Contains(*doc.Error, "serde stays at 1.0.193") {
		t.Errorf("error = %v", doc.Error)
	}
}

// A restore that fails for one project leaves only that project behind.
func TestUpdateWithoutPackageListsOnlyTheProjectsLeftBehind(t *testing.T) {
	root, _ := lockedWorkspace(t)
	t.Setenv("GUGET_FAKE_TOOL_FAIL", "other")
	code, stdout, stderr := runHermetic(t, "update", "--all", "--project", root, "--restore", "--format", "json")
	if code != ExitRestore {
		t.Fatalf("code %d: %s", code, stderr)
	}
	doc := decodePlan(t, stdout)
	if len(doc.LockfilesBehind) != 1 || doc.LockfilesBehind[0].Project != "other" {
		t.Errorf("lockfilesBehind = %+v", doc.LockfilesBehind)
	}
	if !slices.Contains(doc.Changed, filepath.Join(root, "py", "uv.lock")) || slices.Contains(doc.Changed, filepath.Join(root, "other", "uv.lock")) {
		t.Errorf("changed = %q", doc.Changed)
	}
	if data, _ := os.ReadFile(filepath.Join(root, "py", "uv.lock")); !strings.Contains(string(data), `version = "3.0.3"`) {
		t.Errorf("py/uv.lock:\n%s", data)
	}
}

// A project without a lockfile waits for a restore, and is no lockfile in
// the count.
func TestUpdateWithoutPackageCountsLockfiles(t *testing.T) {
	root, calls := lockedWorkspace(t)
	code, _, stderr := runHermetic(t, "update", "--all", "--project", root)
	if code != ExitSuccess || !strings.Contains(stderr, "2 lockfiles are behind and 1 project without a lockfile needs a restore") {
		t.Errorf("code %d: %s", code, stderr)
	}
	if runs := recordedCalls(t, calls); runs != nil {
		t.Errorf("ran %q", runs)
	}
}

// The restore after an update of some files covers the targets guget can
// restore, and what their edits reached.
func TestOutdatedRestoreFiles(t *testing.T) {
	root, _ := lockedWorkspace(t)
	mustWriteFile(t, filepath.Join(root, "req", "requirements.txt"), "idna==3.0\n")
	adapter := pypi.New(pypi.Options{})
	at := func(parts ...string) string { return filepath.Join(append([]string{root}, parts...)...) }
	loaded, _ := adapter.Load(root, []string{at("py", "pyproject.toml"), at("py", "uv.lock"), at("other", "pyproject.toml"), at("other", "uv.lock"), at("req", "requirements.txt")})
	targets := map[string]*ecoProject{}
	for _, p := range loaded {
		targets[filepath.Base(filepath.Dir(p.Manifest))] = &ecoProject{adapter: adapter, project: p}
	}
	net := &ecoProject{project: ecosystem.Project{Ecosystem: ecosystem.NuGet, Manifest: "A.csproj"}}
	edited := []string{"pypi"}
	for _, tt := range []struct {
		name    string
		targets []*ecoProject
		edited  []string
		behind  []lockfileBehindRow
		want    []string
	}{
		{"targets only", []*ecoProject{targets["py"]}, edited, nil, []string{at("py", "pyproject.toml")}},
		{"a file they share", []*ecoProject{targets["py"]}, edited, []lockfileBehindRow{{ProjectPath: at("other", "pyproject.toml")}}, []string{at("py", "pyproject.toml"), at("other", "pyproject.toml")}},
		{"one that cannot be restored", []*ecoProject{targets["py"], targets["req"]}, edited, nil, []string{at("py", "pyproject.toml")}},
		{"none that can", []*ecoProject{targets["req"]}, edited, nil, []string{at("req", "requirements.txt")}},
		{"an ecosystem with no edit", []*ecoProject{targets["py"], net}, []string{"nuget"}, nil, []string{"A.csproj"}},
	} {
		got := outdatedRestoreFiles(tt.targets, tt.edited, tt.behind)
		if !slices.Equal(got, tt.want) {
			t.Errorf("%s: %q, want %q", tt.name, got, tt.want)
		}
	}
}

// update of one .NET project, with or without PACKAGE, also restores the
// projects that reference it, as their restore reads its packages, and no
// other project.
func TestUpdateOfAFileRestoresNuGetReferences(t *testing.T) {
	for _, pkg := range []string{"", "A"} {
		t.Run("update "+pkg, func(t *testing.T) {
			isolateNuGetUser(t)
			feed := newGoldenFeed(t, []goldenFeedPackage{registrationPackage("A")}, false)
			root := t.TempDir()
			mustWriteFile(t, filepath.Join(root, "NuGet.Config"), `<configuration><packageSources><clear/><add key="local" value="`+feed.indexURL()+`"/></packageSources></configuration>`)
			for name, items := range map[string]string{"Lib": "", "App": `<ProjectReference Include="../Lib/Lib.csproj"/>`, "Alone": `<PackageReference Include="A" Version="1.0.0"/>`} {
				if name == "Lib" {
					items = `<PackageReference Include="A" Version="1.0.0"/>`
				}
				mustWriteFile(t, filepath.Join(root, name, name+".csproj"), `<Project><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup>`+items+`</ItemGroup></Project>`)
			}
			var ran []string
			runtime := &cliRuntime{runCommand: func(_ context.Context, _ string, args []string, _ io.Reader, _, _ io.Writer) error {
				ran = append(ran, filepath.Base(args[1]))
				return nil
			}}
			args := []string{"update", "--file", "Lib/Lib.csproj", "--project", root, "--restore", "--format", "json"}
			if pkg != "" {
				args = slices.Insert(args, 1, pkg)
			}
			code, stdout, stderr := runCLIWith(t, runtime, args...)
			if doc := decodePlan(t, stdout); code != ExitSuccess || len(doc.Changed) != 1 {
				t.Fatalf("code %d, changed %q: %s", code, doc.Changed, stderr)
			}
			slices.Sort(ran)
			if !slices.Equal(ran, []string{"App.csproj", "Lib.csproj"}) {
				t.Errorf("restored %q", ran)
			}
		})
	}
}

// With nothing newer the project can use, update PACKAGE says what moves it,
// with --all as with --file, and for a held range both flags it takes.
func TestUpdateWithNothingUsableSaysWhatMovesIt(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	resetEcosystemsAfter(t)
	useFakeManagers(t, func(a ecosystem.Adapter) ecosystem.Adapter {
		if a, ok := a.(*pypi.Adapter); ok {
			return &listedPyPI{a, map[string][]string{"django": {"!6.1.4", "4.2.30"}, "flask": {"!3.0.3", "2.2.5"}}}
		}
		return a
	})
	root := t.TempDir()
	mustWriteFile(t, filepath.Join(root, "site", "requirements.txt"), "django~=4.2.30\nflask==2.2.5\n")
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"django", "--all", "--include-pinned"}, "--include-pinned --version 6.1.4 updates django anyway"},
		{[]string{"django", "--file", "site/requirements.txt"}, "--include-pinned --version 6.1.4 updates django anyway"},
		{[]string{"flask", "--all"}, "; --version 3.0.3 updates flask anyway"},
	} {
		code, stdout, stderr := runHermetic(t, append([]string{"update", "--project", root, "--format", "json"}, c.args...)...)
		if doc := decodePlan(t, stdout); code != ExitSuccess || len(doc.Warnings) != 1 || !strings.Contains(doc.Warnings[0], c.want) {
			t.Errorf("%v: code %d, warnings %q: %s", c.args, code, doc.Warnings, stderr)
		}
	}
}

// update without PACKAGE says that the .NET projects it edits need a restore,
// as update PACKAGE does, in its one summary: a project with a lock file Guget
// wrote too, and one that only reads a file it wrote. With --restore, or with
// nothing edited, it says nothing.
func TestUpdateWithoutPackageSaysDotnetProjectsNeedARestore(t *testing.T) {
	const one = "Guget runs no package manager: 1 .NET project needs a restore; pass --restore, or run guget restore later"
	reference := shapeProject(shapeCentralReference)
	for _, tc := range []struct {
		name  string
		files map[string]string
		args  []string
		want  string
	}{
		{"one project", map[string]string{"App/App.csproj": netProject("A", "1.0.0"), "Current/Current.csproj": netProject("A", "2.0.0")}, nil, one},
		{"a dry run", map[string]string{"App/App.csproj": netProject("A", "1.0.0")}, []string{"--dry-run"}, one},
		{"a shared file, one project named", map[string]string{"Directory.Packages.props": shapeCentral, "App/App.csproj": reference, "Lib/Lib.csproj": reference},
			[]string{"--file", "App/App.csproj"}, "2 .NET projects need a restore"},
		{"nothing newer", map[string]string{"App/App.csproj": netProject("A", "2.0.0")}, nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := linkedCLIRoot(t, tc.files, actionTestPackages())
			code, stdout, stderr := runHermetic(t, append([]string{"update", "--project", root, "--format", "json"}, tc.args...)...)
			doc := decodePlan(t, stdout)
			if code != ExitSuccess {
				t.Fatalf("exit %d: %s", code, stderr)
			}
			if tc.want == "" && len(doc.Warnings) > 0 || tc.want != "" && (len(doc.Warnings) != 1 || !strings.Contains(doc.Warnings[0], tc.want) || strings.Count(stderr, tc.want) != 1) {
				t.Errorf("warnings %q, want one with %q\n%s", doc.Warnings, tc.want, stderr)
			}
		})
	}
}

// The summary counts a .NET project once: as a lockfile behind, or as a
// project to restore.
func TestOutdatedLockfileWarningsCountsDotnetProjects(t *testing.T) {
	behind := []lockfileBehindRow{{Lockfile: "/w/uv.lock"}, {}}
	for _, tc := range []struct {
		rows   []lockfileBehindRow
		dotnet int
		want   string
	}{
		{nil, 0, ""},
		{nil, 2, "Guget runs no package manager: 2 .NET projects need a restore;"},
		{behind, 0, "manager: 1 lockfile is behind and 1 project without a lockfile needs a restore;"},
		{behind[:1], 1, "manager: 1 lockfile is behind and 1 .NET project needs a restore;"},
	} {
		if got := strings.Join(outdatedLockfileWarnings(tc.rows, tc.dotnet), "\n"); (got == "") != (tc.want == "") || !strings.Contains(got, tc.want) {
			t.Errorf("%d rows, %d .NET projects: %q, want %q", len(tc.rows), tc.dotnet, got, tc.want)
		}
	}
}

// Moves of several packages in one lockfile can need one another, which a
// package manager that is asked for one alone refuses: the command of each
// makes them all. One move alone names its package.
func TestPendingMovesOfOneLockfileShareACommand(t *testing.T) {
	root, _ := lockedWorkspace(t)
	for _, tc := range []struct {
		args string
		want []string
	}{
		{"update", []string{"guget update --file other/pyproject.toml --restore", "guget update --file py/pyproject.toml --restore"}},
		{"update --update-target stable --file py/pyproject.toml", []string{"guget update --update-target stable --file py/pyproject.toml --restore"}},
		{"update idna --file py/pyproject.toml", []string{"guget update idna --file py/pyproject.toml --restore"}},
	} {
		code, stdout, stderr := runHermetic(t, append(strings.Fields(tc.args), "--ecosystem", "pypi", "--project", root, "--format", "json")...)
		var got []string
		for _, row := range decodePlan(t, stdout).LockfilesBehind {
			for _, move := range row.PendingMoves {
				got = append(got, move.Command)
			}
		}
		slices.Sort(got)
		if got = slices.Compact(got); code != ExitSuccess || !slices.Equal(got, tc.want) {
			t.Errorf("%s: code %d, commands %q, want %q: %s", tc.args, code, got, tc.want, stderr)
		}
	}
	doc := &planDocument{Workspace: root, LockfilesBehind: []lockfileBehindRow{{ProjectPath: filepath.Join(root, "p", "pyproject.toml"), Lockfile: "pdm.lock",
		PendingMoves: []pendingMoveRow{{Package: "urllib3"}, {Package: "requests"}}}}}
	joinMoveCommands(doc, cliArgs{positionals: []string{"urllib3"}})
	if got := doc.LockfilesBehind[0].PendingMoves[0].Command; got != "guget update urllib3 --include-needed --file p/pyproject.toml --restore" {
		t.Errorf("update PACKAGE with one it needs: %q", got)
	}
}
