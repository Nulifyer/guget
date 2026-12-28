package main

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nulifyer/guget/internal/ui"
	text "github.com/nulifyer/guget/internal/ui/text"
)

// lockFeed is a NuGet feed with a flat container, which guget's lock file
// writer reads: Acme.A 1.0.0 and 1.5.0, without dependencies.
type lockFeed struct {
	*httptest.Server
	versions []string
	// nupkgs counts the .nupkg downloads.
	nupkgs atomic.Int32
}

func newLockFeed(t *testing.T) *lockFeed {
	t.Helper()
	f := &lockFeed{versions: []string{"1.0.0", "1.5.0"}}
	f.Server = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.Close)
	return f
}

func (f *lockFeed) nuspec(version string) string {
	return `<?xml version="1.0" encoding="utf-8"?><package xmlns="http://schemas.microsoft.com/packaging/2013/05/nuspec.xsd"><metadata><id>Acme.A</id><version>` + version + `</version><authors>acme</authors><description>a</description></metadata></package>`
}

func (f *lockFeed) nupkg(version string) []byte {
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	fw, _ := w.CreateHeader(&zip.FileHeader{Name: "Acme.A.nuspec", Method: zip.Store, Modified: time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)})
	fw.Write([]byte(f.nuspec(version)))
	w.Close()
	return buf.Bytes()
}

func (f *lockFeed) hash(version string) string {
	sum := sha512.Sum512(f.nupkg(version))
	return base64.StdEncoding.EncodeToString(sum[:])
}

func (f *lockFeed) serve(w http.ResponseWriter, r *http.Request) {
	switch path := r.URL.Path; {
	case path == "/v3/index.json":
		fmt.Fprintf(w, `{"version":"3.0.0","resources":[{"@id":"%[1]s/registration/","@type":"RegistrationsBaseUrl/3.6.0"},{"@id":"%[1]s/flat/","@type":"PackageBaseAddress/3.0.0"}]}`, f.URL)
	case path == "/registration/acme.a/index.json":
		var items []map[string]any
		for _, v := range f.versions {
			items = append(items, map[string]any{"catalogEntry": map[string]any{"id": "Acme.A", "version": v, "listed": true}})
		}
		json.NewEncoder(w).Encode(map[string]any{"count": 1, "items": []map[string]any{{"count": len(items), "lower": f.versions[0], "upper": f.versions[len(f.versions)-1], "items": items}}})
	case path == "/flat/acme.a/index.json":
		json.NewEncoder(w).Encode(map[string]any{"versions": f.versions})
	case strings.HasPrefix(path, "/flat/acme.a/"):
		parts := strings.Split(strings.TrimPrefix(path, "/flat/acme.a/"), "/")
		if len(parts) == 2 {
			switch parts[1] {
			case "acme.a." + parts[0] + ".nupkg":
				f.nupkgs.Add(1)
				w.Write(f.nupkg(parts[0]))
				return
			case "acme.a.nuspec":
				w.Write([]byte(f.nuspec(parts[0])))
				return
			}
		}
		http.NotFound(w, r)
	default:
		http.NotFound(w, r)
	}
}

// restoreNewlines gives lock the line endings restore writes here.
func restoreNewlines(lock string) string {
	if runtime.GOOS == "windows" {
		return strings.ReplaceAll(lock, "\n", "\r\n")
	}
	return lock
}

// lock is the packages.lock.json restore writes for a net8.0 project
// with Acme.A at version.
func (f *lockFeed) lock(version int, requested, resolved, kind string) string {
	return restoreNewlines(fmt.Sprintf(`{
  "version": %d,
  "dependencies": {
    "net8.0": {
      "Acme.A": {
        "type": %q,
        "requested": %q,
        "resolved": %q,
        "contentHash": %q
      }
    }
  }
}`, version, kind, requested, resolved, f.hash(resolved)))
}

// u writes the packages.lock.json of the project it updates as restore
// would, and runs no dotnet.
func TestNuGetUpdateWritesThePackagesLockJSON(t *testing.T) {
	isolateNuGetUser(t)
	t.Setenv("NUGET_PACKAGES", t.TempDir())
	feed := newLockFeed(t)
	root := t.TempDir()
	path := filepath.Join(root, "App", "App.csproj")
	lockfile := filepath.Join(root, "App", "packages.lock.json")
	project := `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework><RestorePackagesWithLockFile>true</RestorePackagesWithLockFile></PropertyGroup><ItemGroup><PackageReference Include="Acme.A" Version="1.0.0"/></ItemGroup></Project>`
	mustWriteFile(t, path, project)
	mustWriteFile(t, lockfile, feed.lock(1, "[1.0.0, )", "1.0.0", "Direct"))
	mustWriteFile(t, filepath.Join(root, "NuGet.Config"), `<configuration><packageSources><clear/><add key="local" value="`+feed.URL+`/v3/index.json" allowInsecureConnections="true"/></packageSources></configuration>`)
	m := loadTestApp(t, root, BuiltFlags{SortBy: "status:asc", NoUpdateCheck: true})
	messages := make(chan ui.Event, 30)
	m.SetSender(func(msg ui.Event) { messages <- msg })
	selectProjectFile(t, m, path)
	m.selectPackageByName("Acme.A")
	updateWithoutSDK(t, m, messages, 'u')
	if got := readFile(t, path); got != strings.Replace(project, `Version="1.0.0"`, `Version="1.5.0"`, 1) {
		t.Fatalf("App.csproj:\n%s", got)
	}
	if got, want := readFile(t, lockfile), feed.lock(1, "[1.5.0, )", "1.5.0", "Direct"); got != want {
		t.Fatalf("packages.lock.json:\n%s\nwant\n%s\nstatus: %s", got, want, m.ctx.StatusLine)
	}
	if got := text.Strip(m.pendingRestoreNote()); got != "1 edited file not restored · r" {
		t.Errorf("reminder %q", got)
	}
}

// dependentLock is the packages.lock.json restore writes for a net8.0
// project with only a ProjectReference to lib, which references Acme.A at
// version.
func (f *lockFeed) dependentLock(version string) string {
	return restoreNewlines(fmt.Sprintf(`{
  "version": 1,
  "dependencies": {
    "net8.0": {
      "Acme.A": {
        "type": "Transitive",
        "resolved": %[1]q,
        "contentHash": %[2]q
      },
      "lib": {
        "type": "Project",
        "dependencies": {
          "Acme.A": "[%[1]s, )"
        }
      }
    }
  }
}`, version, f.hash(version)))
}

// dependentWorkspace is lib, with Acme.A 1.0.0 and a lock file, and app,
// which references lib through ProjectReference and has a lock file too.
func dependentWorkspace(t *testing.T, feed *lockFeed) (root, lib, app string) {
	t.Helper()
	root = t.TempDir()
	lib = filepath.Join(root, "lib", "lib.csproj")
	app = filepath.Join(root, "app", "app.csproj")
	mustWriteFile(t, lib, `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework><RestorePackagesWithLockFile>true</RestorePackagesWithLockFile></PropertyGroup><ItemGroup><PackageReference Include="Acme.A" Version="1.0.0"/></ItemGroup></Project>`)
	mustWriteFile(t, filepath.Join(root, "lib", "packages.lock.json"), feed.lock(1, "[1.0.0, )", "1.0.0", "Direct"))
	mustWriteFile(t, app, `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework><RestorePackagesWithLockFile>true</RestorePackagesWithLockFile></PropertyGroup><ItemGroup><ProjectReference Include="../lib/lib.csproj"/></ItemGroup></Project>`)
	mustWriteFile(t, filepath.Join(root, "app", "packages.lock.json"), feed.dependentLock("1.0.0"))
	mustWriteFile(t, filepath.Join(root, "NuGet.Config"), `<configuration><packageSources><clear/><add key="local" value="`+feed.URL+`/v3/index.json" allowInsecureConnections="true"/></packageSources></configuration>`)
	return root, lib, app
}

// u on a package of lib writes the lock file of app, which references lib,
// too: app's restore takes the edit.
func TestNuGetUpdateWritesTheLockFileOfAReferencingProject(t *testing.T) {
	isolateNuGetUser(t)
	t.Setenv("NUGET_PACKAGES", t.TempDir())
	feed := newLockFeed(t)
	root, lib, _ := dependentWorkspace(t, feed)
	m := loadTestApp(t, root, BuiltFlags{SortBy: "status:asc", NoUpdateCheck: true})
	messages := make(chan ui.Event, 30)
	m.SetSender(func(msg ui.Event) { messages <- msg })
	selectProjectFile(t, m, lib)
	m.selectPackageByName("Acme.A")
	updateWithoutSDK(t, m, messages, 'u')
	if got, want := readFile(t, filepath.Join(root, "lib", "packages.lock.json")), feed.lock(1, "[1.5.0, )", "1.5.0", "Direct"); got != want {
		t.Fatalf("lib/packages.lock.json:\n%s\nwant\n%s\nstatus: %s", got, want, m.ctx.StatusLine)
	}
	if got, want := readFile(t, filepath.Join(root, "app", "packages.lock.json")), feed.dependentLock("1.5.0"); got != want {
		t.Errorf("app/packages.lock.json:\n%s\nwant\n%s\nstatus: %s", got, want, m.ctx.StatusLine)
	}
	if got := text.Strip(m.pendingRestoreNote()); got != "1 edited file not restored · r" {
		t.Errorf("reminder %q", got)
	}
}

// guget update on lib writes app's lock file too, and lists neither as
// behind.
func TestCLINuGetUpdateWritesTheLockFileOfAReferencingProject(t *testing.T) {
	isolateNuGetUser(t)
	t.Setenv("NUGET_PACKAGES", t.TempDir())
	feed := newLockFeed(t)
	root, lib, _ := dependentWorkspace(t, feed)
	_, stdout, stderr := runHermetic(t, "update", "Acme.A", "--file", lib, "--version", "1.5.0", "--project", root, "--format", "json")
	doc := decodePlan(t, stdout)
	if doc.Status != "changed" || len(doc.LockfilesBehind) != 0 {
		t.Fatalf("status %q, lockfilesBehind %+v: %s", doc.Status, doc.LockfilesBehind, stderr)
	}
	if got, want := readFile(t, filepath.Join(root, "app", "packages.lock.json")), feed.dependentLock("1.5.0"); got != want {
		t.Errorf("app/packages.lock.json:\n%s\nwant\n%s", got, want)
	}
}

// A removal from lib writes the lock file of app, which references lib,
// too.
func TestNuGetRemoveWritesTheLockFileOfAReferencingProject(t *testing.T) {
	isolateNuGetUser(t)
	t.Setenv("NUGET_PACKAGES", t.TempDir())
	feed := newLockFeed(t)
	root, lib, _ := dependentWorkspace(t, feed)
	m := loadTestApp(t, root, BuiltFlags{SortBy: "status:asc", NoUpdateCheck: true})
	var refs []ecoRef
	for _, p := range m.eco.projects {
		for i, d := range p.project.Dependencies {
			if samePath(p.project.Manifest, lib) && d.Name == "Acme.A" {
				refs = append(refs, ecoRef{project: p, index: i})
			}
		}
	}
	if len(refs) != 1 {
		t.Fatalf("refs %d", len(refs))
	}
	plan, err := planEcoRemove(context.Background(), refs, m.eco.projects)
	if err != nil {
		t.Fatal(err)
	}
	appLock := filepath.Join(root, "app", "packages.lock.json")
	if !slices.Contains(plan.locked, appLock) || len(plan.lockLeft) > 0 {
		t.Fatalf("locked %v, left %v", plan.locked, plan.lockLeft)
	}
	for _, c := range plan.changes() {
		if c.Path == appLock && strings.Contains(string(c.After), "Acme.A") {
			t.Errorf("app/packages.lock.json keeps Acme.A:\n%s", c.After)
		}
	}
}

// guget update --all writes lib's and app's lock files at the end, once
// each, and lists neither as behind.
func TestCLINuGetUpdateAllWritesTheLockFilesOnce(t *testing.T) {
	isolateNuGetUser(t)
	t.Setenv("NUGET_PACKAGES", t.TempDir())
	feed := newLockFeed(t)
	root, _, _ := dependentWorkspace(t, feed)
	_, stdout, stderr := runHermetic(t, "update", "--all", "--project", root, "--format", "json")
	doc := decodePlan(t, stdout)
	if doc.Status != "changed" || len(doc.LockfilesBehind) != 0 {
		t.Fatalf("status %q, lockfilesBehind %+v: %s", doc.Status, doc.LockfilesBehind, stderr)
	}
	libLock, appLock := filepath.Join(root, "lib", "packages.lock.json"), filepath.Join(root, "app", "packages.lock.json")
	if got, want := readFile(t, libLock), feed.lock(1, "[1.5.0, )", "1.5.0", "Direct"); got != want {
		t.Errorf("lib/packages.lock.json:\n%s\nwant\n%s", got, want)
	}
	if got, want := readFile(t, appLock), feed.dependentLock("1.5.0"); got != want {
		t.Errorf("app/packages.lock.json:\n%s\nwant\n%s", got, want)
	}
	for _, lock := range []string{libLock, appLock} {
		if n := strings.Count(stderr, "changed "+lock); n != 1 {
			t.Errorf("%s written %d times:\n%s", lock, n, stderr)
		}
	}
	// Both lock files need Acme.A 1.5.0's hash: one download serves them.
	if n := feed.nupkgs.Load(); n != 1 {
		t.Errorf("%d .nupkg downloads, want 1", n)
	}
}

// guget update --all writes lib's lock file and leaves app's, which guget
// would not have written as it is, behind, named by its path.
func TestCLINuGetUpdateAllLeavesALockFileItDoesNotMatch(t *testing.T) {
	isolateNuGetUser(t)
	t.Setenv("NUGET_PACKAGES", t.TempDir())
	feed := newLockFeed(t)
	root, _, app := dependentWorkspace(t, feed)
	appLock := filepath.Join(root, "app", "packages.lock.json")
	stale := strings.Replace(feed.dependentLock("1.0.0"), `"lib": {`, `"Acme.Old": {"type": "Transitive", "resolved": "1.0.0", "contentHash": "x"},
      "lib": {`, 1)
	mustWriteFile(t, appLock, stale)
	_, stdout, stderr := runHermetic(t, "update", "--all", "--project", root, "--format", "json")
	doc := decodePlan(t, stdout)
	if len(doc.LockfilesBehind) != 1 || doc.LockfilesBehind[0].ProjectPath != app {
		t.Fatalf("lockfilesBehind %+v: %s", doc.LockfilesBehind, stderr)
	}
	if got, want := readFile(t, filepath.Join(root, "lib", "packages.lock.json")), feed.lock(1, "[1.5.0, )", "1.5.0", "Direct"); got != want {
		t.Errorf("lib/packages.lock.json:\n%s\nwant\n%s", got, want)
	}
	if readFile(t, appLock) != stale {
		t.Errorf("app/packages.lock.json changed")
	}
	if want := "app/packages.lock.json is left to restore: "; !strings.Contains(stderr, want) {
		t.Errorf("no %q:\n%s", want, stderr)
	}
}
