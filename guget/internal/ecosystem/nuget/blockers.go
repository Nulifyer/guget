package nuget

import (
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/feed"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/framework"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/projectedit"
	nugetversion "github.com/nulifyer/guget/internal/ecosystem/nuget/version"
)

// Blockers are the packages project must update before its declaration dep
// can move to to: to's dependency group for one of the project's target
// frameworks asks for a newer version of a package the project references
// directly than the project asks for. Restore would raise that reference
// (NU1605 downgrade), so guget's update refuses until it is updated.
//
// Only known direct-version downgrades count. It reads the dependency
// groups Assess fetched, from memory: a version whose metadata is not
// cached has no blockers. It does no file or network access.
//
// The framework rule: a group for exactly the project's framework wins;
// without one, every compatible group must ask for more (NuGet's nearest-
// framework choice is not guessed); groups usable only through
// AssetTargetFallback count when no group is directly compatible.
func (a *Adapter) Blockers(project ecosystem.Project, dep int, to ecosystem.PublishedVersion) []ecosystem.Blocker {
	if dep < 0 || dep >= len(project.Dependencies) || to.Version == "" {
		return nil
	}
	a.mu.Lock()
	p := a.parsed[project.Manifest]
	workspace, sources, err := a.workspace, a.sources, a.sourcesErr
	a.mu.Unlock()
	if p == nil || err != nil || p.TargetFrameworks.Len() == 0 {
		return nil
	}
	d := project.Dependencies[dep]
	sharers := sharersOf(workspace, p, project, d)
	paths := make([]string, len(sharers))
	for i, sharer := range sharers {
		paths[i] = sharer.FilePath
	}
	metadata, ok := a.cachedMetadata(sources.Mapping, d.Name, sources.Mapping.ScopesForPaths(paths...))
	if !ok || metadata.Info == nil {
		return nil
	}
	want := nugetversion.ParseSemVer(to.Version)
	var candidate *feed.PackageVersion
	for i := range metadata.Info.Versions {
		if metadata.Info.Versions[i].SemVer.Equal(want) {
			candidate = &metadata.Info.Versions[i]
			break
		}
	}
	if candidate == nil || len(candidate.DependencyGroups) == 0 {
		return nil
	}
	return blockersFor(project, p, d.Name, candidate.DependencyGroups)
}

// blockersFor applies Blockers' rule to p, whose declarations project
// lists, for an update of packageID to a version with groups.
func blockersFor(project ecosystem.Project, p *msbuild.ParsedProject, packageID string, groups []feed.DependencyGroup) []ecosystem.Blocker {
	var out []ecosystem.Blocker
	for _, need := range Needs(p, packageID, groups) {
		at := slices.IndexFunc(project.Dependencies, func(d ecosystem.Dependency) bool {
			return d.Role != ecosystem.RoleDownload && strings.EqualFold(d.Name, need.Name)
		})
		if at < 0 {
			continue
		}
		out = append(out, ecosystem.Blocker{Dep: at, Requested: need.Requested, Minimum: need.Minimum})
	}
	return out
}

// Need is a package reference of a project that must move before another
// package can: the project asks for Requested, and the update needs
// Minimum, with ">=" or ">" before it.
type Need struct {
	Name, Requested, Minimum string
}

// Needs applies Blockers' rule to p, for an update of packageID to a
// version whose dependency groups are groups: the direct references of p
// the update needs newer first, by name.
func Needs(p *msbuild.ParsedProject, packageID string, groups []feed.DependencyGroup) []Need {
	ids := make(map[string]bool)
	for _, group := range groups {
		for _, dependency := range group.Dependencies {
			if !strings.EqualFold(dependency.ID, packageID) {
				ids[strings.ToLower(dependency.ID)] = true
			}
		}
	}
	references := make(map[string][]msbuild.PackageReference)
	for ref := range p.Packages {
		id := strings.ToLower(ref.Name)
		if ids[id] {
			references[id] = append(references[id], ref)
		}
	}
	frameworks := p.TargetFrameworks.ToSlice()
	slices.SortFunc(frameworks, func(a, b framework.TargetFramework) int { return strings.Compare(a.String(), b.String()) })
	groupsByTarget := make(map[framework.TargetFramework][]feed.DependencyGroup)
	sorted := make([]string, 0, len(ids))
	for id := range ids {
		sorted = append(sorted, id)
	}
	slices.Sort(sorted)
	var out []Need
	for _, id := range sorted {
		refs := references[id]
		if len(refs) != 1 {
			continue
		}
		reference := refs[0]
		requested := reference.Requested
		if requested == "" {
			requested = reference.Version.String()
		}
		current, known := literalDependencyRequest(requested)
		if !known {
			continue
		}
		for _, target := range frameworks {
			targetGroups, cached := groupsByTarget[target]
			if !cached {
				targetGroups = preflightDependencyGroups(groups, target)
				groupsByTarget[target] = targetGroups
			}
			if len(targetGroups) == 0 {
				continue
			}
			var required nugetversion.SemVer
			requiredInclusive, conflict := false, false
			for _, group := range targetGroups {
				minimum, inclusive, found := dependencyGroupMinimum(group, reference.Name)
				if !found || current.IsNewerThan(minimum) || (!minimum.IsNewerThan(current) && inclusive) {
					conflict = false
					break
				}
				if !conflict || required.IsNewerThan(minimum) {
					required, requiredInclusive = minimum, inclusive
				} else if !minimum.IsNewerThan(required) {
					requiredInclusive = requiredInclusive || inclusive
				}
				conflict = true
			}
			if !conflict {
				continue
			}
			operator := ">="
			if !requiredInclusive {
				operator = ">"
			}
			out = append(out, Need{Name: reference.Name, Requested: requested, Minimum: operator + required.String()})
			break // one blocker per dependency, whichever framework found it
		}
	}
	return out
}

// preflightDependencyGroups are the groups of a version that apply to
// target: an exact framework group, or else every compatible group, or
// else the AssetTargetFallback ones. A group whose framework is unknown
// makes the choice unknowable, so none apply.
func preflightDependencyGroups(groups []feed.DependencyGroup, target framework.TargetFramework) []feed.DependencyGroup {
	if target.IsUnsupported() {
		return nil
	}
	var exact, compatible, fallback []feed.DependencyGroup
	unknown := false
	for _, group := range groups {
		groupFramework := framework.ParsePackageFramework(group.TargetFramework)
		if framework.SameFramework(groupFramework, target) {
			exact = append(exact, group)
		}
		if groupFramework.IsUnsupported() {
			unknown = true
			continue
		}
		switch target.CompatibilityWith([]framework.TargetFramework{groupFramework}) {
		case framework.FrameworkCompatible:
			compatible = append(compatible, group)
		case framework.FrameworkFallback:
			fallback = append(fallback, group)
		}
	}
	switch {
	case len(exact) > 0:
		return exact
	case unknown:
		return nil
	case len(compatible) > 0:
		return compatible
	}
	return fallback
}

// literalDependencyRequest is the version a request names exactly: a
// plain version or an exact pin. Ranges and floats name none.
func literalDependencyRequest(requested string) (nugetversion.SemVer, bool) {
	value := strings.TrimSpace(requested)
	if strings.HasPrefix(value, "[") && strings.HasSuffix(value, "]") && !strings.Contains(value, ",") {
		value = value[1 : len(value)-1]
	}
	if strings.ContainsAny(value, "[](),*") || projectedit.ValidateVersion(value) != nil {
		return nugetversion.SemVer{}, false
	}
	return nugetversion.ParseSemVer(value), true
}

// dependencyGroupMinimum is the lowest version of packageID group asks
// for, and whether that bound is inclusive. A package listed twice is
// ambiguous, and counts as not found.
func dependencyGroupMinimum(group feed.DependencyGroup, packageID string) (nugetversion.SemVer, bool, bool) {
	var result nugetversion.SemVer
	inclusive, found := false, false
	for _, dependency := range group.Dependencies {
		if !strings.EqualFold(dependency.ID, packageID) {
			continue
		}
		if found {
			return nugetversion.SemVer{}, false, false
		}
		var known bool
		result, inclusive, known = dependencyMinimum(dependency.Range)
		if !known {
			return nugetversion.SemVer{}, false, false
		}
		found = true
	}
	return result, inclusive, found
}

// dependencyMinimum is a dependency range's lower bound and whether it is
// inclusive; ok is false for a range without one, or one that is empty.
func dependencyMinimum(expression string) (nugetversion.SemVer, bool, bool) {
	value := strings.TrimSpace(expression)
	if projectedit.ValidateVersion(value) != nil {
		return nugetversion.SemVer{}, false, false
	}
	if minimum, known := literalDependencyRequest(value); known {
		return minimum, true, true
	}
	if len(value) < 3 || !strings.ContainsAny(value[:1], "[(") || !strings.Contains(value, ",") {
		return nugetversion.SemVer{}, false, false
	}
	lower, upper, _ := strings.Cut(value[1:len(value)-1], ",")
	minimum, known := literalDependencyRequest(lower)
	if !known {
		return nugetversion.SemVer{}, false, false
	}
	inclusive := value[0] == '['
	if strings.TrimSpace(upper) != "" {
		maximum, known := literalDependencyRequest(upper)
		if !known || minimum.IsNewerThan(maximum) || (!maximum.IsNewerThan(minimum) && (!inclusive || value[len(value)-1] != ']')) {
			return nugetversion.SemVer{}, false, false
		}
	}
	return minimum, inclusive, true
}
