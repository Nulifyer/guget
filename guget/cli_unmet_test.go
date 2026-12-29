package main

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// A version the stable policy writes that a project's target frameworks
// cannot use is named with them, as is one that stopped building for them.
// The compatible update target takes neither, and says nothing.
func TestStablePolicyWarnsWhatAFrameworkCannotUse(t *testing.T) {
	only10 := []string{"net10.0"}
	feed := []goldenFeedPackage{
		{id: "New", versions: []goldenFeedVersion{feedVersion("1.0.0", built8), feedVersion("2.0.0", only10)}},
		droppedC,
	}
	conditional := `<Project>
  <PropertyGroup><TargetFrameworks>net8.0;net10.0</TargetFrameworks></PropertyGroup>
  <ItemGroup Condition="'$(TargetFramework)' == 'net8.0'"><PackageReference Include="C" Version="9.0.0" /></ItemGroup>
  <ItemGroup Condition="'$(TargetFramework)' == 'net10.0'"><PackageReference Include="New" Version="1.0.0" /></ItemGroup>
</Project>
`
	central := map[string]string{
		"Directory.Packages.props": `<Project><PropertyGroup><ManagePackageVersionsCentrally>true</ManagePackageVersionsCentrally></PropertyGroup><ItemGroup><PackageVersion Include="New" Version="1.0.0" /></ItemGroup></Project>`,
	}
	for name, tf := range map[string]string{"old": "net8.0", "now": "net10.0"} {
		central[name+"/"+name+".csproj"] = `<Project><PropertyGroup><TargetFramework>` + tf + `</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="New" /></ItemGroup></Project>`
	}
	const newOn8 = "New 2.0.0 does not support net8.0 (%s.csproj); restore may fail"
	app := func(frameworks string, refs ...string) map[string]string {
		return map[string]string{"app/app.csproj": droppedProject(frameworks, refs)}
	}
	for _, tc := range []struct {
		name  string
		files map[string]string
		args  []string
		want  []string
	}{
		{"every package", app("net8.0", "New 1.0.0", "C"), []string{"--update-target", "stable"}, []string{strings.ReplaceAll(newOn8, "%s", "app"), "C 11.0.0 has no net8.0 build (app.csproj)"}},
		{"one package", app("net8.0", "New 1.0.0"), []string{"New", "--update-target", "stable"}, []string{"New 2.0.0 does not support net8.0 (app.csproj)"}},
		{"the stable policy", app("net8.0", "New 1.0.0"), []string{"--update-target", "stable"}, []string{strings.ReplaceAll(newOn8, "%s", "app")}},
		{"one of two frameworks", app("net8.0;net10.0", "New 1.0.0"), []string{"--update-target", "stable"}, []string{strings.ReplaceAll(newOn8, "%s", "app")}},
		{"frameworks that can", app("net10.0", "New 1.0.0", "C"), []string{"--update-target", "stable"}, nil},
		{"on a dropped version already", app("net8.0", "C 11.0.0"), []string{"--update-target", "stable"}, nil},
		{"the compatible policy", app("net8.0", "New 1.0.0", "C"), nil, nil},
		{"a shared version", central, []string{"--update-target", "stable"}, []string{strings.ReplaceAll(newOn8, "%s", "old")}},
		{"one project of a shared version", central, []string{"New", "--update-target", "stable", "--file", "now"}, []string{"New 2.0.0 does not support net8.0 (old.csproj)"}},
		{"a reference for one framework", map[string]string{"app/app.csproj": conditional}, []string{"New", "--update-target", "stable"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := linkedCLIRoot(t, tc.files, feed)
			code, stdout, stderr := runHermetic(t, append(append([]string{"update"}, tc.args...), "--project", root, "--format", "json")...)
			if code != ExitSuccess {
				t.Fatalf("code %d: %s", code, stderr)
			}
			checkUnusable(t, decodePlan(t, stdout).Warnings, stderr, tc.want)
		})
	}
	t.Run("add", func(t *testing.T) {
		for id, want := range map[string]string{"New": "New 2.0.0 does not support net8.0 (app.csproj)", "C": "C 11.0.0 has no net8.0 build (app.csproj)"} {
			root := linkedCLIRoot(t, map[string]string{"app/app.csproj": droppedProject("net8.0", nil)}, feed)
			code, stdout, stderr := runHermetic(t, "add", id, "--update-target", "stable", "--project", root, "--format", "json")
			if code != ExitSuccess {
				t.Fatalf("code %d: %s", code, stderr)
			}
			checkUnusable(t, decodePlan(t, stdout).Warnings, stderr, []string{want})
		}
	})
}

// Other ecosystems name the platform the version is not for.
func TestStablePolicyWarnsWhatAPlatformCannotUse(t *testing.T) {
	for _, args := range [][]string{{"update"}, {"update", "vitest"}} {
		root, _ := vitestCLIRoot(t, `{"engines":{"node":">=18"},"devDependencies":{"vitest":"^3.2.4"}}`)
		code, stdout, stderr := runHermetic(t, append(args, "--update-target", "stable", "--project", root, "--format", "json")...)
		if code != ExitSuccess {
			t.Fatalf("%v: code %d: %s", args, code, stderr)
		}
		checkUnusable(t, decodePlan(t, stdout).Warnings, stderr, []string{
			"vitest 4.0.18 needs Node.js >=20, but this project's engines.node (>=18) includes 18.0.0 (package.json)",
		})
	}
}

// Every project of a shared entry is named, by its path where the
// workspace has several of that file name.
func TestStablePolicyNamesEachProjectOfAnEntry(t *testing.T) {
	for _, args := range [][]string{{"update"}, {"update", "vitest"}} {
		root, manifest := vitestCLIRoot(t, `{"name":"root"}`)
		mustWriteFile(t, filepath.Join(root, "pnpm-workspace.yaml"), "packages:\n  - a\n  - b\ncatalog:\n  vitest: ^3.2.4\n")
		mustWriteFile(t, filepath.Join(root, "a", "package.json"), `{"name":"a","dependencies":{"vitest":"catalog:"}}`)
		mustWriteFile(t, filepath.Join(root, "b", "package.json"), `{"name":"b","engines":{"node":">=18"},"dependencies":{"vitest":"catalog:"}}`)
		code, stdout, stderr := runHermetic(t, append(args, "--update-target", "stable", "--project", root, "--format", "json")...)
		if code != ExitSuccess {
			t.Fatalf("%v: code %d: %s %s", args, code, stderr, manifest)
		}
		checkUnusable(t, decodePlan(t, stdout).Warnings, stderr, []string{
			"vitest 4.0.18 needs Node.js >=20, but this project's engines.node (>=18) includes 18.0.0 (b/package.json)",
		})
	}
}

// checkUnusable checks that the warnings about platforms are want, in the
// JSON and once each on stderr.
func checkUnusable(t *testing.T, warnings []string, stderr string, want []string) {
	t.Helper()
	var got []string
	for _, warning := range warnings {
		if strings.Contains(warning, "does not support") || strings.Contains(warning, " build (") || strings.Contains(warning, "Node.js") {
			got = append(got, warning)
		}
	}
	slices.Sort(got)
	want = slices.Sorted(slices.Values(want))
	if !slices.Equal(got, want) {
		t.Errorf("warnings %q\nwant %q", got, want)
	}
	for _, text := range want {
		if n := strings.Count(stderr, text); n != 1 {
			t.Errorf("stderr says %q %d times:\n%s", text, n, stderr)
		}
	}
}
