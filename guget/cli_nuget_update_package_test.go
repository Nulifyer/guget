package main

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// update --version writes a version its source unlisted, with a warning, as
// add does: also into a file shared by projects with other sources.
func TestUpdateVersionWritesAnUnlistedVersionWithAWarning(t *testing.T) {
	unlisted := false
	setup := func(t *testing.T, second string) (root string) {
		feeds := newTestFeeds(t)
		for _, feed := range []string{"feed", "other"} {
			feeds.add(feed, "A", testLeaf{Version: "1.0.0"}, testLeaf{Version: "1.1.0", Listed: &unlisted}, testLeaf{Version: "2.0.0"})
		}
		root = t.TempDir()
		mustWriteFile(t, filepath.Join(root, "Directory.Packages.props"), nugetCentral)
		for project, feed := range map[string]string{"one": "feed", "two": second} {
			mustWriteFile(t, filepath.Join(root, project, "NuGet.Config"), feeds.config([]string{feed}, nil))
			mustWriteFile(t, filepath.Join(root, project, project+".csproj"), shapeProject(shapeCentralReference))
		}
		return root
	}
	for _, second := range []string{"feed", "other"} {
		t.Run(second, func(t *testing.T) {
			isolateNuGetUser(t)
			root := setup(t, second)
			code, stdout, stderr := runHermetic(t, "update", "A", "--version", "1.1.0", "--project", root, "--format", "json")
			if code != ExitSuccess || !strings.Contains(centralProps(t, root), `Include="A" Version="1.1.0"`) {
				t.Fatalf("exit %d: %s\n%s", code, stderr, centralProps(t, root))
			}
			if !slices.ContainsFunc(decodePlan(t, stdout).Warnings, func(w string) bool { return strings.Contains(w, "A 1.1.0") && strings.Contains(w, "unlisted") }) {
				t.Errorf("no warning of the unlisted version: %s", stderr)
			}
		})
	}
}

// A source that failed for a package others answered for: nobody can be
// asked, so update PACKAGE writes what the others have, warns and exits 7.
func TestUpdateNuGetPackageWithAFailedSource(t *testing.T) {
	isolateNuGetUser(t)
	feeds := newTestFeeds(t)
	feeds.add("feed", "A", testLeaf{Version: "1.0.0"}, testLeaf{Version: "2.0.0"})
	feeds.add("other", "A", testLeaf{Version: "1.0.0"})
	feeds.failing["other"] = true
	root := t.TempDir()
	mustWriteFile(t, filepath.Join(root, "NuGet.Config"), feeds.config([]string{"feed", "other"}, nil))
	project := writeCLIProject(t, root, "App", netProject("A", "1.0.0"))
	code, stdout, stderr := runHermetic(t, "update", "A", "--project", root, "--format", "json")
	if doc := decodePlan(t, stdout); code != ExitPartial || doc.Status != "changed" || projectVersion(t, project) != "2.0.0" || !strings.Contains(stderr, "other") {
		t.Fatalf("exit %d, status %s, at %s: %s", code, doc.Status, projectVersion(t, project), stderr)
	}
	feeds.failing["feed"] = true
	mustWriteFile(t, project, netProject("A", "1.0.0"))
	code, stdout, stderr = runHermetic(t, "update", "A", "--project", root, "--format", "json")
	if doc := decodePlan(t, stdout); code != ExitSource || len(doc.Changes) != 0 || projectVersion(t, project) != "1.0.0" {
		t.Fatalf("every source failed: exit %d, %+v: %s", code, doc.Changes, stderr)
	}
}

// update PACKAGE names every --file target that does not declare the package,
// and refuses one it cannot edit, as for the other ecosystems.
func TestUpdateNuGetPackageRefusesTargetsItCannotUpdate(t *testing.T) {
	isolateNuGetUser(t)
	feeds := newTestFeeds(t)
	feeds.add("feed", "A", testLeaf{Version: "1.0.0"}, testLeaf{Version: "2.0.0"})
	for _, tc := range []struct{ name, one, two, want string }{
		{"not declared in one", netProject("A", "1.0.0"), netProject("B", "1.0.0"), "A is not declared in two.csproj"},
		{"only downloaded", shapeProject(`<ItemGroup><PackageDownload Include="A" Version="[1.0.0]"/></ItemGroup>`), netProject("A", "1.0.0"), "read-only"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			mustWriteFile(t, filepath.Join(root, "NuGet.Config"), feeds.config([]string{"feed"}, nil))
			args := []string{"update", "A", "--project", root, "--file", "one.csproj"}
			if !strings.Contains(tc.one, "PackageDownload") {
				args = append(args, "--file", "two.csproj")
			}
			mustWriteFile(t, filepath.Join(root, "one.csproj"), tc.one)
			mustWriteFile(t, filepath.Join(root, "two.csproj"), tc.two)
			code, _, stderr := runHermetic(t, args...)
			if code != ExitRefused || !strings.Contains(stderr, tc.want) {
				t.Errorf("exit %d: %s", code, stderr)
			}
			if got := readFile(t, filepath.Join(root, "one.csproj")); got != tc.one {
				t.Errorf("wrote %s", got)
			}
		})
	}
}

// What keeps a .NET package below its newest version is said, and --file says
// which linked projects stay lower.
func TestUpdateNuGetPackageSaysWhatStaysLower(t *testing.T) {
	isolateNuGetUser(t)
	feeds := newTestFeeds(t)
	feeds.add("feed", "A", testLeaf{Version: "1.0.0"}, testLeaf{Version: "2.0.0"})
	root := t.TempDir()
	mustWriteFile(t, filepath.Join(root, "NuGet.Config"), feeds.config([]string{"feed"}, nil))
	for name, content := range linkedPair {
		mustWriteFile(t, filepath.Join(root, filepath.FromSlash(name)), content)
	}
	code, stdout, stderr := runHermetic(t, "update", "A", "--file", filepath.Join("lib", "lib.csproj"), "--project", root, "--format", "json")
	if got := fmt.Sprint(versionsIn(t, filepath.Join(root, "lib", "lib.csproj")), "; ", versionsIn(t, filepath.Join(root, "app", "app.csproj"))); code != ExitSuccess || got != "A 2.0.0; A 1.0.0" {
		t.Fatalf("exit %d, %s: %s", code, got, stderr)
	}
	if !slices.ContainsFunc(decodePlan(t, stdout).Warnings, func(w string) bool { return strings.Contains(w, "app.csproj") && strings.Contains(w, "--all") }) {
		t.Errorf("app.csproj stays lower unsaid: %s", stderr)
	}
}

// --version takes a NuGet range or float, as add does, and writes it as given.
func TestUpdateVersionWritesARange(t *testing.T) {
	for _, tc := range []struct {
		version string
		code    ExitCode
	}{{"[1.0.0,2.0.0)", ExitSuccess}, {"2.*", ExitSuccess}, {"zz", ExitUsage}} {
		root := linkedCLIRoot(t, map[string]string{"App/App.csproj": netProject("A", "1.0.0")}, actionTestPackages())
		code, _, stderr := runHermetic(t, "update", "A", "--version", tc.version, "--project", root)
		want := tc.version
		if tc.code != ExitSuccess {
			want = "1.0.0"
		}
		if got := projectVersion(t, filepath.Join(root, "App", "App.csproj")); code != tc.code || got != want {
			t.Errorf("--version %s: exit %d, wrote %s: %s", tc.version, code, got, stderr)
		}
	}
}
