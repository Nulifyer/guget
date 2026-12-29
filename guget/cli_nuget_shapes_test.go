package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// nugetShape is a workspace add or remove works on: the files it changes,
// what they hold or lose, and what the command says.
type nugetShape struct {
	name  string
	files map[string]string
	args  []string
	code  ExitCode
	// after are texts a file has afterwards, "file: text", or has not,
	// "file: !text".
	after []string
	// rows are the plan rows (planRows), and says texts of stderr.
	rows string
	says []string
}

func sdkProject(items string) string {
	return "<Project Sdk=\"Microsoft.NET.Sdk\">\n  <PropertyGroup>\n    <TargetFramework>net8.0</TargetFramework>\n  </PropertyGroup>\n  <ItemGroup>\n    " + items + "\n  </ItemGroup>\n</Project>\n"
}

func centralFile(items string) string {
	return "<Project>\n  <PropertyGroup>\n    <ManagePackageVersionsCentrally>true</ManagePackageVersionsCentrally>\n  </PropertyGroup>\n  <ItemGroup>\n    " + items + "\n  </ItemGroup>\n</Project>\n"
}

// run runs verb PACKAGE in the shape's workspace, as a dry run and then for
// real: a refusal and a dry run leave every file as it was.
func (s nugetShape) run(t *testing.T, root, verb, pkg string) {
	t.Helper()
	for name, content := range s.files {
		mustWriteFile(t, filepath.Join(root, filepath.FromSlash(name)), content)
	}
	args := append([]string{verb, pkg, "--project", root, "--format", "json"}, s.args...)
	code, stdout, stderr := runHermetic(t, append(args, "--dry-run")...)
	if code != s.code {
		t.Errorf("dry run: code %d, want %d: %s", code, s.code, stderr)
	}
	checkWorkspace(t, root, s.files, nil)
	if got := planRows(root, decodePlan(t, stdout).Changes); got != s.rows {
		t.Errorf("rows\n%s\nwant\n%s", got, s.rows)
	}
	code, _, stderr = runHermetic(t, args...)
	if code != s.code {
		t.Errorf("code %d, want %d: %s", code, s.code, stderr)
	}
	for _, text := range s.says {
		if !strings.Contains(filepath.ToSlash(stderr), text) {
			t.Errorf("stderr does not say %q: %s", text, stderr)
		}
	}
	changed := map[string]bool{}
	for _, check := range s.after {
		name, text, _ := strings.Cut(check, ": ")
		changed[name] = true
		text, not := strings.CutPrefix(text, "!")
		if got := readFile(t, filepath.Join(root, filepath.FromSlash(name))); strings.Contains(got, text) == not {
			t.Errorf("%s: want %s\n%s", name, check, got)
		}
	}
	for name, content := range s.files {
		if !changed[name] && readFile(t, filepath.Join(root, filepath.FromSlash(name))) != content {
			t.Errorf("%s changed", name)
		}
	}
}

// remove takes a reference out of the shapes a .NET project declares it in,
// through the planner of the TUI and the other ecosystems.
func TestRemoveNuGetShapes(t *testing.T) {
	const a, b = `<PackageReference Include="Acme.A" Version="1.0.0" />`, `<PackageReference Include="B" Version="1.0.0" />`
	central := centralFile(`<PackageVersion Include="Acme.A" Version="1.0.0" />`)
	feed := newLockFeed(t)
	for _, shape := range []nugetShape{
		{name: "a project's own", files: map[string]string{"App/App.csproj": sdkProject(a + b)}, args: []string{"--file", "App/App.csproj"},
			after: []string{"App/App.csproj: !Acme.A", "App/App.csproj: " + b}, rows: "App/App.csproj remove reference Acme.A -",
			says: []string{"restore App.csproj with --restore, or later with guget restore --file App/App.csproj"}},
		{name: "a project without it is left alone", files: map[string]string{"App/App.csproj": sdkProject(b), "Web/Web.csproj": sdkProject(a)}, args: []string{"--file", "App", "--file", "Web"},
			after: []string{"Web/Web.csproj: !Acme.A"}, rows: "Web/Web.csproj remove reference Acme.A -"},
		{name: "a central version", files: map[string]string{"Directory.Packages.props": central, "App/App.csproj": sdkProject(`<PackageReference Include="Acme.A" />`)}, args: []string{"--all"},
			after: []string{"App/App.csproj: !Acme.A"}, rows: "App/App.csproj remove reference Acme.A -"},
		{name: "a VersionOverride", files: map[string]string{"Directory.Packages.props": central, "App/App.csproj": sdkProject(`<PackageReference Include="Acme.A" VersionOverride="1.5.0" />`)}, args: []string{"--all"},
			after: []string{"App/App.csproj: !Acme.A"}, rows: "App/App.csproj remove reference Acme.A -"},
		{name: "a GlobalPackageReference", files: map[string]string{"Directory.Packages.props": centralFile(`<GlobalPackageReference Include="Acme.A" Version="1.0.0" />`), "App/App.csproj": sdkProject(b)}, args: []string{"--all"},
			code: ExitRefused, says: []string{"is a GlobalPackageReference in", "remove it from that file for all of them"}},
		{name: "an imported reference", files: map[string]string{"Directory.Build.props": `<Project><ItemGroup>` + a + `</ItemGroup></Project>`, "App/App.csproj": sdkProject(b)}, args: []string{"--all"},
			code: ExitRefused, says: []string{"is inherited by App.csproj from", "no project-owned reference can be removed safely"}},
		{name: "an imported reference beside a project's own", files: map[string]string{"src/Directory.Build.props": `<Project><ItemGroup>` + a + `</ItemGroup></Project>`, "src/App/App.csproj": sdkProject(b), "Web/Web.csproj": sdkProject(a)}, args: []string{"--all"},
			code: ExitPartial, after: []string{"Web/Web.csproj: !Acme.A"}, rows: "Web/Web.csproj remove reference Acme.A -", says: []string{"Acme.A not removed from src/App/App.csproj: package \"Acme.A\" is inherited by App.csproj"}},
		{name: "a conditional reference", files: map[string]string{"App/App.csproj": sdkProject(`<PackageReference Include="Acme.A" Version="1.0.0" Condition="'$(TargetFramework)' == 'net8.0'" />`)}, args: []string{"--all"},
			code: ExitRefused, says: []string{"edit refused: "}},
		{name: "a PackageDownload", files: map[string]string{"App/App.csproj": sdkProject(`<PackageDownload Include="Acme.A" Version="[1.0.0]" />`)}, args: []string{"--all"},
			code: ExitRefused, says: []string{"Acme.A is a PackageDownload in App.csproj; guget does not edit it"}},
		{name: "a lock file", files: map[string]string{"App/App.csproj": sdkProject(a), "App/packages.lock.json": feed.lock(1, "[1.0.0, )", "1.0.0", "Direct")}, args: []string{"--all"},
			after: []string{"App/App.csproj: !Acme.A", "App/packages.lock.json: !Acme.A"}, rows: "App/App.csproj remove reference Acme.A - | App/packages.lock.json update lockfile Acme.A -"},
		{name: "a file projects import", files: map[string]string{"Directory.Packages.props": central, "App/App.csproj": sdkProject(`<PackageReference Include="Acme.A" />`)}, args: []string{"--file", "Directory.Packages.props"},
			code: ExitUsage, says: []string{"--file target is not a discovered project in this workspace: Directory.Packages.props"}},
	} {
		t.Run(shape.name, func(t *testing.T) {
			isolateNuGetUser(t)
			t.Setenv("NUGET_PACKAGES", t.TempDir())
			root := t.TempDir()
			mustWriteFile(t, filepath.Join(root, "NuGet.Config"), `<configuration><packageSources><clear/><add key="local" value="`+feed.URL+`/v3/index.json" allowInsecureConnections="true"/></packageSources></configuration>`)
			shape.run(t, root, "remove", "Acme.A")
		})
	}
}

// A target that cannot be edited does not stop the others in any ecosystem:
// they are written, it is named with its reason, and the exit code is 7.
func TestRemoveWritesTheTargetsItCan(t *testing.T) {
	isolateEcosystemHome(t)
	root := writeWorkspace(t, map[string]string{
		"a/go.mod":  "module example.com/a\n\ngo 1.22\n\nrequire example.com/x v1.0.0\n",
		"a/main.go": "package main\n\nimport _ \"example.com/x\"\n\nfunc main() {}\n",
		"b/go.mod":  "module example.com/b\n\ngo 1.22\n\nrequire example.com/x v1.0.0\n",
		"b/main.go": "package main\n\nfunc main() {}\n",
	})
	code, stdout, stderr := runHermetic(t, "remove", "example.com/x", "--all", "--project", root, "--format", "json")
	doc := decodePlan(t, stdout)
	if code != ExitPartial || doc.Status != "changed" || len(doc.Changed) != 1 || !strings.Contains(strings.Join(doc.Warnings, "\n"), "example.com/x not removed from "+filepath.Join("a", "go.mod")+": ") {
		t.Errorf("code %d, %+v: %s", code, doc, stderr)
	}
	if got, _ := os.ReadFile(filepath.Join(root, "b", "go.mod")); strings.Contains(string(got), "example.com/x") {
		t.Errorf("b/go.mod:\n%s", got)
	}
	if got, _ := os.ReadFile(filepath.Join(root, "a", "go.mod")); !strings.Contains(string(got), "example.com/x") {
		t.Errorf("a/go.mod:\n%s", got)
	}
}
