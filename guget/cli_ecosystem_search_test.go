package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
	nugetconfig "github.com/nulifyer/guget/internal/ecosystem/nuget/config"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
)

func TestSearchAndSourcesCoverOtherEcosystems(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	resetEcosystemsAfter(t)
	useFakeManagers(t, npmManager)
	root := mixedWorkspace(t)

	code, stdout, stderr := runHermetic(t, "search", "odd", "--project", root, "--ecosystem", "npm", "--format", "json")
	if code != ExitSuccess {
		t.Fatalf("search: code %d: %s", code, stderr)
	}
	var search searchDocument
	if err := json.Unmarshal([]byte(stdout), &search); err != nil {
		t.Fatal(err)
	}
	if len(search.Results) != 2 || search.Results[0].Package != "odd" || search.Results[1].Package != "is-odd" || search.Results[1].Ecosystem != "npm" || search.Results[1].Version != "3.0.1" || search.Results[1].Source != "npmjs" {
		t.Errorf("results = %+v", search.Results)
	}
	code, stdout, _ = runHermetic(t, "search", "odd", "--project", root, "--ecosystem", "npm")
	if code != ExitSuccess || !strings.HasPrefix(stdout, "ECOSYSTEM") {
		t.Errorf("table: code %d:\n%s", code, stdout)
	}
	if code, _, stderr := runHermetic(t, "search", "odd", "--project", root, "--ecosystem", "npm", "--source", "nuget.org"); code != ExitUsage || !strings.Contains(stderr, "npm picks the source of a package from its configuration") {
		t.Errorf("--source: code %d: %s", code, stderr)
	}

	code, stdout, stderr = runHermetic(t, "sources", "--project", root, "--ecosystem", "npm", "--format", "json")
	if code != ExitSuccess {
		t.Fatalf("sources: code %d: %s", code, stderr)
	}
	if strings.Contains(stdout, "secret") || strings.Contains(stdout, "token") {
		t.Fatalf("sources leaks credentials:\n%s", stdout)
	}
	var sources sourcesDocument
	if err := json.Unmarshal([]byte(stdout), &sources); err != nil {
		t.Fatal(err)
	}
	if len(sources.Sources) != 2 || sources.Sources[1].Name != "@corp" || !sources.Sources[1].Authenticated || !sources.Sources[1].Mapped || sources.Sources[1].Patterns[0] != "@corp/*" || !*sources.Sources[0].Public {
		t.Errorf("sources = %+v", sources.Sources)
	}
}

// Without --ecosystem, search asks every ecosystem with projects here, and
// puts a package of the exact name first.
func TestSearchCoversEveryEcosystem(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GUGET_ECOSYSTEMS", "npm,cargo")
	resetEcosystemsAfter(t)
	crates := &fakeManager{search: map[string][]ecosystem.SearchResult{"odd": {{Name: "odd-rs", Latest: "1.0.0"}}, "@corp/odd": {{Name: "leak", Latest: "1.0.0"}}}}
	useFakeManagers(t, func(a ecosystem.Adapter) ecosystem.Adapter {
		if a.ID() == ecosystem.Cargo {
			crates.Adapter = a
			return crates
		}
		return npmManager(a)
	})
	root := mixedWorkspace(t)
	mustWriteFile(t, filepath.Join(root, "svc", "Cargo.toml"), "[package]\nname = \"svc\"\nversion = \"0.1.0\"\n")
	for _, tc := range []struct{ query, want string }{
		{"odd", "npm odd\nnpm is-odd\ncargo odd-rs\n"},
		{"@corp/odd", ""}, // only npm has such names, and it finds none
	} {
		code, stdout, stderr := runHermetic(t, "search", tc.query, "--project", root, "--format", "{{.ecosystem}} {{.package}}")
		if code != ExitSuccess || stdout != tc.want {
			t.Errorf("search %s: code %d, %q, want %q: %s", tc.query, code, stdout, tc.want, stderr)
		}
	}
	// One registry that fails leaves the others' results.
	crates.searchErr = errors.New("crates.io is down")
	code, stdout, stderr := runHermetic(t, "search", "odd", "--project", root, "--format", "{{.package}}")
	if code != ExitPartial || stdout != "odd\nis-odd\n" || !strings.Contains(stderr, "crates.io is down") {
		t.Errorf("code %d, %q: %s", code, stdout, stderr)
	}
	// NuGet is off: the other ecosystems' commands still work.
	if code, _, stderr := runHermetic(t, "remove", "left-pad", "--project", root, "--dry-run"); code != ExitSuccess {
		t.Errorf("remove with NuGet off: code %d: %s", code, stderr)
	}
}

// A name package source mapping keeps from nuget.org reaches no other
// ecosystem's registry.
func TestSearchKeepsPrivateNuGetNamesFromOtherRegistries(t *testing.T) {
	isolateNuGetUser(t)
	resetEcosystemsAfter(t)
	npm := &fakeManager{search: map[string][]ecosystem.SearchResult{"shared": {{Name: "shared"}}}}
	useFakeManagers(t, func(a ecosystem.Adapter) ecosystem.Adapter {
		if a.ID() != ecosystem.NPM {
			return a
		}
		npm.Adapter = a
		return npm
	})
	root := mixedWorkspace(t)
	feed := newGoldenFeed(t, linkedFeed(), false)
	mustWriteFile(t, filepath.Join(root, "NuGet.Config"), `<configuration><packageSources><clear/><add key="corp" value="`+feed.indexURL()+`"/><add key="nuget.org" value="`+feed.indexURL()+`"/></packageSources>
<packageSourceMapping><packageSource key="corp"><package pattern="Contoso.*"/></packageSource><packageSource key="nuget.org"><package pattern="*"/></packageSource></packageSourceMapping></configuration>`)
	for _, query := range []string{"Contoso.Secret", "auth contoso.secret", `title:"Contoso.Secret"`, "auth,Contoso.Secret", "(Contoso.Secret)", "packageid:Other"} {
		_, _, stderr := runHermetic(t, "search", query, "--project", root)
		if npm.searched != 0 || query != "packageid:Other" && !strings.Contains(stderr, "searched NuGet only") && !strings.HasPrefix(query, "title:") {
			t.Errorf("%s: npm searched %d times: %s", query, npm.searched, stderr)
		}
	}
	if runHermetic(t, "search", "shared", "--project", root); npm.searched != 1 {
		t.Errorf("npm searched %d times for a public name", npm.searched)
	}
	// Private sources alone: any name may be a private package's.
	mustWriteFile(t, filepath.Join(root, "NuGet.Config"), `<configuration><packageSources><clear/><add key="corp" value="`+feed.indexURL()+`"/></packageSources></configuration>`)
	if _, _, stderr := runHermetic(t, "search", "shared", "--project", root); npm.searched != 1 || !strings.Contains(stderr, "--ecosystem searches the others") {
		t.Errorf("private sources: npm searched %d times: %s", npm.searched, stderr)
	}
	if runHermetic(t, "search", "shared", "--project", root, "--ecosystem", "npm"); npm.searched != 2 {
		t.Errorf("--ecosystem npm: npm searched %d times", npm.searched)
	}
}

// A directory without .NET projects still goes by the NuGet.Config above it.
func TestAPrivateNuGetNameStaysHomeWithoutDotnetProjects(t *testing.T) {
	isolateNuGetUser(t)
	root := useNPMDirs(t, "web")
	mustWriteFile(t, filepath.Join(root, "NuGet.Config"), `<configuration><packageSources><clear/><add key="corp" value="http://127.0.0.1:1/index.json"/></packageSources>
<packageSourceMapping><packageSource key="corp"><package pattern="Contoso.*"/></packageSource></packageSourceMapping></configuration>`)
	for _, command := range []string{"add", "search"} {
		if code, _, stderr := runHermetic(t, command, "Contoso.Secret", "--project", filepath.Join(root, "web")); code != ExitRefused || !strings.Contains(stderr, "Contoso.Secret") {
			t.Errorf("%s: code %d: %s", command, code, stderr)
		}
	}
	if got := manifestsWith(t, root, "Contoso", "web"); got != "" {
		t.Errorf("added to %s", got)
	}
}

// Where one ecosystem has private registries only, a name may be private to
// it: the public registries of the others do not hear it, but nuget.org,
// which hears every query.
func TestPrivateSearch(t *testing.T) {
	fake := func(id ecosystem.ID, registries ...ecosystem.Registry) *ecoProject {
		return &ecoProject{adapter: &fakeManager{registries: registries}, project: ecosystem.Project{Ecosystem: id}}
	}
	public, private := ecosystem.Registry{Public: true, Scope: "all"}, ecosystem.Registry{Scope: "all"}
	scoped := ecosystem.Registry{Public: true, Scope: "@types/*"}
	snapshot := &workspaceSnapshot{ParsedProjects: []*msbuild.ParsedProject{{}}, Sources: []nugetconfig.Source{{Name: "nuget.org", URL: "https://api.nuget.org/v3/index.json"}}}
	for _, tc := range []struct {
		name     string
		projects []*ecoProject
		want     []ecosystem.ID
		says     string
	}{
		{"all public", []*ecoProject{fake(ecosystem.NPM, public), fake(ecosystem.Cargo, public)}, []ecosystem.ID{ecosystem.NPM, ecosystem.Cargo}, ""},
		{"npm private", []*ecoProject{fake(ecosystem.NPM, private, scoped), fake(ecosystem.Cargo, public)}, []ecosystem.ID{ecosystem.NPM}, "searched NuGet, npm only: the npm sources"},
		{"public for build plugins alone", []*ecoProject{fake(ecosystem.NPM, private, ecosystem.Registry{Public: true, Scope: "plugins"}), fake(ecosystem.Cargo, public)}, []ecosystem.ID{ecosystem.NPM}, "searched NuGet, npm only: the npm sources"},
		{"both private", []*ecoProject{fake(ecosystem.NPM, private), fake(ecosystem.Cargo, private)}, []ecosystem.ID{ecosystem.NPM, ecosystem.Cargo}, ""},
		{"a private one beside the public", []*ecoProject{fake(ecosystem.NPM, private, public), fake(ecosystem.Cargo, public)}, []ecosystem.ID{ecosystem.NPM, ecosystem.Cargo}, ""},
	} {
		got, note := privateSearch(snapshot, tc.projects, "x", true, []ecosystem.ID{ecosystem.NPM, ecosystem.Cargo})
		if !slices.Equal(got, tc.want) || !strings.HasPrefix(note, tc.says) || (note == "") != (tc.says == "") {
			t.Errorf("%s: %v, %q", tc.name, got, note)
		}
	}
}

// A name whose form is another registry's goes to none that cannot have it.
func TestQueryEcosystem(t *testing.T) {
	for query, want := range map[string]ecosystem.ID{
		"@contoso/ui": ecosystem.NPM, "forms @contoso/ui": ecosystem.NPM, "packageid:A.B": ecosystem.NuGet, "Owner:me json": ecosystem.NuGet,
		"com.example:lib": ecosystem.Maven, "github.com/a/b": ecosystem.Go, "json": "", "A.B": "", "a/b": "",
	} {
		if got := queryEcosystem(query); got != want {
			t.Errorf("%s: %q, want %q", query, got, want)
		}
	}
	for _, tc := range []struct {
		query  string
		nuget  bool
		others []ecosystem.ID
		want   ecosystem.ID
	}{
		{"@contoso/ui", false, []ecosystem.ID{ecosystem.NPM}, ""},
		{"@contoso/ui", true, nil, ecosystem.NPM},
		{"@contoso/ui", false, []ecosystem.ID{ecosystem.Cargo}, ecosystem.NPM},
		{"@contoso/ui", false, []ecosystem.ID{ecosystem.LibMan}, ""},
		{"packageid:A.B", false, []ecosystem.ID{ecosystem.Cargo}, ecosystem.NuGet},
		{"packageid:A.B", true, nil, ""},
		{"example.com/a", true, nil, ""},
		{"example.com/a", false, []ecosystem.ID{ecosystem.Cargo}, ecosystem.Go},
		{"json", false, []ecosystem.ID{ecosystem.Cargo}, ""},
	} {
		if got := absentEcosystem(tc.query, tc.nuget, tc.others); got != tc.want {
			t.Errorf("%s with NuGet %v, %v: %q, want %q", tc.query, tc.nuget, tc.others, got, tc.want)
		}
	}
}

func TestShowListsPublishedVersionsAndTransitivePackages(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	resetEcosystemsAfter(t)
	published := time.Date(2024, 5, 1, 0, 0, 0, 0, time.UTC)
	useFakeManagers(t, func(a ecosystem.Adapter) ecosystem.Adapter {
		if a.ID() != ecosystem.NPM {
			return a
		}
		return &fakeManager{
			Adapter: a,
			packages: map[string]ecosystem.PackageInfo{"left-pad": {Name: "left-pad", Source: "https://registry.npmjs.org/", Versions: []ecosystem.PublishedVersion{
				{Version: "1.3.0", Published: published}, {Version: "1.2.0-beta.1", Prerelease: true}, {Version: "1.0.0", Deprecated: "use String.prototype.padStart"},
			}}},
			graph: &ecosystem.Graph{From: "package-lock.json", Nodes: []ecosystem.GraphNode{
				{Name: "left-pad", Version: "1.0.0", Direct: true, Requires: []ecosystem.Edge{{Node: 1}}},
				{Name: "repeat-string", Version: "1.6.1"},
			}},
		}
	})
	root := mixedWorkspace(t)
	code, stdout, stderr := runHermetic(t, "show", "left-pad", "--project", root, "--versions", "--format", "json")
	if code != ExitSuccess {
		t.Fatalf("show: code %d: %s", code, stderr)
	}
	var doc listDocument
	if err := json.Unmarshal([]byte(stdout), &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Packages) != 1 || len(doc.Versions) != 3 || doc.Versions[0].Version != "1.3.0" || *doc.Versions[0].Published != "2024-05-01T00:00:00Z" || !doc.Versions[1].Prerelease || doc.Versions[2].Deprecated == nil {
		t.Errorf("packages = %+v, versions = %+v", doc.Packages, doc.Versions)
	}
	code, stdout, _ = runHermetic(t, "show", "left-pad", "--project", root, "--versions", "--format", "tsv", "--no-headers")
	if code != ExitSuccess || !strings.HasPrefix(stdout, "npm\t1.3.0\t2024-05-01T00:00:00Z") {
		t.Errorf("tsv: code %d:\n%s", code, stdout)
	}
	// Without --versions the document has no versions key.
	if _, stdout, _ = runHermetic(t, "show", "left-pad", "--project", root, "--format", "json"); strings.Contains(stdout, `"versions"`) {
		t.Errorf("versions without --versions:\n%s", stdout)
	}

	code, stdout, stderr = runHermetic(t, "list", "--project", root, "--ecosystem", "npm", "--include-transitive", "--format", "json")
	if code != ExitSuccess {
		t.Fatalf("list: code %d: %s", code, stderr)
	}
	doc = listDocument{}
	if err := json.Unmarshal([]byte(stdout), &doc); err != nil {
		t.Fatal(err)
	}
	var transitive []cliPackageRow
	for _, row := range doc.Packages {
		if !row.Direct {
			transitive = append(transitive, row)
		}
	}
	if len(transitive) != 1 || transitive[0].Package != "repeat-string" || *transitive[0].ResolvedVersion != "1.6.1" || transitive[0].EditSupported {
		t.Errorf("transitive rows = %+v", transitive)
	}
}

func TestAddAndRemoveRestoreUpdateTheLockfile(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	resetEcosystemsAfter(t)
	useFakeManagers(t, npmManager)
	root := mixedWorkspace(t)
	var ran []string
	runtime := func() *cliRuntime {
		return &cliRuntime{refresh: func(_ context.Context, step lockfileRefresh, _ io.Writer) error {
			ran = append(ran, step.String())
			return nil
		}}
	}
	// --restore is a full restore: npm install, as guget restore runs it.
	code, stdout, stderr := runCLIWith(t, runtime(), "add", "is-odd", "--project", root, "--file", "web/package.json", "--version", "1.0.0", "--restore", "--format", "json")
	if code != ExitSuccess || len(ran) != 1 || ran[0] != "npm install --no-audit --no-fund" || decodePlan(t, stdout).Restore != "succeeded" {
		t.Fatalf("add --restore: code %d, ran %v: %s", code, ran, stderr)
	}
	code, stdout, stderr = runCLIWith(t, runtime(), "remove", "is-odd", "--project", root, "--all", "--ecosystem", "npm", "--restore", "--dry-run", "--format", "json")
	if code != ExitSuccess || len(ran) != 1 || decodePlan(t, stdout).Restore != "skipped-dry-run" {
		t.Fatalf("remove --restore --dry-run: code %d, ran %v: %s", code, ran, stderr)
	}
}

func TestTransitiveListWarnsWhenAGraphIsUnavailable(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	resetEcosystemsAfter(t)
	useFakeManagers(t, func(a ecosystem.Adapter) ecosystem.Adapter {
		if a.ID() != ecosystem.NPM {
			return a
		}
		return &fakeManager{Adapter: a, graphErr: errors.New("no lockfile to read")}
	})
	root := mixedWorkspace(t)
	code, _, stderr := runHermetic(t, "list", "--project", root, "--ecosystem", "npm", "--include-transitive")
	if code != ExitPartial || !strings.Contains(stderr, "web: resolved packages unavailable: no lockfile to read") {
		t.Errorf("code %d: %s", code, stderr)
	}
}
