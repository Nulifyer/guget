package main

import (
	"maps"
	"path/filepath"
	"strings"
	"testing"
)

// bulkLockWorkspace is dependentWorkspace, lib and app with a lock file each,
// with two projects that share a central version, one with a lock file.
func bulkLockWorkspace(t *testing.T, feed *lockFeed) (root string, files []string) {
	t.Helper()
	root, lib, app := dependentWorkspace(t, feed)
	mustWriteFile(t, filepath.Join(root, "central", "Directory.Packages.props"), `<Project><PropertyGroup><ManagePackageVersionsCentrally>true</ManagePackageVersionsCentrally></PropertyGroup><ItemGroup><PackageVersion Include="Acme.A" Version="1.0.0"/></ItemGroup></Project>`)
	for name, locked := range map[string]string{"one": "true", "two": "false"} {
		mustWriteFile(t, filepath.Join(root, "central", name, name+".csproj"), `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework><RestorePackagesWithLockFile>`+locked+`</RestorePackagesWithLockFile></PropertyGroup><ItemGroup><PackageReference Include="Acme.A"/></ItemGroup></Project>`)
	}
	mustWriteFile(t, filepath.Join(root, "central", "one", "packages.lock.json"), feed.lock(2, "[1.0.0, )", "1.0.0", "Direct"))
	return root, []string{lib, app,
		filepath.Join(root, "lib", "packages.lock.json"), filepath.Join(root, "app", "packages.lock.json"),
		filepath.Join(root, "central", "Directory.Packages.props"), filepath.Join(root, "central", "one", "packages.lock.json"),
	}
}

// update --dry-run of a .NET workspace plans the bytes the run writes, lock
// files included, in the same transactions: the central file and the lock file
// of a project that reads it are one.
func TestNuGetBatchWritesWhatItsDryRunPlans(t *testing.T) {
	isolateNuGetUser(t)
	t.Setenv("NUGET_PACKAGES", t.TempDir())
	feed := newLockFeed(t)
	root, files := bulkLockWorkspace(t, feed)
	read := func() map[string]string {
		out := map[string]string{}
		for _, file := range files {
			out[file] = readFile(t, file)
		}
		return out
	}
	before := read()

	snapshot, err := scanWorkspaceWith(root, workspaceScanOptions{})
	if err != nil {
		t.Fatal(err)
	}
	projects := (&cliRuntime{}).loadCLINuGetFiles(snapshot, UpdateTargetCompatibleStable)
	assessCLIEcoProjects(t.Context(), projects, nil)
	settled, unread := settleOutdated(t.Context(), projects, projects, true, false, UpdateTargetCompatibleStable)
	if len(unread) > 0 {
		t.Fatalf("unread %v", unread)
	}
	var ups []ecoUpdate
	for _, p := range settleEcoUpdate(settled, projects, projects, nil, true, false).packages {
		ups = append(ups, p.up)
	}
	dry := writeUpdateBatch(t.Context(), ups, projects, nil)
	if len(dry.refused)+len(dry.failed) != 0 || !maps.Equal(read(), before) {
		t.Fatalf("refused %v, failed %v, or the dry run wrote", dry.refused, dry.failed)
	}
	planned := maps.Clone(before)
	for _, transaction := range dry.transactions {
		written := map[string]bool{}
		for _, change := range transaction.changes {
			if !change.ReadOnly {
				planned[change.Path], written[filepath.Base(change.Path)] = string(change.After), true
			}
		}
		if written["Directory.Packages.props"] && !written["packages.lock.json"] {
			t.Errorf("the central file is written without its project's lock file: %v", written)
		}
	}

	_, stdout, stderr := runHermetic(t, "update", "--project", root, "--dry-run", "--format", "json")
	plan := decodePlan(t, stdout)
	if !maps.Equal(read(), before) {
		t.Fatal("update --dry-run wrote")
	}
	code, stdout, stderr2 := runHermetic(t, "update", "--project", root, "--format", "json")
	doc := decodePlan(t, stdout)
	if code != ExitSuccess || len(doc.Changed) != 5 || len(doc.LockfilesBehind) != 0 {
		t.Fatalf("exit %d, changed %q, lockfilesBehind %+v:\n%s", code, doc.Changed, doc.LockfilesBehind, stderr2)
	}
	if planSummary(plan) != planSummary(doc) || len(plan.LockfilesBehind) != 0 {
		t.Errorf("dry run plans %s, the run made %s, lockfilesBehind %+v\n%s", planSummary(plan), planSummary(doc), plan.LockfilesBehind, stderr)
	}
	got := read()
	for _, file := range files {
		if got[file] != planned[file] {
			t.Errorf("%s:\n%s\nplanned\n%s", file, got[file], planned[file])
		}
	}
	if text := got[files[5]]; text != feed.lock(2, "[1.5.0, )", "1.5.0", "Direct") {
		t.Errorf("central/one/packages.lock.json:\n%s", text)
	}
}

// A .NET project that cannot be written stops no other package's update, of
// its ecosystem or another. The run still ends as a failed write.
func TestAFailedNuGetWriteStopsNoOtherUpdate(t *testing.T) {
	isolateNuGetUser(t)
	t.Setenv("HOME", t.TempDir())
	resetEcosystemsAfter(t)
	registry, _ := npmRegistry(t, map[string]string{"left-pad": `{"name":"left-pad","dist-tags":{"latest":"2.0.0"},"versions":{"1.0.0":{},"2.0.0":{}}}`})
	t.Setenv("npm_config_registry", registry.URL+"/")
	useFakeManagers(t, npmManager)
	feed := newGoldenFeed(t, []goldenFeedPackage{registrationPackage("A"), registrationPackage("B")}, false)
	root := t.TempDir()
	files := map[string]string{
		"NuGet.Config":     `<configuration><packageSources><clear/><add key="local" value="` + feed.indexURL() + `"/></packageSources></configuration>`,
		"one/one.csproj":   droppedProject("net8.0", []string{"A 1.0.0"}),
		"two/two.csproj":   droppedProject("net8.0", []string{"B 1.0.0"}),
		"web/package.json": `{"name": "web", "dependencies": {"left-pad": "^1.0.0"}}`,
	}
	for name, content := range files {
		mustWriteFile(t, filepath.Join(root, filepath.FromSlash(name)), content)
	}
	readOnlyFolder(t, filepath.Join(root, "one"))
	code, stdout, stderr := runHermetic(t, "update", "--project", root, "--update-target", string(UpdateTargetStable), "--format", "json")
	doc := decodePlan(t, stdout)
	if code != ExitWrite || doc.Status != "failed" || !strings.Contains(stderr, "not written in one/one.csproj") {
		t.Errorf("exit %d, status %q:\n%s", code, doc.Status, stderr)
	}
	for name, want := range map[string]string{"one/one.csproj": `"1.0.0"`, "two/two.csproj": `"2.0.0"`, "web/package.json": "^2.0.0"} {
		if got := readFile(t, filepath.Join(root, filepath.FromSlash(name))); !strings.Contains(got, want) {
			t.Errorf("%s lacks %s:\n%s", name, want, got)
		}
	}
}
