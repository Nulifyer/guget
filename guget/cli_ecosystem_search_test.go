package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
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

// search covers one ecosystem: the one its query is a name of, or the one
// chosen on a terminal. With nobody to ask it names them and sends nothing.
func TestSearchCoversOneEcosystem(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GUGET_ECOSYSTEMS", "npm,cargo")
	resetEcosystemsAfter(t)
	npm := &fakeManager{search: map[string][]ecosystem.SearchResult{"odd": {{Name: "is-odd"}, {Name: "odd"}}}}
	crates := &fakeManager{search: map[string][]ecosystem.SearchResult{"odd": {{Name: "odd-rs"}}}}
	useFakeManagers(t, func(a ecosystem.Adapter) ecosystem.Adapter {
		switch a.ID() {
		case ecosystem.NPM:
			npm.Adapter = a
			return npm
		case ecosystem.Cargo:
			crates.Adapter = a
			return crates
		}
		return a
	})
	root := mixedWorkspace(t)
	mustWriteFile(t, filepath.Join(root, "svc", "Cargo.toml"), "[package]\nname = \"svc\"\nversion = \"0.1.0\"\n")
	names := "{{.package}}"
	for _, tc := range []struct {
		query, answer string // no answer: no terminal
		args          []string
		code          ExitCode
		stdout, says  string
		npm, crates   int
	}{
		{"odd", "", []string{"--format", names}, ExitRefused, "", "choose with --ecosystem: npm, cargo", 0, 0},
		{"odd", "1\n", []string{"--format", "json"}, ExitRefused, `"couldSearch":["npm","cargo"]`, "choose with --ecosystem: npm, cargo", 0, 0},
		{"odd", "1\n", []string{"--format", "jsonl"}, ExitRefused, "", "choose with --ecosystem: npm, cargo", 0, 0},
		{"odd", "1\n", []string{"--format", names}, ExitSuccess, "odd\nis-odd\n", "2  cargo", 1, 0},
		{"odd", "2\n", []string{"--format", names}, ExitSuccess, "odd-rs\n", "1  npm", 0, 1},
		{"odd", "1,2\n", []string{"--format", names}, ExitUsage, "", "one number", 0, 0},
		{"odd", "\n", []string{"--format", names}, ExitRefused, "", "no number given", 0, 0},
		{"odd", "", []string{"--format", names, "--ecosystem", "cargo"}, ExitSuccess, "odd-rs\n", "", 0, 1},
		{"@corp/odd", "", []string{"--format", names}, ExitSuccess, "", "", 1, 0},
		{"com.corp:odd", "", []string{"--format", names}, ExitRefused, "", "no project here", 0, 0},
	} {
		npm.searched, crates.searched = 0, 0
		runtime := &cliRuntime{}
		if tc.answer != "" {
			runtime = answerOnTerminal(t, tc.answer)
		}
		code, stdout, stderr := runCLIWith(t, runtime, append([]string{"search", tc.query, "--project", root}, tc.args...)...)
		if code != tc.code || tc.code == ExitSuccess && stdout != tc.stdout || tc.code != ExitSuccess && !strings.Contains(strings.Join(strings.Fields(stdout), ""), tc.stdout) || !strings.Contains(stderr, tc.says) || npm.searched != tc.npm || crates.searched != tc.crates {
			t.Errorf("search %s %v, answer %q: code %d, %q, npm %d, cargo %d: %s", tc.query, tc.args, tc.answer, code, stdout, npm.searched, crates.searched, stderr)
		}
	}
	// NuGet is off: the other ecosystems' commands still work.
	if code, _, stderr := runHermetic(t, "remove", "left-pad", "--project", root, "--dry-run"); code != ExitSuccess {
		t.Errorf("remove with NuGet off: code %d: %s", code, stderr)
	}
}

// Which ecosystem hears a query, without --ecosystem.
func TestSearchEcosystem(t *testing.T) {
	isolateNuGetUser(t)
	dir := t.TempDir()
	project := func(path string) *workspaceSnapshot {
		s := &workspaceSnapshot{ProjectDir: dir}
		if path != "" {
			s.ParsedProjects = []*msbuild.ParsedProject{{FilePath: filepath.Join(dir, path)}}
		}
		return s
	}
	const ask, refuse = ecosystem.ID("ask"), ecosystem.ID("refuse")
	npm, cargo, libman, golang := ecosystem.NPM, ecosystem.Cargo, ecosystem.LibMan, ecosystem.Go
	for _, tc := range []struct {
		query, dotnet string
		others        []ecosystem.ID
		at            string // the directory of others
		want          ecosystem.ID
		source        string // --source
	}{
		{"@contoso/ui", "A.csproj", []ecosystem.ID{libman}, "", libman, "unpkg"},
		{"@contoso/ui", "A.csproj", []ecosystem.ID{npm}, "web", npm, "nuget.org"},
		{"@contoso/ui", "A.csproj", nil, "web", ecosystem.NuGet, "nuget.org"},
		{"json", "A.csproj", []ecosystem.ID{libman}, "", ecosystem.NuGet, "nuget.org"},
		{"json", "src/A.csproj", []ecosystem.ID{npm}, "web", ecosystem.NuGet, "nuget.org"},
		{"packageid:A.B", "", []ecosystem.ID{cargo}, "web", refuse, "crates-io"},
		{"com.corp:lib", "A.csproj", nil, "web", ecosystem.NuGet, "nuget.org"},
		{"com.corp:lib", "A.csproj", []ecosystem.ID{libman}, "", ecosystem.NuGet, "nuget.org"},
		{"json", "", nil, "web", ecosystem.NuGet, ""},
		{"json", "", []ecosystem.ID{cargo}, "web", cargo, ""},
		{"json", "src/A.csproj", nil, "web", ecosystem.NuGet, ""},
		{"json", "src/A.csproj", []ecosystem.ID{npm}, "web", ask, ""},
		{"json", "A.csproj", []ecosystem.ID{npm}, "web", ecosystem.NuGet, ""},
		{"json", "A.csproj", []ecosystem.ID{npm}, "", ask, ""},
		{"json", "A.csproj", []ecosystem.ID{libman}, "", ecosystem.NuGet, ""},
		{"json", "", []ecosystem.ID{npm, cargo}, "web", ask, ""},
		{"json", "", []ecosystem.ID{libman}, "web", libman, ""},
		{"json", "", []ecosystem.ID{libman, cargo}, "web", cargo, ""},
		{"json", "src/A.csproj", []ecosystem.ID{libman}, "web", ecosystem.NuGet, ""},
		{"@contoso/ui", "", nil, "web", refuse, ""},
		{"@contoso/ui", "A.csproj", nil, "web", refuse, ""},
		{"@contoso/ui", "A.csproj", []ecosystem.ID{npm}, "web", npm, ""},
		{"@contoso/ui", "", []ecosystem.ID{cargo}, "web", refuse, ""},
		{"@contoso/ui", "", []ecosystem.ID{libman}, "web", libman, ""},
		{"@contoso/ui", "A.csproj", []ecosystem.ID{libman}, "", libman, ""},
		{"@contoso/ui", "src/A.csproj", []ecosystem.ID{libman, cargo}, "web", libman, ""},
		{"@contoso/ui", "A.csproj", []ecosystem.ID{libman, npm}, "", npm, ""},
		{"packageid:A.B", "", nil, "web", ecosystem.NuGet, ""},
		{"packageid:A.B", "", []ecosystem.ID{cargo}, "web", refuse, ""},
		{"packageid:A.B", "src/A.csproj", []ecosystem.ID{npm}, "web", ecosystem.NuGet, ""},
		{"example.com/a", "A.csproj", nil, "web", refuse, ""},
		{"com.corp:lib", "A.csproj", nil, "web", refuse, ""},
		{"com.corp:lib", "A.csproj", []ecosystem.ID{libman}, "", refuse, ""},
		{"example.com/a", "A.csproj", []ecosystem.ID{npm}, "web", refuse, ""},
		{"example.com/a", "A.csproj", []ecosystem.ID{golang}, "web", golang, ""},
		{"example.com/a", "", []ecosystem.ID{cargo}, "web", refuse, ""},
	} {
		var others []*ecoProject
		for _, id := range tc.others {
			others = append(others, &ecoProject{project: ecosystem.Project{Ecosystem: id, Manifest: filepath.Join(dir, tc.at, "manifest")}})
		}
		r := &cliRuntime{stdin: strings.NewReader(""), stdout: io.Discard, stderr: io.Discard}
		inv := &cliInvocation{runtime: r, args: cliArgs{positionals: []string{tc.query}}}
		doc := &searchDocument{}
		if tc.source != "" {
			inv.args.values = map[string][]string{"source": {tc.source}}
		}
		got, code := r.searchEcosystem(context.Background(), inv, doc, cliEcosystemScope{}, project(tc.dotnet), others, nil)
		switch {
		case len(doc.CouldSearch) > 0:
			got = ask
		case code == ExitRefused:
			got = refuse
		}
		if got != tc.want {
			t.Errorf("%s with %q and %v: %q, want %q", tc.query, tc.dotnet, tc.others, got, tc.want)
		}
	}
	// Copies without a libman.json, and a package.json nobody could read,
	// do not make npm's name LibMan's.
	declared := &ecoProject{project: ecosystem.Project{Ecosystem: libman, Manifest: filepath.Join(dir, "libman.json")}}
	copies := &ecoProject{project: ecosystem.Project{Ecosystem: libman, Tool: "none", Manifest: filepath.Join(dir, "A.csproj")}}
	crate := &ecoProject{project: ecosystem.Project{Ecosystem: cargo, Manifest: filepath.Join(dir, "svc", "Cargo.toml")}}
	unread := []unreadManifest{{path: filepath.Join(dir, "package.json"), readers: []ecosystem.ID{npm}}}
	for name, c := range map[string]struct {
		projects []*ecoProject
		unread   []unreadManifest
		want     ecosystem.ID
	}{
		"a libman.json":          {[]*ecoProject{declared, crate}, nil, libman},
		"copies":                 {[]*ecoProject{copies, crate}, nil, ""},
		"an unread package.json": {[]*ecoProject{declared}, unread, ""},
	} {
		r := &cliRuntime{stdin: strings.NewReader(""), stdout: io.Discard, stderr: io.Discard}
		inv := &cliInvocation{runtime: r, args: cliArgs{positionals: []string{"@contoso/ui"}}}
		got, code := r.searchEcosystem(context.Background(), inv, &searchDocument{}, cliEcosystemScope{}, project("A.csproj"), c.projects, c.unread)
		if got != c.want || (code == ExitRefused) != (c.want == "") {
			t.Errorf("%s: %q, code %d", name, got, code)
		}
	}
}

// A name of npm's form beside .NET projects reaches LibMan's providers
// only for a libman.json, and only when every package.json was read.
func TestSearchTakesNPMNamesToALibManFile(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	resetEcosystemsAfter(t)
	libman := &fakeManager{search: map[string][]ecosystem.SearchResult{"@acme/ui": {{Name: "@acme/ui"}}}}
	useFakeManagers(t, func(a ecosystem.Adapter) ecosystem.Adapter {
		if a.ID() != ecosystem.LibMan {
			return a
		}
		libman.Adapter = a
		return libman
	})
	const file = `{"version":"1.0","defaultProvider":"unpkg","libraries":[]}`
	for _, tc := range []struct {
		name     string
		files    map[string]string
		code     ExitCode
		searched int
	}{
		{"a libman.json", map[string]string{"App/libman.json": file}, ExitSuccess, 1},
		{"copies without one", map[string]string{"App/wwwroot/lib/jquery/jquery.js": "/*! jQuery v3.7.1 */\n", "svc/Cargo.toml": "[package]\nname = \"svc\"\nversion = \"0.1.0\"\n"}, ExitRefused, 0},
		{"a package.json nobody could read", map[string]string{"App/libman.json": file, "App/package.json": "{"}, ExitRefused, 0},
	} {
		root := t.TempDir()
		writeCLIProject(t, root, "App", `<Project Sdk="Microsoft.NET.Sdk.Web"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup></Project>`)
		for path, text := range tc.files {
			mustWriteFile(t, filepath.Join(root, path), text)
		}
		libman.searched = 0
		if code, _, stderr := runHermetic(t, "search", "@acme/ui", "--project", root); code != tc.code || libman.searched != tc.searched {
			t.Errorf("%s: code %d, LibMan searched %d times: %s", tc.name, code, libman.searched, stderr)
		}
	}
}

// A name package source mapping keeps from nuget.org reaches no other
// ecosystem's registry, unless --ecosystem sends it there.
func TestSearchKeepsPrivateNuGetNamesFromOtherRegistries(t *testing.T) {
	isolateNuGetUser(t)
	resetEcosystemsAfter(t)
	npm := &fakeManager{search: map[string][]ecosystem.SearchResult{}}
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
		if code, _, stderr := runHermetic(t, "search", query, "--project", root); npm.searched != 0 || code == ExitUsage || code == ExitRefused {
			t.Errorf("%s: code %d, npm searched %d times: %s", query, code, npm.searched, stderr)
		}
	}
	if runHermetic(t, "search", "Contoso.Secret", "--project", root, "--ecosystem", "npm"); npm.searched != 1 {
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
