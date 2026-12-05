package main

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/nuget"
	"github.com/nulifyer/guget/internal/edit"
	"github.com/nulifyer/guget/internal/logging"
)

// The CLI and the TUI search, add, remove, list versions, and read
// dependency graphs of ecosystems other than NuGet through each adapter's
// ecosystem.PackageManager. This file holds what both front ends share.

// packageManagerOf is adapter as a full package manager, or an error saying
// that this Guget cannot do what NuGet can for its ecosystem. Every adapter
// implements PackageManager; the error covers one that does not yet.
func packageManagerOf(adapter ecosystem.Adapter) (ecosystem.PackageManager, error) {
	if pm, ok := adapter.(ecosystem.PackageManager); ok {
		return pm, nil
	}
	name := adapter.Info().DisplayName
	if name == "" {
		name = string(adapter.ID())
	}
	return nil, fmt.Errorf("this Guget cannot search, add, or remove %s packages", name)
}

// ecoChangePlan is a planned add or remove in an ecosystem other than
// NuGet: the file changes, one plan row per change, and the projects whose
// lockfiles the changes leave behind.
type ecoChangePlan struct {
	changes []edit.Change
	rows    []nuget.PlanRow
	touched []*ecoProject
	// again counts targets left out because another target's change
	// already writes one of their files; another run takes them from the
	// files as written. refused counts targets the adapter refused, with
	// the first reason.
	again, refused int
	refusal        string
}

// addTo appends one target's changes, unless an earlier target already
// changes one of their files differently. A change identical to one
// already planned (two projects adding the same central version) is kept
// once, as is a guard on a file planned from the same contents.
func (c *ecoChangePlan) addTo(p *ecoProject, changes []edit.Change, operation, name, version string) {
	var fresh []edit.Change
	for _, change := range changes {
		duplicate := false
		for _, planned := range c.changes {
			if !samePath(planned.Path, change.Path) {
				continue
			}
			switch {
			case planned.Same(change), change.ReadOnly && planned.SameBefore(change):
				duplicate = true
			case planned.ReadOnly && planned.SameBefore(change):
				// A write of a file an earlier target only read.
			default:
				c.again++
				return
			}
		}
		if !duplicate {
			fresh = append(fresh, change)
		}
	}
	for _, change := range fresh {
		c.changes = append(c.changes, change)
		op := operation
		if change.Delete {
			op = "delete file" // a LibMan library's installed file
		}
		c.rows = append(c.rows, nuget.PlanRow{Operation: op, Package: name, Version: version, Path: change.Path})
	}
	if !slices.Contains(c.touched, p) {
		c.touched = append(c.touched, p)
	}
}

func (c *ecoChangePlan) refuse(err error) {
	c.refused++
	if c.refusal == "" {
		c.refusal = err.Error()
	}
}

// planEcoAdd plans declaring name at version in kind in each target. A
// target the adapter refuses is counted, not fatal; the caller decides.
func planEcoAdd(ctx context.Context, targets []*ecoProject, name, version, kind string) (ecoChangePlan, error) {
	kinds := make([]string, len(targets))
	for i := range kinds {
		kinds[i] = kind
	}
	return planEcoAddKinds(ctx, targets, kinds, name, version)
}

// planEcoAddKinds is planEcoAdd with a kind for each target.
func planEcoAddKinds(ctx context.Context, targets []*ecoProject, kinds []string, name, version string) (ecoChangePlan, error) {
	return planEcoAddFrom(ctx, targets, kinds, name, version, "")
}

// planEcoAddFrom is planEcoAddKinds taking the package from source, a name
// AddSources lists; the empty source is the default.
func planEcoAddFrom(ctx context.Context, targets []*ecoProject, kinds []string, name, version, source string) (ecoChangePlan, error) {
	var plan ecoChangePlan
	for i, p := range targets {
		pm, err := packageManagerOf(p.adapter)
		if err != nil {
			return plan, err
		}
		var changes []edit.Change
		if chooser, ok := p.adapter.(ecosystem.SourceChooser); ok && source != "" {
			changes, err = chooser.AddDependencySource(ctx, p.project, name, version, kinds[i], source)
		} else if source != "" {
			err = errSourceFromConfiguration(p)
		} else {
			changes, err = pm.AddDependency(ctx, p.project, name, version, kinds[i])
		}
		if err != nil {
			plan.refuse(fmt.Errorf("%s: %w", ecoProjectName(p), err))
			continue
		}
		plan.addTo(p, changes, "add reference", name, version)
	}
	return plan, nil
}

// planEcoRemove plans deleting each declaration in refs. A declaration the
// adapter refuses (inherited, vendored) is counted, not fatal.
func planEcoRemove(ctx context.Context, refs []ecoRef) (ecoChangePlan, error) {
	var plan ecoChangePlan
	for _, ref := range refs {
		pm, err := packageManagerOf(ref.project.adapter)
		if err != nil {
			return plan, err
		}
		dep := ref.project.project.Dependencies[ref.index]
		changes, err := pm.RemoveDependency(ctx, ref.project.project, ref.index)
		if err != nil {
			plan.refuse(err)
			continue
		}
		plan.addTo(ref.project, changes, "remove reference", dep.Name, "")
	}
	return plan, nil
}

// addKind is the section an add writes to: the requested one when the
// project offers it, or the project's default. It fails naming the choices.
func addKind(pm ecosystem.PackageManager, p *ecoProject, requested string) (string, error) {
	kinds := ecosystem.PlaceKinds(pm.AddPlaces(p.project))
	if len(kinds) == 0 {
		return "", fmt.Errorf("%s offers no section to add a package to", ecoProjectName(p))
	}
	if requested == "" {
		return kinds[0], nil
	}
	for _, kind := range kinds {
		if strings.EqualFold(kind, requested) {
			return kind, nil
		}
	}
	return "", fmt.Errorf("%s has no %q section; choose %s", ecoProjectName(p), requested, strings.Join(kinds, ", "))
}

// addSources are the sources a new dependency of p can come from, the
// default first, or nil when its ecosystem takes the source from its
// configuration (not a SourceChooser).
func addSources(p *ecoProject) []string {
	if chooser, ok := p.adapter.(ecosystem.SourceChooser); ok {
		return chooser.AddSources(p.project)
	}
	return nil
}

// errSourceFromConfiguration refuses a chosen source for an ecosystem
// that picks it from configuration.
func errSourceFromConfiguration(p *ecoProject) error {
	name := p.adapter.Info().DisplayName
	if name == "" {
		name = string(p.project.Ecosystem)
	}
	return fmt.Errorf("%s picks the source of a package from its configuration, not from --source; see guget sources", name)
}

// chooseSource is the source a name means for p, as AddSources spells it,
// or an error listing the names p offers. The empty name is the default.
func chooseSource(p *ecoProject, name string) (string, error) {
	if name == "" {
		return "", nil
	}
	if _, ok := p.adapter.(ecosystem.SourceChooser); !ok {
		return "", errSourceFromConfiguration(p)
	}
	sources := addSources(p)
	for _, source := range sources {
		if strings.EqualFold(source, name) {
			return source, nil
		}
	}
	return "", fmt.Errorf("%s has no source %q; choose %s", ecoProjectName(p), name, strings.Join(sources, ", "))
}

// packageFrom is what source says about name for p: PackageSource for a
// chosen source, or Package for the default.
func packageFrom(ctx context.Context, p *ecoProject, source, name string) (ecosystem.PackageInfo, error) {
	if chooser, ok := p.adapter.(ecosystem.SourceChooser); ok && source != "" {
		return chooser.PackageSource(ctx, p.project, source, name)
	}
	pm, err := packageManagerOf(p.adapter)
	if err != nil {
		return ecosystem.PackageInfo{}, err
	}
	return pm.Package(ctx, p.project, name)
}

// versionPublished reports whether info lists version, compared by the
// ecosystem's rules.
func versionPublished(info ecosystem.PackageInfo, v ecosystem.Versioning, version string) bool {
	for _, published := range info.Versions {
		if c, ok := v.Compare(published.Version, version); ok && c == 0 || published.Version == version {
			return true
		}
	}
	return false
}

// declares reports whether p already declares name.
func declares(p *ecoProject, name string) bool {
	for _, dep := range p.project.Dependencies {
		if samePackage(p.project.Ecosystem, dep.Name, name) {
			return true
		}
	}
	return false
}

// ecoSearchResult is one package a search found, with the project whose
// registries found it.
type ecoSearchResult struct {
	ecosystem.SearchResult
	project *ecoProject
}

// ecoSearch searches the registries projects use for query: once for each
// distinct set of registries, all at once. Results are merged in each
// search's order, exact name matches first, each package once per source.
// failures are the searches that failed, by project, so a caller can tell a
// partial result from a failed one; searched is how many ran.
func ecoSearch(ctx context.Context, projects []*ecoProject, query string, limit int) (results []ecoSearchResult, failures []error, searched int) {
	return ecoSearchFrom(ctx, projects, "", query, limit)
}

// ecoSearchFrom is ecoSearch in one source of a SourceChooser ecosystem;
// the empty source searches as ecoSearch does.
func ecoSearchFrom(ctx context.Context, projects []*ecoProject, source, query string, limit int) (results []ecoSearchResult, failures []error, searched int) {
	return ecoSearchWith(ctx, projects, source, query, limit, false)
}

// ecoSearchWith is ecoSearchFrom including prereleases, when prerelease is
// set, from registries that leave them out unless asked
// (ecosystem.PrereleaseSearcher).
func ecoSearchWith(ctx context.Context, projects []*ecoProject, source, query string, limit int, prerelease bool) (results []ecoSearchResult, failures []error, searched int) {
	type group struct {
		project *ecoProject
		results []ecosystem.SearchResult
		err     error
	}
	var groups []*group
	seenKey := map[string]bool{}
	for _, p := range projects {
		pm, err := packageManagerOf(p.adapter)
		if err != nil {
			groups = append(groups, &group{project: p, err: err})
			continue
		}
		key := registriesKey(p.project.Ecosystem, pm.Registries(p.project))
		if seenKey[key] {
			continue
		}
		seenKey[key] = true
		groups = append(groups, &group{project: p})
	}
	var wg sync.WaitGroup
	for _, g := range groups {
		if g.err != nil {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			if chooser, ok := g.project.adapter.(ecosystem.SourceChooser); ok && source != "" {
				g.results, g.err = chooser.SearchSource(ctx, g.project.project, source, query, limit)
				return
			}
			if searcher, ok := g.project.adapter.(ecosystem.PrereleaseSearcher); ok && prerelease {
				g.results, g.err = searcher.SearchPrerelease(ctx, g.project.project, query, limit, true)
				return
			}
			pm, _ := packageManagerOf(g.project.adapter)
			g.results, g.err = pm.Search(ctx, g.project.project, query, limit)
		}()
	}
	wg.Wait()
	seen := map[string]bool{}
	for _, g := range groups {
		searched++
		if g.err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", ecoProjectName(g.project), g.err))
			continue
		}
		for _, r := range g.results {
			key := string(g.project.project.Ecosystem) + "\x00" + strings.ToLower(r.Name) + "\x00" + r.Source
			if seen[key] {
				continue
			}
			seen[key] = true
			results = append(results, ecoSearchResult{SearchResult: r, project: g.project})
		}
	}
	sort.SliceStable(results, func(i, j int) bool {
		a := samePackage(results[i].project.project.Ecosystem, results[i].Name, query)
		b := samePackage(results[j].project.project.Ecosystem, results[j].Name, query)
		return a && !b
	})
	return results, failures, searched
}

// registriesKey identifies a set of registries, so projects that use the
// same ones are searched once.
func registriesKey(id ecosystem.ID, registries []ecosystem.Registry) string {
	parts := []string{string(id)}
	for _, r := range registries {
		parts = append(parts, r.Name+"\x01"+r.URL+"\x01"+r.Scope)
	}
	return strings.Join(parts, "\x00")
}

// ecoRegistryRows are the registries projects use, once each, public first
// as the adapters list them.
func ecoRegistries(projects []*ecoProject) []ecoRegistry {
	var out []ecoRegistry
	seen := map[string]bool{}
	for _, p := range projects {
		pm, err := packageManagerOf(p.adapter)
		if err != nil {
			continue
		}
		for _, r := range pm.Registries(p.project) {
			key := string(p.project.Ecosystem) + "\x00" + r.Name + "\x00" + r.URL + "\x00" + r.Scope
			if seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, ecoRegistry{Registry: r, ecosystem: p.project.Ecosystem})
		}
	}
	return out
}

// ecoRegistry is one registry some project of an ecosystem uses.
type ecoRegistry struct {
	ecosystem.Registry
	ecosystem ecosystem.ID
}

// registryURL is a registry's URL safe to show: without any user
// information, which for registries is often a token, and with credentials
// in the rest redacted.
func registryURL(raw string) string {
	if u, err := url.Parse(raw); err == nil && u.User != nil {
		u.User = nil
		raw = u.String()
	}
	return logging.RedactURL(raw)
}

// registryName is how a registry is named in a list: its configured name, or
// its host.
func registryName(r ecosystem.Registry) string {
	if r.Name != "" {
		return r.Name
	}
	return shortURLHost(registryURL(r.URL))
}

// graphTransitive are the graph's packages that no project declares
// itself, in name order, each version once.
func graphTransitive(g ecosystem.Graph) []ecosystem.GraphNode {
	var out []ecosystem.GraphNode
	seen := map[string]bool{}
	for _, node := range g.Nodes {
		key := node.Name + "\x00" + node.Version
		if node.Direct || seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, node)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if !strings.EqualFold(out[i].Name, out[j].Name) {
			return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
		}
		return out[i].Version < out[j].Version
	})
	return out
}
