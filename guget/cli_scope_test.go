package main

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
)

// useNPMDirs is a workspace of npm projects in dirs, each with left-pad.
func useNPMDirs(t *testing.T, dirs ...string) string {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	resetEcosystemsAfter(t)
	useFakeManagers(t, npmManager)
	root := t.TempDir()
	for _, dir := range dirs {
		mustWriteFile(t, filepath.Join(root, dir, "package.json"), `{"name": "p", "dependencies": {"left-pad": "~1.0.0"}}`)
	}
	return root
}

// manifestsWith are the projects under root whose manifest names text.
func manifestsWith(t *testing.T, root, text string, dirs ...string) string {
	t.Helper()
	var out []string
	for _, dir := range dirs {
		data, err := os.ReadFile(filepath.Join(root, dir, "package.json"))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), text) {
			out = append(out, dir)
		}
	}
	return strings.Join(out, " ")
}

// LibMan's CDNs serve npm's packages, so a libman.json takes a name of
// npm's form where no package.json does, also beside .NET projects.
func TestAddTakesNPMNamesToLibMan(t *testing.T) {
	isolateNuGetUser(t)
	dir := t.TempDir()
	npm, cargo, libman := ecosystem.NPM, ecosystem.Cargo, ecosystem.LibMan
	for _, tc := range []struct {
		others []ecosystem.ID
		at     string // the directory of others
		want   ecosystem.ID
	}{
		{[]ecosystem.ID{libman}, "", libman},
		{[]ecosystem.ID{libman}, "web", libman},
		{[]ecosystem.ID{libman, cargo}, "web", libman},
		{[]ecosystem.ID{libman, npm}, "web", npm},
		{[]ecosystem.ID{cargo}, "web", ""},
		{nil, "", ""},
	} {
		var others []*ecoProject
		for _, id := range tc.others {
			others = append(others, &ecoProject{adapter: &fakeManager{}, project: ecosystem.Project{Ecosystem: id, Manifest: filepath.Join(dir, tc.at, string(id), "manifest")}})
		}
		snapshot := &workspaceSnapshot{ProjectDir: dir, ParsedProjects: []*msbuild.ParsedProject{{FilePath: filepath.Join(dir, "A.csproj")}}}
		r := &cliRuntime{stdin: strings.NewReader(""), stdout: io.Discard, stderr: io.Discard}
		inv := &cliInvocation{runtime: r, args: cliArgs{positionals: []string{"@contoso/ui"}}}
		got, code := r.addTargets(context.Background(), inv, &planDocument{Workspace: dir}, cliEcosystemScope{}, others, snapshot, nil, nil)
		want := []string{filepath.Join(dir, tc.at, string(tc.want), "manifest")}
		if tc.want == "" {
			want = nil
		}
		if !slices.Equal(got, want) || (code == ExitRefused) != (want == nil) {
			t.Errorf("with %v in %q: code %d, %q, want %q: %s", tc.others, tc.at, code, got, want, inv.failure)
		}
	}
	// Copies without a libman.json, and a package.json nobody could read,
	// do not make npm's name LibMan's.
	declared := &ecoProject{adapter: &fakeManager{}, project: ecosystem.Project{Ecosystem: libman, Manifest: filepath.Join(dir, "libman.json")}}
	copies := &ecoProject{adapter: &fakeManager{}, project: ecosystem.Project{Ecosystem: libman, Tool: "none", Manifest: filepath.Join(dir, "A.csproj")}}
	crate := &ecoProject{adapter: &fakeManager{}, project: ecosystem.Project{Ecosystem: cargo, Manifest: filepath.Join(dir, "svc", "Cargo.toml")}}
	unread := []unreadManifest{{path: filepath.Join(dir, "package.json"), warning: "cannot read package.json", readers: []ecosystem.ID{npm}}}
	for name, c := range map[string]struct {
		projects []*ecoProject
		unread   []unreadManifest
		code     ExitCode
	}{
		"copies":                 {[]*ecoProject{copies, crate}, nil, ExitRefused},
		"an unread package.json": {[]*ecoProject{declared}, unread, ExitWorkspace},
	} {
		snapshot := &workspaceSnapshot{ProjectDir: dir, ParsedProjects: []*msbuild.ParsedProject{{FilePath: filepath.Join(dir, "A.csproj")}}}
		r := &cliRuntime{stdin: strings.NewReader(""), stdout: io.Discard, stderr: io.Discard}
		inv := &cliInvocation{runtime: r, args: cliArgs{positionals: []string{"@contoso/ui"}}}
		doc := &planDocument{Workspace: dir}
		if got, code := r.addTargets(context.Background(), inv, doc, cliEcosystemScope{}, c.projects, snapshot, c.unread, nil); got != nil || code != c.code {
			t.Errorf("%s: code %d, %q: %s", name, code, got, inv.failure)
		}
	}
}

// add without --file writes to the project in the workspace directory, or
// to the only one below it, and otherwise lists the choices.
func TestAddFindsItsProject(t *testing.T) {
	for _, tc := range []struct {
		name string
		dirs []string
		want string // the projects with is-odd afterwards
		says string // for a refusal
	}{
		{"the project here", []string{"."}, ".", ""},
		{"the project here, not one below", []string{".", "web"}, ".", ""},
		{"the only project below", []string{"web"}, "web", ""},
		{"several below", []string{"api", "web"}, "", "2 projects here could take is-odd; choose with --file: api/package.json, web/package.json"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := useNPMDirs(t, tc.dirs...)
			code, _, stderr := runHermetic(t, "add", "is-odd", "--project", root)
			want := ExitSuccess
			if tc.says != "" {
				want = ExitRefused
			}
			if got := manifestsWith(t, root, "is-odd", tc.dirs...); code != want || got != tc.want || !strings.Contains(stderr, tc.says) {
				t.Errorf("code %d, added to %q, want %d %q: %s", code, got, want, tc.want, stderr)
			}
		})
	}
	// Whoever cannot answer reads every choice in the document.
	t.Run("several below, as data", func(t *testing.T) {
		dirs := []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j", "k", "l"}
		root := useNPMDirs(t, dirs...)
		code, stdout, stderr := runHermetic(t, "add", "is-odd", "--project", root, "--format", "json")
		var doc planDocument
		if err := json.Unmarshal([]byte(stdout), &doc); err != nil {
			t.Fatal(err)
		}
		if code != ExitRefused || len(doc.CouldTake) != len(dirs) || doc.CouldTake[11] != "l/package.json" || !strings.Contains(stderr, "j/package.json (+2 more)") {
			t.Errorf("code %d, couldTake %q: %s", code, doc.CouldTake, stderr)
		}
	})
	t.Run("two ecosystems here", func(t *testing.T) {
		root := useNPMDirs(t, ".")
		writeCLIProject(t, root, ".", `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup></Project>`)
		if code, _, stderr := runHermetic(t, "add", "is-odd", "--project", root); code != ExitRefused || !strings.Contains(stderr, "2 projects here") {
			t.Errorf("code %d: %s", code, stderr)
		}
		if code, _, stderr := runHermetic(t, "add", "is-odd", "--project", root, "--ecosystem", "npm"); code != ExitSuccess || manifestsWith(t, root, "is-odd", ".") != "." {
			t.Errorf("--ecosystem: code %d: %s", code, stderr)
		}
	})
	// A root package.json does not say that a .NET repository's package is
	// npm's, nor may npm's registry hear a private name.
	t.Run("a root package.json with .NET projects below", func(t *testing.T) {
		root := useNPMDirs(t, ".")
		app := filepath.Join(root, "src", "App", "App.csproj")
		mustWriteFile(t, app, `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup></Project>`)
		add := func(args ...string) (ExitCode, string) {
			code, _, stderr := runHermetic(t, append([]string{"add", "--project", root}, args...)...)
			return code, stderr
		}
		if code, stderr := add("is-odd"); code != ExitRefused || !strings.Contains(stderr, "2 projects here could take is-odd; choose with --ecosystem or --file") {
			t.Errorf("is-odd: code %d: %s", code, stderr)
		}
		if code, stderr := add("is-odd", "--ecosystem", "npm"); code != ExitSuccess || manifestsWith(t, root, "is-odd", ".") != "." {
			t.Errorf("--ecosystem npm: code %d: %s", code, stderr)
		}
		if _, stderr := add("@acme/ui"); strings.Contains(stderr, "choose with") || !strings.Contains(stderr, "@acme/ui") {
			t.Errorf("@acme/ui is npm's: %s", stderr)
		}
		mustWriteFile(t, filepath.Join(root, "NuGet.Config"), `<configuration><packageSources><clear/><add key="corp" value="`+newGoldenFeed(t, []goldenFeedPackage{registrationPackage("Contoso.Secret")}, false).indexURL()+`"/></packageSources>
<packageSourceMapping><packageSource key="corp"><package pattern="Contoso.*"/></packageSource></packageSourceMapping></configuration>`)
		if code, stderr := add("Contoso.Secret", "--version", "1.0.0"); code != ExitSuccess || !strings.Contains(readFile(t, app), "Contoso.Secret") {
			t.Errorf("Contoso.Secret: code %d: %s", code, stderr)
		}
	})
	t.Run("a .NET project here with npm below", func(t *testing.T) {
		root := useNPMDirs(t, "ClientApp")
		app := writeCLIProject(t, root, ".", `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup></Project>`)
		useNuGetFeed(t, root, "Serilog")
		if code, _, stderr := runHermetic(t, "add", "Serilog", "--version", "2.0.0", "--project", root); code != ExitSuccess || !strings.Contains(readFile(t, app), "Serilog") {
			t.Errorf("code %d: %s", code, stderr)
		}
	})
	t.Run("requirements.txt before requirements-dev.txt", func(t *testing.T) {
		root := useNPMDirs(t)
		mustWriteFile(t, filepath.Join(root, "requirements.txt"), "a==1.0\n")
		mustWriteFile(t, filepath.Join(root, "requirements-dev.txt"), "-r requirements.txt\nb==1.0\n")
		t.Setenv("PIP_INDEX_URL", servePython(t, map[string][][2]string{"a": {{"1.0", ""}}, "b": {{"1.0", ""}}, "c": {{"1.0", ""}}})+"/simple/")
		code, stdout, stderr := runHermetic(t, "add", "c", "--version", "1.0", "--project", root, "--dry-run")
		if code != ExitSuccess || strings.Contains(stderr, "choose with --file") {
			t.Errorf("%s%s", stdout, stderr)
		}
	})
	t.Run("a root libman.json does not take a name for a project below", func(t *testing.T) {
		root := useNPMDirs(t)
		mustWriteFile(t, filepath.Join(root, "libman.json"), `{"version":"1.0","defaultProvider":"cdnjs","libraries":[]}`)
		app := writeCLIProject(t, root, "App", `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup></Project>`)
		useNuGetFeed(t, root, "Serilog")
		if code, _, stderr := runHermetic(t, "add", "Serilog", "--version", "2.0.0", "--project", root); code != ExitSuccess || !strings.Contains(readFile(t, app), "Serilog") {
			t.Errorf("code %d: %s", code, stderr)
		}
	})
	t.Run("a name of an ecosystem that is not here", func(t *testing.T) {
		root := useNPMDirs(t, "web")
		mustWriteFile(t, filepath.Join(root, "libs", "libman.json"), `{"version":"1.0","defaultProvider":"cdnjs","libraries":[]}`)
		for _, dir := range []string{"web", "libs", "."} {
			for name, eco := range map[string]string{"com.contoso:lib": "maven", "corp.contoso.example/lib": "go"} {
				if code, _, stderr := runHermetic(t, "add", name, "--project", filepath.Join(root, dir)); code != ExitRefused || !strings.Contains(stderr, "no "+eco+" project here takes "+name) {
					t.Errorf("%s in %s: code %d: %s", name, dir, code, stderr)
				}
			}
		}
	})
	t.Run("a libman.json does not compete with the project", func(t *testing.T) {
		root := useNPMDirs(t, ".")
		mustWriteFile(t, filepath.Join(root, "libman.json"), `{"version":"1.0","defaultProvider":"cdnjs","libraries":[]}`)
		if code, _, stderr := runHermetic(t, "add", "is-odd", "--project", root); code != ExitSuccess {
			t.Errorf("code %d: %s", code, stderr)
		}
	})
}

// remove without a scope takes the package from the one project that
// declares it. From several it asks once, or refuses and lists them where
// nobody can answer; --all says yes in advance.
func TestRemoveAsksBeforeSeveralProjects(t *testing.T) {
	both := []string{"api", "web"}
	left := func(t *testing.T, root string, dirs ...string) string {
		return manifestsWith(t, root, "left-pad", dirs...)
	}
	t.Run("one project", func(t *testing.T) {
		root := useNPMDirs(t, "web")
		if code, _, stderr := runHermetic(t, "remove", "left-pad", "--project", root); code != ExitSuccess || left(t, root, "web") != "" {
			t.Errorf("code %d: %s", code, stderr)
		}
	})
	for _, tc := range []struct {
		name, answer, left string
		args               []string
		code               ExitCode
		asks               bool
	}{
		{"yes", "y\n", "", nil, ExitSuccess, true},
		{"no", "\n", "api web", nil, ExitRefused, true},
		{"--all", "", "", []string{"--all"}, ExitSuccess, false},
		{"--file", "", "web", []string{"--file", "api/package.json"}, ExitSuccess, false},
		{"json never asks", "y\n", "api web", []string{"--format", "json"}, ExitRefused, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := useNPMDirs(t, both...)
			code, _, stderr := runCLIWith(t, answerOnTerminal(t, tc.answer), append([]string{"remove", "left-pad", "--project", root}, tc.args...)...)
			if got := left(t, root, both...); code != tc.code || got != tc.left || strings.Contains(stderr, "Remove it from all 2? [y/N]") != tc.asks {
				t.Errorf("code %d, left in %q, want %d %q: %s", code, got, tc.code, tc.left, stderr)
			}
		})
	}
	for _, args := range [][]string{nil, {"--dry-run"}} {
		root := useNPMDirs(t, both...)
		code, stdout, stderr := runHermetic(t, append([]string{"remove", "left-pad", "--project", root, "--format", "json"}, args...)...)
		var doc planDocument
		if err := json.Unmarshal([]byte(stdout), &doc); err != nil {
			t.Fatal(err)
		}
		want := ExitRefused
		if args != nil {
			want = ExitSuccess
		}
		if code != want || strings.Join(doc.RemovesFrom, " ") != "api/package.json web/package.json" || !strings.Contains(stderr, "pass --all") || left(t, root, both...) != "api web" {
			t.Errorf("%v: code %d, removesFrom %q: %s", args, code, doc.RemovesFrom, stderr)
		}
	}
}

// update and restore without a scope cover every project; --file with --all
// is a contradiction.
func TestUpdateAndRestoreCoverEveryProject(t *testing.T) {
	root, projects := latestWorkspace(t)
	code, _, stderr := runHermetic(t, "update", "Example", "--include-pinned", "--project", root)
	if code != ExitSuccess || projectVersion(t, projects["Behind"]) != "2.0.0" || projectVersion(t, projects["Pinned"]) != "[2.0.0]" {
		t.Errorf("update Example: code %d, %s: %s", code, projectVersion(t, projects["Behind"]), stderr)
	}
	root, projects = latestWorkspace(t)
	code, _, stderr = runHermetic(t, "update", "--project", root)
	if code != ExitSuccess || projectVersion(t, projects["Behind"]) != "2.0.0" {
		t.Errorf("update: code %d, %s: %s", code, projectVersion(t, projects["Behind"]), stderr)
	}
	npm := useNPMDirs(t, "api", "web")
	code, stdout, stderr := runHermetic(t, "restore", "--project", npm, "--format", "{{.projectPath}}")
	if code != ExitSuccess || strings.Count(stdout, "package.json") != 2 {
		t.Errorf("restore: code %d, %s: %s", code, stdout, stderr)
	}
	for _, verb := range []string{"update", "remove", "restore"} {
		args := []string{verb, "left-pad", "--all", "--file", "web/package.json", "--project", npm}
		if verb == "restore" {
			args = append(args[:1], args[2:]...)
		}
		if code, _, stderr := runHermetic(t, args...); code != ExitUsage || !strings.Contains(stderr, "not both") {
			t.Errorf("%s: code %d: %s", verb, code, stderr)
		}
	}
}

// --file takes a project's name as guget shows it, or its folder, besides
// the path of its manifest. A name in several folders is refused.
func TestFileNamesAProject(t *testing.T) {
	workspace := func(t *testing.T) string {
		root := useNPMDirs(t)
		npm := func(dir, name, dep string) {
			mustWriteFile(t, filepath.Join(root, dir, "package.json"), `{"name": "`+name+`", "dependencies": {"`+dep+`": "~1.0.0"}}`)
		}
		npm("web", "@acme/web", "left-pad")
		npm("one", "twin", "left-pad")
		npm("two", "twin", "left-pad")
		npm("src/Site", "site", "left-pad")
		for _, name := range []string{"Api", "Site"} {
			mustWriteFile(t, filepath.Join(root, "src", name, name+".csproj"), `<Project><ItemGroup><PackageReference Include="Example" Version="1.0.0" /></ItemGroup></Project>`)
		}
		return root
	}
	for _, tc := range []struct {
		file, pkg, want string
	}{
		{"web/package.json", "left-pad", "web/package.json"},
		{"web", "left-pad", "web/package.json"},
		{"./web/", "left-pad", "web/package.json"},
		{"@acme/web", "left-pad", "web/package.json"},
		{"src/Api", "Example", "src/Api/Api.csproj"},
		{"Api", "Example", "src/Api/Api.csproj"},
		{"api", "Example", "src/Api/Api.csproj"},
		{"Api.csproj", "Example", "src/Api/Api.csproj"},
		// Two projects in one folder: the one that has the package.
		{"src/Site", "left-pad", "src/Site/package.json"},
		{"src/Site", "Example", "src/Site/Site.csproj"},
		{"twin", "left-pad", "2 projects are named twin; choose one by its path: one/package.json, two/package.json"},
		{"nowhere", "left-pad", "not a discovered project in this workspace: nowhere"},
		{"package.json", "left-pad", "not a discovered project"},
	} {
		t.Run(tc.file+" "+tc.pkg, func(t *testing.T) {
			root := workspace(t)
			code, stdout, stderr := runHermetic(t, "remove", tc.pkg, "--file", tc.file, "--project", root, "--dry-run", "--format", "json")
			if strings.Contains(tc.want, " ") { // a refusal
				if code != ExitUsage || !strings.Contains(stderr, tc.want) {
					t.Errorf("code %d: %s", code, stderr)
				}
				return
			}
			var paths []string
			for _, change := range decodePlan(t, stdout).Changes {
				paths = append(paths, relOrAbs(root, change.Path))
			}
			if code != ExitSuccess || strings.Join(paths, " ") != tc.want {
				t.Errorf("code %d, changes %v, want %s: %s", code, paths, tc.want, stderr)
			}
		})
	}
	// Every command that takes --file takes a name.
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"restore", "--file", "@acme/web", "--format", "{{.projectPath}}"}, "web/package.json"},
		{[]string{"restore", "--file", "src/Site", "--ecosystem", "npm", "--format", "{{.projectPath}}"}, "src/Site/package.json"},
		{[]string{"add", "is-odd", "--file", "@acme/web", "--dry-run", "--format", "{{.path}}"}, "web/package.json"},
		{[]string{"graph", "--file", "nobody"}, ""},
	} {
		root := workspace(t)
		code, stdout, stderr := runHermetic(t, append(tc.args, "--project", root)...)
		if tc.want == "" {
			if code != ExitUsage {
				t.Errorf("%v: code %d: %s", tc.args, code, stderr)
			}
		} else if code != ExitSuccess || !strings.HasSuffix(strings.TrimSpace(filepath.ToSlash(stdout)), tc.want) {
			t.Errorf("%v: code %d, %s: %s", tc.args, code, stdout, stderr)
		}
	}
}

// On a terminal, add asks which of several projects it writes to, by
// number. Anything else changes nothing, and JSON output never asks.
func TestAddAsksWhichProject(t *testing.T) {
	const listed = "Add is-odd to which project?\n  1  api/package.json  has it\n  2  site/package.json\n  3  web/package.json\n"
	for _, tc := range []struct {
		name, answer string
		args         []string
		code         ExitCode
		want, says   string
	}{
		{"one", "2\n", nil, ExitSuccess, "site", listed},
		{"several", "2, 3\n", nil, ExitSuccess, "site web", listed},
		{"a dry run", "3\n", []string{"--dry-run"}, ExitSuccess, "", listed},
		{"enter", "\n", nil, ExitRefused, "", "nothing done"},
		{"end of input", "", nil, ExitRefused, "", "nothing done"},
		{"no such number", "2,4\n", nil, ExitUsage, "", "4 is not a number from 1 to 3"},
		{"no number", "web\n", nil, ExitUsage, "", "web is not a number from 1 to 3"},
		{"json", "2\n", []string{"--format", "json"}, ExitRefused, "", "choose with --file"},
		{"named", "", []string{"--file", "web"}, ExitSuccess, "web", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := useNPMDirs(t, "site", "web")
			mustWriteFile(t, filepath.Join(root, "api", "package.json"), `{"name": "p", "dependencies": {"is-odd": "~1.0.0"}}`)
			code, _, stderr := runCLIWith(t, answerOnTerminal(t, tc.answer), append([]string{"add", "is-odd", "--project", root}, tc.args...)...)
			if got := manifestsWith(t, root, "is-odd", "site", "web"); code != tc.code || got != tc.want {
				t.Errorf("code %d, added to %q, want %d %q", code, got, tc.code, tc.want)
			}
			if !strings.Contains(filepath.ToSlash(stderr), tc.says) {
				t.Errorf("stderr %s\nwant %q", stderr, tc.says)
			}
			if asked := strings.Contains(stderr, "which project?"); asked != (len(tc.args) == 0 || tc.args[0] == "--dry-run") {
				t.Errorf("asked %v:\n%s", asked, stderr)
			}
		})
	}
	// A root package.json does not say that npm is meant.
	t.Run("two ecosystems", func(t *testing.T) {
		root := useNPMDirs(t, ".")
		mustWriteFile(t, filepath.Join(root, "src", "App", "App.csproj"), `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup></Project>`)
		code, _, stderr := runCLIWith(t, answerOnTerminal(t, "1\n"), "add", "is-odd", "--project", root)
		if code != ExitSuccess || manifestsWith(t, root, "is-odd", ".") != "." || !strings.Contains(filepath.ToSlash(stderr), "  2  src/App/App.csproj\n") {
			t.Errorf("code %d: %s", code, stderr)
		}
		if code, _, stderr := runCLIWith(t, answerOnTerminal(t, "1,2\n"), "add", "ms", "--project", root); code != ExitUsage || !strings.Contains(stderr, "are of different ecosystems") {
			t.Errorf("both: code %d: %s", code, stderr)
		}
	})
}
