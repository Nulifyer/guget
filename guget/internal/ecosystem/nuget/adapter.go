package nuget

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/nulifyer/guget/internal/ecosystem"
	nugetconfig "github.com/nulifyer/guget/internal/ecosystem/nuget/config"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/feed"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/framework"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/projectedit"
	nugetversion "github.com/nulifyer/guget/internal/ecosystem/nuget/version"
	"github.com/nulifyer/guget/internal/edit"
	"github.com/nulifyer/guget/internal/parallel"
)

// Options configure an Adapter. There are none yet.
type Options struct{}

// Adapter is NuGet behind the ecosystem contract, for PackageReference
// projects (.csproj, .fsproj, .vbproj).
//
// Load reads projects with the static MSBuild evaluator
// (msbuild.ParseCsproj): it never starts MSBuild or any other process, and
// never runs anything a project file names. Nothing but restore, which the
// user starts, runs dotnet: an update edits the text that sets the version
// wherever it is written (planVersionSites), and Graph reads the last
// restore's project.assets.json.
//
// Assess uses each project's own NuGet configuration (NuGet.Config files
// and RestoreSources), with package source mapping deciding which sources
// may hear each package name, exactly as the CLI's list does.
type Adapter struct {
	opts Options
	mu   sync.Mutex
	// parsed are the projects and imported files of the last Load, by
	// manifest, so Assess need not parse them again.
	parsed map[string]*msbuild.ParsedProject
	// workspace are the project files of the last Load, in order: the
	// projects that may share a version owner, a restore, or a source
	// scope with each other.
	workspace []*msbuild.ParsedProject
	// graph is the workspace's projects and their project references, for
	// the limits an update meets (ProjectGraph.Limits).
	graph *ProjectGraph
	// sources is the source configuration of the last Load; sourcesErr
	// says why it could not be read.
	sources    nugetconfig.Workspace
	sourcesErr error
	// primed are projects the caller already parsed, by path, for the next
	// Load to use instead of parsing them again (UseParsed). primedSources
	// is the source configuration the caller resolved for primedOrder, the
	// same projects in the caller's order.
	primed        map[string]*msbuild.ParsedProject
	primedOrder   []*msbuild.ParsedProject
	primedSources *nugetconfig.Workspace
	// services are the metadata services, kept while the configured
	// sources stay the same (sourcesKey), so a service index is read once.
	services    []*feed.NugetService
	servicesKey string
	// lockCaches are the source answers lock files share (lockCache).
	lockCaches map[string]*lockCache
	// metadata caches each package's metadata, audited, by package ID and
	// scope configuration (metadataKey). Only answers are kept: a failure
	// is asked again next time.
	metadata map[string]feed.PackageMetadata
	// answers are what the sources last said of each package a project
	// asked about, failures included (VersionFacts).
	answers map[answered]feed.PackageMetadata
	// flights are the metadata fetches on their way, by metadataKey.
	flights map[string]*metadataFlight
	// metadataGen counts changes to metadata, so remembered limits
	// (limitMemo) are dropped when the metadata they read changes.
	metadataGen uint64
	// readings are the projects as the steps of the current plan read them
	// (planReading).
	readings map[readingKey]*reading
	// evaluated counts the evaluations of planReading, for tests.
	evaluated int
	// checked are the files the plans since the last Load found well formed.
	checked *projectedit.Checked

	// dependencies is like metadata for packages no project references,
	// read only to follow an update's dependencies (ReadForUpdate), so
	// without an audit. dependenciesAsked are the keys asked for, answered
	// or not.
	dependencies      map[string]feed.PackageMetadata
	dependenciesAsked map[string]bool

	// configPackages are the packages of packages.config files read so far.
	configFiles    configFiles
	configPackages configAssetsCache
	// newConfigs are the projects, by manifest, the last add planned for which
	// creates a packages.config.
	newConfigs map[string]bool

	// limitMu guards limits, the limits worked out for the current graph
	// and metadataGen.
	limitMu sync.Mutex
	limits  *limitMemo
	// sharersMemo is guarded by limitMu too.
	sharersMemo sharerMemo
}

// New returns a NuGet adapter.
func New(opts Options) *Adapter {
	return &Adapter{opts: opts, parsed: make(map[string]*msbuild.ParsedProject)}
}

var (
	_ ecosystem.PackageManager    = (*Adapter)(nil)
	_ ecosystem.UpdateBlockers    = (*Adapter)(nil)
	_ ecosystem.UpdateLimiter     = (*Adapter)(nil)
	_ ecosystem.CompanionLimiter  = (*Adapter)(nil)
	_ ecosystem.UpdateReader      = (*Adapter)(nil)
	_ ecosystem.UnusablePlatforms = (*Adapter)(nil)
	_ ecosystem.RemoveRefusals    = (*Adapter)(nil)
	_ ecosystem.Refresher         = (*Adapter)(nil)
)

// UseParsed hands the next Load projects the caller has already parsed with
// msbuild.ParseCsproj, such as the TUI's workspace scan, so Load reuses them
// instead of reading the files again. A project Load is not asked for is
// dropped. sources, when not nil, is the source configuration the caller
// resolved for exactly these projects; Load uses it instead of reading the
// NuGet configuration files again when it loads these projects, in this
// order, and no others.
func (a *Adapter) UseParsed(sources *nugetconfig.Workspace, projects ...*msbuild.ParsedProject) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.primedSources = sources
	a.primedOrder = projects
	a.primed = make(map[string]*msbuild.ParsedProject, len(projects))
	for _, project := range projects {
		if project != nil {
			a.primed[project.FilePath] = project
		}
	}
}

// Refresh drops the metadata services and every cached answer, so the next
// Assess reads service indexes and package metadata again, as an explicit
// reload asks.
func (a *Adapter) Refresh() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.services, a.servicesKey, a.metadata, a.flights = nil, "", nil, nil
	a.dependencies, a.dependenciesAsked, a.answers = nil, nil, nil
	a.metadataGen++
	feed.ForgetServiceIndexes()
}

// nugetOrgIndex is nuget.org's V3 service index, the public registry.
const nugetOrgIndex = "https://api.nuget.org/v3/index.json"

func (a *Adapter) ID() ecosystem.ID { return ecosystem.NuGet }

func (a *Adapter) Wants(name string) bool {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".csproj", ".fsproj", ".vbproj":
		return true
	}
	return false
}

func (a *Adapter) Info() ecosystem.Info {
	return ecosystem.Info{
		DisplayName: "NuGet",
		Manifests:   []string{"*.csproj", "*.fsproj", "*.vbproj"},
		Registries:  map[string]string{"api.nuget.org": "nuget.org"},
		// A NuGet reference names one version (its lower bound), and
		// dotnet package update moves it across majors.
		UpdatePastSpec: true,
		ListPlatforms:  true,
	}
}

func (a *Adapter) Versioning() ecosystem.Versioning { return nugetversion.Versioning{} }

// PackageURL is the package's nuget.org page when nuget.org is the only
// source the project may get it from. A package any other source may
// supply could be a private package that shares a public name.
func (a *Adapter) PackageURL(dep ecosystem.Dependency) string {
	if dep.Name == "" || !PublicSource(dep.Source) {
		return ""
	}
	return "https://www.nuget.org/packages/" + url.PathEscape(dep.Name)
}

// PublicSource reports whether sourceURL is nuget.org's V3 index, the one
// public NuGet source.
func PublicSource(sourceURL string) bool {
	return strings.EqualFold(strings.TrimRight(sourceURL, "/"), nugetOrgIndex)
}

// Load parses each project file with static evaluation and reads the NuGet
// configuration each one restores with. It does no network access and
// starts no process.
//
// After the projects come the .props files that set a version for them
// (Directory.Packages.props, an imported props file), as Imported
// projects of their own declarations, so those can be seen and updated in
// one place. Each one's dependencies are the PackageVersion and
// PackageReference items the file itself declares.
func (a *Adapter) Load(root string, files []string) ([]ecosystem.Project, []string) {
	var warnings []string
	parse := msbuild.NewProjectParser()
	a.mu.Lock()
	primed, primedOrder, primedSources := a.primed, a.primedOrder, a.primedSources
	a.primed, a.primedOrder, a.primedSources = nil, nil, nil
	a.mu.Unlock()
	// The projects the scan did not parse already are read at the same
	// time; the list keeps the files' order.
	type loaded struct {
		project *msbuild.ParsedProject
		warning string
	}
	results := make([]loaded, len(files))
	parallel.For(len(files), func(i int) {
		file := files[i]
		if !a.Wants(filepath.Base(file)) {
			return
		}
		abs, err := filepath.Abs(file)
		if err != nil {
			results[i].warning = fmt.Sprintf("%s: %v", file, err)
			return
		}
		project := primed[abs]
		if project == nil {
			if project, err = parse(abs); err != nil {
				results[i].warning = err.Error()
				return
			}
		}
		results[i].project = project
	})
	var parsed []*msbuild.ParsedProject
	for _, r := range results {
		if r.warning != "" {
			warnings = append(warnings, r.warning)
		} else if r.project != nil {
			parsed = append(parsed, r.project)
		}
	}
	warnings = append(warnings, SDKGapWarnings(parsed)...)
	imported, problems := importedFiles(parsed)
	warnings = append(warnings, problems...)
	var sources nugetconfig.Workspace
	var err error
	if primedSources != nil && len(parsed) > 0 && slices.Equal(parsed, primedOrder) {
		sources = *primedSources
	} else {
		sources, err = resolveSources(parsed)
	}
	if err != nil {
		warnings = append(warnings, "NuGet configuration: "+err.Error())
	}
	a.mu.Lock()
	a.readings, a.checked = nil, &projectedit.Checked{}
	a.parsed = make(map[string]*msbuild.ParsedProject, len(parsed)+len(imported))
	a.newConfigs = nil
	for _, project := range parsed {
		a.parsed[project.FilePath] = project
	}
	for _, file := range imported {
		a.parsed[file.FilePath] = file
	}
	references := ProjectReferences(parsed)
	graph := NewProjectGraph(parsed, references)
	a.workspace, a.graph = parsed, graph
	a.sources, a.sourcesErr = sources, err
	a.mu.Unlock()
	projects := make([]ecosystem.Project, 0, len(parsed)+len(imported))
	for _, project := range parsed {
		p := a.project(project, sources, err == nil)
		p.References = references[project.FilePath]
		if project.UsesPackagesConfig() {
			// It runs with the assemblies of the libraries it references, so it
			// needs their packages at least as new. NuGet holds two
			// packages.config projects to nothing.
			p.References = slices.DeleteFunc(slices.Clone(p.References), func(path string) bool {
				other := graph.byKey[OwnerKey(filepath.Clean(path))]
				return other == nil || other.UsesPackagesConfig()
			})
		}
		projects = append(projects, p)
	}
	for _, file := range imported {
		projects = append(projects, a.importedProject(file, parsed, sources, err == nil))
	}
	numberEntries(projects, slices.Concat(parsed, imported))
	return projects, warnings
}

// numberEntries tells apart the entries one file has for a package, or its
// definitions of a property, under different conditions, when the projects,
// read from parsed, or the target frameworks of one do not all take the
// version from the same place: their VersionRefs get a number in file order
// ("A #1", "A #2"), so an update of one is no update of the others. The
// entries of a project's own file, and an imported file's own
// declarations, get one when only some frameworks read them.
func numberEntries(projects []ecosystem.Project, parsed []*msbuild.ParsedProject) {
	type entry struct {
		places string
		start  int
		deps   []*ecosystem.Dependency
	}
	shared := map[string][]*entry{}
	for i := range projects {
		for j := range projects[i].Dependencies {
			dep := &projects[i].Dependencies[j]
			if dep.Condition == "" && dep.Via == "" {
				continue
			}
			name := strings.ToLower(dep.Name)
			sites := groupSites(parsed[i], name, declarationFrameworks(parsed[i], *dep))
			if len(sites) == 0 {
				continue
			}
			places, start := make([]string, len(sites)), sites[0].Start
			for k, site := range sites {
				places[k], start = site.Key(), min(start, site.Start)
			}
			slices.Sort(places)
			key, at := OwnerKey(dep.VersionOwner)+"\x00"+strings.ToLower(dep.VersionRef), strings.Join(places, "\x01")
			if dep.Via == ecosystem.ViaProperty {
				key += "\x00property" // a package may have the property's name
			}
			found := slices.IndexFunc(shared[key], func(e *entry) bool { return e.places == at })
			if found < 0 {
				found = len(shared[key])
				shared[key] = append(shared[key], &entry{places: at, start: start})
			}
			shared[key][found].deps = append(shared[key][found].deps, dep)
		}
	}
	for _, entries := range shared {
		if len(entries) < 2 {
			continue
		}
		slices.SortFunc(entries, func(a, b *entry) int {
			return cmp.Or(cmp.Compare(a.start, b.start), strings.Compare(a.places, b.places))
		})
		for n, e := range entries {
			for _, dep := range e.deps {
				dep.VersionRef = fmt.Sprintf("%s #%d", dep.VersionRef, n+1)
			}
		}
	}
}

// sharedProperty is the property whose definitions sites, the places one
// version is written, all are, or "" when one of them is not a property's.
func sharedProperty(sites []msbuild.VersionSite) string {
	property := sites[0].Property
	if slices.ContainsFunc(sites, func(s msbuild.VersionSite) bool { return !strings.EqualFold(s.Property, property) }) {
		return ""
	}
	return property
}

// importedFiles parses the .props files that own a package version of one
// of the projects, or a central version none of them references, each as a
// project of its own declarations (msbuild.ParsePropsAsProjectReading), in path
// order. A file that declares no package is left out.
func importedFiles(projects []*msbuild.ParsedProject) ([]*msbuild.ParsedProject, []string) {
	seen := make(map[string]bool)
	var paths []string
	add := func(project *msbuild.ParsedProject, owner string) {
		if !strings.EqualFold(filepath.Ext(owner), ".props") {
			return
		}
		if _, sdk := project.SDKOf(owner); sdk {
			return // an SDK's own file is not the workspace's
		}
		abs, err := filepath.Abs(owner)
		if err != nil || seen[abs] {
			return
		}
		seen[abs] = true
		paths = append(paths, abs)
	}
	for _, project := range projects {
		for _, owner := range project.PackageSources {
			add(project, owner)
		}
		for _, version := range project.CentralVersions {
			if owner := version.Owner; owner != "" && !seen[owner] {
				add(project, owner)
			}
		}
	}
	sort.Strings(paths)
	var files []*msbuild.ParsedProject
	var warnings []string
	for _, path := range paths {
		file, err := msbuild.ParsePropsAsProjectReading(path, nil, consumerPlatforms(consumersOf(projects, path))...)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("%s: %v", path, err))
			continue
		}
		if file.Packages.Len() > 0 {
			files = append(files, file)
		}
	}
	return files, warnings
}

// importedProject describes a .props file's own declarations. Each one's
// version owner is the file, or the one defining the property it takes its
// version from. The file's consumers are the projects that
// take a version from it: their frameworks are its Platforms, and their
// configuration its source.
func (a *Adapter) importedProject(file *msbuild.ParsedProject, projects []*msbuild.ParsedProject, sources nugetconfig.Workspace, configured bool) ecosystem.Project {
	out := ecosystem.Project{
		Ecosystem: ecosystem.NuGet,
		Manifest:  file.FilePath,
		Name:      file.FileName,
		Tool:      "dotnet",
		Imported:  true,
		Inputs:    slices.Compact(slices.Sorted(slices.Values(msbuild.ProjectInputPaths(file)))),
	}
	consumers := consumersOf(projects, file.FilePath)
	out.Platforms = consumerPlatforms(consumers)
	refs := file.Packages.ToSlice()
	slices.SortFunc(refs, func(a, b msbuild.PackageReference) int {
		return cmp.Or(strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)), strings.Compare(a.Requested, b.Requested), strings.Compare(a.PrivateAssets, b.PrivateAssets), strings.Compare(a.Name, b.Name))
	})
	entries := map[string]int{}
	for _, ref := range refs {
		entries[strings.ToLower(ref.Name)]++
	}
	describe := func(ref msbuild.PackageReference) ecosystem.Dependency {
		dep := ecosystem.Dependency{
			Name:          ref.Name,
			Kind:          "PackageVersion",
			Spec:          ref.Requested,
			EffectiveSpec: ref.Requested,
			VersionOwner:  file.FilePath,
			Pinned:        ref.Locked,
			Held:          !ref.Locked && nugetversion.Held(ref.Requested),
			Edit:          ecosystem.EditSupport{Supported: true},
		}
		// A pin whose entry is for some frameworks only, takes its version
		// from elsewhere, or has an Update entry too is not one guget can
		// move.
		name := strings.ToLower(ref.Name)
		if written := file.Versions[name]; entries[name] == 1 && len(written.Sites) == 1 && written.Sites[0].Frameworks == nil && written.Unwritten == "" {
			for _, consumer := range PinConsumers(projects, file.FilePath, ref.Name) {
				dep.PinsFor = append(dep.PinsFor, consumer.FilePath)
			}
		}
		if undecided := file.Versions[name].Undecided; undecided != "" {
			dep.Edit = ecosystem.EditSupport{Reason: undecided}
		}
		if ref.Global {
			dep.Kind = globalKind
			dep.Notes = append(dep.Notes, globalNote(file.FilePath))
		}
		if configured {
			paths := make([]string, len(consumers))
			for i, consumer := range consumers {
				paths[i] = consumer.FilePath
			}
			dep.Source, dep.SourceName = onlySourceFor(sources.Mapping, sources.Sources, paths, ref.Name)
		}
		dep.Remote = dep.Source == ""
		return dep
	}
	// written gives dep the version text in sites and, when a property holds
	// it, names the property as the projects reading the file do.
	written := func(dep *ecosystem.Dependency, sites []msbuild.VersionSite) {
		text := sites[0].Text
		dep.Spec, dep.EffectiveSpec, dep.Pinned = text, text, msbuild.IsExactLock(text)
		dep.Held = !dep.Pinned && nugetversion.Held(text)
		if property := sharedProperty(sites); property != "" {
			dep.Via, dep.VersionRef, dep.VersionOwner = ecosystem.ViaProperty, property, sites[0].File
		}
	}
	for i, ref := range refs {
		groups := versionGroups(file, ref.Name)
		if len(groups) == 0 || len(groups) == 1 && groups[0].Sites[0].Frameworks == nil {
			dep := describe(ref)
			if entries[strings.ToLower(ref.Name)] == 1 && len(groups) == 1 && len(groups[0].Sites) == 1 {
				written(&dep, groups[0].Sites)
			}
			out.Dependencies = append(out.Dependencies, dep)
			continue
		}
		if i > 0 && strings.EqualFold(refs[i-1].Name, ref.Name) {
			continue // the package's first reference listed every group
		}
		for _, group := range groups {
			// Each entry the projects' frameworks read, as a project reading
			// the file lists them (references). Its kind is that of the
			// reference with its version.
			text, declared := group.Sites[0].Text, ref
			for _, other := range refs[i : i+entries[strings.ToLower(ref.Name)]] {
				if other.Requested == text {
					declared = other
					break
				}
			}
			own := describe(declared)
			own.Condition, own.VersionRef = frameworkCondition(group.Frameworks), own.Name
			written(&own, group.Sites)
			out.Dependencies = append(out.Dependencies, own)
		}
	}
	return out
}

// consumerPlatforms are the target frameworks of projects, sorted.
func consumerPlatforms(projects []*msbuild.ParsedProject) []string {
	var out []string
	for _, project := range projects {
		for framework := range project.TargetFrameworks {
			out = append(out, framework.Raw)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// consumersOf are the projects that take a package version from path, or
// import it.
func consumersOf(projects []*msbuild.ParsedProject, path string) []*msbuild.ParsedProject {
	var out []*msbuild.ParsedProject
	for _, project := range projects {
		uses := false
		for _, owner := range project.PackageSources {
			if sameFile(owner, path) {
				uses = true
				break
			}
		}
		if !uses {
			for input := range project.InputRevisions {
				if sameFile(input, path) {
					uses = true
					break
				}
			}
		}
		if uses {
			out = append(out, project)
		}
	}
	return out
}

// resolveSources resolves the sources restore uses for each project, as the
// workspace scan does (workspace_sources.go in package main).
func resolveSources(projects []*msbuild.ParsedProject) (nugetconfig.Workspace, error) {
	inputs := make([]nugetconfig.Project, 0, len(projects))
	for _, project := range projects {
		var consumed []string
		for path := range project.InputRevisions {
			consumed = append(consumed, filepath.Clean(path))
		}
		for _, path := range project.PackageSources {
			consumed = append(consumed, filepath.Clean(path))
		}
		slices.Sort(consumed)
		inputs = append(inputs, nugetconfig.Project{
			Path:                            project.FilePath,
			RestoreSources:                  project.RestoreSources,
			RestoreAdditionalProjectSources: project.RestoreAdditionalProjectSources,
			ConsumedFiles:                   slices.Compact(consumed),
		})
	}
	return nugetconfig.ResolveWorkspace(inputs)
}

// project describes one parsed project. configured is false when the NuGet
// configuration could not be read; no dependency then names a source.
func (a *Adapter) project(p *msbuild.ParsedProject, sources nugetconfig.Workspace, configured bool) ecosystem.Project {
	out := ecosystem.Project{
		Ecosystem: ecosystem.NuGet,
		Manifest:  p.FilePath,
		Name:      p.FileName,
		Tool:      "dotnet",
	}
	if p.LockFile.Exists {
		out.Lockfile = p.LockFile.Path
	}
	for framework := range p.TargetFrameworks {
		out.Platforms = append(out.Platforms, framework.Raw)
	}
	sort.Strings(out.Platforms)
	out.Inputs = projectInputs(p, sources)

	refs := p.Packages.ToSlice()
	sort.Slice(refs, func(i, j int) bool { return strings.ToLower(refs[i].Name) < strings.ToLower(refs[j].Name) })
	for _, ref := range refs {
		out.Dependencies = append(out.Dependencies, a.references(p, ref)...)
	}
	for _, download := range p.Downloads {
		dep := ecosystem.Dependency{
			Name:          download.Name,
			Kind:          "PackageDownload",
			Role:          ecosystem.RoleDownload,
			Spec:          download.Requested,
			EffectiveSpec: download.Requested,
			VersionOwner:  download.Owner,
			Pinned:        msbuild.IsExactLock(download.Requested),
			Edit:          ecosystem.EditSupport{Reason: "a PackageDownload is downloaded on restore and not referenced; guget does not edit it"},
		}
		if !sameFile(download.Owner, p.FilePath) {
			dep.ReferenceOwner = download.Owner
		}
		out.Dependencies = append(out.Dependencies, dep)
	}
	out.Dependencies = append(out.Dependencies, ConfigDependencies(p)...)
	if configured {
		for i := range out.Dependencies {
			out.Dependencies[i].Source, out.Dependencies[i].SourceName = onlySourceFor(sources.Mapping, sources.Sources, []string{p.FilePath}, out.Dependencies[i].Name)
		}
	}
	for i := range out.Dependencies {
		// Every NuGet package comes from a source, named or not.
		out.Dependencies[i].Remote = out.Dependencies[i].Source == ""
	}
	return out
}

// projectInputs are the files whose change alters what Load reports for p:
// its project file, imports and version owners, the files static evaluation
// found missing, and the NuGet configuration files restore would read.
func projectInputs(p *msbuild.ParsedProject, sources nugetconfig.Workspace) []string {
	inputs := msbuild.ProjectInputPaths(p)
	inputs = append(inputs, p.AbsentInputs...)
	inputs = append(inputs, nugetconfig.CandidatePaths(filepath.Dir(p.FilePath), nugetconfig.Environment{})...)
	for path := range sources.InputRevisions {
		inputs = append(inputs, path)
	}
	slices.Sort(inputs)
	return slices.Compact(inputs)
}

// references describes one PackageReference or GlobalPackageReference: one
// declaration, or one for each set of target frameworks that reads its
// version from different places (versionGroups), so that each is assessed
// and updated against its own frameworks.
func (a *Adapter) references(p *msbuild.ParsedProject, ref msbuild.PackageReference) []ecosystem.Dependency {
	groups := versionGroups(p, ref.Name)
	if len(groups) < 2 {
		return []ecosystem.Dependency{a.reference(p, ref)}
	}
	deps := make([]ecosystem.Dependency, 0, len(groups))
	for _, group := range groups {
		site := group.Sites[0]
		declared := ref
		declared.Requested, declared.Version, declared.Locked = site.Text, nugetversion.RequestedVersion(site.Text), msbuild.IsExactLock(site.Text)
		dep := a.reference(p, declared)
		dep.Condition = frameworkCondition(group.Frameworks)
		dep.VersionOwner = site.File
		if property := sharedProperty(group.Sites); property != "" {
			// Other packages may take their version from it too.
			dep.Via, dep.VersionRef = ecosystem.ViaProperty, property
		} else {
			// Each framework's declaration is its own entry in its file.
			dep.Via, dep.VersionRef = entryVia(p, dep.Name, site.File), dep.Name
		}
		deps = append(deps, dep)
	}
	return deps
}

// entryVia is how packageID's version written in file, which only some of p's
// frameworks may read, reaches p. The other frameworks' can be in other files.
func entryVia(p *msbuild.ParsedProject, packageID, file string) ecosystem.Via {
	own := sameFile(file, p.FilePath)
	entry, central := p.CentralVersions[strings.ToLower(packageID)]
	if central {
		central = sameFile(entry.Owner, file)
	} else {
		// An entry under a framework condition is not among CentralVersions.
		central = !own && ProjectCPMTarget(p) != ""
	}
	switch {
	case central:
		return ecosystem.ViaCentral
	case own:
		return ""
	}
	return ecosystem.ViaImport
}

// reference describes one PackageReference or GlobalPackageReference.
func (a *Adapter) reference(p *msbuild.ParsedProject, ref msbuild.PackageReference) ecosystem.Dependency {
	key := strings.ToLower(ref.Name)
	declaration := p.Declarations[key]
	dep := ecosystem.Dependency{
		Name:          ref.Name,
		Kind:          "PackageReference",
		Spec:          ref.Requested,
		EffectiveSpec: ref.Requested,
		VersionOwner:  p.SourceFileForPackage(ref.Name),
		Pinned:        ref.Locked,
		Held:          !ref.Locked && nugetversion.Held(ref.Requested),
	}
	if owner := p.ReferenceFileForPackage(ref.Name); !sameFile(owner, p.FilePath) {
		dep.ReferenceOwner = owner
	}
	if !sameFile(dep.VersionOwner, p.FilePath) {
		// The version is shared with every project importing the file.
		dep.Via, dep.VersionRef = ecosystem.ViaImport, ref.Name
	}
	if ref.Global {
		dep.Kind = globalKind
		dep.Notes = append(dep.Notes, globalNote(p.ReferenceFileForPackage(ref.Name)))
	}
	switch declaration.VersionSource {
	case msbuild.VersionCentral:
		dep.Via, dep.VersionRef = ecosystem.ViaCentral, ref.Name
	case msbuild.VersionOverride:
		if central, ok := p.CentralVersions[key]; ok {
			dep.Notes = append(dep.Notes, ecosystem.Note{Label: "VersionOverride", Text: "instead of " + central.Version + " in " + filepath.Base(central.Owner)})
		} else {
			dep.Notes = append(dep.Notes, ecosystem.Note{Label: "VersionOverride", Text: "instead of the central version"})
		}
	}
	if declaration.Property != "" {
		// Every declaration taking its version from the property moves
		// with it.
		dep.Via, dep.VersionRef = ecosystem.ViaProperty, declaration.Property
	}
	if ref.PrivateAssets != "" && !ref.Global {
		dep.Notes = append(dep.Notes, ecosystem.Note{Label: "Private assets", Text: ref.PrivateAssets})
	}
	if only := onlyFrameworks(p, ref.Name); only != nil {
		// Each framework's evaluation decided it: only these declare it.
		dep.Notes = append(dep.Notes, ecosystem.Note{Label: "Condition", Text: strings.Join(only, ", ") + " only"})
	} else if declaration.Conditional {
		dep.Notes = append(dep.Notes, ecosystem.Note{Label: "Condition", Text: "could not be evaluated"})
	}
	if declaration.Problem != "" {
		dep.Notes = append(dep.Notes, ecosystem.Note{Label: "Restore error", Text: declaration.Problem})
	}
	if sdk, ok := declarationSDK(p, ref.Name); ok {
		dep.Notes = append(dep.Notes, ecosystem.Note{Label: "SDK", Text: "added by the " + sdk.Name + " " + sdk.Version + " SDK"})
	}
	dep.Edit = UpdateSupport(p, ref.Name)
	return dep
}

// UpdateSupport says whether an update can change the version of p's
// reference to name, by the rules PlanPackageMutation applies: a restore
// error is refused, and so is a version no file writes literally.
func UpdateSupport(p *msbuild.ParsedProject, name string) ecosystem.EditSupport {
	declaration := p.Declarations[strings.ToLower(name)]
	if err := sdkProblem(p, name); err != nil {
		return ecosystem.EditSupport{Reason: err.Error()}
	}
	if err := declarationProblem(p, name); err != nil {
		return ecosystem.EditSupport{Reason: err.Error()}
	}
	if declaration.Problem != "" {
		return ecosystem.EditSupport{Reason: declaration.Problem}
	}
	versions := p.Versions[strings.ToLower(name)]
	if versions.Unwritten != "" {
		return ecosystem.EditSupport{Reason: UnwrittenVersionError{Package: name, Project: p.FileName, Reason: versions.Unwritten}.Error()}
	}
	if versions.Undecided != "" {
		return ecosystem.EditSupport{Reason: versions.Undecided}
	}
	if len(versions.Sites) == 0 {
		return ecosystem.EditSupport{Reason: "no version is written for " + name + " in " + p.FileName + " or the files it imports"}
	}
	for _, site := range versions.Sites {
		if !editableVersionFile(site.File) {
			return ecosystem.EditSupport{Reason: "the version is set in " + filepath.Base(site.File) + "; guget edits versions in project, .props and .targets files"}
		}
	}
	return ecosystem.EditSupport{Supported: true}
}

// onlySourceFor is the URL and name of the one source every project at
// paths may get packageID from, or "" when they may use several, or none,
// or different ones.
func onlySourceFor(mapping *nugetconfig.PackageSourceMapping, sources []nugetconfig.Source, paths []string, packageID string) (url, name string) {
	wrapped := make([]source, len(sources))
	for i, s := range sources {
		wrapped[i] = source{s}
	}
	for i, scope := range mapping.ScopesForPaths(paths...) {
		eligible := nugetconfig.EligibleServices(mapping, wrapped, scope, packageID)
		if len(eligible) != 1 || i > 0 && eligible[0].URL != url {
			return "", ""
		}
		url, name = eligible[0].URL, eligible[0].Name
	}
	return url, name
}

// globalKind is the Kind of a reference every project importing its file has.
const globalKind = "GlobalPackageReference"

// globalNote explains a GlobalPackageReference declared in file.
func globalNote(file string) ecosystem.Note {
	return ecosystem.Note{Label: "Global reference", Text: "every project importing " + filepath.Base(file)}
}

// source lets source mapping filter configured sources.
type source struct{ nugetconfig.Source }

func (s source) SourceName() string { return s.Name }
func (s source) SourceURL() string  { return s.URL }

func sameFile(a, b string) bool {
	return OwnerKey(filepath.Clean(a)) == OwnerKey(filepath.Clean(b))
}

// readAgain parses project's file again, so a plan reflects the files as
// they are now: a project file with static evaluation, an imported .props
// file as a project of its own declarations.
func (a *Adapter) readAgain(project ecosystem.Project) (*msbuild.ParsedProject, error) {
	return parseReading(project, nil)
}

// parseReading parses project's file and what it imports through read, or
// from disk when read is nil.
func parseReading(project ecosystem.Project, read func(string) ([]byte, error)) (*msbuild.ParsedProject, error) {
	if project.Imported {
		return msbuild.ParsePropsAsProjectReading(project.Manifest, read, project.Platforms...)
	}
	return msbuild.NewProjectParserReading(nil, read)(project.Manifest)
}

// parsedProject is project as the last Load parsed it, or a fresh parse.
func (a *Adapter) parsedProject(project ecosystem.Project) (*msbuild.ParsedProject, error) {
	a.mu.Lock()
	parsed := a.parsed[project.Manifest]
	a.mu.Unlock()
	if parsed != nil {
		return parsed, nil
	}
	return a.readAgain(project)
}

// UpdateVersion plans changing project.Dependencies[dep]'s version, with
// the checks the TUI's update makes (PlanPackageMutation): restore errors,
// supported owners, central floating versions. It reads the project again,
// so the plan reflects the files as they are now, and edits the text that
// sets the version wherever it is written: the reference, the central
// PackageVersion, or the property the version comes from. The editor keeps
// an exact pin's brackets. It runs nothing.
//
// A file that holds the version for projects with different NuGet source
// scopes (a Directory.Packages.props shared by projects with different
// source mappings) is written only with a version every one of them can
// get: the check asks their sources when their answers are not cached
// (SharedOwnerVersionProblem).
//
// The update carries edit guards for the files the shown projects were read
// from (theirs, their imports, NuGet configuration): if one changed since
// the last Load, applying the update refuses with edit.ErrStale instead of
// writing a version chosen from what is no longer there. With pending
// edits, the checks and the guards are of the files on disk; the edits go
// to where the project, evaluated again from the pending files, has the
// version written.
func (a *Adapter) UpdateVersion(ctx context.Context, pending []edit.Change, project ecosystem.Project, dep int, version string) (ecosystem.Update, error) {
	if dep >= 0 && dep < len(project.Dependencies) && InPackagesConfig(project.Dependencies[dep]) {
		return a.updateConfig(ctx, pending, project, project.Dependencies[dep], version)
	}
	changes, err := a.editVersion(ctx, pending, project, dep, version)
	if err != nil {
		return ecosystem.Update{}, err
	}
	d := project.Dependencies[dep]
	if err := a.sharedOwnerProblem(ctx, project, d.Name, version); err != nil {
		return ecosystem.Update{}, err
	}
	return ecosystem.Update{Changes: append(changes, a.guards(project, d.Name)...), Lock: a.lockMoves(project, dep, version)}, nil
}

// sharedOwnerProblem refuses version when a file the update writes is
// shared by projects of different source scopes and one of them cannot get
// version from its sources, with ecosystem.ErrNoAnswer when that is not known.
func (a *Adapter) sharedOwnerProblem(ctx context.Context, project ecosystem.Project, packageID, version string) error {
	a.mu.Lock()
	p := a.parsed[project.Manifest]
	graph, workspace, sources, err := a.graph, a.workspace, a.sources, a.sourcesErr
	a.mu.Unlock()
	if p == nil || err != nil {
		return nil
	}
	targets := []*msbuild.ParsedProject{p}
	if project.Imported {
		targets = nil
		for _, consumer := range workspace {
			if ReferencesPackage(consumer, packageID) && sameFile(consumer.SourceFileForPackage(packageID), project.Manifest) {
				targets = append(targets, consumer)
			}
		}
		if len(targets) == 0 {
			pinned := PinConsumers(workspace, project.Manifest, packageID)
			paths := make([]string, len(pinned))
			for i, consumer := range pinned {
				paths[i] = consumer.FilePath
			}
			if len(pinned) > 1 && len(sources.Mapping.ScopesForPaths(paths...)) > 1 {
				if problem := a.versionSourceProblem(ctx, pinned, project.Manifest, packageID, version); problem != "" {
					return errors.New(problem)
				}
				return nil
			}
		}
	}
	owners := SharedOwnersFor(sources.Mapping, a.takers(graph, workspace, packageID), targets, packageID)
	if len(owners) == 0 {
		return nil
	}
	services := a.servicesFor(sources.Sources)
	for _, owner := range owners {
		problem, missing := SharedOwnerVersionProblem(owner, packageID, version, func(consumer *msbuild.ParsedProject) feed.PackageMetadata {
			scopes := sources.Mapping.ScopesForPaths(consumer.FilePath)
			// Nothing chooses an unlisted version: the user named it.
			return withUnlisted(feed.IntersectScopedMetadata(scopes, a.scopedMetadata(ctx, services, sources.Mapping, packageID, scopes, nil)))
		})
		if missing {
			return ecosystem.NoAnswer(problem)
		}
		if problem != "" {
			return errors.New(problem)
		}
	}
	return nil
}

// guards are edit guards for every input the last Load read for the
// projects whose view of packageID the update changes, and for the NuGet
// configuration.
func (a *Adapter) guards(project ecosystem.Project, packageID string) []edit.Change {
	a.mu.Lock()
	p := a.parsed[project.Manifest]
	graph, workspace := a.graph, a.workspace
	a.mu.Unlock()
	if p == nil {
		return nil
	}
	consumers := []*msbuild.ParsedProject{p}
	if project.Imported {
		consumers = append(consumers, PinConsumers(workspace, project.Manifest, packageID)...)
	}
	return a.inputGuards(append(consumers, a.takers(graph, workspace, packageID)[PackageOwner(p, packageID)]...))
}

// inputGuards are edit guards for every input the last Load read for
// projects, and for the NuGet configuration.
func (a *Adapter) inputGuards(projects []*msbuild.ParsedProject) []edit.Change {
	a.mu.Lock()
	sources, err := a.sources, a.sourcesErr
	a.mu.Unlock()
	seen := make(map[string]bool)
	var out []edit.Change
	add := func(revisions map[string][sha256.Size]byte) {
		paths := make([]string, 0, len(revisions))
		for path := range revisions {
			paths = append(paths, path)
		}
		sort.Strings(paths)
		for _, path := range paths {
			if !seen[path] {
				seen[path] = true
				out = append(out, edit.Guard(path, revisions[path]))
			}
		}
	}
	for _, project := range projects {
		add(project.InputRevisions)
	}
	if err == nil {
		add(sources.InputRevisions)
	}
	return out
}

// editVersion is UpdateVersion's manifest edits: one per file the
// declaration's version is written in.
func (a *Adapter) editVersion(ctx context.Context, pending []edit.Change, project ecosystem.Project, dep int, version string) ([]edit.Change, error) {
	if dep < 0 || dep >= len(project.Dependencies) {
		return nil, fmt.Errorf("no dependency %d in %s", dep, project.Manifest)
	}
	d := project.Dependencies[dep]
	if d.Role == ecosystem.RoleDownload {
		return nil, errors.New(d.Edit.Reason)
	}
	parsed, err := a.planReading(project, pending, false)
	if err != nil {
		return nil, err
	}
	target := MutationTarget{Project: parsed, Frameworks: declarationFrameworks(parsed, d)}
	if d.Condition != "" && target.Frameworks == nil {
		return nil, fmt.Errorf("%s no longer declares %s for %s; reload", parsed.FileName, d.Name, d.Condition)
	}
	plan, _, err := PlanPackageMutation("update", d.Name, version, []MutationTarget{target}, MutationOptions{Context: ctx, checked: a.checkedFiles()})
	if err != nil {
		return nil, err
	}
	changes := plan.Changes()
	if len(changes) == 0 {
		if r, ok := nugetversion.ParseVersionRange(d.EffectiveSpec); ok && r.IsFloating() {
			return nil, floatTakesNewest(d, version)
		}
		return nil, fmt.Errorf("%s is already at %s in %s", d.Name, version, filepath.Base(d.VersionOwner))
	}
	if len(pending) == 0 {
		return changes, nil
	}
	return a.editPending(pending, project, d.Name, version, []MutationTarget{target}, MutationOptions{})
}

// floatTakesNewest refuses version, which d's float already matches: no form
// of the float holds the package at it.
func floatTakesNewest(d ecosystem.Dependency, version string) error {
	return fmt.Errorf("%s is pinned at %q, a float that takes the newest version it matches; edit %s by hand to use %s", d.Name, d.EffectiveSpec, filepath.Base(d.VersionOwner), version)
}

// editPending is the edit PlanPackageMutation plans of targets,
// declarations of name in project on disk, planned from the files as
// pending leaves them. The project is evaluated from those files; an update
// moves only version texts, so the places the version is written come in
// the order they have on disk.
func (a *Adapter) editPending(pending []edit.Change, project ecosystem.Project, name, version string, targets []MutationTarget, options MutationOptions) ([]edit.Change, error) {
	now, err := a.planReading(project, pending, true)
	if err != nil {
		return nil, fmt.Errorf("with the edits not written yet: %w", err)
	}
	moved := fmt.Errorf("the edits not written yet change where %s writes the version of %s", now.FileName, name)
	values := map[string][]projectedit.ValueEdit{}
	var files []string
	for _, target := range targets {
		edits, _, err := planVersionSites(target.Project, target.Frameworks, name, version, msbuild.PackageReference{}, options)
		if err != nil {
			return nil, err
		}
		was, is := groupSites(target.Project, name, target.Frameworks), groupSites(now, name, target.Frameworks)
		if len(was) != len(is) {
			return nil, moved
		}
		for _, e := range edits {
			at := slices.IndexFunc(was, func(s msbuild.VersionSite) bool {
				return s.File == e.file && s.Start == e.Start && s.Attribute == e.Attribute
			})
			if at < 0 || is[at].File != e.file || is[at].Attribute != e.Attribute || is[at].Property != was[at].Property {
				return nil, moved
			}
			site := is[at]
			place := name
			if site.Property != "" {
				place = "$(" + site.Property + ")"
			}
			takes, err := ecosystem.PendingTakes(e.file, place, e.Old, site.Text, e.New)
			if err != nil {
				return nil, err
			}
			if _, seen := values[e.file]; !seen {
				files = append(files, e.file)
				values[e.file] = nil
			}
			if takes {
				values[e.file] = append(values[e.file], projectedit.ValueEdit{
					Start: site.Start, TagEnd: site.TagEnd, InnerEnd: site.InnerEnd, Attribute: site.Attribute, Old: site.Text, New: e.New,
				})
			}
		}
	}
	var changes []edit.Change
	for _, file := range files {
		before, err := edit.ReadBefore(pending, file)
		if err != nil {
			return nil, err
		}
		data, err := edit.ReadAfter(pending, file)
		if err != nil {
			return nil, err
		}
		change, err := projectedit.SetValues(file, before, data, values[file], a.checkedFiles())
		if err != nil {
			return nil, err
		}
		if !bytes.Equal(change.Before, change.After) {
			changes = append(changes, change)
		}
	}
	return changes, nil
}

// groupSites are the places packageID's version is written for frameworks,
// or every place without them.
func groupSites(project *msbuild.ParsedProject, packageID string, frameworks []string) []msbuild.VersionSite {
	var sites []msbuild.VersionSite
	for _, group := range versionGroups(project, packageID) {
		if frameworks == nil || slices.Equal(group.Frameworks, frameworks) {
			sites = append(sites, group.Sites...)
		}
	}
	return sites
}

// UpdateVersions writes each of deps, the definitions of one package for
// different target frameworks in project, its own version, in one change
// (ecosystem.JointUpdater).
func (a *Adapter) UpdateVersions(ctx context.Context, pending []edit.Change, project ecosystem.Project, deps []int, versions []string) (ecosystem.Update, error) {
	if len(deps) == 1 {
		return a.UpdateVersion(ctx, pending, project, deps[0], versions[0])
	}
	if len(deps) == 0 || len(deps) != len(versions) {
		return ecosystem.Update{}, fmt.Errorf("no versions for the declarations of %s", project.Manifest)
	}
	parsed, err := a.planReading(project, pending, false)
	if err != nil {
		return ecosystem.Update{}, err
	}
	name := ""
	targets := make([]MutationTarget, len(deps))
	byFrameworks := map[string]string{}
	lowers := false // an older version was picked
	for i, dep := range deps {
		if dep < 0 || dep >= len(project.Dependencies) {
			return ecosystem.Update{}, fmt.Errorf("no dependency %d in %s", dep, project.Manifest)
		}
		d := project.Dependencies[dep]
		if name == "" {
			name = d.Name
		} else if !strings.EqualFold(name, d.Name) {
			return ecosystem.Update{}, fmt.Errorf("%s and %s are not one package", name, d.Name)
		}
		if d.Role == ecosystem.RoleDownload {
			return ecosystem.Update{}, errors.New(d.Edit.Reason)
		}
		frameworks := declarationFrameworks(parsed, d)
		if frameworks == nil {
			return ecosystem.Update{}, fmt.Errorf("%s no longer declares %s for %s; reload", parsed.FileName, d.Name, d.Condition)
		}
		targets[i] = MutationTarget{Project: parsed, Frameworks: frameworks}
		byFrameworks[frameworksKey(frameworks)] = versions[i]
		lowers = lowers || Downgrades(d.EffectiveSpec, versions[i])
	}
	options := MutationOptions{Context: ctx, NoDowngrade: !lowers, checked: a.checkedFiles(),
		SelectVersion: func(view *msbuild.ParsedProject, _ msbuild.PackageReference) (string, bool) {
			var frameworks []string
			for tf := range view.TargetFrameworks {
				frameworks = append(frameworks, tf.String())
			}
			version, ok := byFrameworks[frameworksKey(frameworks)]
			return version, ok
		}}
	plan, _, err := PlanPackageMutation("update", name, "", targets, options)
	if err != nil {
		return ecosystem.Update{}, err
	}
	changes := plan.Changes()
	if len(changes) == 0 {
		for i, dep := range deps {
			d := project.Dependencies[dep]
			if r, ok := nugetversion.ParseVersionRange(d.EffectiveSpec); ok && r.IsFloating() {
				return ecosystem.Update{}, floatTakesNewest(d, versions[i])
			}
		}
		return ecosystem.Update{}, fmt.Errorf("%s is already at its versions in %s", name, filepath.Base(project.Manifest))
	}
	if len(pending) > 0 {
		if changes, err = a.editPending(pending, project, name, "", targets, options); err != nil {
			return ecosystem.Update{}, err
		}
	}
	for _, version := range versions {
		if err := a.sharedOwnerProblem(ctx, project, name, version); err != nil {
			return ecosystem.Update{}, err
		}
	}
	var lock []ecosystem.LockMove
	for i, dep := range deps {
		for _, move := range a.lockMoves(project, dep, versions[i]) {
			if !slices.Contains(lock, move) {
				lock = append(lock, move)
			}
		}
	}
	return ecosystem.Update{Changes: append(changes, a.guards(project, name)...), Lock: lock}, nil
}

// frameworksKey compares lists of target frameworks as sets.
func frameworksKey(frameworks []string) string {
	keys := make([]string, len(frameworks))
	for i, name := range frameworks {
		keys[i] = strings.ToLower(framework.ParseTargetFramework(name).String())
	}
	slices.Sort(keys)
	return strings.Join(keys, ";")
}

func findReference(project *msbuild.ParsedProject, name string) (msbuild.PackageReference, bool) {
	for ref := range project.Packages {
		if strings.EqualFold(ref.Name, name) {
			return ref, true
		}
	}
	return msbuild.PackageReference{}, false
}

// changesOf returns a plan's changes, refusing an empty plan.
func changesOf(plan edit.Plan, what string) ([]edit.Change, error) {
	changes := plan.Changes()
	if len(changes) == 0 {
		return nil, fmt.Errorf("%s changes no file", what)
	}
	return changes, nil
}
