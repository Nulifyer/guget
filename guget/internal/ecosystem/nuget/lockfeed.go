package nuget

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	nugetconfig "github.com/nulifyer/guget/internal/ecosystem/nuget/config"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/feed"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/framework"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/lockgraph"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
	nugetversion "github.com/nulifyer/guget/internal/ecosystem/nuget/version"
)

// lockSource is where a lock file's packages come from: the project's
// HTTP sources, as package source mapping allows them, and the global
// packages folder. Answers are kept for the source's life, one write.
type lockSource struct {
	ctx      context.Context
	services []*feed.NugetService
	mapping  *nugetconfig.PackageSourceMapping
	scope    int
	folder   string
	// old is the lock file written over; nil for an estimate.
	old *lockgraph.Lockfile

	mu     sync.Mutex
	hashes map[string]*future[string]
	cache  *lockCache
}

// lockCache is what the sources answer, shared by the lock files that use
// the same sources and packages folder for a while: restore's HTTP cache
// keeps answers for 30 minutes too. A failure is asked again.
type lockCache struct {
	mu       sync.Mutex
	made     time.Time
	versions map[string]*future[[]versionAt]
	nuspecs  map[string]*future[*nuspec]
	remote   map[string]*future[remotePackage]
}

const lockCacheTTL = 10 * time.Minute

func newLockCache() *lockCache {
	return &lockCache{
		made:     time.Now(),
		versions: map[string]*future[[]versionAt]{},
		nuspecs:  map[string]*future[*nuspec]{},
		remote:   map[string]*future[remotePackage]{},
	}
}

// cached returns f unless it failed.
func cached[T any](m map[string]*future[T], key string) (*future[T], bool) {
	f, ok := m[key]
	if !ok {
		return nil, false
	}
	select {
	case <-f.done:
		if f.err != nil {
			delete(m, key)
			return nil, false
		}
	default:
	}
	return f, true
}

// lockCacheFor is the cache for these sources, the scope's sources and
// mapping, and the packages folder: keyed on their content, so a reload
// that reads the same configuration shares it. Expired caches are dropped.
func (a *Adapter) lockCacheFor(mapping *nugetconfig.PackageSourceMapping, scope int, folder string, services []*feed.NugetService) *lockCache {
	h := sha256.New()
	fmt.Fprintf(h, "%s\x01%s", mapping.ScopeKey(scope), folder)
	for _, service := range services {
		fmt.Fprintf(h, "\x01%s", service.SourceKey())
	}
	key := string(h.Sum(nil))
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.lockCaches == nil {
		a.lockCaches = map[string]*lockCache{}
	}
	c, ok := a.lockCaches[key]
	if !ok || time.Since(c.made) > lockCacheTTL {
		for k, old := range a.lockCaches {
			if time.Since(old.made) > lockCacheTTL {
				delete(a.lockCaches, k)
			}
		}
		c = newLockCache()
		a.lockCaches[key] = c
	}
	return c
}

// remotePackage is what a downloaded .nupkg tells: its content hash and
// its files.
type remotePackage struct {
	hash  string
	files []string
}

// versionAt is a version and where it is: a service, or the global
// packages folder (service nil).
type versionAt struct {
	version nugetversion.SemVer
	service *feed.NugetService
}

type future[T any] struct {
	done  chan struct{}
	value T
	err   error
	// ctx is the context run runs under: the lock write that started it.
	ctx context.Context
}

func start[T any](ctx context.Context, run func() (T, error)) *future[T] {
	f := &future[T]{done: make(chan struct{}), ctx: ctx}
	go func() {
		defer close(f.done)
		f.value, f.err = run()
	}()
	return f
}

// awaitShared waits under ctx for the future get returns from a cache other
// lock writes share. When the write that started it ended first and so
// cancelled it, it asks again under ctx.
func awaitShared[T any](ctx context.Context, get func() *future[T]) (T, error) {
	for range 3 {
		f := get()
		v, err := f.wait(ctx)
		if err == nil || ctx.Err() != nil || f.ctx == nil || f.ctx.Err() == nil {
			return v, err
		}
	}
	return get().wait(ctx)
}

func (f *future[T]) wait(ctx context.Context) (T, error) {
	select {
	case <-f.done:
		return f.value, f.err
	case <-ctx.Done():
		var zero T
		return zero, ctx.Err()
	}
}

// lockSource finds the sources restore uses for owner. why says what
// guget does not read as restore does.
func (a *Adapter) lockSource(ctx context.Context, owner *msbuild.ParsedProject, old *lockgraph.Lockfile) (*lockSource, string, error) {
	a.mu.Lock()
	workspace, sourcesErr := a.sources, a.sourcesErr
	a.mu.Unlock()
	if sourcesErr != nil {
		return nil, "", sourcesErr
	}
	scopes := workspace.Mapping.ScopesForPaths(owner.FilePath)
	if len(scopes) != 1 || scopes[0] == nugetconfig.WorkspaceScope {
		return nil, "its package sources are not known", nil
	}
	sources, _ := workspace.Mapping.ScopeSources(scopes[0])
	if len(sources) == 0 {
		return nil, "the project has no package source", nil
	}
	for _, source := range sources {
		// An estimate asks the HTTP sources and the packages folder.
		if !source.IsHTTP() && old != nil {
			return nil, "local package sources are left to restore", nil
		}
	}
	var services []*feed.NugetService
	for _, service := range a.servicesFor(workspace.Sources) {
		for _, source := range sources {
			if service.SourceName() == source.Name && service.SourceURL() == source.URL {
				services = append(services, service)
				break
			}
		}
	}
	folder, why := packagesFolder(owner.FilePath)
	if why != "" {
		return nil, why, nil
	}
	return &lockSource{
		ctx:      ctx,
		services: services,
		mapping:  workspace.Mapping,
		scope:    scopes[0],
		folder:   folder,
		old:      old,
		hashes:   map[string]*future[string]{},
		cache:    a.lockCacheFor(workspace.Mapping, scopes[0], folder, services),
	}, "", nil
}

// packagesFolder is the global packages folder restore uses for the
// project: RestorePackagesPath, else NUGET_PACKAGES, else NuGet.Config's
// globalPackagesFolder, else .nuget/packages in the home directory.
func packagesFolder(project string) (string, string) {
	parsed, err := msbuild.Evaluate(project, msbuild.Options{})
	if err != nil {
		return "", "the project could not be read"
	}
	if text, known, set := parsed.Property("RestorePackagesPath"); set {
		if !known {
			return "", "RestorePackagesPath needs MSBuild evaluation"
		}
		if text = strings.TrimSpace(text); text != "" {
			if !filepath.IsAbs(text) {
				text = filepath.Join(filepath.Dir(project), text)
			}
			return filepath.Clean(text), ""
		}
	}
	if folder := strings.TrimSpace(os.Getenv("NUGET_PACKAGES")); folder != "" {
		return filepath.Clean(folder), ""
	}
	settings, err := nugetconfig.Load(filepath.Dir(project), nugetconfig.Environment{LookupEnv: os.LookupEnv})
	if err != nil {
		return "", "its NuGet.Config could not be read"
	}
	if settings.GlobalPackagesFolder != "" {
		return settings.GlobalPackagesFolder, ""
	}
	home := os.Getenv("HOME")
	if runtime.GOOS == "windows" || home == "" {
		if profile := os.Getenv("USERPROFILE"); profile != "" {
			home = profile
		}
	}
	if home == "" {
		return "", "the global packages folder is not known"
	}
	return filepath.Join(home, ".nuget", "packages"), ""
}

// eligible are the services that may supply id.
func (s *lockSource) eligible(id string) []*feed.NugetService {
	return nugetconfig.EligibleServices(s.mapping, s.services, s.scope, id)
}

// versionsOf lists id's versions on the eligible sources.
func (s *lockSource) versionsOf(id string) *future[[]versionAt] {
	key := strings.ToLower(id)
	c := s.cache
	c.mu.Lock()
	defer c.mu.Unlock()
	if f, ok := cached(c.versions, key); ok {
		return f
	}
	f := start(s.ctx, func() ([]versionAt, error) {
		services := s.eligible(id)
		lists := make([][]string, len(services))
		errs := make([]error, len(services))
		var wg sync.WaitGroup
		for i, service := range services {
			wg.Add(1)
			go func() {
				defer wg.Done()
				lists[i], errs[i] = service.FlatVersionsContext(s.ctx, id)
			}()
		}
		wg.Wait()
		var out []versionAt
		seen := map[string]bool{}
		for i, list := range lists {
			if errs[i] != nil {
				// Restore fails when a source fails (NU1301).
				return nil, fmt.Errorf("%s: %w", services[i].SourceName(), errs[i])
			}
			for _, raw := range list {
				v := nugetversion.ParseSemVer(raw)
				if !v.IsValid() || seen[v.VersionKey()] {
					continue
				}
				seen[v.VersionKey()] = true
				out = append(out, versionAt{version: v, service: services[i]})
			}
		}
		return out, nil
	})
	c.versions[key] = f
	return f
}

// local reports whether the global packages folder holds version of id.
func (s *lockSource) local(id string, version nugetversion.SemVer) bool {
	lower := strings.ToLower(id)
	dir := filepath.Join(s.folder, lower, strings.ToLower(version.Normalized()))
	for _, name := range []string{".nupkg.metadata", lower + "." + strings.ToLower(version.Normalized()) + ".nupkg.sha512"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err == nil {
			if _, err := os.Stat(filepath.Join(dir, lower+".nuspec")); err == nil {
				return true
			}
		}
	}
	return false
}

// pick is the version restore takes for rng: the lower bound when the
// global packages folder has it, else the lowest in rng on the sources.
func (s *lockSource) pick(ctx context.Context, id string, rng nugetversion.VersionRange) (versionAt, bool, error) {
	if rng.HasMin && rng.IncludeMin && !rng.IsFloating() && s.local(id, rng.Min) {
		return versionAt{version: rng.Min}, true, nil
	}
	versions, err := awaitShared(ctx, func() *future[[]versionAt] { return s.versionsOf(id) })
	if err != nil {
		return versionAt{}, false, err
	}
	at, ok := best(versions, rng)
	return at, ok, nil
}

// nuspec is what restore reads from a package's .nuspec.
type nuspec struct {
	id      string
	version nugetversion.SemVer
	groups  []nuspecGroup
}

type nuspecGroup struct {
	framework    framework.TargetFramework
	dependencies []lockgraph.Dependency
}

func (s *lockSource) nuspecOf(id string, at versionAt) *future[*nuspec] {
	key := strings.ToLower(id) + "/" + at.version.VersionKey()
	if at.service != nil {
		key += "@" + at.service.SourceName()
	}
	c := s.cache
	c.mu.Lock()
	defer c.mu.Unlock()
	if f, ok := cached(c.nuspecs, key); ok {
		return f
	}
	f := start(s.ctx, func() (*nuspec, error) {
		lower, ver := strings.ToLower(id), strings.ToLower(at.version.Normalized())
		var body []byte
		if at.service == nil {
			data, err := os.ReadFile(filepath.Join(s.folder, lower, ver, lower+".nuspec"))
			if err != nil {
				return nil, err
			}
			body = data
		} else {
			text, ok, err := at.service.NuspecContext(s.ctx, id, at.version.Normalized())
			if err != nil {
				return nil, err
			}
			if !ok {
				return nil, fmt.Errorf("%s has no .nuspec for %s %s", at.service.SourceName(), id, at.version.Normalized())
			}
			body = []byte(text)
		}
		return parseNuspec(body)
	})
	c.nuspecs[key] = f
	return f
}

type nuspecXML struct {
	Metadata struct {
		ID           string `xml:"id"`
		Version      string `xml:"version"`
		Dependencies struct {
			Plain  []nuspecDependencyXML `xml:"dependency"`
			Groups []struct {
				TargetFramework *string               `xml:"targetFramework,attr"`
				Dependencies    []nuspecDependencyXML `xml:"dependency"`
			} `xml:"group"`
		} `xml:"dependencies"`
	} `xml:"metadata"`
}

type nuspecDependencyXML struct {
	ID      string  `xml:"id,attr"`
	Version *string `xml:"version,attr"`
}

func parseNuspec(body []byte) (*nuspec, error) {
	var doc nuspecXML
	if err := xml.Unmarshal(body, &doc); err != nil {
		return nil, unsupportedf("a .nuspec could not be read: %v", err)
	}
	out := &nuspec{id: strings.TrimSpace(doc.Metadata.ID), version: nugetversion.ParseSemVer(strings.TrimSpace(doc.Metadata.Version))}
	if out.id == "" || !out.version.IsValid() {
		return nil, unsupportedf("a .nuspec has no id or version")
	}
	deps := func(list []nuspecDependencyXML) ([]lockgraph.Dependency, error) {
		var out []lockgraph.Dependency
		seen := map[string]bool{}
		for _, d := range list {
			id := strings.TrimSpace(d.ID)
			if id == "" || seen[strings.ToLower(id)] {
				return nil, unsupportedf("a .nuspec repeats or leaves out a dependency id")
			}
			seen[strings.ToLower(id)] = true
			if d.Version == nil || strings.TrimSpace(*d.Version) == "" {
				return nil, unsupportedf("dependency %s without a version", id)
			}
			rng, ok := nugetversion.ParseVersionRange(*d.Version)
			if !ok || rng.IsFloating() {
				return nil, unsupportedf("dependency %s %s", id, *d.Version)
			}
			out = append(out, lockgraph.Dependency{Name: id, Range: rng, HasRange: true, Kind: lockgraph.KindAny})
		}
		return out, nil
	}
	ds := doc.Metadata.Dependencies
	if len(ds.Groups) > 0 && len(ds.Plain) > 0 {
		return nil, unsupportedf("a .nuspec mixes dependency groups and plain dependencies")
	}
	if len(ds.Groups) == 0 {
		list, err := deps(ds.Plain)
		if err != nil {
			return nil, err
		}
		out.groups = append(out.groups, nuspecGroup{framework: framework.ParsePackageFramework(""), dependencies: list})
		return out, nil
	}
	for _, g := range ds.Groups {
		raw := ""
		if g.TargetFramework != nil {
			raw = strings.TrimSpace(*g.TargetFramework)
		}
		tf := framework.ParsePackageFramework(raw)
		if raw != "" && tf.IsUnsupported() {
			return nil, unsupportedf("dependency group %s", raw)
		}
		list, err := deps(g.Dependencies)
		if err != nil {
			return nil, err
		}
		out.groups = append(out.groups, nuspecGroup{framework: tf, dependencies: list})
	}
	return out, nil
}

func unsupportedf(format string, args ...any) error {
	return fmt.Errorf("%w: %s", lockgraph.ErrUnsupported, fmt.Sprintf(format, args...))
}

// contentHash is the base64 SHA-512 of version's .nupkg of id: from the
// global packages folder, the old lock file, or the source.
func (s *lockSource) contentHash(ctx context.Context, id string, version nugetversion.SemVer) (string, error) {
	key := strings.ToLower(id) + "/" + version.VersionKey()
	s.mu.Lock()
	f, ok := s.hashes[key]
	if !ok {
		f = start(ctx, func() (string, error) {
			lower, ver := strings.ToLower(id), strings.ToLower(version.Normalized())
			if data, err := os.ReadFile(filepath.Join(s.folder, lower, ver, ".nupkg.metadata")); err == nil {
				var metadata struct {
					ContentHash string `json:"contentHash"`
				}
				if json.Unmarshal(data, &metadata) == nil && metadata.ContentHash != "" {
					return metadata.ContentHash, nil
				}
			}
			if hash := s.oldHash(ctx, id, version); hash != "" {
				return hash, nil
			}
			p, err := s.download(ctx, id, version)
			return p.hash, err
		})
		s.hashes[key] = f
	}
	s.mu.Unlock()
	return f.wait(ctx)
}

// download reads version's .nupkg of id from the first source that has it.
func (s *lockSource) download(ctx context.Context, id string, version nugetversion.SemVer) (remotePackage, error) {
	return awaitShared(ctx, func() *future[remotePackage] { return s.remoteOf(ctx, id, version) })
}

// remoteOf is the shared download of version's .nupkg of id, started
// under ctx when no other lock write has it.
func (s *lockSource) remoteOf(ctx context.Context, id string, version nugetversion.SemVer) *future[remotePackage] {
	key := strings.ToLower(id) + "/" + version.VersionKey()
	c := s.cache
	c.mu.Lock()
	f, ok := cached(c.remote, key)
	if !ok {
		f = start(ctx, func() (remotePackage, error) {
			versions, err := awaitShared(ctx, func() *future[[]versionAt] { return s.versionsOf(id) })
			if err != nil {
				return remotePackage{}, err
			}
			for _, at := range versions {
				if at.service != nil && at.version.Equal(version) {
					hash, files, err := at.service.PackageContext(ctx, id, version.Normalized())
					return remotePackage{hash: hash, files: files}, err
				}
			}
			return remotePackage{}, fmt.Errorf("no source has %s %s", id, version.Normalized())
		})
		c.remote[key] = f
	}
	c.mu.Unlock()
	return f
}

// files are the paths of the files of version's package of id, from the
// global packages folder or the source.
func (s *lockSource) files(ctx context.Context, id string, version nugetversion.SemVer) ([]string, error) {
	lower, ver := strings.ToLower(id), strings.ToLower(version.Normalized())
	dir := filepath.Join(s.folder, lower, ver)
	if _, err := os.Stat(filepath.Join(dir, ".nupkg.metadata")); err == nil {
		var out []string
		err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			rel, err := filepath.Rel(dir, path)
			if err == nil {
				out = append(out, filepath.ToSlash(rel))
			}
			return err
		})
		return out, err
	}
	p, err := s.download(ctx, id, version)
	return p.files, err
}

// compatible reports whether restore finds assets in a package with files
// for target, as its compatibility check does (NU1202 otherwise): a
// package without lib/ or ref/ files is compatible; one with them needs a
// folder for a compatible framework. fallback is set when only restore's
// .NET Framework fallback has one (NU1701). Other assets restore counts
// are not read: such a package is left to restore.
func compatible(target framework.TargetFramework, files []string) (ok, fallback bool, err error) {
	var folders []framework.TargetFramework
	assemblies := false
	for _, f := range files {
		parts := strings.Split(f, "/")
		top := strings.ToLower(parts[0])
		if top != "lib" && top != "ref" {
			continue
		}
		assemblies = true
		if len(parts) < 3 {
			continue
		}
		tf := framework.ParseTargetFramework(parts[1])
		if !tf.IsUnsupported() {
			folders = append(folders, tf)
		}
	}
	if !assemblies {
		return true, false, nil
	}
	pick, err := framework.Nearest(target, folders)
	if err != nil || pick >= 0 {
		return pick >= 0, false, err
	}
	pick, err = framework.NearestWithFallback(target, folders)
	return pick >= 0, pick >= 0, err
}

// oldHash is the content hash the old lock file records for version of
// id, or "".
func (s *lockSource) oldHash(_ context.Context, id string, version nugetversion.SemVer) string {
	for _, t := range s.old.Targets {
		if e := t.Entry(id); e != nil && e.ContentHash != "" && nugetversion.ParseSemVer(e.Resolved).Equal(version) {
			return e.ContentHash
		}
	}
	return ""
}

// oldHashes answers content hashes from the old lock file only, for
// checking it against the project as it is.
func (s *lockSource) oldHashes(ctx context.Context, id string, version nugetversion.SemVer) (string, error) {
	return s.oldHash(ctx, id, version), nil
}

// provider answers restore's questions for one target framework.
func (s *lockSource) provider(target framework.TargetFramework, projects map[string]*lockgraph.ProjectNode) lockgraph.Provider {
	return &lockProvider{source: s, target: target, projects: projects}
}

type lockProvider struct {
	source   *lockSource
	target   framework.TargetFramework
	projects map[string]*lockgraph.ProjectNode
	// locked, when set, is the old lock file's target: a floating range
	// takes the version it records, which was the best match when restore
	// wrote it.
	locked *lockgraph.Target
}

func (p *lockProvider) Project(name string) (*lockgraph.ProjectNode, error) {
	return p.projects[strings.ToLower(name)], nil
}

func (p *lockProvider) Package(ctx context.Context, name string, rng nugetversion.VersionRange) (*lockgraph.Package, error) {
	at, ok, err := p.lockedFloat(ctx, name, rng)
	if err == nil && !ok {
		at, ok, err = p.source.pick(ctx, name, rng)
	}
	if err != nil || !ok {
		return nil, err
	}
	spec, err := awaitShared(ctx, func() *future[*nuspec] { return p.source.nuspecOf(name, at) })
	if err != nil {
		return nil, err
	}
	if !strings.EqualFold(spec.id, name) || !spec.version.Equal(at.version) {
		return nil, unsupportedf("the .nuspec of %s %s names %s %s", name, at.version.Normalized(), spec.id, spec.version.Normalized())
	}
	candidates := make([]framework.TargetFramework, len(spec.groups))
	for i, g := range spec.groups {
		candidates[i] = g.framework
	}
	pick, err := framework.NearestWithFallback(p.target, candidates)
	if errors.Is(err, framework.ErrNearestUnsure) {
		return nil, unsupportedf("the dependency group of %s for %s is not covered", spec.id, p.target.String())
	}
	if err != nil {
		return nil, err
	}
	// Restore takes the package's identity from its .nuspec: a feed lists
	// versions in lowercase, the .nuspec keeps the case of release labels.
	out := &lockgraph.Package{ID: spec.id, Version: spec.version}
	if pick >= 0 {
		out.Dependencies = spec.groups[pick].dependencies
	}
	out.Above = rng.HasMin && !at.version.Equal(rng.Min)
	p.prefetch(out.Dependencies)
	return out, nil
}

// prefetch starts the lookups the walk asks next.
// lockedFloat is the version the old lock file records for a floating
// range, when the sources still have it and it is in the range.
func (p *lockProvider) lockedFloat(ctx context.Context, name string, rng nugetversion.VersionRange) (versionAt, bool, error) {
	if p.locked == nil || !rng.IsFloating() {
		return versionAt{}, false, nil
	}
	e := p.locked.Entry(name)
	if e == nil || e.Type == lockgraph.TypeProject {
		return versionAt{}, false, nil
	}
	v := nugetversion.ParseSemVer(e.Resolved)
	if !v.IsValid() || !rng.Satisfies(v) {
		return versionAt{}, false, nil
	}
	versions, err := awaitShared(ctx, func() *future[[]versionAt] { return p.source.versionsOf(name) })
	if err != nil {
		return versionAt{}, false, err
	}
	for _, at := range versions {
		if at.version.Equal(v) {
			return at, true, nil
		}
	}
	return versionAt{}, false, nil
}

func (p *lockProvider) prefetch(deps []lockgraph.Dependency) {
	s := p.source
	for _, d := range deps {
		go func() {
			if at, ok, err := s.pick(s.ctx, d.Name, d.Range); err == nil && ok {
				s.nuspecOf(d.Name, at)
			}
		}()
	}
}

// best is the version restore takes for rng: the lowest in it.
func best(versions []versionAt, rng nugetversion.VersionRange) (versionAt, bool) {
	list := make([]nugetversion.SemVer, len(versions))
	for i, v := range versions {
		list[i] = v.version
	}
	v, ok := rng.FindBestMatch(list)
	if !ok {
		return versionAt{}, false
	}
	for _, at := range versions {
		if at.version.Equal(v) {
			return at, true
		}
	}
	return versionAt{}, false
}
