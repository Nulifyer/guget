package nuget

import (
	"errors"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/feed"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/framework"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
	nugetversion "github.com/nulifyer/guget/internal/ecosystem/nuget/version"
	"github.com/nulifyer/guget/internal/set"
)

// answered names a package the sources were asked about for one project.
type answered struct {
	manifest, id string // id lower-cased
}

// remember keeps metadata as the last answer for packageID in project.
func (a *Adapter) remember(project ecosystem.Project, packageID string, metadata feed.PackageMetadata) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.answers == nil {
		a.answers = make(map[answered]feed.PackageMetadata)
	}
	a.answers[answered{project.Manifest, strings.ToLower(packageID)}] = metadata
}

// VersionFacts are what NuGet sources say of one version of a package that
// ecosystem.PublishedVersion has no field for.
type VersionFacts struct {
	// DeprecationReasons and AlternatePackage are its deprecation's, as the
	// source words them.
	DeprecationReasons []string
	AlternatePackage   string
	// Advisories are those restore reports for the project itself, under its
	// own NuGetAudit settings. PublishedVersion's are of every project that
	// shares the declaration.
	Advisories []ecosystem.Advisory
}

// VersionFacts are the facts of a version of packageID, from the last
// answer Assess or Package had for project. It is false when the answer has
// no such version.
func (a *Adapter) VersionFacts(project ecosystem.Project, packageID, version string) (VersionFacts, bool) {
	v, parsed := a.answeredVersion(project, packageID, version)
	if v == nil {
		return VersionFacts{}, false
	}
	var facts VersionFacts
	if v.Deprecation != nil {
		facts.DeprecationReasons, facts.AlternatePackage = v.Deprecation.Reasons, v.Deprecation.AlternatePackageID
	}
	for _, vulnerability := range v.Vulnerabilities {
		if parsed == nil || (scope{project: parsed}).reports(vulnerability) {
			facts.Advisories = append(facts.Advisories, advisory(vulnerability))
		}
	}
	return facts, true
}

// VersionSource is the name of the source that listed a version of packageID,
// from the same answer, or "".
func (a *Adapter) VersionSource(project ecosystem.Project, packageID, version string) string {
	if v, _ := a.answeredVersion(project, packageID, version); v != nil {
		return v.Source
	}
	return ""
}

// answeredVersion is a version of packageID in the last answer for project,
// or nil, and project as parsed.
func (a *Adapter) answeredVersion(project ecosystem.Project, packageID, version string) (*feed.PackageVersion, *msbuild.ParsedProject) {
	a.mu.Lock()
	info, parsed := a.answers[answered{project.Manifest, strings.ToLower(packageID)}].Info, a.parsed[project.Manifest]
	a.mu.Unlock()
	at := nugetversion.ParseSemVer(version)
	if info == nil || !at.IsValid() {
		return nil, parsed
	}
	i := slices.IndexFunc(info.Versions, func(v feed.PackageVersion) bool { return v.SemVer.Equal(at) })
	if i < 0 {
		return nil, parsed
	}
	return &info.Versions[i], parsed
}

// AuditSourcesWithoutData are the audit sources that publish no vulnerability
// data, which restore warns of (NU1905), among the last answers.
func (a *Adapter) AuditSourcesWithoutData() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	var names []string
	for _, metadata := range a.answers {
		for _, failure := range metadata.AuditFailures {
			if errors.Is(failure.Err, feed.ErrNoVulnerabilityData) && !slices.Contains(names, failure.Source) {
				names = append(names, failure.Source)
			}
		}
	}
	slices.Sort(names)
	return names
}

// NotInEverySource is the newest stable version newer than at, a version in
// use, that the sources of some project taking dep's version have and those of
// another, lacks, do not: the reason a shared version cannot move to it. It
// counts versions every one of those projects can use, from what the sources
// answered last, and is "" when there is none.
func (a *Adapter) NotInEverySource(project ecosystem.Project, dep ecosystem.Dependency, at string) (version, lacks string) {
	a.mu.Lock()
	p, workspace, graph, sources, err := a.parsed[project.Manifest], a.workspace, a.graph, a.sources, a.sourcesErr
	a.mu.Unlock()
	newest := nugetversion.ParseSemVer(at)
	if p == nil || err != nil || !newest.IsValid() {
		return "", ""
	}
	sharers := a.sharers(graph, workspace, p, project, dep)
	paths, targets := make([]string, len(sharers)), set.New[framework.TargetFramework]()
	for i, sharer := range sharers {
		paths[i] = sharer.FilePath
		for target := range sharer.TargetFrameworks {
			targets.Add(target)
		}
	}
	scopes := sources.Mapping.ScopesForPaths(paths...)
	if len(scopes) < 2 {
		return "", ""
	}
	infos := make(map[int]*feed.PackageInfo, len(scopes))
	for _, scope := range scopes {
		metadata, ok := a.cachedMetadata(sources.Mapping, dep.Name, []int{scope})
		if !ok || metadata.Info == nil {
			return "", ""
		}
		infos[scope] = metadata.Info
	}
	for _, scope := range scopes {
		for i, v := range infos[scope].Versions {
			if !v.Unlisted && !v.SemVer.IsPreRelease() && v.SemVer.IsNewerThan(newest) && !Compatibility(infos[scope].CompatibilityAt(i, targets)).Disqualifies() {
				version, newest = v.SemVer.String(), v.SemVer
			}
		}
	}
	for _, path := range paths {
		for _, scope := range sources.Mapping.ScopesForPaths(path) {
			if version != "" && !slices.ContainsFunc(infos[scope].Versions, func(v feed.PackageVersion) bool { return !v.Unlisted && v.SemVer.Equal(newest) }) {
				return version, path
			}
		}
	}
	return "", ""
}

// DefinedFor are the target frameworks of project that dep, one of several
// definitions of its package, gives a version to, or nil when there is one
// definition for all.
func (a *Adapter) DefinedFor(project ecosystem.Project, dep ecosystem.Dependency) []string {
	a.mu.Lock()
	p := a.parsed[project.Manifest]
	a.mu.Unlock()
	if p == nil {
		return nil
	}
	return declarationFrameworks(p, dep)
}

// Frameworks are the target frameworks of project that read dep, or nil when
// all of them do, and the ones its version has to suit: those of every
// project that takes it from the same place.
func (a *Adapter) Frameworks(project ecosystem.Project, dep ecosystem.Dependency) (reads, suits []string) {
	a.mu.Lock()
	p, workspace, graph := a.parsed[project.Manifest], a.workspace, a.graph
	a.mu.Unlock()
	if p == nil {
		return nil, nil
	}
	if reads = declarationFrameworks(p, dep); reads == nil && !InPackagesConfig(dep) {
		reads = onlyFrameworks(p, dep.Name)
	}
	for _, sharer := range a.sharers(graph, workspace, p, project, dep) {
		for _, framework := range sortedFrameworks(sharer) {
			if name := framework.String(); !slices.Contains(suits, name) {
				suits = append(suits, name)
			}
		}
	}
	slices.Sort(suits)
	return reads, suits
}
