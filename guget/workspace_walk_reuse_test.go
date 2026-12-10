package main

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

// Only a reload that guget's own save of files the last walk lists asked
// for, and nothing else, reuses that walk.
func TestReusableWalkOnlyForOwnSavesOfListedFiles(t *testing.T) {
	root := t.TempDir()
	project := filepath.Join(root, "App", "App.csproj")
	mustWriteFile(t, project, "<Project/>")
	props := filepath.Join(root, "Directory.Packages.props")
	mustWriteFile(t, props, "<Project/>")
	walk, err := walkWorkspace(root, workspaceScanOptions{})
	if err != nil {
		t.Fatal(err)
	}
	created := filepath.Join(root, "App", "packages.lock.json")
	save := reloadRequestedMsg{reason: "package files changed", wrote: []string{project, props}}
	cases := []struct {
		name  string
		walk  *workspaceTree
		req   reloadRequestedMsg
		reuse bool
	}{
		{"own save of listed files", walk, save, true},
		{"no walk yet", nil, save, false},
		{"nothing written", walk, reloadRequestedMsg{reason: "package files changed"}, false},
		{"a written file the walk does not list", walk, reloadRequestedMsg{reason: "package files changed", wrote: []string{project, created}}, false},
		{"merged with disk changes", walk, reloadRequestedMsg{reason: "package files changed", wrote: []string{project}, paths: []string{props}}, false},
		{"automatic", walk, reloadRequestedMsg{reason: "package files changed", wrote: []string{project}, automatic: true}, false},
		{"failed save", walk, reloadRequestedMsg{reason: "package files changed", wrote: []string{project}, saveError: errors.New("partial")}, false},
		{"manual", walk, reloadRequestedMsg{reason: manualReloadReason, wrote: []string{project}}, false},
		{"initial", walk, reloadRequestedMsg{reason: initialLoadReason, wrote: []string{project}}, false},
	}
	for _, c := range cases {
		m := &App{lastWalk: c.walk}
		if got := m.reusableWalk(c.req) != nil; got != c.reuse {
			t.Errorf("%s: reuse = %v, want %v", c.name, got, c.reuse)
		}
	}
}

// Merged requests keep the files written only when each request was a
// save alone; any other request makes the merged reload walk.
func TestMergeReloadRequestsKeepsWrittenFilesOnlyFromSaves(t *testing.T) {
	a := reloadRequestedMsg{reason: "package files changed", wrote: []string{"/w/B.csproj"}}
	b := reloadRequestedMsg{reason: "package files changed", wrote: []string{"/w/A.csproj", "/w/B.csproj"}}
	if got := mergeReloadRequests(a, b).wrote; !slices.Equal(got, []string{"/w/A.csproj", "/w/B.csproj"}) {
		t.Fatalf("two saves merged wrote %v", got)
	}
	watcher := reloadRequestedMsg{reason: "disk changes detected", paths: []string{"/w/C.csproj"}, automatic: true}
	if got := mergeReloadRequests(a, watcher).wrote; got != nil {
		t.Fatalf("save then disk change merged wrote %v", got)
	}
	if got := mergeReloadRequests(watcher, a).wrote; got != nil {
		t.Fatalf("disk change then save merged wrote %v", got)
	}
}

// A walk reused after a project was removed lists a project that cannot be
// read; the scan walks again and publishes the workspace as it is.
func TestScanOnReusedWalkFallsBackWhenAListedProjectIsGone(t *testing.T) {
	root := t.TempDir()
	keep := filepath.Join(root, "Keep", "Keep.csproj")
	gone := filepath.Join(root, "Gone", "Gone.csproj")
	for _, path := range []string{keep, gone} {
		mustWriteFile(t, path, `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup></Project>`)
	}
	first, err := scanWorkspaceWith(root, workspaceScanOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(gone); err != nil {
		t.Fatal(err)
	}
	snapshot, err := scanWorkspaceReusingWalk(root, workspaceScanOptions{}, first.walk)
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.ParsedProjects) != 1 || snapshot.ParsedProjects[0].FilePath != keep {
		t.Fatalf("projects %v, want only %s", projectPaths(snapshot), keep)
	}
	if snapshot.walk == first.walk {
		t.Fatal("the snapshot kept the walk that listed the removed project")
	}
}

// On a reused walk the scan still reads every listed file from disk: an
// own save's new bytes are in the snapshot, the same as a full scan's.
func TestScanOnReusedWalkReadsTheSavedFiles(t *testing.T) {
	root, owner := sharedCoherenceFixture(t)
	props := filepath.Join(root, "Directory.Packages.props")
	mustWriteFile(t, props, `<Project><ItemGroup><PackageVersion Include="B" Version="1.0.0"/></ItemGroup></Project>`)
	first, err := scanWorkspaceWith(root, workspaceScanOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := rewriteVersionOfA(owner, "2.0.0"); err != nil {
		t.Fatal(err)
	}
	mustWriteFile(t, props, `<Project><ItemGroup><PackageVersion Include="B" Version="3.0.0"/></ItemGroup></Project>`)
	reused, err := scanWorkspaceReusingWalk(root, workspaceScanOptions{}, first.walk)
	if err != nil {
		t.Fatal(err)
	}
	if reused.walk != first.walk {
		t.Fatal("the scan walked again")
	}
	full, err := scanWorkspaceWith(root, workspaceScanOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !sameWorkspaceInputRevisions(reused.FileRevisions, full.FileRevisions) {
		t.Fatalf("revisions differ:\nreused %v\nfull   %v", reused.FileRevisions, full.FileRevisions)
	}
	assertCoherentVersion(t, reused, "2.0.0")
}

func projectPaths(snapshot *workspaceSnapshot) []string {
	var paths []string
	for _, project := range snapshot.ParsedProjects {
		paths = append(paths, project.FilePath)
	}
	return paths
}

// In the app, the reload after a save reuses the last walk; a reload the
// watcher asks for walks again, so a project created meanwhile appears.
func TestSaveReloadReusesWalkAndWatcherReloadWalksAgain(t *testing.T) {
	m, messages, project := newActionTestApp(t, "")
	root := filepath.Dir(project)
	if m.lastWalk == nil {
		t.Fatal("the initial load kept no walk")
	}
	pump := func(what string) {
		t.Helper()
		deadline := time.After(10 * time.Second)
		for m.ctx.Reloading || m.eco.loading {
			select {
			case e := <-messages:
				m.HandleEvent(e)
			case <-time.After(10 * time.Millisecond):
			case <-deadline:
				t.Fatalf("%s did not finish", what)
			}
		}
	}
	walk := m.lastWalk
	m.HandleEvent(writeResultMsg{reload: true, written: 1, files: []string{project}})
	if !m.ctx.Reloading || m.reusableWalk(m.activeReload) != walk {
		t.Fatal("the reload after a save does not reuse the walk")
	}
	pump("the save's reload")
	if m.lastWalk != walk {
		t.Fatal("the save's reload walked the workspace again")
	}
	added := filepath.Join(root, "Other", "Other.csproj")
	mustWriteFile(t, added, `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup></Project>`)
	m.HandleEvent(watchedWorkspaceChangeMsg{paths: []string{added}, states: map[string]watchedFileState{}})
	if !m.ctx.Reloading {
		t.Fatal("the watcher's change did not reload")
	}
	pump("the watcher's reload")
	if m.lastWalk == walk || !m.lastWalk.lists(added) {
		t.Fatal("the watcher's reload did not walk again")
	}
	found := false
	for _, p := range m.eco.projects {
		if samePath(p.project.Manifest, added) {
			found = true
		}
	}
	if !found {
		t.Fatal("the created project was not loaded")
	}
}
