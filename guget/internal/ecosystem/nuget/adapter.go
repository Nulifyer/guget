package nuget

import (
	"context"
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
	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
	nugetversion "github.com/nulifyer/guget/internal/ecosystem/nuget/version"
	"github.com/nulifyer/guget/internal/edit"
)

// Options configure an Adapter.
type Options struct {
	// Runner runs dotnet for the operations that need MSBuild's own answer:
	// an edit whose owning file static evaluation cannot establish, and
	// Graph, which reads the restored graph with dotnet package list. Nil
	// means the adapter never starts a process; those operations then
	// refuse, saying why. Load never uses it.
	Runner msbuild.ProcessRunner
}

// Adapter is NuGet behind the ecosystem contract, for PackageReference
// projects (.csproj, .fsproj, .vbproj).
//
// Load reads projects with the static MSBuild evaluator
// (msbuild.ParseCsproj), the TUI's reader: it never starts MSBuild or any
// other process, and never runs anything a project file names. Projects
// whose declarations depend on what static evaluation cannot decide are
// still listed; their declarations that cannot be edited without MSBuild
// evaluation say so in Edit, unless Options.Runner allows evaluation.
//
// Assess uses each project's own NuGet configuration (NuGet.Config files
// and RestoreSources), with package source mapping deciding which sources
// may hear each package name, exactly as the CLI's list does.
type Adapter struct {
	opts Options
	mu   sync.Mutex
	// parsed are the projects of the last Load, by manifest, so Assess
	// need not parse them again.
	parsed map[string]*msbuild.ParsedProject
}

// New returns a NuGet adapter.
func New(opts Options) *Adapter {
	return &Adapter{opts: opts, parsed: make(map[string]*msbuild.ParsedProject)}
}

var _ ecosystem.PackageManager = (*Adapter)(nil)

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
	}
}

func (a *Adapter) Versioning() ecosystem.Versioning { return nugetversion.Versioning{} }

// PackageURL is the package's nuget.org page when nuget.org is the only
// source the project may get it from. A package any other source may
// supply could be a private package that shares a public name.
func (a *Adapter) PackageURL(dep ecosystem.Dependency) string {
	if dep.Name == "" || !publicSource(dep.Source) {
		return ""
	}
	return "https://www.nuget.org/packages/" + url.PathEscape(dep.Name)
}

func publicSource(sourceURL string) bool {
	return strings.EqualFold(strings.TrimRight(sourceURL, "/"), nugetOrgIndex)
}

// Load parses each project file with static evaluation and reads the NuGet
// configuration each one restores with. It does no network access and
// starts no process.
func (a *Adapter) Load(root string, files []string) ([]ecosystem.Project, []string) {
	var warnings []string
	parse := msbuild.NewProjectParser()
	var parsed []*msbuild.ParsedProject
	for _, file := range files {
		if !a.Wants(filepath.Base(file)) {
			continue
		}
		abs, err := filepath.Abs(file)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("%s: %v", file, err))
			continue
		}
		project, err := parse(abs)
		if err != nil {
			warnings = append(warnings, err.Error())
			continue
		}
		parsed = append(parsed, project)
	}
	sources, err := resolveSources(parsed)
	if err != nil {
		warnings = append(warnings, "NuGet configuration: "+err.Error())
	}
	a.mu.Lock()
	a.parsed = make(map[string]*msbuild.ParsedProject, len(parsed))
	for _, project := range parsed {
		a.parsed[project.FilePath] = project
	}
	a.mu.Unlock()
	projects := make([]ecosystem.Project, 0, len(parsed))
	for _, project := range parsed {
		projects = append(projects, a.project(project, sources, err == nil))
	}
	return projects, warnings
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
		Name:      strings.TrimSuffix(p.FileName, filepath.Ext(p.FileName)),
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
		out.Dependencies = append(out.Dependencies, a.reference(p, ref))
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
	if configured {
		for i := range out.Dependencies {
			out.Dependencies[i].Source = onlySource(sources.Mapping, sources.Sources, p.FilePath, out.Dependencies[i].Name)
		}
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
	}
	if owner := p.ReferenceFileForPackage(ref.Name); !sameFile(owner, p.FilePath) {
		dep.ReferenceOwner = owner
	}
	if ref.Global {
		dep.Kind = "GlobalPackageReference"
		dep.Notes = append(dep.Notes, ecosystem.Note{Label: "Global", Text: "GlobalPackageReference in " + filepath.Base(p.ReferenceFileForPackage(ref.Name)) + "; it applies to every project that imports that file"})
	}
	switch declaration.VersionSource {
	case msbuild.VersionCentral:
		dep.Via, dep.VersionRef = ecosystem.ViaCentral, ref.Name
	case msbuild.VersionOverride:
		if central, ok := p.CentralVersions[key]; ok {
			dep.Notes = append(dep.Notes, ecosystem.Note{Label: "VersionOverride", Text: "overrides the central version " + central.Version + " in " + filepath.Base(central.Owner)})
		} else {
			dep.Notes = append(dep.Notes, ecosystem.Note{Label: "VersionOverride", Text: "overrides the central version"})
		}
	}
	if ref.PrivateAssets != "" {
		dep.Notes = append(dep.Notes, ecosystem.Note{Label: "PrivateAssets", Text: ref.PrivateAssets})
	}
	if declaration.Conditional {
		dep.Notes = append(dep.Notes, ecosystem.Note{Label: "Condition", Text: "declared under a condition static evaluation could not decide"})
	}
	if declaration.Problem != "" {
		dep.Notes = append(dep.Notes, ecosystem.Note{Label: "Restore error", Text: declaration.Problem})
	}
	dep.Edit = a.editSupport(p, ref.Name, declaration)
	return dep
}

// editSupport says whether UpdateVersion can change the reference's
// version, by the rules PlanPackageMutation applies, without running
// MSBuild unless Options.Runner allows it.
func (a *Adapter) editSupport(p *msbuild.ParsedProject, name string, declaration msbuild.PackageDeclaration) ecosystem.EditSupport {
	if err := declarationProblem(p, name); err != nil {
		return ecosystem.EditSupport{Reason: err.Error()}
	}
	if declaration.Problem != "" {
		return ecosystem.EditSupport{Reason: declaration.Problem}
	}
	if owner := p.SourceFileForPackage(name); !supportedMutationOwner(owner) {
		return ecosystem.EditSupport{Reason: "the version is set in " + filepath.Base(owner) + "; guget edits only project and .props files"}
	}
	if p.RequiresEvaluation && a.opts.Runner == nil && !CanEditLiteralDeclaration(p, name) {
		return ecosystem.EditSupport{Reason: errNeedsEvaluation.Error()}
	}
	return ecosystem.EditSupport{Supported: true}
}

var errNeedsEvaluation = errors.New("static evaluation cannot establish which file sets the version, and finding it needs MSBuild evaluation, which this NuGet adapter does not run")

// noRunner refuses every command, so a plan that would need MSBuild
// evaluation fails instead of starting a process.
type noRunner struct{}

func (noRunner) Run(context.Context, string, ...string) ([]byte, error) {
	return nil, errNeedsEvaluation
}

func (a *Adapter) runner() msbuild.ProcessRunner {
	if a.opts.Runner == nil {
		return noRunner{}
	}
	return a.opts.Runner
}

// onlySource is the URL of the one source the project at path may get
// packageID from, or "" when several or none may.
func onlySource(mapping *nugetconfig.PackageSourceMapping, sources []nugetconfig.Source, path, packageID string) string {
	wrapped := make([]source, len(sources))
	for i, s := range sources {
		wrapped[i] = source{s}
	}
	eligible := nugetconfig.EligibleServices(mapping, wrapped, mapping.ScopesForPaths(path)[0], packageID)
	if len(eligible) != 1 {
		return ""
	}
	return eligible[0].URL
}

// source lets source mapping filter configured sources.
type source struct{ nugetconfig.Source }

func (s source) SourceName() string { return s.Name }
func (s source) SourceURL() string  { return s.URL }

func sameFile(a, b string) bool {
	return OwnerKey(filepath.Clean(a)) == OwnerKey(filepath.Clean(b))
}

// parsedProject is project as the last Load parsed it, or a fresh parse.
func (a *Adapter) parsedProject(project ecosystem.Project) (*msbuild.ParsedProject, error) {
	a.mu.Lock()
	parsed := a.parsed[project.Manifest]
	a.mu.Unlock()
	if parsed != nil {
		return parsed, nil
	}
	return msbuild.ParseCsproj(project.Manifest)
}

// UpdateVersion plans changing project.Dependencies[dep]'s version, with
// the checks the TUI's update makes (PlanPackageMutation): restore errors,
// supported owners, central floating versions. It reads the project again,
// so the plan reflects the files as they are now. The editor keeps an exact
// pin's brackets. It never runs MSBuild unless Options.Runner allows it.
func (a *Adapter) UpdateVersion(ctx context.Context, project ecosystem.Project, dep int, version string) (ecosystem.Update, error) {
	change, err := a.editVersion(ctx, project, dep, version)
	if err != nil {
		return ecosystem.Update{}, err
	}
	return ecosystem.Update{Changes: []edit.Change{change}}, nil
}

// editVersion is UpdateVersion's manifest edit.
func (a *Adapter) editVersion(ctx context.Context, project ecosystem.Project, dep int, version string) (edit.Change, error) {
	if dep < 0 || dep >= len(project.Dependencies) {
		return edit.Change{}, fmt.Errorf("no dependency %d in %s", dep, project.Manifest)
	}
	d := project.Dependencies[dep]
	if d.Role == ecosystem.RoleDownload {
		return edit.Change{}, errors.New(d.Edit.Reason)
	}
	parsed, err := msbuild.ParseCsproj(project.Manifest)
	if err != nil {
		return edit.Change{}, err
	}
	plan, _, _, err := PlanPackageMutation("update", d.Name, version, []MutationTarget{{Project: parsed}}, MutationOptions{
		Context:         ctx,
		StaticOwnership: true,
		Runner:          a.runner(),
	})
	if err != nil {
		return edit.Change{}, err
	}
	changes := plan.Changes()
	switch len(changes) {
	case 0:
		return edit.Change{}, fmt.Errorf("%s is already at %s in %s", d.Name, version, filepath.Base(d.VersionOwner))
	case 1:
		return changes[0], nil
	}
	return edit.Change{}, fmt.Errorf("updating %s in %s changes %d files", d.Name, project.Manifest, len(changes))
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
