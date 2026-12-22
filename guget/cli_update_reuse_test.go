package main

import (
	"crypto/sha256"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem/nuget/feed"
	"github.com/nulifyer/guget/internal/edit"
)

func propsWith(version string) string {
	return `<Project><ItemGroup><PackageVersion Include="Alpha" Version="` + version + `" /></ItemGroup></Project>`
}

func alphaVersion(t *testing.T, snapshot *workspaceSnapshot) string {
	t.Helper()
	for _, project := range snapshot.ParsedProjects {
		for ref := range project.Packages {
			if ref.Name == "Alpha" {
				return ref.Version.String()
			}
		}
	}
	t.Fatal("no Alpha reference")
	return ""
}

func writePlan(t *testing.T, changes ...edit.Change) edit.Plan {
	t.Helper()
	plan, err := edit.NewPlan(changes...)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := plan.Apply(); err != nil {
		t.Fatal(err)
	}
	return plan
}

// A nested update reads the last scan while no input changed, scans on its
// walk after guget's own write of a file the walk lists, and walks again
// after any other change.
func TestBulkShareScansOnlyWhatChanged(t *testing.T) {
	root := t.TempDir()
	project := filepath.Join(root, "App", "App.csproj")
	props := filepath.Join(root, "Directory.Packages.props")
	mustWriteFile(t, project, `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework><ManagePackageVersionsCentrally>true</ManagePackageVersionsCentrally></PropertyGroup><ItemGroup><PackageReference Include="Alpha" /></ItemGroup></Project>`)
	mustWriteFile(t, props, propsWith("1.0.0"))
	options := workspaceScanOptions{AllowEcosystemOnly: true}
	b := &bulkShare{}
	first, err := b.scan(root, options)
	if err != nil {
		t.Fatal(err)
	}
	if again, err := b.scan(root, options); err != nil || again != first {
		t.Fatalf("unchanged workspace scanned again (%v)", err)
	}
	// NuGet-only commands accept fewer workspaces: theirs serves one that
	// accepts more, not the other way round.
	if other, err := b.scan(root, workspaceScanOptions{}); err != nil || other == first {
		t.Fatalf("a scan accepting more served one accepting fewer (%v)", err)
	}
	first, err = b.scan(root, options)
	if err != nil {
		t.Fatal(err)
	}

	b.wrotePlan(writePlan(t, mustChange(t, props, propsWith("1.0.0"), propsWith("2.0.0"))))
	second, err := b.scan(root, options)
	if err != nil {
		t.Fatal(err)
	}
	if second == first || second.walk != first.walk {
		t.Fatalf("guget's own write: new snapshot %v, same walk %v", second != first, second.walk == first.walk)
	}
	if got := alphaVersion(t, second); got != "2.0.0" {
		t.Fatalf("Alpha after the write = %s", got)
	}

	// A change guget did not make: the walk may be out of date too.
	mustWriteFile(t, props, propsWith("3.0.0"))
	third, err := b.scan(root, options)
	if err != nil {
		t.Fatal(err)
	}
	if third == second || third.walk == second.walk || alphaVersion(t, third) != "3.0.0" {
		t.Fatalf("external change: new snapshot %v, new walk %v, Alpha %s", third != second, third.walk != second.walk, alphaVersion(t, third))
	}

	// A file guget created is not on the walk.
	created, err := edit.NewCreation(filepath.Join(root, "App", "packages.lock.json"), []byte("{}"))
	if err != nil {
		t.Fatal(err)
	}
	b.wrotePlan(writePlan(t, created, mustChange(t, props, propsWith("3.0.0"), propsWith("4.0.0"))))
	fourth, err := b.scan(root, options)
	if err != nil {
		t.Fatal(err)
	}
	if fourth.walk == third.walk || alphaVersion(t, fourth) != "4.0.0" {
		t.Fatalf("after a creation: new walk %v, Alpha %s", fourth.walk != third.walk, alphaVersion(t, fourth))
	}

	// Another root is another workspace.
	if _, err := b.scan(filepath.Join(root, "App"), options); err != nil {
		t.Fatal(err)
	}
	if b.root != filepath.Join(root, "App") {
		t.Fatalf("root %s", b.root)
	}
}

func mustChange(t *testing.T, path, before, after string) edit.Change {
	t.Helper()
	change, err := edit.NewChange(path, []byte(before), []byte(after))
	if err != nil {
		t.Fatal(err)
	}
	return change
}

// NuGet metadata is kept only when every source answered, and only for the
// source configuration it was fetched under.
func TestBulkShareKeepsMetadataOnlyWhenComplete(t *testing.T) {
	snapshot := &workspaceSnapshot{InputRevisions: map[string][sha256.Size]byte{"/w/nuget.config": {1}}}
	b := &bulkShare{}
	key := metadataKey(metadataRequest{ID: "Alpha"}, []int{0})
	if key != metadataKey(metadataRequest{ID: "alpha"}, []int{0}) || key == metadataKey(metadataRequest{ID: "Alpha", Unaudited: true}, []int{0}) || key == metadataKey(metadataRequest{ID: "Alpha"}, []int{0, 1}) {
		t.Fatal("metadataKey ignores the case of the ID only")
	}
	answered := map[int]feed.PackageMetadata{0: {Info: &feed.PackageInfo{ID: "Alpha"}}}
	b.keepMetadata(snapshot, key, answered)
	if got, ok := b.cachedMetadata(snapshot, key); !ok || got[0].Info != answered[0].Info {
		t.Fatal("complete metadata not kept")
	}
	for name, failed := range map[string]feed.PackageMetadata{
		"error":          {Err: errors.New("not found")},
		"source failure": {Info: &feed.PackageInfo{}, Failures: []feed.SourceFailure{{}}},
		"audit failure":  {Info: &feed.PackageInfo{}, AuditFailures: []feed.SourceFailure{{}}},
	} {
		other := metadataKey(metadataRequest{ID: name}, []int{0})
		b.keepMetadata(snapshot, other, map[int]feed.PackageMetadata{0: failed})
		if _, ok := b.cachedMetadata(snapshot, other); ok {
			t.Errorf("%s kept", name)
		}
	}
	changed := &workspaceSnapshot{InputRevisions: map[string][sha256.Size]byte{"/w/nuget.config": {2}}}
	if _, ok := b.cachedMetadata(changed, key); ok {
		t.Fatal("metadata served under another source configuration")
	}
}

// pathIdentity reads each path once and answers as outputPathIdentity, from
// any goroutine.
func TestBulkSharePathIdentity(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "real.csproj")
	mustWriteFile(t, target, "<Project/>")
	link := filepath.Join(root, "link.csproj")
	if err := os.Symlink(target, link); err != nil {
		t.Skip(err)
	}
	b := &bulkShare{}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if got, want := b.pathIdentity(link), outputPathIdentity(link); got != want {
				t.Errorf("pathIdentity = %s, want %s", got, want)
			}
		})
	}
	wg.Wait()
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if got := b.pathIdentity(link); !strings.HasSuffix(got, "real.csproj") {
		t.Fatalf("pathIdentity read again: %s", got)
	}
}
