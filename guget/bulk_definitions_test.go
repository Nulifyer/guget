package main

import (
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	ui "github.com/nulifyer/guget/internal/ui"
)

// definitionsFeed is cond's EF Core in small: Db 3.0.0 is the newest
// netstandard2.0 (net48) can use, 9.0.0 is for net8.0 and needs Cache
// 9.0.0 first.
func definitionsFeed() []goldenFeedPackage {
	return []goldenFeedPackage{
		{id: "Db", versions: []goldenFeedVersion{
			{version: "1.0.0", frameworks: []string{"netstandard2.0"}},
			{version: "3.0.0", frameworks: []string{"netstandard2.0"}},
			{version: "8.0.0", frameworks: []string{"net8.0"}, deps: map[string]string{"Cache": "8.0.0"}},
			{version: "9.0.0", frameworks: []string{"net8.0"}, deps: map[string]string{"Cache": "9.0.0"}},
		}},
		{id: "Cache", versions: []goldenFeedVersion{
			{version: "8.0.0", frameworks: []string{"net8.0"}},
			{version: "9.0.0", frameworks: []string{"net8.0"}},
		}},
	}
}

// definitionsFiles: C defines Db once per framework, 1.0.0 for net48 and
// 8.0.0 for net8.0; E pins Cache to [8.0.0], so its Db stays at 8.0.0.
func definitionsFiles() map[string]string {
	return map[string]string{
		"C/C.csproj": `<Project Sdk="Microsoft.NET.Sdk">
  <PropertyGroup><TargetFrameworks>net48;net8.0</TargetFrameworks></PropertyGroup>
  <ItemGroup Condition="'$(TargetFramework)' == 'net48'">
    <PackageReference Include="Db" Version="1.0.0" />
  </ItemGroup>
  <ItemGroup Condition="'$(TargetFramework)' == 'net8.0'">
    <PackageReference Include="Db" Version="8.0.0" />
  </ItemGroup>
</Project>
`,
		"E/E.csproj": `<Project Sdk="Microsoft.NET.Sdk">
  <PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup>
  <ItemGroup>
    <PackageReference Include="Db" Version="8.0.0" />
    <PackageReference Include="Cache" Version="[8.0.0]" />
  </ItemGroup>
</Project>
`,
	}
}

var dbVersions = regexp.MustCompile(`Include="Db" Version="([^"]+)"`)

func dbVersionsIn(t *testing.T, path string) string {
	t.Helper()
	var out []string
	for _, m := range dbVersions.FindAllStringSubmatch(readFile(t, path), -1) {
		out = append(out, m[1])
	}
	return strings.Join(out, " ")
}

// An update without PACKAGE gives each definition of a file that defines
// the package once per framework its own target, also when the package
// is held back in another project of the run, and never writes one
// version over all of them: the net8.0 definition is not moved down to
// net48's 3.0.0.
func TestUpdateWithoutPackageMovesEachDefinitionWhenNarrowed(t *testing.T) {
	for _, args := range [][]string{{"update", "--all"}, {"update", "--file", "C/C.csproj", "--file", "E/E.csproj"}, {"update", "--file", "C/C.csproj"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			root := linkedCLIRoot(t, definitionsFiles(), definitionsFeed())
			for i, arg := range args {
				if strings.HasSuffix(arg, ".csproj") {
					args[i] = filepath.Join(root, arg)
				}
			}
			code, stdout, stderr := runHermetic(t, append(args, "--project", root, "--format", "json")...)
			if code != ExitSuccess {
				t.Fatalf("code=%d\nstdout=%s\nstderr=%s", code, stdout, stderr)
			}
			if got := dbVersionsIn(t, filepath.Join(root, "C", "C.csproj")); got != "3.0.0 9.0.0" {
				t.Fatalf("C: Db %s, want 3.0.0 9.0.0\nstdout=%s\nstderr=%s", got, stdout, stderr)
			}
			if got := dbVersionsIn(t, filepath.Join(root, "E", "E.csproj")); got != "8.0.0" {
				t.Fatalf("E: Db %s, want 8.0.0", got)
			}
		})
	}
}

// Ctrl+U writes every definition of a package in a file, each its own
// target, as update --all does: Db's two in C.csproj, and the two
// definitions of the property Json takes its version from.
func TestCtrlUMovesEveryDefinitionInAFile(t *testing.T) {
	files := definitionsFiles()
	files["Directory.Build.props"] = `<Project>
  <PropertyGroup>
    <JsonVersion Condition="'$(TargetFramework)' == 'net48'">1.0.0</JsonVersion>
    <JsonVersion Condition="'$(TargetFramework)' != 'net48'">1.0.0</JsonVersion>
  </PropertyGroup>
</Project>
`
	files["C/C.csproj"] = strings.Replace(files["C/C.csproj"], "</Project>", `  <ItemGroup><PackageReference Include="Json" Version="$(JsonVersion)" /></ItemGroup>
</Project>`, 1)
	feed := append(definitionsFeed(), goldenFeedPackage{id: "Json", versions: []goldenFeedVersion{
		{version: "1.0.0", frameworks: []string{"netstandard2.0"}},
		{version: "2.0.0", frameworks: []string{"netstandard2.0"}},
		{version: "3.0.0", frameworks: []string{"net8.0"}},
	}})
	m, messages, root := newActionTestAppFiles(t, files, feed)
	m.selectProjectByKey("")
	m.rebuildPackageRows()
	m.focus = focusPackages
	m.HandleEvent(ctrl('u'))
	executeActionCmd(t, m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'y'})))
	finishActionReload(t, m, messages)
	if got := dbVersionsIn(t, filepath.Join(root, "C", "C.csproj")); got != "3.0.0 9.0.0" {
		t.Fatalf("C: Db %s, want 3.0.0 9.0.0; status %q", got, m.ctx.StatusLine)
	}
	if got := dbVersionsIn(t, filepath.Join(root, "E", "E.csproj")); got != "8.0.0" {
		t.Fatalf("E: Db %s, want 8.0.0", got)
	}
	props := readFile(t, filepath.Join(root, "Directory.Build.props"))
	if !strings.Contains(props, `'net48'">2.0.0<`) || !strings.Contains(props, `'net48'">3.0.0<`) {
		t.Fatalf("Directory.Build.props:\n%s\nstatus %q", props, m.ctx.StatusLine)
	}
}
