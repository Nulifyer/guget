package main

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/logging"
	"github.com/nulifyer/guget/internal/model"
)

// transitiveEditReason explains why a transitive row of another ecosystem
// cannot be edited, and what moves it instead.
const transitiveEditReason = "transitive: not declared by the project; guget update PACKAGE plans its fix (a lockfile move, its parent's update, or an override)"

// ecoTransitiveSets reads the packages each project's resolved graph has
// beyond the ones it declares, or only onlyPackage, as list and show
// --include-transitive add them. A project whose graph cannot be read adds
// a warning and makes the result partial, as does one whose graph lacks
// something (graphProblem).
func ecoTransitiveSets(ctx context.Context, projects []*ecoProject, onlyPackage string) (sets []*transitiveSet, warnings []string, partial bool) {
	var keep func(ecosystem.ID, string) bool
	if onlyPackage != "" {
		keep = func(id ecosystem.ID, name string) bool { return samePackage(id, name, onlyPackage) }
	}
	all, errs := readTransitiveSets(ctx, projects, keep)
	var owners []*ecoProject
	var graphs []ecosystem.Graph
	for i, p := range projects {
		if errs[i] != nil {
			if onlyPackage == "" || slices.ContainsFunc(p.project.Dependencies, func(d ecosystem.Dependency) bool { return samePackage(p.project.Ecosystem, d.Name, onlyPackage) }) {
				partial = true
				warnings = append(warnings, fmt.Sprintf("%s: resolved packages unavailable: %v", ecoProjectName(p), errs[i]))
			}
			continue
		}
		sets = append(sets, all[i])
		owners, graphs = append(owners, p), append(graphs, all[i].graph)
	}
	if problems := graphWarnings(owners, graphs); len(problems) > 0 {
		warnings, partial = append(warnings, problems...), true
	}
	return sets, append(warnings, setNotes(sets)...), partial
}

// ecoTransitiveRows are the list rows of the sets' packages, each with the
// paths that bring it in; assessed fills the assessment fields from the
// sets' assessments.
func ecoTransitiveRows(sets []*transitiveSet, onlyPackage string, assessed bool) []ecoListed {
	listed := []ecoListed{}
	for _, set := range sets {
		mp := set.project.modelProject()
		name := ecoProjectName(set.owner)
		for _, r := range model.Build(&model.Workspace{Projects: []*model.Project{mp}}, model.View{Project: mp}, "") {
			if onlyPackage != "" && !samePackage(r.Ecosystem, r.Name, onlyPackage) {
				continue
			}
			for _, ref := range r.Refs {
				l := ecoListRowOf(&r, ref, name, assessed)
				l.row.Direct, l.row.EditSupported = false, false
				l.row.EditReason = stringPtr(transitiveEditReason)
				l.row.RequestedExpression, l.row.Kind, l.row.LockfileBehind = nil, nil, false
				l.row.setOwners(set.owner.project.Manifest, ref.Dependency().VersionOwner)
				l.row.Paths, _ = set.paths(ref.Dep, transitivePathLimit)
				l.row.Approximate = set.graph.Approximate
				if l.row.Paths == nil {
					l.row.Paths = []string{}
				}
				listed = append(listed, l)
			}
		}
	}
	return listed
}

// versionRow is one version a registry publishes for the package show
// names, in show --versions.
type versionRow struct {
	Ecosystem string `json:"ecosystem"`
	Version   string `json:"version"`
	// Published is the publication time in RFC 3339, or null when the
	// registry does not say.
	Published *string `json:"published"`
	// Deprecated says why the version should not be used (a deprecation,
	// yank, or retraction), or null.
	Deprecated *string `json:"deprecated"`
	Prerelease bool    `json:"prerelease"`
	// Source is the source or registry that listed the version.
	Source string `json:"source"`
}

// publishedVersions are the versions of onlyPackage the sources of the
// projects that declare it publish, newest first within each ecosystem:
// NuGet's from its sources, the other ecosystems' through their adapters,
// once for each distinct set of registries. failed counts the lookups that
// failed, each with a warning; asked counts every lookup.
func (r *cliRuntime) publishedVersions(ctx context.Context, snapshot *workspaceSnapshot, rows []cliPackageRow, projects []*ecoProject, onlyPackage string) (versions []versionRow, warnings []string, asked, failed int, incomplete bool) {
	versions = []versionRow{}
	var nugetProjects []string
	for _, row := range rows {
		if row.Ecosystem == string(ecosystem.NuGet) && !slices.Contains(nugetProjects, row.ProjectPath) {
			nugetProjects = append(nugetProjects, row.ProjectPath)
		}
	}
	seen := map[string]bool{}
	add := func(row versionRow) {
		key := row.Ecosystem + "\x00" + row.Version + "\x00" + row.Source
		if !seen[key] {
			seen[key] = true
			versions = append(versions, row)
		}
	}
	if len(nugetProjects) > 0 {
		asked++
		metadata := r.fetchCLIMetadata(ctx, snapshot, []metadataRequest{{ID: onlyPackage, Projects: nugetProjects}})
		warnings = append(warnings, metadata.warnings...)
		found := false
		for _, path := range nugetProjects {
			info := metadata.forProject(onlyPackage, path).Info
			if info == nil {
				continue
			}
			found = true
			for _, v := range info.Versions {
				row := versionRow{Ecosystem: string(ecosystem.NuGet), Version: v.SemVer.String(), Prerelease: v.SemVer.IsPreRelease(), Source: v.Source}
				if !v.Published.IsZero() {
					row.Published = stringPtr(v.Published.UTC().Format(time.RFC3339))
				}
				if v.Deprecation != nil {
					reason := v.Deprecation.Message
					if reason == "" {
						reason = strings.Join(v.Deprecation.Reasons, ", ")
					}
					if reason == "" {
						reason = "deprecated"
					}
					row.Deprecated = stringPtr(reason)
				}
				add(row)
			}
		}
		if !found {
			failed++
		}
	}
	checked := map[string]bool{}
	for _, p := range projects {
		if !declares(p, onlyPackage) {
			continue
		}
		pm, err := packageManagerOf(p.adapter)
		if err != nil {
			asked++
			failed++
			warnings = append(warnings, fmt.Sprintf("%s: %v", p.project.Ecosystem, err))
			continue
		}
		key := registriesKey(p.project.Ecosystem, pm.Registries(p.project))
		if checked[key] {
			continue
		}
		checked[key] = true
		asked++
		info, err := pm.Package(ctx, p.project, onlyPackage)
		if err != nil {
			failed++
			warnings = append(warnings, fmt.Sprintf("%s: versions of %s unavailable: %s", ecoProjectName(p), onlyPackage, logging.RedactCredentials(err.Error())))
			continue
		}
		if warning := unansweredWarning(onlyPackage, info.Unanswered); warning != "" {
			warnings, incomplete = append(warnings, warning), true
		}
		source := info.Source
		for _, v := range listedVersions(info) {
			row := versionRow{Ecosystem: string(p.project.Ecosystem), Version: v.Version, Prerelease: v.Prerelease, Source: model.SourceLabel(p.adapter, ecosystem.Dependency{Source: source})}
			if source == "" {
				row.Source = ""
			}
			if !v.Published.IsZero() {
				row.Published = stringPtr(v.Published.UTC().Format(time.RFC3339))
			}
			if v.Deprecated != "" {
				row.Deprecated = stringPtr(v.Deprecated)
			}
			add(row)
		}
	}
	return versions, warnings, asked, failed, incomplete
}
