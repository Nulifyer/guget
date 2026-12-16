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
// reached: exit 0 would say it was.
func TestUpdateOfARefusedMoveFails(t *testing.T) {
	root, _ := lockedWorkspace(t)
	t.Setenv("GUGET_FAKE_TOOL_REFUSE", "flask==3.0.3")
	code, stdout, stderr := runHermetic(t, "update", "flask", "--version", "3.0.3", "--file", "py/pyproject.toml", "--project", root, "--restore", "--format", "json")
	doc := decodePlan(t, stdout)
	if code != ExitRestore || doc.Error == nil || !strings.Contains(*doc.Error, "flask stays at 2.2.5") || changeOf(doc, root, "py", "flask") != "unchanged 2.2.5" || len(doc.Changed) != 0 {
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
	if runs := recordedCalls(t, calls); len(runs) != 3 || !strings.HasSuffix(runs[2], "cargo fetch") {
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
	edited := map[string]bool{"pypi": true}
	for _, tt := range []struct {
		name    string
		targets []*ecoProject
		nuget   []string
		edited  map[string]bool
		behind  []lockfileBehindRow
		want    []string
	}{
		{"targets only", []*ecoProject{targets["py"]}, nil, edited, nil, []string{at("py", "pyproject.toml")}},
		{"a file they share", []*ecoProject{targets["py"]}, nil, edited, []lockfileBehindRow{{ProjectPath: at("other", "pyproject.toml")}}, []string{at("py", "pyproject.toml"), at("other", "pyproject.toml")}},
		{"one that cannot be restored", []*ecoProject{targets["py"], targets["req"]}, nil, edited, nil, []string{at("py", "pyproject.toml")}},
		{"none that can", []*ecoProject{targets["req"]}, nil, edited, nil, []string{at("req", "requirements.txt")}},
		{"an ecosystem with no edit", []*ecoProject{targets["py"]}, []string{"A.csproj"}, map[string]bool{"nuget": true}, nil, []string{"A.csproj"}},
	} {
		got := outdatedRestoreFiles(tt.targets, tt.nuget, tt.edited, tt.behind)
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
		{[]string{"django", "--all", "--include-pinned"}, "--include-pinned --latest-stable updates django to 6.1.4"},
		{[]string{"django", "--file", "site/requirements.txt"}, "--include-pinned --latest-stable updates django to 6.1.4"},
		{[]string{"flask", "--all"}, "; --latest-stable updates flask to 3.0.3"},
	} {
		code, stdout, stderr := runHermetic(t, append([]string{"update", "--project", root, "--format", "json"}, c.args...)...)
		if doc := decodePlan(t, stdout); code != ExitSuccess || len(doc.Warnings) != 1 || !strings.Contains(doc.Warnings[0], c.want) {
			t.Errorf("%v: code %d, warnings %q: %s", c.args, code, doc.Warnings, stderr)
		}
	}
}
