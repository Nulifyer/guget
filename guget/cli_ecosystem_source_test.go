package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/edit"
)

// fakeChooser is a fakeManager whose manifests can name a source, as
// LibMan's providers and Cargo's registries are named. Search and
// Package answer for the default source; SearchSource and PackageSource
// answer from bySource and search["source:query"].
type fakeChooser struct {
	*fakeManager
	sources  []string
	bySource map[string]map[string]ecosystem.PackageInfo
	// searchedIn are the sources SearchSource was asked for, in order.
	searchedIn []string
}

var _ ecosystem.SourceChooser = (*fakeChooser)(nil)

func (f *fakeChooser) AddSources(ecosystem.Project) []string { return f.sources }

func (f *fakeChooser) SearchSource(_ context.Context, _ ecosystem.Project, source, query string, _ int) ([]ecosystem.SearchResult, error) {
	f.searchedIn = append(f.searchedIn, source)
	return f.search[source+":"+query], nil
}

func (f *fakeChooser) PackageSource(_ context.Context, _ ecosystem.Project, source, name string) (ecosystem.PackageInfo, error) {
	info, ok := f.bySource[source][name]
	if !ok {
		return ecosystem.PackageInfo{}, errors.New(name + ": not found in " + source)
	}
	return info, nil
}

// AddDependencySource writes the source after the version, "^2.0.0+unpkg",
// so a test can see which source the add used.
func (f *fakeChooser) AddDependencySource(project ecosystem.Project, name, version, kind, source string) ([]edit.Change, error) {
	return f.AddDependency(project, name, version+"+"+source, kind)
}

// npmChooser makes npm a SourceChooser with the sources npmjs (the default)
// and unpkg. unpkg alone publishes tiny-lib 2.0.0.
func npmChooser(a ecosystem.Adapter) ecosystem.Adapter {
	if a.ID() != ecosystem.NPM {
		return a
	}
	return &fakeChooser{
		fakeManager: npmManager(a).(*fakeManager),
		sources:     []string{"npmjs", "unpkg"},
		bySource: map[string]map[string]ecosystem.PackageInfo{
			"unpkg": {"tiny-lib": {Name: "tiny-lib", Versions: []ecosystem.PublishedVersion{{Version: "2.0.0"}, {Version: "1.0.0"}}}},
		},
	}
}

func TestSearchFromAChosenSource(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	resetEcosystemsAfter(t)
	var chooser *fakeChooser
	useFakeManagers(t, func(a ecosystem.Adapter) ecosystem.Adapter {
		wrapped := npmChooser(a)
		if c, ok := wrapped.(*fakeChooser); ok {
			c.search["unpkg:tiny"] = []ecosystem.SearchResult{{Name: "tiny-lib", Latest: "2.0.0", Source: "unpkg"}}
			chooser = c
		}
		return wrapped
	})
	root := mixedWorkspace(t)

	code, stdout, stderr := runHermetic(t, "search", "tiny", "--project", root, "--ecosystem", "npm", "--source", "UNPKG", "--format", "json")
	if code != ExitSuccess {
		t.Fatalf("search: code %d: %s", code, stderr)
	}
	var search searchDocument
	if err := json.Unmarshal([]byte(stdout), &search); err != nil {
		t.Fatal(err)
	}
	if len(search.Results) != 1 || search.Results[0].Package != "tiny-lib" || search.Results[0].Source != "unpkg" {
		t.Errorf("results = %+v", search.Results)
	}
	if chooser == nil || len(chooser.searchedIn) != 1 || chooser.searchedIn[0] != "unpkg" || chooser.searched != 0 {
		t.Errorf("searched in %v, default searches %d", chooser.searchedIn, chooser.searched)
	}

	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"--ecosystem", "npm", "--source", "cdnjs"}, `web has no source "cdnjs"; choose npmjs, unpkg`},
		{[]string{"--ecosystem", "npm", "--source", "unpkg", "--source", "npmjs"}, "--source can name one npm source at a time"},
		{[]string{"--ecosystem", "nuget,npm", "--source", "unpkg"}, "choose that ecosystem with --ecosystem"},
	} {
		args := append([]string{"search", "tiny", "--project", root}, c.args...)
		if code, _, stderr := runHermetic(t, args...); code != ExitUsage || !strings.Contains(stderr, c.want) {
			t.Errorf("%v: code %d: %s", c.args, code, stderr)
		}
	}
}

func TestAddFromAChosenSource(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	resetEcosystemsAfter(t)
	useFakeManagers(t, npmChooser)
	root := mixedWorkspace(t)
	manifest := filepath.Join(root, "web", "package.json")

	for _, c := range []struct {
		args []string
		code ExitCode
		want string
	}{
		// The default source does not publish tiny-lib.
		{[]string{"--version", "2.0.0"}, ExitSource, "no registry supplied metadata for tiny-lib"},
		{[]string{"--version", "3.0.0", "--source", "unpkg"}, ExitRefused, "tiny-lib 3.0.0 is not published in unpkg; the newest is 2.0.0"},
		{[]string{"--version", "2.0.0", "--source", "cdnjs"}, ExitUsage, `invalid --source: web has no source "cdnjs"; choose npmjs, unpkg`},
	} {
		args := append([]string{"add", "tiny-lib", "--project", root, "--file", "web/package.json", "--dry-run"}, c.args...)
		if code, _, stderr := runHermetic(t, args...); code != c.code || !strings.Contains(stderr, c.want) {
			t.Errorf("%v: code %d, want %d with %q: %s", c.args, code, c.code, c.want, stderr)
		}
	}

	code, _, stderr := runHermetic(t, "add", "tiny-lib", "--project", root, "--file", "web/package.json", "--version", "2.0.0", "--source", "Unpkg", "--kind", "dependencies")
	if code != ExitSuccess {
		t.Fatalf("apply: code %d: %s", code, stderr)
	}
	data, _ := os.ReadFile(manifest)
	if !strings.Contains(string(data), `"tiny-lib": "^2.0.0+unpkg",`) {
		t.Errorf("package.json does not take tiny-lib from unpkg:\n%s", data)
	}
}

func TestSourceIsRefusedWhereTheConfigurationPicksIt(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	resetEcosystemsAfter(t)
	useFakeManagers(t, npmManager)
	root := mixedWorkspace(t)
	want := "npm picks the source of a package from its configuration, not from --source"
	if code, _, stderr := runHermetic(t, "add", "is-odd", "--project", root, "--file", "web/package.json", "--version", "3.0.1", "--source", "npmjs", "--dry-run"); code != ExitUsage || !strings.Contains(stderr, want) {
		t.Errorf("add: code %d: %s", code, stderr)
	}
	if code, _, stderr := runHermetic(t, "add", "shared", "--project", root, "--file", "Api/Api.csproj", "--version", "1.0.0", "--source", "nuget.org", "--dry-run"); code != ExitUsage || !strings.Contains(stderr, "a .NET project takes its packages from its NuGet sources") {
		t.Errorf("add to .NET: code %d: %s", code, stderr)
	}
}

// libmanRestorer gives an adapter LibMan's refresh, libman restore.
type libmanRestorer struct{ ecosystem.Adapter }

func (a libmanRestorer) RefreshCommands(p ecosystem.Project, _ []int) ([]ecosystem.Command, bool) {
	if p.Tool != "libman" {
		return nil, false
	}
	return []ecosystem.Command{{Dir: filepath.Dir(p.Manifest), Argv: []string{"libman", "restore"}}}, true
}

func TestLibManRestoresLibrariesRatherThanALockfile(t *testing.T) {
	ws := filepath.Join(string(filepath.Separator), "ws")
	web := &ecoProject{adapter: libmanRestorer{}, project: ecosystem.Project{Ecosystem: ecosystem.LibMan, Name: "Web", Tool: "libman", Manifest: filepath.Join(ws, "Web", "libman.json")}}
	vendored := &ecoProject{adapter: libmanRestorer{}, project: ecosystem.Project{Ecosystem: ecosystem.LibMan, Name: "Site", Tool: "none", Manifest: filepath.Join(ws, "Site", "Site.csproj")}}
	steps := lockfileRefreshes([]*ecoProject{web, vendored}, nil)
	if len(steps) != 1 || !steps[0].restores || steps[0].lockfile != "Web's LibMan libraries" || steps[0].String() != "libman restore" {
		t.Fatalf("steps = %+v", steps)
	}
	if got := ecoRefreshRefusal(vendored); got != "Site has no libman.json libraries to restore" {
		t.Errorf("refusal = %q", got)
	}
	hint := lockfileHint(ws, steps, ecosystem.LibMan)
	if want := "Guget changes manifests only; restore Web's LibMan libraries with --restore, or later with guget restore --file Web/libman.json"; hint != filepath.FromSlash(want) && hint != want {
		t.Errorf("hint = %q", hint)
	}

	// guget restore reports no lockfile for the LibMan row.
	var stderr strings.Builder
	r := &cliRuntime{stderr: &stderr, refresh: func(context.Context, lockfileRefresh, io.Writer) error { return nil }}
	rows, code := r.refreshLockfiles(context.Background(), steps, []*ecoProject{web})
	if code != ExitSuccess || len(rows) != 1 || rows[0].Lockfile != nil || rows[0].Ecosystem != "libman" {
		t.Errorf("rows = %+v, code %d", rows, code)
	}
	if got := stderr.String(); got != "guget: restoring Web's LibMan libraries: libman restore\n" {
		t.Errorf("stderr = %q", got)
	}
}
