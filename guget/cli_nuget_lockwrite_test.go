package main

import (
	"path/filepath"
	"strings"
	"testing"
)

// An update writes the packages.lock.json of each project it edits, as
// restore would, and runs no dotnet: for a version in the project file
// and for one in a Directory.Packages.props that two projects share.
func TestCLINuGetUpdateWritesTheLockFile(t *testing.T) {
	for _, c := range []struct {
		name, props, ref string
		projects         []string
		lockVersion      int
	}{
		{"project file", "", `<PackageReference Include="Acme.A" Version="1.0.0"/>`, []string{"Locked"}, 1},
		{"central props", `<Project><PropertyGroup><ManagePackageVersionsCentrally>true</ManagePackageVersionsCentrally></PropertyGroup><ItemGroup><PackageVersion Include="Acme.A" Version="1.0.0"/></ItemGroup></Project>`, `<PackageReference Include="Acme.A"/>`, []string{"Locked", "Other"}, 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			isolateNuGetUser(t)
			t.Setenv("NUGET_PACKAGES", t.TempDir())
			feed := newLockFeed(t)
			root := t.TempDir()
			for _, name := range c.projects {
				mustWriteFile(t, filepath.Join(root, name, name+".csproj"), `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework><RestorePackagesWithLockFile>true</RestorePackagesWithLockFile></PropertyGroup><ItemGroup>`+c.ref+`</ItemGroup></Project>`)
				mustWriteFile(t, filepath.Join(root, name, "packages.lock.json"), feed.lock(c.lockVersion, "[1.0.0, )", "1.0.0", "Direct"))
			}
			if c.props != "" {
				mustWriteFile(t, filepath.Join(root, "Directory.Packages.props"), c.props)
			}
			mustWriteFile(t, filepath.Join(root, "NuGet.Config"), `<configuration><packageSources><clear/><add key="local" value="`+feed.URL+`/v3/index.json" allowInsecureConnections="true"/></packageSources></configuration>`)
			// Without a package the plan has the same row for each lock file.
			_, stdout, stderr := runHermetic(t, "update", "--project", root, "--dry-run", "--format", "json")
			if rows := lockRows(decodePlan(t, stdout)); len(rows) != len(c.projects) || !strings.HasPrefix(rows[0], "packages.lock.json Acme.A ") {
				t.Errorf("update --dry-run: rows %q: %s", rows, stderr)
			}
			_, stdout, stderr = runHermetic(t, "update", "Acme.A", "--all", "--version", "1.5.0", "--project", root, "--format", "json")
			doc := decodePlan(t, stdout)
			if doc.Status != "changed" || len(doc.LockfilesBehind) != 0 {
				t.Fatalf("status %q, lockfilesBehind %+v: %s", doc.Status, doc.LockfilesBehind, stderr)
			}
			// The note counts the lock files it wrote among what it changed.
			wrote := map[int]string{1: "project files and Locked/packages.lock.json only", 2: "project files and 2 lockfiles only"}[len(c.projects)]
			if !strings.Contains(stderr, "Guget changes "+wrote+"; restore ") {
				t.Errorf("the note lacks %q: %s", wrote, stderr)
			}
			want := feed.lock(c.lockVersion, "[1.5.0, )", "1.5.0", "Direct")
			for _, name := range c.projects {
				if got := readFile(t, filepath.Join(root, name, "packages.lock.json")); got != want {
					t.Errorf("%s/packages.lock.json:\n%s\nwant\n%s", name, got, want)
				}
			}
		})
	}
}
