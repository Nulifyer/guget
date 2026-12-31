package nuget

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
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

// updateConfig is UpdateVersion for a package of a packages.config: its entry
// and those of the packages the new version adds, and the project file's
// References of their assemblies, as nuget.exe update leaves them. It refuses
// a package with more than assemblies, and one that would leave a need of a
// listed package unmet once all of project.Moved is made. The packages are
// read from the project's own sources; nothing is unpacked.
// A refusal is an ecosystem.ErrReadOnly, unless a source did not answer.
func (a *Adapter) updateConfig(ctx context.Context, pending []edit.Change, project ecosystem.Project, d ecosystem.Dependency, version string) (ecosystem.Update, error) {
	update, err := a.planConfig(ctx, pending, project, d, version)
	if err != nil && ctx.Err() == nil && !errors.Is(err, ecosystem.ErrNoAnswer) {
		err = ecosystem.ReadOnly(err.Error())
	}
	return update, err
}

// planConfig is updateConfig, with its refusals not marked.
func (a *Adapter) planConfig(ctx context.Context, pending []edit.Change, project ecosystem.Project, d ecosystem.Dependency, version string) (ecosystem.Update, error) {
	disk, now, err := readOn(pending, project)
	if err != nil {
		return ecosystem.Update{}, err
	}
	s, err := a.scopeOf(project)
	if err != nil {
		return ecosystem.Update{}, err
	}
	info := s.configInfo(ctx)
	state := newConfigState(now, info)
	if state == nil {
		return ecosystem.Update{}, fmt.Errorf("%s changed; reload", now.FileName)
	}
	if err := a.configUnsupported(now); err != nil {
		return ecosystem.Update{}, err
	}
	file := filepath.Base(now.PackagesConfig.Path)
	id, to := strings.ToLower(d.Name), nugetversion.ParseSemVer(version)
	entry, listed := state.listed[id]
	if !listed {
		return ecosystem.Update{}, fmt.Errorf("%s no longer lists %s; reload", file, d.Name)
	}
	if !to.IsValid() {
		return ecosystem.Update{}, fmt.Errorf("%q is not a version", version)
	}
	from := nugetversion.ParseSemVer(entry.Version)
	if from.Equal(to) {
		return ecosystem.Update{}, fmt.Errorf("%s is already at %s in %s", d.Name, version, file)
	}
	if allowed, ok := nugetversion.ParseVersionRange(entry.AllowedVersions); ok && entry.AllowedVersions != "" && !allowed.Satisfies(to) {
		return ecosystem.Update{}, fmt.Errorf("allowedVersions %s in %s holds %s", entry.AllowedVersions, file, d.Name)
	}
	moved := &ecosystem.Moves{To: func(manifest, name string) string {
		if strings.EqualFold(name, d.Name) {
			return version
		}
		if project.Moved == nil {
			return ""
		}
		return project.Moved.To(manifest, name)
	}}
	state.mu.Lock()
	followed := state.follow(id, to, moved, true)
	state.mu.Unlock()
	for _, name := range followed.unread {
		if strings.EqualFold(name, d.Name) {
			return ecosystem.Update{}, fmt.Errorf("no source has %s %s", d.Name, version)
		}
		return ecosystem.Update{}, ecosystem.NoAnswer(fmt.Sprintf("no source supplied %s, which %s %s needs", name, d.Name, version))
	}
	if followed.err != nil {
		return ecosystem.Update{}, followed.err
	}
	for _, lack := range followed.lacks {
		return ecosystem.Update{}, fmt.Errorf("%s %s needs %s, and no version of it fits", d.Name, version, lack)
	}
	if problem := state.broken(id, followed.adds, moved); problem != "" {
		return ecosystem.Update{}, errors.New(problem)
	}
	return a.writeConfig(ctx, pending, project, disk, state, s, entry, to, followed.adds)
}

// writeConfig is planConfig's edits, of entry to to with adds.
func (a *Adapter) writeConfig(ctx context.Context, pending []edit.Change, project ecosystem.Project, disk *msbuild.ParsedProject, state *configState, s scope, entry msbuild.ConfigPackage, to nugetversion.SemVer, adds []*configVersion) (ecosystem.Update, error) {
	// The assemblies the old version brought are those for the framework the
	// project had then.
	was := framework.ParseTargetFramework(entry.TargetFramework)
	if entry.TargetFramework == "" || was.IsUnsupported() {
		was = state.target
	}
	reads := []configRead{{entry.ID, nugetversion.ParseSemVer(entry.Version), was}, {entry.ID, to, state.target}}
	for _, add := range adds {
		reads = append(reads, configRead{add.id, add.info.SemVer, state.target})
	}
	assets, err := a.configAssets(ctx, s, reads)
	if err != nil {
		return ecosystem.Update{}, err
	}
	for _, read := range slices.Concat(assets[1:], assets[:1]) {
		if read.kind != "" {
			return ecosystem.Update{}, fmt.Errorf("%s %s has %s", read.id, read.version, read.kind)
		}
	}
	var old []string
	for _, r := range assets[0].references {
		old = append(old, r.Assembly)
	}
	var references []projectedit.AssemblyReference
	var entries []projectedit.ConfigEntry
	for _, read := range assets[1:] {
		for _, r := range read.references {
			if slices.ContainsFunc(references, func(o projectedit.AssemblyReference) bool { return strings.EqualFold(o.Assembly, r.Assembly) }) {
				return ecosystem.Update{}, fmt.Errorf("%s %s has %s.dll, which another package the update writes has too", read.id, read.version, r.Assembly)
			}
			references = append(references, r)
		}
		entries = append(entries, projectedit.ConfigEntry{ID: read.id, Version: read.version, TargetFramework: configFolder(state.target), Development: read.development})
	}
	config, err := projectedit.SetConfigPackages(pending, state.project.PackagesConfig.Path, entries[0], entries[1:])
	if err != nil {
		return ecosystem.Update{}, err
	}
	changes := []edit.Change{config}
	if len(old)+len(references) > 0 {
		manifest := state.project.FilePath
		data, err := edit.ReadAfter(pending, manifest)
		if err != nil {
			return ecosystem.Update{}, err
		}
		folder, err := projectedit.PackagesFolder(data, entry.ID, state.order)
		if err != nil {
			return ecosystem.Update{}, fmt.Errorf("read %s: %w", filepath.Base(manifest), err)
		}
		if folder == "" && len(references) > 0 {
			return ecosystem.Update{}, fmt.Errorf("no HintPath in %s shows the packages folder", filepath.Base(manifest))
		}
		change, err := projectedit.SetReferences(pending, manifest, old, references, folder)
		if err != nil {
			return ecosystem.Update{}, err
		}
		if !bytes.Equal(change.Before, change.After) {
			changes = append(changes, change)
		}
	}
	return ecosystem.Update{Changes: append(changes, a.inputGuards([]*msbuild.ParsedProject{disk})...)}, nil
}

// configInfo is the metadata of packages from the project's sources, each
// read once.
func (s scope) configInfo(ctx context.Context) func(id string) *feed.PackageInfo {
	known := map[string]*feed.PackageInfo{}
	return func(id string) *feed.PackageInfo {
		info, ok := known[id]
		if !ok {
			metadata, cached := s.adapter.cachedMetadata(s.sources.Mapping, id, s.scopes)
			if !cached || metadata.Info == nil {
				metadata = s.metadata(ctx, id)
			}
			info = metadata.Info
			known[id] = info
		}
		return info
	}
}

// configReadOnly is why guget edits no package of p's packages.config, or "".
func configReadOnly(p *msbuild.ParsedProject) string {
	if p.PackagesConfig.Problem != "" {
		return "guget could not read all of " + filepath.Base(p.PackagesConfig.Path)
	}
	if _, ok := configTargetOf(p); !ok {
		return "guget edits packages.config only for one .NET Framework version"
	}
	return ""
}

// configUnsupported refuses p for another file that would have to change too.
func (a *Adapter) configUnsupported(p *msbuild.ParsedProject) error {
	a.mu.Lock()
	workspace := a.workspace
	a.mu.Unlock()
	for _, other := range workspace {
		if other.PackagesConfig != nil && !sameFile(other.FilePath, p.FilePath) && sameFile(other.PackagesConfig.Path, p.PackagesConfig.Path) {
			return fmt.Errorf("%s uses %s too", filepath.Base(other.FilePath), filepath.Base(p.PackagesConfig.Path))
		}
	}
	dir, name := filepath.Split(p.FilePath)
	for _, lock := range []string{"packages.lock.json", "packages." + strings.TrimSuffix(name, filepath.Ext(name)) + ".lock.json"} {
		if _, err := os.Stat(filepath.Join(dir, lock)); err == nil {
			return fmt.Errorf("guget does not write the %s of a packages.config", lock)
		}
	}
	return nil
}

// configRead is a package to read for target.
type configRead struct {
	name    string
	version nugetversion.SemVer
	target  framework.TargetFramework
}

// configAssetsCache are the packages read since the last Load.
type configAssetsCache struct {
	mu   sync.Mutex
	read map[string]configAssets
}

// configAssets reads the packages side by side, each from the source its
// metadata names, else from the first the project may use for it that has it.
func (a *Adapter) configAssets(ctx context.Context, s scope, reads []configRead) ([]configAssets, error) {
	out, errs := make([]configAssets, len(reads)), make([]error, len(reads))
	parallel.For(len(reads), func(i int) { out[i], errs[i] = a.readConfigPackage(ctx, s, reads[i]) })
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	for _, err := range errs {
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (a *Adapter) readConfigPackage(ctx context.Context, s scope, read configRead) (configAssets, error) {
	services := nugetconfig.EligibleServices(s.sources.Mapping, s.services, s.index, read.name)
	if metadata, ok := a.cachedMetadata(s.sources.Mapping, read.name, s.scopes); ok && metadata.Info != nil {
		if at := metadata.Info.IndexOf(read.version); at >= 0 && metadata.Info.Versions[at].Source != "" {
			services = slices.DeleteFunc(slices.Clone(services), func(service *feed.NugetService) bool {
				return service.SourceName() != metadata.Info.Versions[at].Source
			})
		}
	}
	what := read.name + " " + read.version.String()
	missing := fmt.Errorf("no source has the package %s", what)
	for _, service := range services {
		key := strings.Join([]string{service.SourceName(), service.SourceURL(), strings.ToLower(read.name), read.version.VersionKey(), read.target.String()}, "\x00")
		a.configPackages.mu.Lock()
		assets, known := a.configPackages.read[key]
		a.configPackages.mu.Unlock()
		if known {
			return assets, nil
		}
		data, err := service.PackageFileContext(ctx, read.name, read.version.Normalized())
		if feed.IsNotFound(err) {
			continue
		}
		if errors.Is(err, feed.ErrNoFlatContainer) {
			return configAssets{}, fmt.Errorf("%s: %w", service.SourceName(), err)
		}
		if err != nil {
			return configAssets{}, ecosystem.NoAnswer(fmt.Sprintf("read %s from %s: %v", what, service.SourceName(), err))
		}
		assets, err = readConfigAssets(data, read.target)
		if err != nil {
			return configAssets{}, fmt.Errorf("%s: %w", what, err)
		}
		if !strings.EqualFold(assets.id, read.name) || !nugetversion.ParseSemVer(assets.version).Equal(read.version) {
			return configAssets{}, fmt.Errorf("%s has the package %s %s for %s", service.SourceName(), assets.id, assets.version, what)
		}
		a.configPackages.mu.Lock()
		if a.configPackages.read == nil {
			a.configPackages.read = map[string]configAssets{}
		}
		a.configPackages.read[key] = assets
		a.configPackages.mu.Unlock()
		return assets, nil
	}
	return configAssets{}, missing
}

var _ ecosystem.AheadReader = (*Adapter)(nil)

// ReadAhead reads the packages of a packages.config the updates write.
func (a *Adapter) ReadAhead(ctx context.Context, project ecosystem.Project, deps []int, versions []string) {
	if !a.UsesPackagesConfig(project) {
		return
	}
	s, err := a.scopeOf(project)
	if err != nil {
		return
	}
	target, ok := configTargetOf(s.project)
	if !ok {
		return
	}
	var reads []configRead
	for i, dep := range deps {
		if dep < 0 || dep >= len(project.Dependencies) || !InPackagesConfig(project.Dependencies[dep]) {
			continue
		}
		d := project.Dependencies[dep]
		reads = append(reads, configRead{d.Name, nugetversion.ParseSemVer(versions[i]), target}, configRead{d.Name, nugetversion.ParseSemVer(d.Resolved), target})
	}
	_, _ = a.configAssets(ctx, s, reads)
}

var _ ecosystem.Raiser = (*Adapter)(nil)

// Raised are the packages change adds to a packages.config.
func (a *Adapter) Raised(change edit.Change, _ string) []ecosystem.Raise {
	base := strings.ToLower(filepath.Base(change.Path))
	if change.ReadOnly || !strings.HasPrefix(base, "packages.") || !strings.HasSuffix(base, ".config") {
		return nil
	}
	before := msbuild.ParsePackagesConfig(change.Before).Packages
	var out []ecosystem.Raise
	for _, entry := range msbuild.ParsePackagesConfig(change.After).Packages {
		if !slices.ContainsFunc(before, func(b msbuild.ConfigPackage) bool { return strings.EqualFold(b.ID, entry.ID) }) {
			out = append(out, ecosystem.Raise{Name: entry.ID, Version: entry.Version, Added: true})
		}
	}
	return out
}
