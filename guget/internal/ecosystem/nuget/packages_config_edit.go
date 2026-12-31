package nuget

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	nugetconfig "github.com/nulifyer/guget/internal/ecosystem/nuget/config"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/projectedit"
	nugetversion "github.com/nulifyer/guget/internal/ecosystem/nuget/version"
	"github.com/nulifyer/guget/internal/edit"
	"github.com/nulifyer/guget/internal/parallel"
)

// withPackagesConfig is p, or for a project that can get its first package in
// a packages.config, p with an empty one that is not there yet. It is nil for
// a project of PackageReference items. A .NET Framework project that is not
// SDK-style and has no package can get either.
func withPackagesConfig(p *msbuild.ParsedProject) *msbuild.ParsedProject {
	if p.UsesPackagesConfig() {
		return p
	}
	if _, ok := configTargetOf(p); !ok || p.UsesPackageReference || p.Packages.Len() > 0 || ProjectCPMTarget(p) != "" {
		return nil
	}
	created := *p
	created.PackagesConfig = &msbuild.PackagesConfig{Path: msbuild.PackagesConfigPaths(p.FilePath)[0]}
	return &created
}

// configPlaces are the places of a package project, read as p, can get in a
// packages.config, or nil when it cannot. Where there is no file yet, a
// PackageReference is one too, and the first when NuGet.Config says so.
func configPlaces(p *msbuild.ParsedProject) []ecosystem.AddPlace {
	with := withPackagesConfig(p)
	if with == nil {
		return nil
	}
	places := []ecosystem.AddPlace{{File: with.PackagesConfig.Path, Kind: PackagesConfigKind}}
	if p.UsesPackagesConfig() {
		return places
	}
	places = append(places, ecosystem.AddPlace{File: p.FilePath, Kind: "PackageReference"})
	if settings, err := nugetconfig.Load(filepath.Dir(p.FilePath), nugetconfig.Environment{LookupEnv: os.LookupEnv}); err == nil && settings.NewPackageReference {
		slices.Reverse(places)
	}
	return places
}

// addsToConfig reports whether an add in kind to p goes in a packages.config.
func addsToConfig(p *msbuild.ParsedProject, kind string) bool {
	places := configPlaces(p)
	return len(places) > 0 && (p.UsesPackagesConfig() || strings.EqualFold(cmp.Or(kind, places[0].Kind), PackagesConfigKind))
}

// AddRefusal is why project takes no new package, or "".
func (a *Adapter) AddRefusal(project ecosystem.Project) string {
	a.mu.Lock()
	p := a.parsed[project.Manifest]
	a.mu.Unlock()
	if p == nil || !p.UsesPackagesConfig() {
		return ""
	}
	return configReadOnly(p)
}

// noteNewConfig records whether the last add planned for the project at
// manifest creates its packages.config (UsesPackagesConfig).
func (a *Adapter) noteNewConfig(manifest string, creates bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.newConfigs == nil {
		a.newConfigs = map[string]bool{}
	}
	a.newConfigs[manifest] = creates
}

// configEdit is an edit of a packages.config project under way.
type configEdit struct {
	a         *Adapter
	pending   []edit.Change
	disk, now *msbuild.ParsedProject
	scope     scope
	state     *configState
	moved     *ecosystem.Moves // what the whole update moves, nil for an add or a removal
}

// startConfig reads project as pending leaves it, and what each package its
// packages.config lists needs.
func (a *Adapter) startConfig(ctx context.Context, pending []edit.Change, project ecosystem.Project) (*configEdit, error) {
	disk, now, err := readOn(pending, project)
	if err != nil {
		return nil, err
	}
	s, err := a.scopeOf(project)
	if err != nil {
		return nil, err
	}
	if now = withPackagesConfig(now); now == nil {
		return nil, fmt.Errorf("%s changed; reload", disk.FileName)
	}
	if reason := configReadOnly(now); reason != "" {
		return nil, errors.New(reason)
	}
	if err := a.configUnsupported(now); err != nil {
		return nil, err
	}
	state := newConfigState(now, s.configInfo(ctx))
	parallel.For(len(state.order), func(i int) { s.metadata(ctx, state.order[i]) })
	return &configEdit{a: a, pending: pending, disk: disk, now: now, scope: s, state: state}, ctx.Err()
}

// addConfig plans what Visual Studio's install of name at version writes: the
// entry in packages.config, which it creates and gives an item when there is
// none, with those of the packages it needs, and in the project file and its
// folder what an update writes for a new version. It moves no listed package,
// and refuses a version that needs that.
func (a *Adapter) addConfig(ctx context.Context, pending []edit.Change, project ecosystem.Project, name, version string) (ecosystem.Update, error) {
	e, err := a.startConfig(ctx, pending, project)
	if err != nil {
		return ecosystem.Update{}, err
	}
	id, to, file := strings.ToLower(name), nugetversion.ParseSemVer(version), filepath.Base(e.now.PackagesConfig.Path)
	if !to.IsValid() || strings.ContainsAny(version, "[](),*") {
		return ecosystem.Update{}, fmt.Errorf("%s takes one version, not %s", file, version)
	}
	if entry, listed := e.state.listed[id]; listed {
		if e.disk.PackagesConfig == nil || !slices.ContainsFunc(e.disk.PackagesConfig.Packages, func(p msbuild.ConfigPackage) bool { return strings.EqualFold(p.ID, name) }) {
			if err := ecosystem.PendingAdded(e.now.PackagesConfig.Path, name, entry.Version, version); err != nil {
				return ecosystem.Update{}, err
			}
			change, err := asPending(pending, project.Manifest)
			return ecosystem.Update{Changes: []edit.Change{change}}, err
		}
		return ecosystem.Update{}, fmt.Errorf("%s already lists %s", file, name)
	}
	moved := &ecosystem.Moves{To: func(string, string) string { return "" }}
	adds, err := e.brings(name, to, moved)
	if err != nil {
		return ecosystem.Update{}, err
	}
	e.state.mu.Lock()
	own := e.state.version(id, to)
	e.state.mu.Unlock()
	if problem := e.state.broken(id, append([]*configVersion{own}, adds...), moved); problem != "" {
		return ecosystem.Update{}, errors.New(problem)
	}
	return e.write(ctx, nil, e.reads(own.id, to, adds))
}

// removeConfig plans what Visual Studio's uninstall of the package d writes:
// what an update takes out of the old version. As there, a package that
// another listed one needs is refused, and the packages only d needed stay.
func (a *Adapter) removeConfig(ctx context.Context, pending []edit.Change, project ecosystem.Project, d ecosystem.Dependency) (ecosystem.Update, error) {
	e, err := a.startConfig(ctx, pending, project)
	if err != nil {
		return ecosystem.Update{}, err
	}
	entry, listed := e.state.listed[strings.ToLower(d.Name)]
	if !listed {
		if e.disk.PackagesConfig == nil || !slices.ContainsFunc(e.disk.PackagesConfig.Packages, func(p msbuild.ConfigPackage) bool { return strings.EqualFold(p.ID, d.Name) }) {
			return ecosystem.Update{}, fmt.Errorf("%s no longer lists %s; reload", filepath.Base(e.now.PackagesConfig.Path), d.Name)
		}
		change, err := asPending(pending, project.Manifest)
		return ecosystem.Update{Changes: []edit.Change{change}}, err
	}
	by, unknown := e.state.neededBy(d.Name)
	if by != "" {
		return ecosystem.Update{}, errors.New(by)
	}
	if unknown != "" {
		return ecosystem.Update{}, ecosystem.NoAnswer(fmt.Sprintf("guget cannot tell whether %s needs %s", unknown, d.Name))
	}
	return e.write(ctx, &entry, nil)
}

// neededBy says which listed package needs the package name, "B.Lib 1.0.0
// needs A.Lib >=1.0.0", or "". unknown is one of which that is not known.
func (s *configState) neededBy(name string) (by, unknown string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, other := range s.order {
		if strings.EqualFold(other, name) {
			continue
		}
		at, _ := s.at(other, nil)
		v := s.version(other, at)
		if v == nil || v.err != nil {
			unknown = s.listed[other].ID + " " + at.String()
			continue
		}
		for _, need := range v.needs {
			if strings.EqualFold(need.id, name) {
				return fmt.Sprintf("%s %s needs %s", v.id, at, need), ""
			}
		}
	}
	return "", unknown
}

// brings are the packages name at to adds to the file once moved is made. It
// refuses a version that needs what no version gives.
func (e *configEdit) brings(name string, to nugetversion.SemVer, moved *ecosystem.Moves) ([]*configVersion, error) {
	id := strings.ToLower(name)
	e.state.mu.Lock()
	followed := e.state.follow(id, to, moved, true)
	e.state.mu.Unlock()
	for other, unread := range followed.unread {
		if other == id {
			return nil, fmt.Errorf("no source has %s %s", name, to)
		}
		return nil, ecosystem.NoAnswer(fmt.Sprintf("no source supplied %s, which %s %s needs", unread, name, to))
	}
	if followed.err != nil {
		return nil, followed.err
	}
	for _, lack := range followed.lacks {
		what := ""
		if !strings.EqualFold(lack.by.id, name) {
			what = fmt.Sprintf("%s %s: ", name, to)
		}
		return nil, fmt.Errorf("%s%s %s needs %s, and no version of it fits", what, lack.by.id, lack.by.info.SemVer, lack.need)
	}
	return followed.adds, nil
}

// reads are the packages to read to write id at to with adds.
func (e *configEdit) reads(id string, to nugetversion.SemVer, adds []*configVersion) []configRead {
	reads := []configRead{{id, to, e.state.target}}
	for _, add := range adds {
		reads = append(reads, configRead{add.id, add.info.SemVer, e.state.target})
	}
	return reads
}

// MissingPackages reports whether the packages folder lacks a package that
// project's packages.config lists once changes are written. A folder is that of
// a package when NuGet takes its version for the same (1.0.0, 1.0.0.0). So is
// one without a version that a HintPath names. It only looks for folders, and
// a packages folder guget cannot tell lacks nothing.
func (a *Adapter) MissingPackages(project ecosystem.Project, changes []edit.Change) bool {
	a.mu.Lock()
	p := a.parsed[project.Manifest]
	a.mu.Unlock()
	path := msbuild.PackagesConfigPaths(project.Manifest)[0] // an add's new one
	if p != nil && p.PackagesConfig != nil {
		path = p.PackagesConfig.Path
	}
	data, err := edit.ReadAfter(changes, path)
	if err != nil {
		return false // the last package took it along
	}
	listed := msbuild.ParsePackagesConfig(data).Packages
	if data, err = edit.ReadAfter(changes, project.Manifest); err != nil || len(listed) == 0 {
		return false
	}
	ids := make([]string, len(listed))
	for i, entry := range listed {
		ids[i] = entry.ID
	}
	folder, err := projectedit.PackagesFolder(data, ids[0], ids[1:])
	if err == nil && (folder == "" || strings.ContainsAny(folder, "$%@")) {
		folder, err = packagesFolderOf(project.Manifest)
	}
	if err != nil {
		return false
	}
	folder = filepath.FromSlash(strings.ReplaceAll(folder, `\`, "/"))
	if !filepath.IsAbs(folder) {
		folder = filepath.Join(filepath.Dir(project.Manifest), folder)
	}
	entries, err := os.ReadDir(folder)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return false
	}
	there := make(map[string]bool, len(entries))
	for _, entry := range entries {
		there[strings.ToLower(entry.Name())] = true
	}
	references, _ := projectedit.ReferencedFiles(data)
	return slices.ContainsFunc(listed, func(entry msbuild.ConfigPackage) bool {
		return !there[strings.ToLower(entry.ID+"."+folderVersion(entry.Version))] &&
			!slices.ContainsFunc(entries, func(f os.DirEntry) bool { return isFolderOf(f.Name(), entry) }) &&
			!slices.ContainsFunc(references, func(r projectedit.ReferencedFile) bool { return hintedFolder(project.Manifest, r.Path, entry) })
	})
}

// isFolderOf reports whether name is <id>.<version> of entry, as NuGet
// compares the two.
func isFolderOf(name string, entry msbuild.ConfigPackage) bool {
	n := len(entry.ID)
	return len(name) > n && name[n] == '.' && strings.EqualFold(name[:n], entry.ID) &&
		nugetversion.ParseSemVer(name[n+1:]).Equal(nugetversion.ParseSemVer(entry.Version))
}

// hintedFolder reports whether hint, a HintPath of the project at manifest,
// leads through a folder of entry's that is there, wherever it is: one of its
// version, or one named by the ID alone.
func hintedFolder(manifest, hint string, entry msbuild.ConfigPackage) bool {
	parts := strings.Split(hint, "/")
	for i, part := range parts {
		if !strings.EqualFold(part, entry.ID) && !isFolderOf(part, entry) {
			continue
		}
		folder := filepath.FromSlash(strings.Join(parts[:i+1], "/"))
		if !filepath.IsAbs(folder) {
			folder = filepath.Join(filepath.Dir(manifest), folder)
		}
		if info, err := os.Stat(folder); err == nil && info.IsDir() {
			return true
		}
	}
	return false
}

// packagesFolderOf is the packages folder of the project at manifest that no
// HintPath shows, as a HintPath writes it: "..\packages\". It is the
// repositoryPath of NuGet.Config, else the folder packages beside the solution
// that lists the project (PackagesFolderPathUtility), which guget looks for in
// the folders above it.
func packagesFolderOf(manifest string) (string, error) {
	project := filepath.Base(manifest)
	env := nugetconfig.Environment{LookupEnv: os.LookupEnv}
	var folders []string
	for dir := filepath.Dir(manifest); ; dir = filepath.Dir(dir) {
		if listedIn(dir, manifest) {
			settings, err := nugetconfig.Load(dir, env)
			if err != nil {
				return "", fmt.Errorf("the NuGet.Config of %s could not be read", project)
			}
			folder := settings.RepositoryPath
			if folder == "" {
				folder = filepath.Join(dir, "packages")
			}
			if !slices.Contains(folders, folder) {
				folders = append(folders, folder)
			}
		}
		if filepath.Dir(dir) == dir {
			break
		}
	}
	if len(folders) == 0 {
		settings, err := nugetconfig.Load(filepath.Dir(manifest), env)
		if err != nil {
			return "", fmt.Errorf("the NuGet.Config of %s could not be read", project)
		}
		if settings.RepositoryPath != "" {
			folders = append(folders, settings.RepositoryPath)
		}
	}
	switch len(folders) {
	case 0:
		return "", fmt.Errorf("no HintPath, repositoryPath or solution shows the packages folder of %s", project)
	case 1:
	default:
		return "", fmt.Errorf("solutions with different packages folders list %s", project)
	}
	folder, err := filepath.Rel(filepath.Dir(manifest), folders[0])
	if err != nil || strings.ContainsAny(folder, `%$@;*?'"<>&`) {
		return "", fmt.Errorf("guget cannot write the packages folder %s in %s", folders[0], project)
	}
	return strings.ReplaceAll(filepath.ToSlash(folder), "/", `\`) + `\`, nil
}

// listedIn reports whether a solution in dir lists the project at manifest.
func listedIn(dir, manifest string) bool {
	entries, _ := os.ReadDir(dir)
	for _, entry := range entries {
		if ext := strings.ToLower(filepath.Ext(entry.Name())); entry.IsDir() || ext != ".sln" && ext != ".slnx" {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		if slices.ContainsFunc(msbuild.SolutionProjects(path, data), func(project string) bool {
			return !strings.Contains(project, ":") && sameFile(filepath.Join(dir, filepath.FromSlash(project)), manifest)
		}) {
			return true
		}
	}
	return false
}

// itemOf is the change of the packages.config itself to the project file: an
// item for one the edit creates, and none for one it deletes.
func itemOf(pending []edit.Change, manifest string, config edit.Change) (edit.Change, error) {
	name := filepath.Base(config.Path)
	var removed []string
	var added []projectedit.AddedFile
	if config.Delete {
		removed = []string{name}
	} else {
		added = []projectedit.AddedFile{{Path: name}}
	}
	return projectedit.SetFiles(pending, manifest, removed, added, func(string) projectedit.ItemType { return projectedit.ItemType{Kind: "None"} })
}
