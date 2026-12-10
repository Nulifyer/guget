//go:build integration

package main

import (
	"archive/zip"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// TestWhyPathsMatchDotnetNuGetWhy restores a workspace offline from a local
// folder source and compares the paths guget why reads from each
// project.assets.json with the ones dotnet nuget why prints. App targets
// two frameworks, references Mid.B 2.0.0 only for one of them, and has a
// ProjectReference to Lib, whose restore output Directory.Build.props
// moves out of obj/. Each direct package and project reaches each package
// by one shortest path, so dotnet's every path and guget's shortest ones
// are the same set.
func TestWhyPathsMatchDotnetNuGetWhy(t *testing.T) {
	requireIsolatedDotnet(t)
	base := t.TempDir()
	env := isolatedNuGetEnv(base)
	for name, value := range env {
		t.Setenv(name, value)
	}
	feed := filepath.Join(base, "feed")
	writeDependencyPackage(t, feed, "Top.A", "1.0.0", map[string]string{"Mid.B": "1.0.0"})
	writeDependencyPackage(t, feed, "Mid.B", "1.0.0", map[string]string{"Leaf.C": "1.0.0"})
	writeDependencyPackage(t, feed, "Mid.B", "2.0.0", map[string]string{"Leaf.C": "2.0.0"})
	writeDependencyPackage(t, feed, "Leaf.C", "1.0.0", nil)
	writeDependencyPackage(t, feed, "Leaf.C", "2.0.0", nil)

	root := filepath.Join(base, "repo")
	mustWriteFile(t, filepath.Join(root, "NuGet.Config"), oracleConfig(`<packageSources><clear/><add key="local" value="`+feed+`"/></packageSources>`))
	// Targeting packs are not on the local source; the SDK's own are enough
	// for restore.
	mustWriteFile(t, filepath.Join(root, "Directory.Build.props"), `<Project><PropertyGroup>
<EnableTargetingPackDownload>false</EnableTargetingPackDownload>
<NuGetAudit>false</NuGetAudit>
<EnableWindowsTargeting>true</EnableWindowsTargeting>
<BaseIntermediateOutputPath Condition="'$(MSBuildProjectName)' == 'Lib'">$(MSBuildThisFileDirectory)build/Lib/</BaseIntermediateOutputPath>
</PropertyGroup></Project>`)
	app := filepath.Join(root, "App", "App.csproj")
	mustWriteFile(t, app, `<Project Sdk="Microsoft.NET.Sdk">
<PropertyGroup><TargetFrameworks>net10.0;net10.0-windows</TargetFrameworks></PropertyGroup>
<ItemGroup><PackageReference Include="Top.A" Version="1.0.0" /><ProjectReference Include="../Lib/Lib.csproj" /></ItemGroup>
<ItemGroup Condition="'$(TargetFramework)' == 'net10.0-windows'"><PackageReference Include="Mid.B" Version="2.0.0" /></ItemGroup>
</Project>`)
	lib := filepath.Join(root, "Lib", "Lib.csproj")
	mustWriteFile(t, lib, `<Project Sdk="Microsoft.NET.Sdk">
<PropertyGroup><TargetFramework>net10.0</TargetFramework></PropertyGroup>
<ItemGroup><PackageReference Include="Mid.B" Version="1.0.0" /></ItemGroup>
</Project>`)

	if output, err := runDotnet(t, env, root, "restore", app); err != nil {
		t.Fatalf("dotnet restore: %v\n%s", err, output)
	}
	if _, err := os.Stat(filepath.Join(root, "build", "Lib", "project.assets.json")); err != nil {
		t.Fatalf("restore did not write Lib's assets where the fixture moves them: %v", err)
	}
	projects := map[string]struct {
		path       string
		frameworks []string
	}{"App.csproj": {app, []string{"net10.0", "net10.0-windows"}}, "Lib.csproj": {lib, []string{"net10.0"}}}
	packages := []string{"Leaf.C", "Mid.B", "Top.A", "Lib"}
	// dotnet answers first: guget runs with no dotnet on PATH.
	dotnetWhy := map[string]string{}
	for _, pkg := range packages {
		for name, project := range projects {
			output, err := runDotnet(t, env, root, "nuget", "why", project.path, pkg)
			if err != nil {
				t.Fatalf("dotnet nuget why %s %s: %v\n%s", name, pkg, err, output)
			}
			dotnetWhy[name+" "+pkg] = output
		}
	}
	for _, pkg := range packages {
		code, stdout, stderr := runHermetic(t, "why", pkg, "--project", root, "--format", "json")
		if code != ExitSuccess {
			t.Fatalf("guget why %s: code=%d stderr=%s", pkg, code, stderr)
		}
		document := decodeWhy(t, stdout)
		for name, project := range projects {
			output := dotnetWhy[name+" "+pkg]
			want := dotnetWhyPaths(output, pkg, "Lib")
			got := gugetWhyPaths(document, name, project.frameworks)
			t.Logf("%s %s: %q", name, pkg, want)
			if !slices.Equal(got, want) {
				t.Errorf("%s %s:\nguget:  %q\ndotnet: %q\n%s", name, pkg, got, want, output)
			}
		}
	}
}

// writeDependencyPackage writes a .nupkg for net8.0 whose dependencies are
// deps (name → minimum version).
func writeDependencyPackage(t *testing.T, feed, id, version string, deps map[string]string) {
	t.Helper()
	if err := os.MkdirAll(feed, 0o755); err != nil {
		t.Fatal(err)
	}
	var group strings.Builder
	names := make([]string, 0, len(deps))
	for name := range deps {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		fmt.Fprintf(&group, `<dependency id="%s" version="%s" />`, name, deps[name])
	}
	nuspec := `<?xml version="1.0" encoding="utf-8"?><package xmlns="http://schemas.microsoft.com/packaging/2013/05/nuspec.xsd"><metadata><id>` + id +
		`</id><version>` + version + `</version><authors>guget</authors><description>why oracle</description><dependencies><group targetFramework="net8.0">` +
		group.String() + `</group></dependencies></metadata></package>`
	file, err := os.Create(filepath.Join(feed, strings.ToLower(id)+"."+version+".nupkg"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	archive := zip.NewWriter(file)
	for name, content := range map[string]string{id + ".nuspec": nuspec, "lib/net8.0/" + id + ".dll": "probe"} {
		w, err := archive.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
}

// dotnetWhyPaths reads dotnet nuget why's trees as sorted
// "framework: A 1.0.0 > B 2.0.0" lines, one per framework and path to pkg.
// Frameworks whose trees are the same are listed together above one tree.
// A project reference among projects is named alone: SDK 10.0.1xx prints
// it with the project's version, 10.0.4xx without, and guget shows none.
func dotnetWhyPaths(output, pkg string, projects ...string) []string {
	var paths []string
	var frameworks []string
	collecting := false // the next [framework] line starts a new group
	var stack []string
	top := 0
	for _, line := range strings.Split(ansiEscape.ReplaceAllString(output, ""), "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]") {
			if !collecting {
				frameworks = nil
			}
			frameworks = append(frameworks, strings.Trim(trimmed, "[]"))
			collecting = true
			stack = nil
			continue
		}
		branch := strings.Index(line, "── ")
		if branch < 0 {
			continue
		}
		// The tree is indented two columns, and each level four more.
		indent := len([]rune(line[:branch])) - 1
		if collecting {
			top = indent
		}
		depth := (indent - top) / 4
		collecting = false
		name, version := dotnetWhyNode(strings.TrimSpace(line[branch+len("── "):]))
		step := name
		if version != "" && !slices.Contains(projects, name) {
			step += " " + version
		}
		stack = append(stack[:depth], step)
		if strings.EqualFold(name, pkg) {
			for _, framework := range frameworks {
				paths = append(paths, framework+": "+strings.Join(stack, " > "))
			}
		}
	}
	slices.Sort(paths)
	return paths
}

// ansiEscape matches the color codes newer SDKs put around the package
// asked about.
var ansiEscape = regexp.MustCompile("\x1b\\[[0-9;]*m")

// dotnetWhyNode reads one tree node: "Mid.B (v1.0.0)" from SDK 10.0.1xx,
// "Mid.B@1.0.0 (>= 1.0.0)" from 10.0.4xx, or a project name alone.
func dotnetWhyNode(node string) (name, version string) {
	if before, _, ok := strings.Cut(node, " ("); ok && strings.Contains(before, "@") {
		name, version, _ = strings.Cut(before, "@")
		return name, version
	}
	name, version, _ = strings.Cut(node, " (v")
	return name, strings.TrimSuffix(version, ")")
}

// gugetWhyPaths are project's rows of document as dotnetWhyPaths lines. A
// row without frameworks is in every one of frameworks.
func gugetWhyPaths(document whyDocument, project string, frameworks []string) []string {
	var paths []string
	for _, row := range document.Paths {
		if row.Project != project || row.Chain == nil {
			continue
		}
		in := frameworks
		if row.TargetFramework != nil {
			in = strings.Split(*row.TargetFramework, ", ")
		}
		for _, framework := range in {
			paths = append(paths, framework+": "+*row.Chain)
		}
	}
	slices.Sort(paths)
	return paths
}
