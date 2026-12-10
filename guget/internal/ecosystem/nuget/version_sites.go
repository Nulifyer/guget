package nuget

import (
	"fmt"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/framework"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/projectedit"
	nugetversion "github.com/nulifyer/guget/internal/ecosystem/nuget/version"
	"github.com/nulifyer/guget/internal/set"
)

// An update edits the text that sets a package's version wherever static
// evaluation found it written (msbuild.PackageVersions): the Version or
// VersionOverride of the reference, its central PackageVersion, or the
// definition of the property the version is taken from. It never runs
// MSBuild: building and validating the result is the developer's, and
// restore is theirs to run.

// siteEdit is one planned edit of the text at a version site.
type siteEdit struct {
	file string
	projectedit.ValueEdit
}

// versionGroup is the declarations of a package that one set of target
// frameworks reads: all of them for a project evaluated once, or for a
// package whose every declaration serves every framework.
type versionGroup struct {
	// Frameworks are the target frameworks reading these sites, or nil
	// when they serve all of the project's frameworks.
	Frameworks []string
	Sites      []msbuild.VersionSite
}

// versionGroups splits where packageID's version is written in project by
// the target frameworks reading each place. A package written once, or in
// places every framework reads alike, is one group with no frameworks.
func versionGroups(project *msbuild.ParsedProject, packageID string) []versionGroup {
	versions := project.Versions[strings.ToLower(packageID)]
	var groups []versionGroup
	index := make(map[string]int)
	for _, site := range versions.Sites {
		frameworks := slices.Clone(site.Frameworks)
		sort.Strings(frameworks)
		key := strings.Join(frameworks, ";")
		at, ok := index[key]
		if !ok {
			at = len(groups)
			index[key] = at
			groups = append(groups, versionGroup{Frameworks: frameworks})
		}
		groups[at].Sites = append(groups[at].Sites, site)
	}
	if len(groups) == 1 {
		groups[0].Frameworks = nil
	}
	sort.SliceStable(groups, func(i, j int) bool {
		return strings.Join(groups[i].Frameworks, ";") < strings.Join(groups[j].Frameworks, ";")
	})
	return groups
}

// frameworkCondition is how a declaration for frameworks is shown.
func frameworkCondition(frameworks []string) string {
	if len(frameworks) == 0 {
		return ""
	}
	return "TargetFramework " + strings.Join(frameworks, ", ")
}

// declarationFrameworks are the target frameworks that alone read dep:
// those its Condition names, for a declaration the adapter gives for one
// group of frameworks, or nil for one that serves all of them.
func declarationFrameworks(project *msbuild.ParsedProject, dep ecosystem.Dependency) []string {
	if dep.Condition == "" {
		return nil
	}
	for _, group := range versionGroups(project, dep.Name) {
		if group.Frameworks != nil && frameworkCondition(group.Frameworks) == dep.Condition {
			return group.Frameworks
		}
	}
	return nil
}

// onlyFrameworks are the target frameworks that alone read packageID's
// version when it is written for some of project's frameworks only, in
// one place or in places those frameworks all read alike: a reference
// under a TargetFramework condition, which only that framework's
// evaluation declares. Nil when every framework reads it, or when the
// frameworks read it from different places (versionGroups).
func onlyFrameworks(project *msbuild.ParsedProject, packageID string) []string {
	sites := project.Versions[strings.ToLower(packageID)].Sites
	if len(sites) == 0 || len(sites[0].Frameworks) == 0 {
		return nil
	}
	frameworks := slices.Clone(sites[0].Frameworks)
	sort.Strings(frameworks)
	for _, site := range sites[1:] {
		other := slices.Clone(site.Frameworks)
		sort.Strings(other)
		if !slices.Equal(frameworks, other) {
			return nil
		}
	}
	reads := set.New[framework.TargetFramework]()
	for _, name := range frameworks {
		reads.Add(framework.ParseTargetFramework(name))
	}
	for tf := range project.TargetFrameworks {
		if !reads.Contains(tf) {
			return frameworks
		}
	}
	return nil
}

// withFrameworks is project as the given frameworks alone see it, for
// choosing the version of a declaration only they read.
func withFrameworks(project *msbuild.ParsedProject, frameworks []string) *msbuild.ParsedProject {
	if len(frameworks) == 0 {
		return project
	}
	view := *project
	view.TargetFrameworks = set.New[framework.TargetFramework]()
	for _, name := range frameworks {
		view.TargetFrameworks.Add(framework.ParseTargetFramework(name))
	}
	return &view
}

// DeclarationView is a package's declaration as one set of target
// frameworks reads it: the project limited to those frameworks, and the
// reference with the version written for them.
type DeclarationView struct {
	Project *msbuild.ParsedProject
	Ref     msbuild.PackageReference
	// Frameworks are the frameworks reading the declaration, or nil when
	// it serves all of the project's.
	Frameworks []string
}

// DeclarationViews splits ref's declaration in project by the frameworks
// reading each place its version is written (versionGroups): one view for
// a version every framework reads alike, else one per group, so each is
// judged against its own frameworks, as an update writes each one.
func DeclarationViews(project *msbuild.ParsedProject, ref msbuild.PackageReference) []DeclarationView {
	groups := versionGroups(project, ref.Name)
	if len(groups) < 2 {
		// One declaration, which only some frameworks may read.
		only := onlyFrameworks(project, ref.Name)
		return []DeclarationView{{Project: withFrameworks(project, only), Ref: ref, Frameworks: only}}
	}
	views := make([]DeclarationView, 0, len(groups))
	for _, group := range groups {
		declared := ref
		text := group.Sites[0].Text
		declared.Requested, declared.Version, declared.Locked = text, nugetversion.RequestedVersion(text), msbuild.IsExactLock(text)
		views = append(views, DeclarationView{Project: withFrameworks(project, group.Frameworks), Ref: declared, Frameworks: group.Frameworks})
	}
	return views
}

// DeclarationViewFor is the view of ref's declaration that framework
// reads, or the whole project's when no group is for it alone.
func DeclarationViewFor(project *msbuild.ParsedProject, ref msbuild.PackageReference, framework string) DeclarationView {
	views := DeclarationViews(project, ref)
	for _, view := range views {
		for _, name := range view.Frameworks {
			if strings.EqualFold(name, framework) {
				return view
			}
		}
	}
	return DeclarationView{Project: project, Ref: ref}
}

// editableVersionFile reports whether guget writes versions in path: a
// project file, or a .props or .targets file it imports.
func editableVersionFile(path string) bool {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".csproj", ".fsproj", ".vbproj", ".props", ".targets":
		return true
	}
	return false
}

// UnwrittenVersionError refuses an update of a version no file writes
// literally: one computed by an expression, or taken from a property no
// project file defines.
type UnwrittenVersionError struct {
	Package, Project, Reason string
}

func (e UnwrittenVersionError) Error() string {
	return fmt.Sprintf("the version of %s in %s is not written in any file guget can edit: %s", e.Package, e.Project, e.Reason)
}

// planVersionSites plans updating packageID in project: the text at every
// place its version is written, or with frameworks, at the places only
// those frameworks read. Each place keeps its form: an exact pin stays a
// pin, a hold is rewritten in its own form or left alone (as the options
// say). With options.SelectVersion each place gets the target its own
// frameworks allow.
func planVersionSites(project *msbuild.ParsedProject, frameworks []string, packageID, version string, installed msbuild.PackageReference, options MutationOptions, skipped *int) ([]siteEdit, []PlanRow, error) {
	key := strings.ToLower(packageID)
	versions := project.Versions[key]
	if versions.Unwritten != "" {
		return nil, nil, UnwrittenVersionError{Package: packageID, Project: project.FileName, Reason: versions.Unwritten}
	}
	var sites []msbuild.VersionSite
	for _, group := range versionGroups(project, packageID) {
		if frameworks == nil || slices.Equal(group.Frameworks, frameworks) {
			sites = append(sites, group.Sites...)
		}
	}
	if len(sites) == 0 {
		return nil, nil, fmt.Errorf("%s has no version written in %s or the files it imports", packageID, project.FileName)
	}
	declaration := project.Declarations[key]
	central := declaration.VersionSource == msbuild.VersionCentral || declaration.VersionSource == msbuild.VersionGlobal
	var edits []siteEdit
	var rows []PlanRow
	for _, site := range sites {
		owner := site.File
		if !editableVersionFile(owner) {
			return nil, nil, fmt.Errorf("unsupported package owner %s; guget edits versions in project, .props and .targets files", owner)
		}
		current := site.Text
		locked := msbuild.IsExactLock(current)
		if locked && options.RefuseLocked {
			return nil, nil, PinnedPackageError{Package: packageID, Version: current, Owner: owner}
		}
		if locked && options.SkipLocked {
			*skipped++
			rows = append(rows, PlanRow{Operation: PinnedSkipOperation, Package: packageID, Version: current, Path: owner})
			continue
		}
		targetVersion := version
		if options.SelectVersion != nil {
			ref := installed
			ref.Requested, ref.Version, ref.Locked = current, nugetversion.RequestedVersion(current), locked
			selected, ok := options.SelectVersion(withFrameworks(project, site.Frameworks), ref)
			if !ok {
				rows = append(rows, PlanRow{Operation: UnchangedOperation, Package: packageID, Version: current, Path: owner})
				continue
			}
			targetVersion = selected
		}
		if options.NoDowngrade && Downgrades(current, targetVersion) {
			rows = append(rows, PlanRow{Operation: UnchangedOperation, Package: packageID, Version: current, Path: owner})
			continue
		}
		if !locked && nugetversion.Held(current) {
			// A float or bounded range narrowed on purpose: a version
			// inside it a float takes at restore, and a bounded range,
			// whose lowest version restore takes, raises its lower
			// bound to; one past it is a choice made on purpose,
			// written in the hold's own form.
			hold := nugetversion.Versioning{}
			next, rewritten := hold.Rewrite(current, targetVersion)
			if inside, ok := hold.Matches(current, targetVersion); ok && inside {
				if !rewritten || next == current {
					rows = append(rows, PlanRow{Operation: UnchangedOperation, Package: packageID, Version: current, Path: owner})
					continue
				}
			} else {
				if options.RefuseLocked {
					return nil, nil, PinnedPackageError{Package: packageID, Version: current, Owner: owner}
				}
				if options.SkipLocked {
					*skipped++
					rows = append(rows, PlanRow{Operation: PinnedSkipOperation, Package: packageID, Version: current, Path: owner})
					continue
				}
				if !rewritten {
					return nil, nil, fmt.Errorf("%s is pinned at %q, a range guget cannot rewrite; edit %s by hand to go past it", packageID, current, filepath.Base(owner))
				}
			}
			targetVersion = next
		}
		if central && site.Property == "" {
			if err := centralFloatingAllowed(project, targetVersion); err != nil {
				return nil, nil, err
			}
		}
		replacement := targetVersion
		if locked && !msbuild.IsExactLock(replacement) {
			// The editor keeps an exact pin's brackets.
			replacement = "[" + replacement + "]"
		}
		if err := projectedit.ValidateVersion(replacement); err != nil {
			return nil, nil, fmt.Errorf("cannot write %q for %s: %w", replacement, packageID, err)
		}
		edits = append(edits, siteEdit{file: owner, ValueEdit: projectedit.ValueEdit{
			Start: site.Start, TagEnd: site.TagEnd, InnerEnd: site.InnerEnd, Attribute: site.Attribute,
			Old: current, New: replacement,
		}})
		row := PlanRow{Operation: "update version", Package: packageID, Version: targetVersion, Path: owner}
		if site.Property != "" {
			row.Operation, row.Property = "update property", site.Property
			row.SharedWith = strings.Join(PropertySharers(project, site.Site, packageID), ", ")
		}
		rows = append(rows, row)
	}
	return edits, rows, nil
}

// PropertySharers are the other packages of project whose version is
// written at site, a property definition, sorted by name.
func PropertySharers(project *msbuild.ParsedProject, site msbuild.Site, packageID string) []string {
	var names []string
	for ref := range project.Packages {
		if strings.EqualFold(ref.Name, packageID) {
			continue
		}
		for _, other := range project.Versions[strings.ToLower(ref.Name)].Sites {
			if other.Key() == site.Key() {
				names = append(names, ref.Name)
				break
			}
		}
	}
	sort.Slice(names, func(i, j int) bool { return strings.ToLower(names[i]) < strings.ToLower(names[j]) })
	return names
}

// Downgrades reports whether writing version over current, the text a
// version site holds, moves the declaration down: version is older than
// the version current names, or the lowest one its range allows.
func Downgrades(current, version string) bool {
	at := nugetversion.RequestedVersion(current)
	to := nugetversion.ParseSemVer(version)
	return at.IsValid() && to.IsValid() && at.IsNewerThan(to)
}
