package config

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/logging"
)

// Workspace is the NuGet source view of a workspace. Restore resolves
// configuration per project, so the workspace holds the union of every
// project's sources and each project's own source scope.
type Workspace struct {
	Sources        []Source
	Mapping        *PackageSourceMapping // each project's sources and mapping
	InputRevisions map[string][sha256.Size]byte
}

// Project is what source resolution reads from a project.
type Project struct {
	// Path is the project file, as the workspace walk found it.
	Path string
	// RestoreSources and RestoreAdditionalProjectSources are the project's
	// MSBuild source overrides; RestoreSources is nil when unset.
	RestoreSources                  *string
	RestoreAdditionalProjectSources string
	// ConsumedFiles are the files besides the project file whose
	// declarations the project uses: its imports and its package version
	// owners.
	ConsumedFiles []string
}

// InputChangedError reports a configuration file whose content differed
// between two reads in one resolution.
type InputChangedError struct {
	Path string
}

func (e *InputChangedError) Error() string {
	return "source configuration " + e.Path + " changed while resolving"
}

// ResolveWorkspace resolves the sources restore uses for each project:
// NuGet configuration from the project directory upward, then the project's
// RestoreSources overrides. Configuration errors make the view unusable.
func ResolveWorkspace(projects []Project) (Workspace, error) {
	return ResolveWorkspaceReading(projects, nil)
}

// ResolveWorkspaceReading is ResolveWorkspace reading each configuration
// file through read, which must return what os.ReadFile would. A workspace
// scan passes one that shares the reads of its projects. A nil read reads
// the file system.
func ResolveWorkspaceReading(projects []Project, read func(string) ([]byte, error)) (Workspace, error) {
	result := Workspace{InputRevisions: make(map[string][sha256.Size]byte)}
	settingsByDir := make(map[string]*Settings)
	configs := NewCache() // one read of each shared file per resolution
	configs.readFile = read
	scopes := make(map[string]int)
	projectScopes := make(map[string]int)
	importers := make(map[string][]int)
	var all []sourceScope
	var errs []error
	reported := make(map[string]bool)
	report := func(err error) {
		if !reported[err.Error()] {
			reported[err.Error()] = true
			errs = append(errs, err)
		}
	}

	for _, project := range projects {
		projectPath, err := filepath.Abs(project.Path)
		if err != nil {
			report(fmt.Errorf("resolve project path %s: %w", project.Path, err))
			continue
		}
		dir := filepath.Dir(projectPath)
		settings, known := settingsByDir[dir]
		if !known {
			loaded, err := LoadCached(dir, Environment{}, configs)
			for _, file := range loaded.Files {
				if previous, seen := result.InputRevisions[file.Path]; seen && previous != file.Digest {
					return Workspace{}, &InputChangedError{Path: file.Path}
				}
				result.InputRevisions[file.Path] = file.Digest
			}
			if err != nil {
				report(err)
				loaded = nil
			} else {
				for _, warning := range loaded.Warnings {
					if !reported[warning] {
						reported[warning] = true
						logging.Warn("NuGet configuration: %s", warning)
					}
				}
			}
			settings, settingsByDir[dir] = loaded, loaded
		}
		if settings == nil {
			continue
		}
		sources, err := settings.ProjectSources(dir, RestoreProperties{
			Sources:           project.RestoreSources,
			AdditionalSources: project.RestoreAdditionalProjectSources,
		})
		if err != nil {
			report(fmt.Errorf("%s: %w", projectPath, err))
			continue
		}
		scope := sourceScope{sources: sources, mapping: settings.Mapping, auditSources: settings.AuditSources}
		scope.key = scope.signature()
		index, seen := scopes[scope.key]
		if !seen {
			index = len(all)
			scopes[scope.key] = index
			all = append(all, scope)
		}
		projectScopes[filepath.Clean(projectPath)] = index
		for _, consumed := range project.ConsumedFiles {
			if !slices.Contains(importers[consumed], index) {
				importers[consumed] = append(importers[consumed], index)
			}
		}
		if seen {
			continue
		}
		for _, source := range sources {
			logging.RegisterSecret(source.Password)
			if !slices.Contains(result.Sources, source) {
				result.Sources = append(result.Sources, source)
			}
		}
		for _, source := range settings.AuditSources {
			logging.RegisterSecret(source.Password)
		}
	}
	if len(errs) > 0 {
		return result, errors.Join(errs...)
	}
	if len(all) > 1 {
		logging.Info("Projects use %d different NuGet source configurations", len(all))
	}
	result.Mapping = &PackageSourceMapping{scopes: all, projects: projectScopes, importers: importers}
	return result, nil
}

// PackageSourceMapping records the NuGet source scope of every project:
// the sources restore uses for it and its package source mapping. Restore
// resolves each project on its own, so a source may supply a package to a
// project only when that project's scope includes the source and, if the
// scope has a mapping, maps the package to it. A nil value allows every
// source for every project.
type PackageSourceMapping struct {
	scopes []sourceScope
	// projects maps each project file to the index of its scope.
	projects map[string]int
	// importers maps a file that projects import or take package versions
	// from to the scopes of those projects.
	importers map[string][]int
}

type sourceScope struct {
	sources []Source
	mapping *Mapping
	// auditSources are the <auditSources> of the project's configuration.
	auditSources []Source
	key          string // signature, computed once
}

// VulnerabilitySource is a source whose VulnerabilityInfo a scope uses.
type VulnerabilitySource struct {
	Source Source
	// Audit is set for an <auditSources> entry, which should provide
	// vulnerability data (NU1905 when it does not). A package source
	// without the resource is skipped silently.
	Audit bool
}

// vulnerabilitySources are the sources whose VulnerabilityInfo restore
// checks the scope's packages against: its audit sources, or its HTTP
// package sources when it has none (NuGet AuditUtility; package sources
// without the resource are skipped). Package source mapping does not apply:
// the download names no package.
func (s sourceScope) vulnerabilitySources() []VulnerabilitySource {
	var sources []VulnerabilitySource
	if len(s.auditSources) > 0 {
		for _, source := range s.auditSources {
			sources = append(sources, VulnerabilitySource{Source: source, Audit: true})
		}
		return sources
	}
	for _, source := range s.sources {
		if source.IsHTTP() {
			sources = append(sources, VulnerabilitySource{Source: source})
		}
	}
	return sources
}

func (s sourceScope) includes(name, url string) bool {
	for _, source := range s.sources {
		if source.Name == name && source.URL == url {
			return true
		}
	}
	return false
}

// allows reports whether the scope may get packageID from the source.
func (s sourceScope) allows(name, url, packageID string) bool {
	return s.includes(name, url) && (s.mapping == nil || containsFold(s.mapping.SourcesFor(packageID), name))
}

func containsFold(values []string, target string) bool {
	for _, value := range values {
		if strings.EqualFold(value, target) {
			return true
		}
	}
	return false
}

func (s sourceScope) signature() string {
	var b strings.Builder
	for _, source := range s.sources {
		// Hash credentials so signatures never hold secrets.
		fmt.Fprintf(&b, "%s\x00%s\x00%x\n", source.Name, source.URL, sha256.Sum256([]byte(source.Username+"\x00"+source.Password)))
	}
	for _, name := range s.mapping.Sources() {
		fmt.Fprintf(&b, "map %s=%s\n", strings.ToLower(name), strings.Join(s.mapping.Patterns(name), ","))
	}
	for _, source := range s.auditSources {
		fmt.Fprintf(&b, "audit %s\x00%s\x00%x\n", source.Name, source.URL, sha256.Sum256([]byte(source.Username+"\x00"+source.Password)))
	}
	return b.String()
}

// IsConfigured reports whether any project uses package source mapping.
func (m *PackageSourceMapping) IsConfigured() bool {
	if m == nil {
		return false
	}
	for _, scope := range m.scopes {
		if scope.mapping != nil {
			return true
		}
	}
	return false
}

// Allows reports whether some project's scope may get packageID from the
// source with this name and URL. It is the workspace view, for listing what
// any project could use; decisions for a project use AllowsFor.
func (m *PackageSourceMapping) Allows(name, url, packageID string) bool {
	if !m.IsConfigured() {
		return true
	}
	for _, scope := range m.scopes {
		if scope.allows(name, url, packageID) {
			return true
		}
	}
	return false
}

// Names reports whether the mapping of the scope at index names packageID
// with a pattern more specific than "*"; the workspace scope asks whether
// any project's does.
func (m *PackageSourceMapping) Names(index int, packageID string) bool {
	if m == nil {
		return false
	}
	if index >= 0 && index < len(m.scopes) {
		return m.scopes[index].mapping.Names(packageID)
	}
	return slices.ContainsFunc(m.scopes, func(s sourceScope) bool { return s.mapping.Names(packageID) })
}

// AllowsIn reports whether the scope at index may get packageID from the
// source; the workspace scope uses the workspace view.
func (m *PackageSourceMapping) AllowsIn(index int, name, url, packageID string) bool {
	if m == nil || index < 0 || index >= len(m.scopes) {
		return m.Allows(name, url, packageID)
	}
	return m.scopes[index].allows(name, url, packageID)
}

// AllowsFor reports whether every project that uses path may get packageID
// from the source: a project's own scope, or for an imported file the scope
// of each importing project. A path no project uses gets the workspace view.
func (m *PackageSourceMapping) AllowsFor(path, name, url, packageID string) bool {
	scopes := m.scopesOf(path)
	if len(scopes) == 0 {
		return m.Allows(name, url, packageID)
	}
	for _, index := range scopes {
		if !m.scopes[index].allows(name, url, packageID) {
			return false
		}
	}
	return true
}

// scopesOf returns the scope indexes of the projects that use path, or nil
// for a path no project uses.
func (m *PackageSourceMapping) scopesOf(path string) []int {
	if m == nil {
		return nil
	}
	path = filepath.Clean(path)
	if index, ok := m.projects[path]; ok {
		return []int{index}
	}
	return m.importers[path]
}

// WorkspaceScope is the scope index that stands for the workspace view.
const WorkspaceScope = -1

// ScopesForPaths returns the distinct, sorted scope indexes of the projects
// that use the paths, or only the workspace scope when none is known.
func (m *PackageSourceMapping) ScopesForPaths(paths ...string) []int {
	var scopes []int
	for _, path := range paths {
		if len(scopes) > 0 && len(scopes) == len(m.scopes) {
			break // every scope there is
		}
		for _, index := range m.scopesOf(path) {
			if !slices.Contains(scopes, index) {
				scopes = append(scopes, index)
			}
		}
	}
	if len(scopes) == 0 {
		return []int{WorkspaceScope}
	}
	slices.Sort(scopes)
	return scopes
}

// Service is a package source client that source mapping can filter.
type Service interface {
	SourceName() string
	SourceURL() string
}

// EligibleServices returns the services the scope at index may use for
// packageID. The workspace scope uses the workspace view.
func EligibleServices[S Service](m *PackageSourceMapping, services []S, index int, packageID string) []S {
	if m == nil || index < 0 || index >= len(m.scopes) {
		return FilterServices(services, m, packageID)
	}
	scope := m.scopes[index]
	var eligible []S
	for _, service := range services {
		if scope.allows(service.SourceName(), service.SourceURL(), packageID) {
			eligible = append(eligible, service)
		}
	}
	if len(eligible) == 0 && scope.mapping != nil && len(services) > 0 {
		logging.Warn("Package %q matches no available package source mapping", packageID)
	}
	return eligible
}

// ScopeSources returns the sources restore uses for the scope at index, in
// configuration order, and the package patterns its mapping gives each one
// (nil for a scope without package source mapping). The workspace scope,
// or an unknown index, gives nil.
func (m *PackageSourceMapping) ScopeSources(index int) ([]Source, map[string][]string) {
	if m == nil || index < 0 || index >= len(m.scopes) {
		return nil, nil
	}
	scope := m.scopes[index]
	sources := slices.Clone(scope.sources)
	if scope.mapping == nil {
		return sources, nil
	}
	patterns := make(map[string][]string, len(sources))
	for _, source := range sources {
		patterns[source.Name] = scope.mapping.Patterns(source.Name)
	}
	return sources, patterns
}

// VulnerabilitySources returns the sources whose vulnerability data applies
// to the scope at index; the workspace scope uses those of every scope.
func (m *PackageSourceMapping) VulnerabilitySources(index int) []VulnerabilitySource {
	if m == nil {
		return nil
	}
	if index >= 0 && index < len(m.scopes) {
		return m.scopes[index].vulnerabilitySources()
	}
	var all []VulnerabilitySource
	for _, scope := range m.scopes {
		for _, source := range scope.vulnerabilitySources() {
			if !slices.Contains(all, source) {
				all = append(all, source)
			}
		}
	}
	return all
}

// ScopeMapped reports whether the scope at index uses package source mapping.
func (m *PackageSourceMapping) ScopeMapped(index int) bool {
	if m == nil || index < 0 || index >= len(m.scopes) {
		return m.IsConfigured()
	}
	return m.scopes[index].mapping != nil
}

// PackageScopes is the set of scopes whose projects reference a package.
type PackageScopes struct {
	Indexes []int
	// Key identifies the scopes' configurations across workspace loads, so
	// cached metadata is reused only for the same set of scopes.
	Key string
}

// PackageScopesFor returns a lookup of the scopes that reference each
// package: those of the projects that reference it; for a package only a
// .props file declares, those of the projects importing that file; otherwise
// every scope. referenced and declared map lower-case package IDs to the
// project and .props files that reference them. The lookup is safe for
// concurrent use.
func (m *PackageSourceMapping) PackageScopesFor(referenced, declared map[string][]string) func(packageID string) PackageScopes {
	if m == nil || len(m.scopes) == 0 {
		return func(string) PackageScopes { return PackageScopes{Indexes: []int{WorkspaceScope}} }
	}
	every := make([]int, len(m.scopes))
	for i := range every {
		every[i] = i
	}
	return func(packageID string) PackageScopes {
		name := strings.ToLower(packageID)
		paths := referenced[name]
		if len(paths) == 0 {
			paths = declared[name]
		}
		indexes := m.ScopesForPaths(paths...)
		if indexes[0] == WorkspaceScope {
			indexes = every
		}
		keys := make([]string, len(indexes))
		for i, index := range indexes {
			keys[i] = m.scopes[index].key
		}
		slices.Sort(keys)
		return PackageScopes{Indexes: indexes, Key: strings.Join(keys, "\x01")}
	}
}

// Patterns returns the package patterns mapped to a source in any scope.
func (m *PackageSourceMapping) Patterns(source Source) []string {
	if m == nil {
		return nil
	}
	var patterns []string
	for _, scope := range m.scopes {
		if scope.includes(source.Name, source.URL) {
			patterns = append(patterns, scope.mapping.Patterns(source.Name)...)
		}
	}
	slices.Sort(patterns)
	return slices.Compact(patterns)
}

// Signature identifies the set of scopes, so a change in any project's
// sources or mapping invalidates metadata fetched for the old scopes.
func (m *PackageSourceMapping) Signature() string {
	if m == nil || len(m.scopes) == 0 {
		return ""
	}
	parts := make([]string, 0, len(m.scopes))
	for _, scope := range m.scopes {
		parts = append(parts, scope.key)
	}
	slices.Sort(parts)
	return strings.Join(parts, "\x01")
}

// FilterServices returns services allowed for packageID by the mapping. When a
// mapping is configured, no match or an unavailable mapped source is an empty
// result: silently broadening to other feeds would violate the trust boundary.
func FilterServices[S Service](services []S, mapping *PackageSourceMapping, packageID string) []S {
	if !mapping.IsConfigured() {
		return services
	}
	var filtered []S
	for _, service := range services {
		if mapping.Allows(service.SourceName(), service.SourceURL(), packageID) {
			filtered = append(filtered, service)
		}
	}
	if len(filtered) == 0 {
		logging.Warn("Package %q matches no available package source mapping", packageID)
	}
	return filtered
}

// ScopeKey identifies scope index's configuration (its sources, mapping,
// and audit sources) across workspace loads, so metadata fetched for it can
// be reused while it stays the same. Credentials appear only hashed.
func (m *PackageSourceMapping) ScopeKey(index int) string {
	if m == nil || index < 0 || index >= len(m.scopes) {
		return ""
	}
	return m.scopes[index].key
}
