package main

// These tests check the NuGet adapter (internal/ecosystem/nuget) against the
// code the TUI and CLI use today, on the same workspace: Load against the
// workspace scan's ParsedProjects, UpdateVersion against the TUI's
// static-ownership edit plan, Assess plus updates.Choose against
// assessPackage over the CLI's per-project metadata, for every policy, and
// Restore against nuget.PlanRestore. The
// adapter is not wired in yet; these tests keep the two in step until it is.

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/nuget"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/feed"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/framework"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
	"github.com/nulifyer/guget/internal/set"
	"github.com/nulifyer/guget/internal/updates"
)

// adapterWorkspace covers what the adapter must express: several target
// frameworks, an exact pin, a floating version, a range with an exclusive
// lower bound, a condition on the target framework, a PackageDownload,
// central package management with VersionOverride and a
// GlobalPackageReference, two projects sharing a central version, and a
// project with its own NuGet configuration. Contoso.* is mapped to the
// private feed; the public feed also has a Contoso.Lib that must never be
// offered.
func adapterWorkspace(t *testing.T) (root string, feeds *testFeeds) {
	t.Helper()
	isolateNuGetUser(t)
	feeds = newTestFeeds(t)
	feeds.add("private", "Contoso.Lib",
		testLeaf{Version: "1.0.0", Frameworks: []string{"netstandard2.0"}},
		testLeaf{Version: "1.1.0", Frameworks: []string{"net8.0"}},
		testLeaf{Version: "2.0.0-beta.1", Frameworks: []string{"net8.0"}})
	feeds.add("public", "Contoso.Lib", testLeaf{Version: "99.0.0"})
	feeds.add("public", "Shared.Lib",
		testLeaf{Version: "1.0.0", Frameworks: []string{"netstandard2.0"}, Vulnerable: true},
		testLeaf{Version: "1.5.0", Frameworks: []string{"net6.0"}},
		testLeaf{Version: "1.6.0", Frameworks: []string{"net8.0"}},
		testLeaf{Version: "2.0.0", Frameworks: []string{"net9.0"}},
		testLeaf{Version: "2.1.0-beta", Frameworks: []string{"net8.0"}},
		testLeaf{Version: "3.0.0", Listed: listed(false)})
	feeds.add("public", "Float.Lib", testLeaf{Version: "1.0.0"}, testLeaf{Version: "1.2.0"}, testLeaf{Version: "1.4.0"}, testLeaf{Version: "2.0.0"})
	feeds.add("public", "Range.Lib", testLeaf{Version: "1.0.0"}, testLeaf{Version: "2.0.0"}, testLeaf{Version: "2.5.0"}, testLeaf{Version: "3.0.0"})
	feeds.add("public", "Cond.Lib", testLeaf{Version: "1.0.0"}, testLeaf{Version: "1.1.0"})
	feeds.add("public", "Tool.Lib", testLeaf{Version: "2.0.0"}, testLeaf{Version: "2.1.0"})
	feeds.add("public", "Override.Lib", testLeaf{Version: "1.0.0"}, testLeaf{Version: "2.0.0"}, testLeaf{Version: "2.2.0"})
	feeds.add("public", "Global.Analyzer",
		testLeaf{Version: "1.0.0", Deprecated: []string{"Legacy"}, Alternate: "New.Analyzer"},
		testLeaf{Version: "1.1.0"})
	feeds.add("public", "Old.Lib", testLeaf{Version: "1.0.0", Frameworks: []string{"net40"}}, testLeaf{Version: "4.0.0", Frameworks: []string{"net8.0"}})

	root = t.TempDir()
	mustWriteFile(t, filepath.Join(root, "nuget.config"), feeds.config([]string{"private", "public"}, map[string][]string{"private": {"Contoso.*"}, "public": {"*"}}))
	writeCLIProject(t, filepath.Join(root, "plain"), "Plain", `<Project Sdk="Microsoft.NET.Sdk">
  <PropertyGroup><TargetFrameworks>net8.0;netstandard2.0</TargetFrameworks></PropertyGroup>
  <ItemGroup>
    <PackageReference Include="Contoso.Lib" Version="1.0.0" />
    <PackageReference Include="Shared.Lib" Version="[1.0.0]" />
    <PackageReference Include="Float.Lib" Version="1.*" />
    <PackageReference Include="Range.Lib" Version="(1.0.0,3.0.0)" />
    <PackageDownload Include="Tool.Lib" Version="[2.0.0]" />
  </ItemGroup>
  <ItemGroup Condition="'$(TargetFramework)' == 'net8.0'">
    <PackageReference Include="Cond.Lib" Version="1.0.0" />
  </ItemGroup>
</Project>`)
	mustWriteFile(t, filepath.Join(root, "cpm", "Directory.Packages.props"), `<Project>`+testCPMOn+`<ItemGroup>
    <PackageVersion Include="Contoso.Lib" Version="1.0.0" />
    <PackageVersion Include="Shared.Lib" Version="1.0.0" />
    <PackageVersion Include="Override.Lib" Version="1.0.0" />
    <GlobalPackageReference Include="Global.Analyzer" Version="1.0.0" />
  </ItemGroup></Project>`)
	writeCLIProject(t, filepath.Join(root, "cpm"), "A", `<Project Sdk="Microsoft.NET.Sdk">
  <PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup>
  <ItemGroup>
    <PackageReference Include="Contoso.Lib" />
    <PackageReference Include="Shared.Lib" />
    <PackageReference Include="Override.Lib" VersionOverride="2.0.0" />
  </ItemGroup>
</Project>`)
	writeCLIProject(t, filepath.Join(root, "cpm"), "B", `<Project Sdk="Microsoft.NET.Sdk">
  <PropertyGroup><TargetFramework>net6.0</TargetFramework></PropertyGroup>
  <ItemGroup><PackageReference Include="Shared.Lib" /></ItemGroup>
</Project>`)
	mustWriteFile(t, filepath.Join(root, "other", "nuget.config"), feeds.config([]string{"public"}, nil))
	writeCLIProject(t, filepath.Join(root, "other"), "Other", `<Project Sdk="Microsoft.NET.Sdk">
  <PropertyGroup><TargetFramework>net48</TargetFramework></PropertyGroup>
  <ItemGroup>
    <PackageReference Include="Shared.Lib" Version="1.0.0" />
    <PackageReference Include="Old.Lib" Version="1.0.0" />
  </ItemGroup>
</Project>`)
	return root, feeds
}

// loadBoth scans the workspace as the TUI does and loads it with the
// adapter, pairing each adapter project with its ParsedProject.
func loadBoth(t *testing.T, root string) (*workspaceSnapshot, *nuget.Adapter, []ecosystem.Project, []*msbuild.ParsedProject) {
	t.Helper()
	snapshot, err := scanWorkspace(root)
	if err != nil {
		t.Fatal(err)
	}
	var files []string
	for _, project := range snapshot.ParsedProjects {
		files = append(files, project.FilePath)
	}
	adapter := nuget.New(nuget.Options{})
	projects, warnings := adapter.Load(root, files)
	if len(warnings) > 0 {
		t.Fatalf("Load warnings: %q", warnings)
	}
	// The imported .props files Load lists after the projects are the
	// scan's PropsProjects, which it does not compare here.
	projects = slices.DeleteFunc(projects, func(p ecosystem.Project) bool { return p.Imported })
	if len(projects) != len(snapshot.ParsedProjects) {
		t.Fatalf("Load found %d projects, the scan %d", len(projects), len(snapshot.ParsedProjects))
	}
	parsed := make([]*msbuild.ParsedProject, len(projects))
	for i, project := range projects {
		at := slices.IndexFunc(snapshot.ParsedProjects, func(p *msbuild.ParsedProject) bool { return p.FilePath == project.Manifest })
		if at < 0 {
			t.Fatalf("Load reported %s, which the scan did not find", project.Manifest)
		}
		parsed[i] = snapshot.ParsedProjects[at]
	}
	return snapshot, adapter, projects, parsed
}

func TestNuGetAdapterLoadMatchesWorkspaceScan(t *testing.T) {
	root, _ := adapterWorkspace(t)
	snapshot, adapter, projects, parsed := loadBoth(t, root)
	for i, project := range projects {
		p := parsed[i]
		t.Run(p.FileName, func(t *testing.T) {
			var frameworks []string
			for framework := range p.TargetFrameworks {
				frameworks = append(frameworks, framework.Raw)
			}
			sort.Strings(frameworks)
			if !slices.Equal(project.Platforms, frameworks) {
				t.Errorf("Platforms = %q, want %q", project.Platforms, frameworks)
			}
			if want := p.Packages.Len() + len(p.Downloads); len(project.Dependencies) != want {
				t.Errorf("%d dependencies, want %d references and downloads", len(project.Dependencies), want)
			}
			if !slices.Contains(project.Inputs, p.FilePath) {
				t.Errorf("Inputs lack the project file: %q", project.Inputs)
			}
			for _, path := range msbuild.ProjectInputPaths(p) {
				if !slices.Contains(project.Inputs, path) {
					t.Errorf("Inputs lack %s, which the scan watches", path)
				}
			}
			for ref := range p.Packages {
				at := slices.IndexFunc(project.Dependencies, func(d ecosystem.Dependency) bool {
					return d.Name == ref.Name && d.Role != ecosystem.RoleDownload
				})
				if at < 0 {
					t.Errorf("no dependency for reference %s", ref.Name)
					continue
				}
				checkReference(t, p, ref, project.Dependencies[at])
			}
			for _, download := range p.Downloads {
				at := slices.IndexFunc(project.Dependencies, func(d ecosystem.Dependency) bool {
					return d.Name == download.Name && d.Role == ecosystem.RoleDownload
				})
				if at < 0 {
					t.Errorf("no dependency for PackageDownload %s", download.Name)
					continue
				}
				d := project.Dependencies[at]
				if d.Kind != "PackageDownload" || d.Spec != download.Requested || d.VersionOwner != download.Owner || d.Edit.Supported {
					t.Errorf("PackageDownload %s = %+v, want spec %q owned by %s, not editable", download.Name, d, download.Requested, download.Owner)
				}
			}
			for _, d := range project.Dependencies {
				if want := onlyAllowedSource(snapshot, p.FilePath, d.Name); d.Source != want {
					t.Errorf("%s: Source = %q, want %q (the one source its mapping allows)", d.Name, d.Source, want)
				}
				if u := adapter.PackageURL(d); u != "" {
					t.Errorf("%s: PackageURL = %q for a package from a local test feed", d.Name, u)
				}
			}
		})
	}
}

func checkReference(t *testing.T, p *msbuild.ParsedProject, ref msbuild.PackageReference, d ecosystem.Dependency) {
	t.Helper()
	declaration := p.Declarations[strings.ToLower(ref.Name)]
	wantKind := "PackageReference"
	if ref.Global {
		wantKind = "GlobalPackageReference"
	}
	wantOwner := p.ReferenceFileForPackage(ref.Name)
	if wantOwner == p.FilePath {
		wantOwner = ""
	}
	var wantVia ecosystem.Via
	var wantRef string
	switch {
	case declaration.VersionSource == msbuild.VersionCentral:
		wantVia, wantRef = ecosystem.ViaCentral, ref.Name
	case p.SourceFileForPackage(ref.Name) != p.FilePath:
		// The version is set in a file other projects import.
		wantVia, wantRef = ecosystem.ViaImport, ref.Name
	}
	got := fmt.Sprintf("kind=%s spec=%q pinned=%v versionOwner=%s referenceOwner=%s via=%s/%s", d.Kind, d.Spec, d.Pinned, d.VersionOwner, d.ReferenceOwner, d.Via, d.VersionRef)
	want := fmt.Sprintf("kind=%s spec=%q pinned=%v versionOwner=%s referenceOwner=%s via=%s/%s", wantKind, ref.Requested, ref.Locked, p.SourceFileForPackage(ref.Name), wantOwner, wantVia, wantRef)
	if got != want {
		t.Errorf("%s:\n got %s\nwant %s", ref.Name, got, want)
	}
	notes := make(map[string]bool)
	for _, note := range d.Notes {
		notes[note.Label] = true
	}
	for label, expected := range map[string]bool{
		"Global reference": ref.Global,
		"VersionOverride":  declaration.VersionSource == msbuild.VersionOverride,
		"Condition":        declaration.Conditional,
		// A global reference's note already says PrivateAssets=All.
		"Private assets": ref.PrivateAssets != "" && !ref.Global,
	} {
		if notes[label] != expected {
			t.Errorf("%s: note %s present = %v, want %v (notes %+v)", ref.Name, label, notes[label], expected, d.Notes)
		}
	}
}

// onlyAllowedSource is the URL of the one source the project's mapping
// allows for the package, by the mapping's own test (AllowsFor), or "".
func onlyAllowedSource(snapshot *workspaceSnapshot, path, packageID string) string {
	var allowed []string
	for _, source := range snapshot.Sources {
		if snapshot.SourceMapping.AllowsFor(path, source.Name, source.URL, packageID) && slices.Contains(sourcesOfProject(snapshot, path), source.URL) {
			allowed = append(allowed, source.URL)
		}
	}
	if len(allowed) != 1 {
		return ""
	}
	return allowed[0]
}

func sourcesOfProject(snapshot *workspaceSnapshot, path string) []string {
	sources, _ := snapshot.SourceMapping.ScopeSources(snapshot.SourceMapping.ScopesForPaths(path)[0])
	urls := make([]string, len(sources))
	for i, source := range sources {
		urls[i] = source.URL
	}
	return urls
}

func TestNuGetAdapterUpdateVersionMatchesStaticEditPlan(t *testing.T) {
	root, _ := adapterWorkspace(t)
	_, adapter, projects, parsed := loadBoth(t, root)
	edited := 0
	for i, project := range projects {
		for j, d := range project.Dependencies {
			if !d.Edit.Supported {
				continue
			}
			edited++
			change, err := manifestChange(adapter.UpdateVersion(context.Background(), project, j, "9.0.0"))
			plan, _, _, planErr := nuget.PlanPackageMutation("update", d.Name, "9.0.0", []nuget.MutationTarget{{Project: parsed[i]}}, nuget.MutationOptions{StaticOwnership: true, Runner: refusingRunner{}})
			if err != nil {
				// A version past a held range is refused by both, the same way.
				if planErr == nil || planErr.Error() != err.Error() {
					t.Errorf("%s %s: UpdateVersion: %v; the TUI's plan: %v", project.Name, d.Name, err, planErr)
				}
				continue
			}
			if err := planErr; err != nil {
				t.Errorf("%s %s: the TUI's plan refuses what the adapter allows: %v", project.Name, d.Name, err)
				continue
			}
			changes := plan.Changes()
			if len(changes) != 1 || changes[0].Path != change.Path || string(changes[0].After) != string(change.After) {
				t.Errorf("%s %s: UpdateVersion changes %s to\n%s\nthe TUI's plan %d file(s): %+v", project.Name, d.Name, change.Path, change.After, len(changes), plan.Paths())
			}
		}
	}
	if edited == 0 {
		t.Fatal("fixture problem: no dependency is editable")
	}
}

// refusingRunner fails every command, so a plan that would start MSBuild
// fails instead.
type refusingRunner struct{}

func (refusingRunner) Run(context.Context, string, ...string) ([]byte, error) {
	return nil, fmt.Errorf("the test does not run MSBuild")
}

func TestNuGetAdapterAssessAndChooseMatchAssessPackage(t *testing.T) {
	root, _ := adapterWorkspace(t)
	snapshot, adapter, projects, parsed := loadBoth(t, root)
	ctx := context.Background()
	results := ecosystem.AssessAll(ctx, adapter, projects)

	// The CLI's metadata: each package once, each project reading only
	// its own sources' answer.
	var requests []metadataRequest
	byID := make(map[string]int)
	for _, p := range parsed {
		for ref := range p.Packages {
			key := strings.ToLower(ref.Name)
			at, ok := byID[key]
			if !ok {
				at = len(requests)
				byID[key] = at
				requests = append(requests, metadataRequest{ID: ref.Name})
			}
			requests[at].Projects = append(requests[at].Projects, p.FilePath)
		}
	}
	metadata := (&cliRuntime{newService: feed.NewNugetServiceContext}).fetchCLIMetadata(ctx, snapshot, requests)

	compared := 0
	for i, project := range projects {
		p := parsed[i]
		for j, d := range project.Dependencies {
			if d.Role == ecosystem.RoleDownload {
				continue // the CLI does not assess a PackageDownload
			}
			ref, ok := findPackage(p, d.Name)
			if !ok {
				t.Fatalf("%s: no reference %s", p.FileName, d.Name)
			}
			a := results[i][j]
			info := metadata.forProject(d.Name, p.FilePath).Info
			where := p.FileName + " " + d.Name
			if info == nil {
				if a.Err == "" || len(a.Versions) > 0 {
					t.Errorf("%s: the CLI has no metadata, but Assess gives %+v", where, a)
				}
				continue
			}
			if a.Err != "" {
				t.Errorf("%s: Assess failed: %s", where, a.Err)
				continue
			}
			compared++
			// A version set in a shared file must suit every project
			// taking it from there, as the TUI's rows always required.
			frameworks := p.TargetFrameworks
			if owner := p.SourceFileForPackage(d.Name); owner != p.FilePath {
				frameworks = set.New[framework.TargetFramework]()
				for _, other := range parsed {
					if _, ok := findPackage(other, d.Name); ok && other.SourceFileForPackage(d.Name) == owner {
						for framework := range other.TargetFrameworks {
							frameworks.Add(framework)
						}
					}
				}
			}
			for _, policy := range []UpdateTarget{UpdateTargetCompatibleStable, UpdateTargetCompatible, UpdateTargetStable} {
				expected := assessPackage(info, []msbuild.PackageReference{ref}, frameworks, policy)
				expected.Advisories = reportedAdvisories(expected.Advisories, []*msbuild.ParsedProject{p})
				compareOffer(t, where+" "+string(policy), adapter, []ecosystem.Dependency{d}, []ecosystem.Assessment{a}, expected, policy)
			}
			var urls []string
			for _, advisory := range a.Advisories {
				urls = append(urls, advisory.URL)
			}
			var wantURLs []string
			for _, advisory := range assessPackage(info, []msbuild.PackageReference{ref}, p.TargetFrameworks, UpdateTargetStable).Advisories {
				if auditReports([]*msbuild.ParsedProject{p}, advisory.PackageVulnerability) {
					wantURLs = append(wantURLs, advisory.AdvisoryURL)
				}
			}
			if !slices.Equal(urls, wantURLs) {
				t.Errorf("%s: advisories %q, want %q", where, urls, wantURLs)
			}
			wantDeprecated := len(assessPackage(info, []msbuild.PackageReference{ref}, p.TargetFrameworks, UpdateTargetStable).Deprecations) > 0
			if (a.Deprecated != "") != wantDeprecated {
				t.Errorf("%s: Deprecated = %q, want deprecated %v", where, a.Deprecated, wantDeprecated)
			}
		}
	}
	if compared == 0 {
		t.Fatal("fixture problem: nothing compared")
	}

	// A central version shared by A (net8.0) and B (net6.0): the model
	// joins their assessments, each version as compatible as the worst
	// project finds it, which is assessPackage over both references and
	// both projects' frameworks.
	var deps []ecosystem.Dependency
	var assessments []ecosystem.Assessment
	var refs []msbuild.PackageReference
	frameworks := set.New[framework.TargetFramework]()
	var info *feed.PackageInfo
	for i, project := range projects {
		if project.Name != "A.csproj" && project.Name != "B.csproj" {
			continue
		}
		at := slices.IndexFunc(project.Dependencies, func(d ecosystem.Dependency) bool { return d.Name == "Shared.Lib" })
		deps = append(deps, project.Dependencies[at])
		assessments = append(assessments, results[i][at])
		ref, _ := findPackage(parsed[i], "Shared.Lib")
		refs = append(refs, ref)
		for framework := range parsed[i].TargetFrameworks {
			frameworks.Add(framework)
		}
		info = metadata.forProject("Shared.Lib", parsed[i].FilePath).Info
	}
	if len(deps) != 2 || info == nil {
		t.Fatalf("fixture problem: Shared.Lib in A and B: %d references, metadata %v", len(deps), info != nil)
	}
	for _, policy := range []UpdateTarget{UpdateTargetCompatibleStable, UpdateTargetCompatible, UpdateTargetStable} {
		compareOffer(t, "shared Shared.Lib "+string(policy), adapter, deps, assessments, assessPackage(info, refs, frameworks, policy), policy)
	}
}

// compareOffer checks updates.Choose over the adapter's assessments of the
// references against assessPackage's answer. Several assessments are
// joined as the model will join them: the versions every one lists, each
// with the worst compatibility.
func compareOffer(t *testing.T, where string, adapter *nuget.Adapter, deps []ecosystem.Dependency, assessments []ecosystem.Assessment, expected PackageAssessment, policy UpdateTarget) {
	t.Helper()
	in := updates.Input{V: adapter.Versioning(), PastSpec: adapter.Info().UpdatePastSpec, Versions: joinVersions(assessments)}
	for k, d := range deps {
		version := d.Resolved
		if version == "" {
			version = assessments[k].Resolved
		}
		in.Floors = append(in.Floors, updates.Floor{Version: version, Spec: d.EffectiveSpec, Pinned: d.Pinned, Held: d.Held})
	}
	o := updates.Choose(in, policy)
	name := func(v *feed.PackageVersion) string {
		if v == nil {
			return ""
		}
		return v.SemVer.String()
	}
	got := fmt.Sprintf("candidate=%s update=%s latest=%s latestUpdate=%s prerelease=%v", o.Candidate, o.Update, o.Latest, o.LatestUpdate, o.Prerelease)
	want := fmt.Sprintf("candidate=%s update=%s latest=%s latestUpdate=%s prerelease=%v", name(expected.Candidate), name(expected.Target), name(expected.Latest), name(expected.LatestTarget), expected.Prerelease)
	if got != want {
		t.Errorf("%s:\n Choose        %s\n assessPackage %s", where, got, want)
	}
	if expected.Candidate != nil && o.Compat != nuget.Compatibility(expected.CandidateCompatibility) {
		t.Errorf("%s: candidate compatibility %s, assessPackage %s", where, o.Compat, compatibilityLabel(expected.CandidateCompatibility))
	}
}

// joinVersions is the versions every assessment lists, newest first, each
// unlisted when any list has it so and as compatible as the worst list.
func joinVersions(assessments []ecosystem.Assessment) []ecosystem.PublishedVersion {
	joined := slices.Clone(assessments[0].Versions)
	for _, a := range assessments[1:] {
		var kept []ecosystem.PublishedVersion
		for _, v := range joined {
			at := slices.IndexFunc(a.Versions, func(w ecosystem.PublishedVersion) bool { return w.Version == v.Version })
			if at < 0 {
				continue
			}
			v.Unlisted = v.Unlisted || a.Versions[at].Unlisted
			v.Compat = max(v.Compat, a.Versions[at].Compat)
			kept = append(kept, v)
		}
		joined = kept
	}
	return joined
}

// nuget.Adapter's Restore is nuget.PlanRestore over the adapter's projects: the
// same dotnet restore steps, in the same order, with --force-evaluate where
// nuget.PlanRestore adds it. Edited dependencies count as changes to the files
// that own their versions.
func TestNuGetAdapterRestoreMatchesPlanRestore(t *testing.T) {
	isolateNuGetUser(t)
	root, parsed := restoreWorkspace(t)
	byPath := make(map[string]*msbuild.ParsedProject)
	var files []string
	for _, name := range []string{"App", "Lib", "Tool"} {
		byPath[parsed[name].FilePath] = parsed[name]
		files = append(files, parsed[name].FilePath)
	}
	adapter := nuget.New(nuget.Options{})
	projects, _ := adapter.Load(root, files)
	projects = slices.DeleteFunc(projects, func(p ecosystem.Project) bool { return p.Imported })
	if len(projects) != 3 {
		t.Fatalf("Load found %d projects", len(projects))
	}
	workspace := make([]*msbuild.ParsedProject, len(projects))
	index := make(map[string]int)
	for i, p := range projects {
		workspace[i] = byPath[p.Manifest]
		index[strings.TrimSuffix(filepath.Base(p.Manifest), ".csproj")] = i
	}
	props := filepath.Join(root, "Directory.Packages.props")
	shared := slices.IndexFunc(projects[index["Lib"]].Dependencies, func(d ecosystem.Dependency) bool { return d.Name == "Shared" })
	if shared < 0 || filepath.Clean(projects[index["Lib"]].Dependencies[shared].VersionOwner) != filepath.Clean(props) {
		t.Fatalf("Lib's Shared is not owned by %s: %+v", props, projects[index["Lib"]].Dependencies)
	}

	for _, tt := range []struct {
		name      string
		requested []string
		changed   []string
		edited    map[int][]int
		// planned is what nuget.PlanRestore is given as changed.
		planned []string
	}{
		{name: "shared file changed", requested: []string{"Tool"}, changed: []string{props}, planned: []string{props}},
		{name: "project file changed", requested: []string{"Lib"}, changed: []string{parsed["Lib"].FilePath}, planned: []string{parsed["Lib"].FilePath}},
		{name: "nothing changed", requested: []string{"App"}},
		{name: "central version edited", requested: []string{"Lib"}, edited: map[int][]int{index["Lib"]: {shared}}, planned: []string{props}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			req := ecosystem.RestoreRequest{Projects: projects, Changed: tt.changed, Edited: tt.edited}
			var requested []*msbuild.ParsedProject
			for _, name := range tt.requested {
				req.Requested = append(req.Requested, index[name])
				requested = append(requested, parsed[name])
			}
			want := nuget.PlanRestore(workspace, requested, tt.planned)
			got := adapter.Restore(req)
			if len(got) != len(want) || len(want) == 0 {
				t.Fatalf("Restore = %+v\nplanRestore = %v", got, stepNames(want))
			}
			for i, w := range want {
				g := got[i]
				argv := append([]string{"dotnet"}, w.Args...)
				if len(g.Commands) != 1 || !slices.Equal(g.Commands[0].Argv, argv) || g.Commands[0].Dir != "" ||
					g.Label != w.Project.FileName || !slices.Equal(g.Manifests, []string{w.Project.FilePath}) ||
					g.Reason != w.Reason || !g.Files {
					t.Errorf("step %d = %+v, want %v for %s (reason %q)", i, g, argv, w.Project.FileName, w.Reason)
				}
			}
		})
	}
}
