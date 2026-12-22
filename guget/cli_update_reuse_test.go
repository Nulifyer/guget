package main

import (
	"crypto/sha256"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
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

// countingLoader is an adapter whose Load reads its manifests' inputs from
// the test, and counts the loads.
type countingLoader struct {
	ecosystem.Adapter
	loads  int
	inputs []string
}

func (c *countingLoader) ID() ecosystem.ID { return ecosystem.Cargo }

func (c *countingLoader) Load(_ string, files []string) ([]ecosystem.Project, []string) {
	c.loads++
	var projects []ecosystem.Project
	for _, file := range files {
		data, _ := os.ReadFile(file)
		projects = append(projects, ecosystem.Project{Manifest: file, Inputs: append([]string{file}, c.inputs...), Dependencies: []ecosystem.Dependency{{Name: string(data)}}})
	}
	return projects, nil
}

// A nested update loads an adapter's files again only when an input of its
// projects changed, appeared or went away, or when it asks for other files.
func TestBulkShareLoadsAgainOnlyWhenAnInputChanged(t *testing.T) {
	root := t.TempDir()
	manifest := filepath.Join(root, "Cargo.toml")
	lock := filepath.Join(root, "Cargo.lock")
	config := filepath.Join(root, ".cargo", "config.toml")
	mustWriteFile(t, manifest, "a")
	mustWriteFile(t, lock, "lock")
	adapter := &countingLoader{inputs: []string{lock, config}}
	b := &bulkShare{}
	load := func(files ...string) []ecosystem.Project {
		t.Helper()
		projects, _ := b.loadAdapter(adapter, root, files)
		return projects
	}
	steps := []struct {
		name   string
		change func()
		files  []string
		loads  int
	}{
		{"first", func() {}, []string{manifest}, 1},
		{"unchanged", func() {}, []string{manifest}, 1},
		{"manifest written", func() { mustWriteFile(t, manifest, "b") }, []string{manifest}, 2},
		{"lockfile written", func() { mustWriteFile(t, lock, "lock2") }, []string{manifest}, 3},
		{"missing input created", func() { mustWriteFile(t, config, "[registries]") }, []string{manifest}, 4},
		{"input removed", func() { os.Remove(config) }, []string{manifest}, 5},
		{"other files", func() {}, []string{manifest, lock}, 6},
		{"same again", func() {}, []string{manifest, lock}, 6},
	}
	for _, step := range steps {
		step.change()
		projects := load(step.files...)
		if adapter.loads != step.loads {
			t.Fatalf("%s: %d loads, want %d", step.name, adapter.loads, step.loads)
		}
		data, _ := os.ReadFile(manifest)
		if got := projects[0].Dependencies[0].Name; got != string(data) {
			t.Fatalf("%s: project reads %q, file holds %q", step.name, got, data)
		}
		// Callers filter the slice in place; the next load is unharmed.
		projects[0] = ecosystem.Project{}
	}
	if got := load(manifest, lock); got[0].Manifest != manifest {
		t.Fatalf("a caller's change reached the kept load: %+v", got[0])
	}
}
