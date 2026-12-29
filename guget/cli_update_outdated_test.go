package main

import (
	"context"
	"io"
	"path/filepath"
	"strings"
	"testing"
)

func planSummary(document planDocument) string {
	var rows []string
	for _, change := range document.Changes {
		rows = append(rows, filepath.Base(change.Path)+" "+change.Operation+" "+change.Package+" "+change.Version)
	}
	return strings.Join(rows, " | ")
}

// update without PACKAGE moves every outdated package of the scope to
// its update target (also with --latest). Exact pins are left alone unless --include-pinned
// is given.
func TestUpdateWithoutPackageUpdatesEveryOutdatedPackage(t *testing.T) {
	t.Run("all projects, update target", func(t *testing.T) {
		root, projects := latestWorkspace(t)
		code, stdout, stderr := runHermetic(t, "update", "--all", "--project", root, "--dry-run", "--format", "json")
		document := decodePlan(t, stdout)
		if code != ExitSuccess || document.Status != "dry-run" || document.UpdateTarget == nil || *document.UpdateTarget != "compatible-stable" {
			t.Fatalf("code=%d stdout=%s stderr=%s", code, stdout, stderr)
		}
		if got := planSummary(document); !strings.Contains(got, "Behind.csproj update version Example 2.0.0") || strings.Contains(got, "Pinned.csproj update") {
			t.Fatalf("plan = %s", got)
		}
		if !strings.Contains(strings.Join(document.Warnings, "\n"), "exact pin(s) left unchanged") {
			t.Fatalf("warnings = %q", document.Warnings)
		}
		if projectVersion(t, projects["Behind"]) != "1.0.0" {
			t.Fatal("a dry run wrote a project")
		}
	})
	t.Run("--latest writes the update target, as in v1.12.0", func(t *testing.T) {
		root, _ := latestWorkspace(t)
		code, stdout, stderr := runHermetic(t, "update", "--latest", "--all", "--project", root, "--dry-run", "--format", "json")
		document := decodePlan(t, stdout)
		if code != ExitSuccess || *document.UpdateTarget != "compatible-stable" || !strings.Contains(planSummary(document), "Behind.csproj update version Example 2.0.0") {
			t.Fatalf("code=%d stdout=%s stderr=%s", code, stdout, stderr)
		}
	})
	t.Run("--update-target stable writes the latest stable version", func(t *testing.T) {
		root, projects := latestWorkspace(t)
		code, stdout, stderr := runHermetic(t, "update", "--update-target", "stable", "--all", "--project", root, "--format", "json")
		document := decodePlan(t, stdout)
		if code != ExitSuccess || document.Status != "changed" || *document.UpdateTarget != "stable" {
			t.Fatalf("code=%d stdout=%s stderr=%s", code, stdout, stderr)
		}
		if projectVersion(t, projects["Behind"]) != "3.0.0" || projectVersion(t, projects["Ahead"]) != "3.0.0" || projectVersion(t, projects["Pinned"]) != "[1.0.0]" {
			t.Fatalf("versions: %s %s %s", projectVersion(t, projects["Behind"]), projectVersion(t, projects["Ahead"]), projectVersion(t, projects["Pinned"]))
		}
	})
	t.Run("--file limits the scope; --include-pinned moves pins", func(t *testing.T) {
		root, projects := latestWorkspace(t)
		code, stdout, stderr := runHermetic(t, "update", "--file", projects["Pinned"], "--include-pinned", "--project", root, "--dry-run", "--format", "json")
		document := decodePlan(t, stdout)
		if code != ExitSuccess || planSummary(document) != "Pinned.csproj update version Example 2.0.0" {
			t.Fatalf("code=%d plan=%s stderr=%s", code, planSummary(document), stderr)
		}
	})
	t.Run("nothing outdated", func(t *testing.T) {
		root, projects := latestWorkspace(t)
		code, stdout, stderr := runHermetic(t, "update", "--file", projects["Ahead"], "--project", root, "--format", "json")
		document := decodePlan(t, stdout)
		if code != ExitSuccess || document.Status != "unchanged" || len(document.Changes) != 0 || !strings.Contains(stderr, "no outdated packages") {
			t.Fatalf("code=%d stdout=%s stderr=%s", code, stdout, stderr)
		}
	})
	t.Run("usage errors", func(t *testing.T) {
		root, projects := latestWorkspace(t)
		for _, args := range [][]string{
			{"update", "--all", "--version", "2.0.0"},
			{"update", "--file", projects["Behind"], "--all"},
			{"update", "--file", filepath.Join(root, "Nowhere", "Nowhere.csproj")},
		} {
			code, _, stderr := runHermetic(t, append(args, "--project", root)...)
			if code != ExitUsage {
				t.Errorf("%v: code=%d stderr=%s", args, code, stderr)
			}
		}
	})
}

// Other ecosystems take part through their adapters: npm's u target stays
// in the declared range, and it is the version npm would pick, so the
// update moves package-lock.json alone (npm update).
func TestUpdateWithoutPackageCoversOtherEcosystems(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	resetEcosystemsAfter(t)
	registry, _ := npmRegistry(t, map[string]string{
		"left-pad": `{"name":"left-pad","dist-tags":{"latest":"1.3.0"},"versions":{"1.0.0":{},"1.3.0":{}}}`,
		"shared":   `{"name":"shared","dist-tags":{"latest":"1.0.0"},"versions":{"1.0.0":{}}}`,
	})
	t.Setenv("npm_config_registry", registry.URL+"/")
	useFakeManagers(t, npmManager)
	root := mixedWorkspace(t)
	code, stdout, stderr := runHermetic(t, "update", "--all", "--ecosystem", "npm", "--project", root, "--dry-run", "--restore", "--format", "json")
	document := decodePlan(t, stdout)
	if got := planSummary(document); code != ExitSuccess || !strings.Contains(got, "package-lock.json update lockfile left-pad 1.3.0") {
		t.Fatalf("code=%d plan=%s stderr=%s", code, got, stderr)
	}
	code, stdout, stderr = runHermetic(t, "update", "--file", "web/package.json", "--project", root, "--dry-run", "--restore", "--format", "json")
	if got := planSummary(decodePlan(t, stdout)); code != ExitSuccess || got != "package-lock.json update lockfile left-pad 1.3.0" {
		t.Fatalf("--file: code=%d plan=%s stderr=%s", code, got, stderr)
	}
}

// update without PACKAGE tells its --restore what it wrote, so a project
// whose locked-mode lock file the update invalidated is restored with
// --force-evaluate rather than failing with NU1004; a project the update
// left alone restores as it is.
func TestUpdateWithoutPackageRestoreRegeneratesInvalidatedLockFiles(t *testing.T) {
	root, projects := latestWorkspace(t)
	mustWriteFile(t, filepath.Join(root, "Directory.Build.props"), `<Project><PropertyGroup><RestorePackagesWithLockFile>true</RestorePackagesWithLockFile><RestoreLockedMode>true</RestoreLockedMode></PropertyGroup></Project>`)
	for _, name := range []string{"Behind", "Ahead"} {
		mustWriteFile(t, filepath.Join(filepath.Dir(projects[name]), "packages.lock.json"), `{}`)
	}
	ran := map[string]string{}
	runtime := &cliRuntime{runCommand: func(_ context.Context, name string, args []string, _ io.Reader, _, _ io.Writer) error {
		ran[filepath.Base(args[1])] = name + " " + strings.Join(args, " ")
		return nil
	}}
	code, stdout, stderr := runCLIWith(t, runtime, "update", "--all", "--project", root, "--restore", "--format", "json")
	document := decodePlan(t, stdout)
	if code != ExitSuccess || document.Restore != "succeeded" || projectVersion(t, projects["Behind"]) != "2.0.0" {
		t.Fatalf("code=%d stdout=%s stderr=%s", code, stdout, stderr)
	}
	if got := ran["Behind.csproj"]; got != "dotnet restore "+projects["Behind"]+" --force-evaluate" {
		t.Errorf("Behind restore = %q", got)
	}
	if got := ran["Ahead.csproj"]; got != "dotnet restore "+projects["Ahead"] {
		t.Errorf("Ahead restore = %q", got)
	}
	if !strings.Contains(stderr, "guget: restore "+projects["Behind"]+": locked-mode lock file is regenerated with --force-evaluate") {
		t.Errorf("stderr = %s", stderr)
	}
}

// update --all, with or without PACKAGE, gives each NuGet project its own
// newest usable version when the projects target different frameworks, as
// u does on All Projects, with or without --latest; --update-target stable
// writes the latest stable into both.
func TestUpdateAllGivesEachFrameworkItsOwnTarget(t *testing.T) {
	workspace := func(t *testing.T) (string, string, string) {
		feeds := newTestFeeds(t)
		feeds.add("feed", "Example", testLeaf{Version: "1.0.0"}, testLeaf{Version: "2.0.0", Frameworks: []string{"net8.0"}},
			testLeaf{Version: "3.0.0", Frameworks: []string{"net9.0"}}, testLeaf{Version: "4.0.0", Frameworks: []string{"net9.0"}})
		root := t.TempDir()
		mustWriteFile(t, filepath.Join(root, "NuGet.Config"), feeds.config([]string{"feed"}, nil))
		project := func(name, tfm, version string) string {
			return writeCLIProject(t, root, name, `<Project><PropertyGroup><TargetFramework>`+tfm+`</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="Example" Version="`+version+`" /></ItemGroup></Project>`)
		}
		return root, project("Api", "net9.0", "3.0.0"), project("Tests", "net8.0", "1.0.0")
	}
	for _, args := range [][]string{{"update", "--all"}, {"update", "Example", "--all"}, {"update", "--all", "--latest"}, {"update", "Example", "--all", "--latest"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			root, api, tests := workspace(t)
			code, stdout, stderr := runHermetic(t, append(args, "--project", root, "--format", "json")...)
			if code != ExitSuccess || projectVersion(t, api) != "4.0.0" || projectVersion(t, tests) != "2.0.0" {
				t.Fatalf("code=%d Api %s Tests %s\nstdout=%s\nstderr=%s", code, projectVersion(t, api), projectVersion(t, tests), stdout, stderr)
			}
		})
	}
	t.Run("--update-target stable", func(t *testing.T) {
		root, api, tests := workspace(t)
		code, stdout, stderr := runHermetic(t, "update", "--all", "--update-target", "stable", "--project", root, "--format", "json")
		if code != ExitSuccess || projectVersion(t, api) != "4.0.0" || projectVersion(t, tests) != "4.0.0" {
			t.Fatalf("code=%d Api %s Tests %s\nstdout=%s\nstderr=%s", code, projectVersion(t, api), projectVersion(t, tests), stdout, stderr)
		}
	})
}
