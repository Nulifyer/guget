package main

import (
	"fmt"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem/nuget/projectedit"
	"github.com/nulifyer/guget/internal/set"
)

type updateDependencyRequirement struct {
	project   *ParsedProject
	packageID string
	requested string
	minimum   SemVer
	inclusive bool
}

func (r updateDependencyRequirement) requiredVersion() string {
	operator := ">="
	if !r.inclusive {
		operator = ">"
	}
	return operator + r.minimum.String()
}

func (m *App) quickUpdateDependencyConflict(packageID string, candidate *PackageVersion, scope actionScope) string {
	requirements := m.quickUpdateDependencyRequirements(packageID, candidate, scope)
	if len(requirements) == 0 {
		return ""
	}
	return updateDependencyConflict(requirements[0])
}

func updateDependencyConflict(r updateDependencyRequirement) string {
	return fmt.Sprintf("Update %s first: %s -> %s (%s)", r.packageID, r.requested, r.requiredVersion(), r.project.FileName)
}

// Index declarations once per refresh, rather than sorting every project's
// complete package list separately for each available version.
type updateDependencyReferences map[*ParsedProject]map[string][]PackageReference

func indexUpdateDependencyReferences(projects []*ParsedProject) updateDependencyReferences {
	index := make(updateDependencyReferences, len(projects))
	for _, project := range projects {
		references := make(map[string][]PackageReference, len(project.Packages))
		for ref := range project.Packages {
			id := strings.ToLower(ref.Name)
			references[id] = append(references[id], ref)
		}
		index[project] = references
	}
	return index
}

// quickUpdateDependencyRequirements detects only known direct-version downgrades.
// It uses loaded declarations and metadata, not a restore graph or a resolver.
// Explicit stable/version-picker actions remain available for deliberate edits.
func (m *App) quickUpdateDependencyRequirements(packageID string, candidate *PackageVersion, scope actionScope) []updateDependencyRequirement {
	if candidate == nil || len(candidate.DependencyGroups) == 0 {
		return nil
	}
	return m.indexedUpdateDependencyRequirements(packageID, candidate, scope, indexUpdateDependencyReferences(m.ctx.ParsedProjects))
}

func (m *App) indexedUpdateDependencyRequirements(packageID string, candidate *PackageVersion, scope actionScope, index updateDependencyReferences) []updateDependencyRequirement {
	if candidate == nil || len(candidate.DependencyGroups) == 0 {
		return nil
	}
	var requirements []updateDependencyRequirement
	dependencyIDs := set.New[string]()
	for _, group := range candidate.DependencyGroups {
		for _, dependency := range group.Dependencies {
			if !strings.EqualFold(dependency.ID, packageID) {
				dependencyIDs.Add(strings.ToLower(dependency.ID))
			}
		}
	}
	ids := dependencyIDs.ToSlice()
	slices.Sort(ids)
	groupsByTarget := make(map[TargetFramework][]dependencyGroup)
	selected := m.ctx.ParsedProjects
	project := m.selectedProject()
	if scope == scopeSelected && project != nil {
		selected = []*ParsedProject{project}
	}
	var changing []*ParsedProject
	for _, p := range selected {
		for _, ref := range index[p][strings.ToLower(packageID)] {
			if (scope == scopeAll || project == nil) && ref.Locked {
				continue
			}
			requested := ref.Requested
			if requested == "" {
				requested = ref.Version.String()
			}
			if !requestNamesVersion(requested, candidate.SemVer) {
				changing = append(changing, p)
			}
			break
		}
	}
	consumers := append(changing, snapshotAffectedProjects(m.ctx.ParsedProjects, changing, packageID)...)
	slices.SortFunc(consumers, func(a, b *ParsedProject) int { return strings.Compare(a.FilePath, b.FilePath) })
	// Consumers usually share requests and always share the candidate's
	// groups, so parse each request and group minimum once per call.
	type request struct {
		version SemVer
		known   bool
	}
	requests := make(map[string]request)
	type minimumKey struct {
		group *dependencyGroup
		id    string
	}
	type groupMinimum struct {
		version   SemVer
		inclusive bool
		found     bool
	}
	minimums := make(map[minimumKey]groupMinimum)
	for i, consumer := range consumers {
		if i > 0 && consumer.FilePath == consumers[i-1].FilePath {
			continue
		}
		frameworks := consumer.TargetFrameworks.ToSlice()
		slices.SortFunc(frameworks, func(a, b TargetFramework) int { return strings.Compare(a.String(), b.String()) })
		for _, id := range ids {
			references := index[consumer][id]
			if len(references) != 1 {
				continue
			}
			reference := references[0]
			requested := reference.Requested
			if requested == "" {
				requested = reference.Version.String()
			}
			parsed, seen := requests[requested]
			if !seen {
				parsed.version, parsed.known = literalDependencyRequest(requested)
				requests[requested] = parsed
			}
			current, known := parsed.version, parsed.known
			if !known {
				continue
			}
			for _, target := range frameworks {
				groups, cached := groupsByTarget[target]
				if !cached {
					groups = preflightDependencyGroups(candidate.DependencyGroups, target)
					groupsByTarget[target] = groups
				}
				if len(groups) == 0 {
					continue
				}
				var required SemVer
				requiredInclusive, conflict := false, false
				for g := range groups {
					key := minimumKey{group: &groups[g], id: id}
					result, seen := minimums[key]
					if !seen {
						result.version, result.inclusive, result.found = dependencyGroupMinimum(groups[g], reference.Name)
						minimums[key] = result
					}
					minimum, inclusive, found := result.version, result.inclusive, result.found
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
				if conflict {
					requirements = append(requirements, updateDependencyRequirement{
						project: consumer, packageID: reference.Name, requested: requested,
						minimum: required, inclusive: requiredInclusive,
					})
					break // One requirement per dependency/project; avoid repeated target groups.
				}
			}
		}
	}
	return requirements
}

// Exact framework groups take precedence. Without one, require the conflict in
// every compatible group rather than guessing NuGet's nearest-framework choice;
// groups usable only through AssetTargetFallback count when no group is
// directly compatible, as in restore.
func preflightDependencyGroups(groups []dependencyGroup, target TargetFramework) []dependencyGroup {
	if target.IsUnsupported() {
		return nil
	}
	var exact, compatible, fallback []dependencyGroup
	unknown := false
	for _, group := range groups {
		framework := parsePackageFramework(group.TargetFramework)
		if sameFramework(framework, target) {
			exact = append(exact, group)
		}
		if framework.IsUnsupported() {
			unknown = true
			continue
		}
		switch target.CompatibilityWith([]TargetFramework{framework}) {
		case FrameworkCompatible:
			compatible = append(compatible, group)
		case FrameworkFallback:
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

func literalDependencyRequest(requested string) (SemVer, bool) {
	value := strings.TrimSpace(requested)
	if strings.HasPrefix(value, "[") && strings.HasSuffix(value, "]") && !strings.Contains(value, ",") {
		value = value[1 : len(value)-1]
	}
	if strings.ContainsAny(value, "[](),*") || projectedit.ValidateVersion(value) != nil {
		return SemVer{}, false
	}
	return ParseSemVer(value), true
}

func dependencyGroupMinimum(group dependencyGroup, packageID string) (SemVer, bool, bool) {
	var result SemVer
	inclusive, found := false, false
	for _, dependency := range group.Dependencies {
		if !strings.EqualFold(dependency.ID, packageID) {
			continue
		}
		if found { // Duplicate dependency declarations are ambiguous.
			return SemVer{}, false, false
		}
		var known bool
		result, inclusive, known = dependencyMinimum(dependency.Range)
		if !known {
			return SemVer{}, false, false
		}
		found = true
	}
	return result, inclusive, found
}

func dependencyMinimum(expression string) (SemVer, bool, bool) {
	value := strings.TrimSpace(expression)
	if projectedit.ValidateVersion(value) != nil {
		return SemVer{}, false, false
	}
	if minimum, known := literalDependencyRequest(value); known {
		return minimum, true, true
	}
	if len(value) < 3 || !strings.ContainsAny(value[:1], "[(") || !strings.Contains(value, ",") {
		return SemVer{}, false, false
	}
	lower, upper, _ := strings.Cut(value[1:len(value)-1], ",")
	minimum, known := literalDependencyRequest(lower)
	if !known {
		return SemVer{}, false, false
	}
	inclusive := value[0] == '['
	if strings.TrimSpace(upper) != "" {
		maximum, known := literalDependencyRequest(upper)
		if !known || minimum.IsNewerThan(maximum) || (!maximum.IsNewerThan(minimum) && (!inclusive || value[len(value)-1] != ']')) {
			return SemVer{}, false, false
		}
	}
	return minimum, inclusive, true
}
