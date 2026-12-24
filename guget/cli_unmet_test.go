package main

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const mayFail = "restore may fail"

// update --latest-stable writes versions npm refuses together, and says
// which and why. Versions that fit give no warning.
func TestLatestStableWarnsWhatDoesNotFit(t *testing.T) {
	const pinnedUI = `{"devDependencies":{"@vitest/coverage-v8":"^3.2.4","@vitest/ui":"~3.2.4","left-pad":"^3.2.4","vitest":"^3.2.4"}}`
	alone := `{"devDependencies":{"@vitest/coverage-v8":"^3.2.4","@vitest/ui":"^3.2.4","left-pad":"^3.2.4","vitest":"^4.0.18"}}`
	for _, tc := range []struct {
		name, manifest string
		args           []string
		want           string
		warnings       []string
	}{
		{"one package", looseVitest, []string{"vitest"}, alone, []string{
			"vitest 4.0.18 needs @vitest/coverage-v8 >=4.0.18, not ^3.2.4 (package.json); restore may fail",
			"vitest 4.0.18 needs @vitest/ui >=4.0.18, not ^3.2.4 (package.json); restore may fail",
		}},
		{"every package", looseVitest, nil, strings.Replace(movedVitest, `"left-pad":"^3.2.4"`, `"left-pad":"^4.0.18"`, 1), nil},
		{"a pin stays", pinnedUI, nil, strings.Replace(strings.Replace(movedVitest, `"left-pad":"^3.2.4"`, `"left-pad":"^4.0.18"`, 1), `ui":"^4.0.18"`, `ui":"~3.2.4"`, 1), []string{
			"vitest 4.0.18 needs @vitest/ui >=4.0.18, not ~3.2.4 (package.json); restore may fail",
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, path := vitestCLIRoot(t, tc.manifest)
			code, stdout, stderr := runHermetic(t, append(append([]string{"update"}, tc.args...), "--latest-stable", "--project", root, "--format", "json")...)
			if code != ExitSuccess {
				t.Fatalf("code %d: %s", code, stderr)
			}
			if got := readFile(t, path); got != tc.want {
				t.Errorf("package.json %s\nwant %s", got, tc.want)
			}
			checkUnmet(t, decodePlan(t, stdout).Warnings, stderr, tc.warnings)
		})
	}
}

// Both move, and the new version of one caps the other below its own.
func TestLatestStableWarnsWhatANewVersionCaps(t *testing.T) {
	root := t.TempDir()
	mustWriteFile(t, filepath.Join(root, "package.json"), `{"name":"web","devDependencies":{"typescript":"^5.3.0","typescript-eslint":"^7.0.0"}}`)
	npmRegistryWith(t, peerDocs{
		"typescript":        {{"5.3.0", ""}, {"7.0.2", ""}},
		"typescript-eslint": {{"7.0.0", ""}, {"8.7.0", `"typescript":">=4.8.4 <6.1.0"`}},
	})
	code, stdout, stderr := runHermetic(t, "update", "--latest-stable", "--project", root, "--format", "json")
	if code != ExitSuccess {
		t.Fatalf("code %d: %s", code, stderr)
	}
	if got := readFile(t, filepath.Join(root, "package.json")); !strings.Contains(got, `"^7.0.2"`) || !strings.Contains(got, `"^8.7.0"`) {
		t.Errorf("package.json %s", got)
	}
	checkUnmet(t, decodePlan(t, stdout).Warnings, stderr, []string{
		"typescript 7.0.2: typescript-eslint 8.7.0 allows typescript >=4.8.4 <6.1.0 only (package.json); restore may fail",
	})
}

// .NET projects say the same of an installed package's upper limit.
func TestLatestStableWarnsPastANuGetLimit(t *testing.T) {
	for _, args := range [][]string{{"update"}, {"update", "Sub"}} {
		root := linkedCLIRoot(t, limitFiles(), limitFeed(false, true))
		code, stdout, stderr := runHermetic(t, append(args, "--latest-stable", "--project", root, "--format", "json")...)
		if code != ExitSuccess {
			t.Fatalf("%v: code %d: %s", args, code, stderr)
		}
		if got := limitVersionsIn(t, root); got != "Auto 1.0.0, Sub 2.0.0" {
			t.Errorf("%v: versions %s", args, got)
		}
		checkUnmet(t, decodePlan(t, stdout).Warnings, stderr, []string{
			"Sub 2.0.0: Auto 1.0.0 allows Sub < 2.0.0 only (T.csproj); restore may fail",
		})
	}
}

// checkUnmet checks that the warnings about versions that do not fit are
// want, in the JSON and once each on stderr.
func checkUnmet(t *testing.T, warnings []string, stderr string, want []string) {
	t.Helper()
	var got []string
	for _, warning := range warnings {
		if strings.Contains(warning, mayFail) {
			got = append(got, warning)
		}
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("warnings %q\nwant %q", got, want)
	}
	if n := strings.Count(stderr, mayFail); n != len(want) {
		t.Errorf("stderr says it %d times, want %d:\n%s", n, len(want), stderr)
	}
}

// A version --latest-stable writes that a project's target frameworks
// cannot use is named with them, as is one that stopped building for them.
// The compatible update target takes neither, and says nothing.
func TestLatestStableWarnsWhatAFrameworkCannotUse(t *testing.T) {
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
		{"every package", app("net8.0", "New 1.0.0", "C"), []string{"--latest-stable"}, []string{strings.ReplaceAll(newOn8, "%s", "app"), "C 11.0.0 has no net8.0 build (app.csproj)"}},
		{"one package", app("net8.0", "New 1.0.0"), []string{"New", "--latest-stable"}, []string{strings.ReplaceAll(newOn8, "%s", "app")}},
		{"the stable policy", app("net8.0", "New 1.0.0"), []string{"--update-target", "stable"}, []string{strings.ReplaceAll(newOn8, "%s", "app")}},
		{"one of two frameworks", app("net8.0;net10.0", "New 1.0.0"), []string{"--latest-stable"}, []string{strings.ReplaceAll(newOn8, "%s", "app")}},
		{"frameworks that can", app("net10.0", "New 1.0.0", "C"), []string{"--latest-stable"}, nil},
		{"on a dropped version already", app("net8.0", "C 11.0.0"), []string{"--latest-stable"}, nil},
		{"the compatible policy", app("net8.0", "New 1.0.0", "C"), nil, nil},
		{"a shared version", central, []string{"--latest-stable"}, []string{strings.ReplaceAll(newOn8, "%s", "old")}},
		{"one project of a shared version", central, []string{"New", "--latest-stable", "--file", "now"}, []string{strings.ReplaceAll(newOn8, "%s", "old")}},
		{"a reference for one framework", map[string]string{"app/app.csproj": conditional}, []string{"New", "--latest-stable"}, nil},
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
		root := linkedCLIRoot(t, map[string]string{"app/app.csproj": droppedProject("net8.0", nil)}, feed)
		code, stdout, stderr := runHermetic(t, "add", "New", "--latest-stable", "--project", root, "--format", "json")
		if code != ExitSuccess {
			t.Fatalf("code %d: %s", code, stderr)
		}
		checkUnusable(t, decodePlan(t, stdout).Warnings, stderr, []string{strings.ReplaceAll(newOn8, "%s", "app")})
	})
}

// Other ecosystems name the platform the version is not for.
func TestLatestStableWarnsWhatAPlatformCannotUse(t *testing.T) {
	for _, args := range [][]string{{"update"}, {"update", "vitest"}} {
		root, _ := vitestCLIRoot(t, `{"engines":{"node":">=18"},"devDependencies":{"vitest":"^3.2.4"}}`)
		code, stdout, stderr := runHermetic(t, append(args, "--latest-stable", "--project", root, "--format", "json")...)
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
func TestLatestStableNamesEachProjectOfAnEntry(t *testing.T) {
	for _, args := range [][]string{{"update"}, {"update", "vitest"}} {
		root, manifest := vitestCLIRoot(t, `{"name":"root"}`)
		mustWriteFile(t, filepath.Join(root, "pnpm-workspace.yaml"), "packages:\n  - a\n  - b\ncatalog:\n  vitest: ^3.2.4\n")
		mustWriteFile(t, filepath.Join(root, "a", "package.json"), `{"name":"a","dependencies":{"vitest":"catalog:"}}`)
		mustWriteFile(t, filepath.Join(root, "b", "package.json"), `{"name":"b","engines":{"node":">=18"},"dependencies":{"vitest":"catalog:"}}`)
		code, stdout, stderr := runHermetic(t, append(args, "--latest-stable", "--project", root, "--format", "json")...)
		if code != ExitSuccess {
			t.Fatalf("%v: code %d: %s %s", args, code, stderr, manifest)
		}
		checkUnusable(t, decodePlan(t, stdout).Warnings, stderr, []string{
			"vitest 4.0.18 needs Node.js >=20, but this project's engines.node (>=18) includes 18.0.0 (" + filepath.Join("b", "package.json") + ")",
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
