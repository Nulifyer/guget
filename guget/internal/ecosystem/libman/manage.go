package libman

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/fetch"
	"github.com/nulifyer/guget/internal/edit"
)

var (
	_ ecosystem.SourceChooser = (*Adapter)(nil)
	_ ecosystem.Restorer      = (*Adapter)(nil)
)

// kindLibrary is the one kind a LibMan library has; where it comes from is
// its provider, which is the source.
const kindLibrary = "library"

// cdnProviders are the providers guget can search, list versions for, and
// add libraries from, in the order AddPlaces offers them after the default.
var cdnProviders = []string{ProviderCdnjs, ProviderJsDelivr, ProviderUnpkg}

// providerURLs are the CDNs' public addresses, for Registries.
var providerURLs = map[string]string{
	ProviderCdnjs:    "https://cdnjs.cloudflare.com/",
	ProviderJsDelivr: "https://cdn.jsdelivr.net/",
	ProviderUnpkg:    "https://unpkg.com/",
}

func isCDN(provider string) bool { return slices.Contains(cdnProviders, provider) }

// libmanPath is the libman.json beside project's manifest, which is the
// manifest itself unless the project has only vendored libraries.
func libmanPath(project ecosystem.Project) string {
	return filepath.Join(filepath.Dir(project.Manifest), "libman.json")
}

// defaults reads libman.json's defaultProvider and defaultDestination. A
// project without a readable libman.json has neither.
func defaults(project ecosystem.Project) (provider, destination string) {
	data, err := os.ReadFile(libmanPath(project))
	if err != nil {
		return "", ""
	}
	var m manifestFile
	if json.Unmarshal(stripJSONC(data), &m) != nil {
		return "", ""
	}
	return m.DefaultProvider, m.DefaultDestination
}

// addProvider is the provider guget searches and adds from when none is
// named: the project's defaultProvider, or cdnjs (the default libman init
// writes) when that is missing or is the filesystem provider.
func addProvider(project ecosystem.Project) string {
	if provider, _ := defaults(project); isCDN(provider) {
		return provider
	}
	return ProviderCdnjs
}

// providerOf is the provider that serves name in project: the provider of
// the library declaring it, npm for a vendored copy (as Assess does), or
// addProvider for a library the project does not have yet.
func providerOf(project ecosystem.Project, name string) string {
	vendored := false
	for _, dep := range project.Dependencies {
		if dep.Name != name {
			continue
		}
		if dep.Kind == "library" {
			return dep.Source
		}
		vendored = true
	}
	if vendored {
		return ProviderVendored
	}
	return addProvider(project)
}

// sourceProvider checks a source named by the caller: a CDN provider, or ""
// for def.
func sourceProvider(source, def string) (string, error) {
	switch {
	case source == "":
		return def, nil
	case source == ProviderFileSystem:
		return "", errors.New("the filesystem provider copies local paths and has no libraries to search or versions to list; add one with libman install <path> --provider filesystem")
	case !isCDN(source):
		return "", fmt.Errorf("unknown provider %q; LibMan's providers are %s", source, strings.Join(cdnProviders, ", "))
	}
	return source, nil
}

// Search is SearchSource in the default provider.
func (a *Adapter) Search(ctx context.Context, project ecosystem.Project, query string, limit int) ([]ecosystem.SearchResult, error) {
	return a.SearchSource(ctx, project, "", query, limit)
}

// SearchSource finds libraries in one provider, or in the project's default
// provider when source is empty, as Visual Studio's Add Client-Side Library
// dialog does: cdnjs's own search for cdnjs, and the npm registry's search
// for jsDelivr and unpkg, which serve npm packages. An exact name match
// comes first.
func (a *Adapter) SearchSource(ctx context.Context, project ecosystem.Project, source, query string, limit int) ([]ecosystem.SearchResult, error) {
	provider, err := sourceProvider(source, addProvider(project))
	if err != nil {
		return nil, err
	}
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, errors.New("search needs a library name or words to look for")
	}
	if limit <= 0 {
		limit = 20
	}
	var results []ecosystem.SearchResult
	if provider == ProviderCdnjs {
		results, err = a.searchCdnjs(ctx, query, limit)
	} else {
		results, err = a.searchNPM(ctx, query, limit)
	}
	if err != nil {
		return nil, err
	}
	if i := slices.IndexFunc(results, func(r ecosystem.SearchResult) bool { return strings.EqualFold(r.Name, query) }); i > 0 {
		exact := results[i]
		copy(results[1:i+1], results[:i])
		results[0] = exact
	}
	if len(results) > limit {
		results = results[:limit]
	}
	return results, nil
}

// Package is PackageSource from the provider that serves name: the one the
// project declares it with, npm for a vendored copy, or the default.
func (a *Adapter) Package(ctx context.Context, project ecosystem.Project, name string) (ecosystem.PackageInfo, error) {
	return a.PackageSource(ctx, project, "", name)
}

// PackageSource lists the versions a provider offers, as LibMan reads them:
// cdnjs's API for cdnjs, jsDelivr's data API for jsDelivr, and the npm
// registry for unpkg and for vendored copies (through the project's .npmrc,
// as Assess does). An empty source is the provider that serves name in the
// project. Filesystem libraries have no registry.
func (a *Adapter) PackageSource(ctx context.Context, project ecosystem.Project, source, name string) (ecosystem.PackageInfo, error) {
	if name == "" {
		return ecosystem.PackageInfo{}, errors.New("no library name given")
	}
	provider := providerOf(project, name)
	if source != "" {
		var err error
		if provider, err = sourceProvider(source, ""); err != nil {
			return ecosystem.PackageInfo{}, err
		}
	}
	switch provider {
	case ProviderCdnjs:
		doc, err := a.cdnjsLibrary(ctx, name)
		if err != nil {
			if fetch.IsNotFound(err) && strings.HasPrefix(name, "@") {
				// cdnjs names libraries its own way, never with a scope.
				err = fmt.Errorf("%w (cdnjs has no scoped names; jsdelivr and unpkg serve npm's)", err)
			}
			return ecosystem.PackageInfo{}, err
		}
		info := ecosystem.PackageInfo{Name: name, Description: doc.Description, Authors: nameOrString(doc.Author),
			Repository: repositoryURL(doc.Repository), Homepage: doc.Homepage, Source: a.cdnjsAPI,
			Versions: publishedVersions(doc.Versions, nil, nil), Recommended: doc.Version}
		if licenses := nameOrString(doc.License); len(licenses) > 0 {
			info.License = strings.Join(licenses, " OR ")
		}
		if info.Homepage == info.Repository {
			info.Homepage = ""
		}
		return info, nil
	case ProviderJsDelivr:
		doc, err := a.lookupJsDelivr(ctx, name)
		if err != nil {
			return ecosystem.PackageInfo{}, err
		}
		deprecated, recommended := map[string]string{}, ""
		if a.npm != nil && !strings.HasPrefix(name, "gh/") {
			// jsDelivr does not say which versions npm deprecated, nor
			// which one npm tags latest.
			if pkg, err := a.npm.Lookup(ctx, filepath.Dir(project.Manifest), name); err == nil {
				deprecated, recommended = pkg.Deprecated, pkg.Latest
			}
		}
		return ecosystem.PackageInfo{Name: name, Source: a.jsdelivrAPI, Recommended: recommended, Versions: publishedVersions(doc.versionList(), deprecated, nil)}, nil
	case ProviderUnpkg, ProviderVendored:
		if a.npm == nil {
			return ecosystem.PackageInfo{}, errors.New("no npm registry configured")
		}
		pkg, err := a.npm.Lookup(ctx, filepath.Dir(project.Manifest), name)
		if err != nil {
			return ecosystem.PackageInfo{}, err
		}
		return ecosystem.PackageInfo{Name: name, Source: pkg.Registry, Recommended: pkg.Latest, Versions: publishedVersions(pkg.Versions, pkg.Deprecated, nil)}, nil
	case ProviderFileSystem:
		return ecosystem.PackageInfo{}, fmt.Errorf("%s comes from the filesystem provider, which copies local files and has no versions to list", name)
	default:
		return ecosystem.PackageInfo{}, fmt.Errorf("%s uses the unknown provider %q", name, provider)
	}
}

// Dependencies is always empty: a LibMan library is a set of files, and
// LibMan installs nothing a library depends on.
func (a *Adapter) Dependencies(context.Context, ecosystem.Project, string, string) ([]ecosystem.DeclaredDependency, error) {
	return []ecosystem.DeclaredDependency{}, nil
}

// Graph lists the project's libraries as direct nodes with no edges:
// libman.json pins every library to one version and LibMan installs nothing
// else. Vendored copies in wwwroot/lib are installed too, so they are listed
// with the version their banner states.
func (a *Adapter) Graph(_ context.Context, project ecosystem.Project) (ecosystem.Graph, error) {
	g := ecosystem.Graph{Nodes: []ecosystem.GraphNode{}}
	seen := map[string]bool{}
	var libman, vendored bool
	for _, dep := range project.Dependencies {
		if dep.Source == ProviderVendored {
			vendored = true
		} else {
			libman = true
		}
		key := dep.Name + "@" + dep.Resolved
		if seen[key] {
			continue
		}
		seen[key] = true
		g.Nodes = append(g.Nodes, ecosystem.GraphNode{Name: dep.Name, Version: dep.Resolved, Direct: true})
	}
	switch {
	case libman && vendored:
		g.From = "libman.json and wwwroot/lib"
	case vendored:
		g.From = "wwwroot/lib"
	default:
		g.From = "libman.json"
	}
	return g, nil
}

// Registries lists the providers the project uses: the defaultProvider
// first, then each provider a library names, in file order.
func (a *Adapter) Registries(project ecosystem.Project) []ecosystem.Registry {
	defaultProvider, _ := defaults(project)
	path := libmanPath(project)
	var out []ecosystem.Registry
	seen := map[string]bool{}
	add := func(provider, scope string) {
		if provider == "" || seen[provider] {
			return
		}
		seen[provider] = true
		reg := ecosystem.Registry{Name: provider, URL: providerURLs[provider], Scope: scope, Public: isCDN(provider), ConfiguredIn: path}
		if provider == ProviderFileSystem {
			reg.URL = "file://" + filepath.ToSlash(filepath.Dir(path))
		}
		if reg.URL == "" {
			reg.URL = provider
		}
		out = append(out, reg)
	}
	add(defaultProvider, "defaultProvider: libraries that name no provider")
	for _, dep := range project.Dependencies {
		if dep.Kind == "library" {
			add(dep.Source, "libraries that set provider "+dep.Source)
		}
	}
	// Public CDNs first, the filesystem provider last.
	slices.SortStableFunc(out, func(x, y ecosystem.Registry) int {
		switch {
		case x.Public == y.Public:
			return 0
		case x.Public:
			return -1
		}
		return 1
	})
	return out
}

// AddPlaces is "library" in libman.json, the only kind of LibMan library. Where a library
// comes from is its source: see AddSources.
func (a *Adapter) AddPlaces(project ecosystem.Project) []ecosystem.AddPlace {
	return ecosystem.PlacesIn(project.Manifest, kindLibrary)
}

// AddSources are the providers a library can be added from, the one Search
// and Package use by default first. The filesystem provider is left out: it
// copies local paths, which no search finds.
func (a *Adapter) AddSources(project ecosystem.Project) []string {
	first := addProvider(project)
	out := []string{first}
	for _, p := range cdnProviders {
		if p != first {
			out = append(out, p)
		}
	}
	return out
}

// AddDependency is AddDependencySource from the default provider.
func (a *Adapter) AddDependency(ctx context.Context, pending []edit.Change, project ecosystem.Project, name, version, kind string) ([]edit.Change, error) {
	return a.AddDependencySource(ctx, pending, project, name, version, kind, "")
}

// AddDependencySource writes the libraries entry `libman install
// <name>@<version> --provider <source> --destination <dir>` writes, editing
// only the bytes that change. An empty source is the default provider, as
// for Search and Package.
//   - "provider" only when source is not the defaultProvider; with no
//     defaultProvider, source becomes it, as libman install makes it;
//   - "destination" only when there is no defaultDestination, choosing the
//     folder the project's other libraries suggest (wwwroot/lib/<name>
//     when they suggest nothing, as Visual Studio does);
//   - no "files", so every file of the library is restored.
//
// libman.json may define a library once, so a name already there is
// refused (LibMan reports LIB019 for a second definition).
func (a *Adapter) AddDependencySource(_ context.Context, pending []edit.Change, project ecosystem.Project, name, version, kind, source string) ([]edit.Change, error) {
	name, version = strings.TrimSpace(name), strings.TrimSpace(version)
	switch {
	case name == "":
		return nil, errors.New("no library name given")
	case version == "":
		return nil, fmt.Errorf("give a version for %s: libman.json pins every library to one version", name)
	case strings.HasSuffix(name, "@") || strings.Contains(strings.TrimPrefix(name, "@"), "@"):
		return nil, fmt.Errorf("give %q without a version; pass the version separately", name)
	}
	if kind != "" && kind != kindLibrary {
		hint := ""
		if isCDN(kind) || kind == ProviderFileSystem {
			hint = fmt.Sprintf("; %s is a provider, so choose it as the source", kind)
		}
		return nil, fmt.Errorf("unknown kind %q: every LibMan library is a %s%s", kind, kindLibrary, hint)
	}
	provider, err := sourceProvider(source, addProvider(project))
	if err != nil {
		return nil, err
	}
	path := libmanPath(project)
	before, err := edit.ReadBefore(pending, path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("%s has no libman.json; run libman init in that folder first", filepath.Dir(path))
	} else if err != nil {
		return nil, err
	}
	data, err := edit.ReadAfter(pending, path)
	if err != nil {
		return nil, err
	}
	doc, err := scanManifest(path, data)
	if err != nil {
		return nil, err
	}
	if existing, from, ok := doc.library(name); ok {
		disk, err := scanManifest(path, before)
		if err != nil {
			return nil, err
		}
		if _, _, ok := disk.library(name); ok {
			return nil, fmt.Errorf("%s is already in %s; LibMan allows one definition of a library", name, path)
		}
		wanted := version
		if from != provider {
			existing, wanted = existing+" from "+from, version+" from "+provider
		}
		if err := ecosystem.PendingAdded(path, name, existing, wanted); err != nil {
			return nil, err
		}
		change, err := edit.NewChange(path, before, data)
		return []edit.Change{change}, err
	}
	defaultProvider := doc.str(doc.root, "defaultProvider")
	defaultDestination := doc.str(doc.root, "defaultDestination")
	var fields [][2]string
	if defaultProvider != "" && provider != defaultProvider {
		fields = append(fields, [2]string{"provider", provider})
	}
	fields = append(fields, [2]string{"library", name + "@" + version})
	if defaultDestination == "" {
		fields = append(fields, [2]string{"destination", destinationFor(doc, filepath.Dir(path), name)})
	}
	var setDefault [][2]string
	if defaultProvider == "" {
		setDefault = append(setDefault, [2]string{"defaultProvider", provider})
	}
	after, err := doc.addLibrary(fields, setDefault)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	change, err := edit.NewChange(path, before, after)
	if err != nil {
		return nil, err
	}
	return []edit.Change{change}, nil
}

// library is the version and provider of the entry that defines name.
func (d *manifestDoc) library(name string) (version, provider string, ok bool) {
	for _, lib := range d.libs {
		defined, at := splitLibrary(d.str(lib, "library"))
		if defined != name {
			continue
		}
		if provider = d.str(lib, "provider"); provider == "" {
			provider = d.str(d.root, "defaultProvider")
		}
		return at, provider, true
	}
	return "", "", false
}

// libraryPath is the folder a library goes in below a lib folder: its name
// without the @ of a scope or the gh/ of a jsDelivr GitHub library.
func libraryPath(name string) string {
	return strings.TrimPrefix(strings.TrimPrefix(name, "gh/"), "@")
}

// destinationFor chooses where a new library goes when libman.json has no
// defaultDestination. A library whose destination ends in its own name
// ("wwwroot/lib/jquery/" for jquery) gives the pattern, trailing slash and
// separator included; otherwise it is wwwroot/lib/<name>, or lib/<name> in
// a folder without wwwroot, as Visual Studio proposes.
func destinationFor(doc *manifestDoc, dir, name string) string {
	for _, lib := range doc.libs {
		dest := doc.str(lib, "destination")
		libName, _ := splitLibrary(doc.str(lib, "library"))
		if dest == "" || libName == "" {
			continue
		}
		sep := "/"
		if strings.Contains(dest, `\`) && !strings.Contains(dest, "/") {
			sep = `\`
		}
		trimmed := strings.TrimSuffix(dest, sep)
		own := strings.ReplaceAll(libraryPath(libName), "/", sep)
		if prefix, ok := strings.CutSuffix(trimmed, own); ok && (prefix == "" || strings.HasSuffix(prefix, sep)) {
			out := prefix + strings.ReplaceAll(libraryPath(name), "/", sep)
			if trimmed != dest {
				out += sep
			}
			return out
		}
	}
	if info, err := os.Stat(filepath.Join(dir, "wwwroot")); err == nil && info.IsDir() {
		return "wwwroot/lib/" + libraryPath(name)
	}
	return "lib/" + libraryPath(name)
}

// RemoveDependency deletes the libraries entry and the library's files, as
// libman uninstall does: "libraries": [] is left when it was the last, and
// so are folders that still hold other files. The files are the ones LibMan
// would install (see installedFiles), which may need the provider's file
// list; when the provider cannot be asked, nothing is removed, as libman
// uninstall removes nothing when it cannot work them out. A vendored copy
// has no entry to remove.
func (a *Adapter) RemoveDependency(_ context.Context, pending []edit.Change, project ecosystem.Project, index int) ([]edit.Change, error) {
	if index < 0 || index >= len(project.Dependencies) {
		return nil, fmt.Errorf("%s has no dependency %d", project.Manifest, index)
	}
	dep := project.Dependencies[index]
	if dep.Kind != "library" {
		folder := filepath.Join(filepath.Dir(project.Manifest), "wwwroot", "lib", dep.Name)
		return nil, fmt.Errorf("%s is a copy of files in %s with no libman.json entry; delete its folder to remove it", dep.Name, folder)
	}
	// Load reads one dependency per libraries entry, in file order.
	nth := 0
	for _, d := range project.Dependencies[:index] {
		if d.Kind == "library" && d.VersionOwner == dep.VersionOwner {
			nth++
		}
	}
	before, err := edit.ReadBefore(pending, dep.VersionOwner)
	if err != nil {
		return nil, err
	}
	doc, err := scanManifest(dep.VersionOwner, before)
	if err != nil {
		return nil, err
	}
	want := dep.Name
	if dep.Spec != "" {
		want += "@" + dep.Spec
	}
	if nth >= len(doc.libs) || doc.str(doc.libs[nth], "library") != want {
		return nil, fmt.Errorf("%s changed since it was read; reload and try again", dep.VersionOwner)
	}
	if len(pending) > 0 {
		data, err := edit.ReadAfter(pending, dep.VersionOwner)
		if err != nil {
			return nil, err
		}
		now, err := scanManifest(dep.VersionOwner, data)
		if err != nil {
			return nil, err
		}
		was, at := doc.entriesOf(dep.Name, nth)
		is, _ := now.entriesOf(dep.Name, -1)
		i, gone, err := ecosystem.PendingAt(doc.texts(was), now.texts(is), at)
		if err != nil {
			return nil, fmt.Errorf("%s: %s: %w", dep.VersionOwner, dep.Name, err)
		}
		if gone {
			change, err := edit.NewChange(dep.VersionOwner, before, data)
			return []edit.Change{change}, err
		}
		doc, nth = now, is[i]
	}
	change, err := edit.NewChange(dep.VersionOwner, before, doc.removeLibrary(nth))
	if err != nil {
		return nil, err
	}
	changes := []edit.Change{change}
	m, entry, err := libraryAt(project, index)
	if err != nil {
		return nil, err
	}
	dir := filepath.Dir(dep.VersionOwner)
	files, err := a.installedFiles(dir, m, entry)
	if err != nil {
		return nil, err
	}
	for _, file := range files {
		if _, err := edit.ReadAfter(pending, file); errors.Is(err, os.ErrNotExist) {
			continue // another library's removal deletes it
		}
		deletion, err := edit.NewDeletion(file, dir)
		if err != nil {
			return nil, err
		}
		deletion.Of = edit.PackageFile{Name: dep.Name, Version: dep.Resolved, Project: dir}
		changes = append(changes, deletion)
	}
	return changes, nil
}

// entriesOf are the indexes of name's entries in libs, and which of them
// is nth.
func (d *manifestDoc) entriesOf(name string, nth int) (indexes []int, at int) {
	for i, lib := range d.libs {
		if i == nth {
			at = len(indexes)
		}
		if existing, _ := splitLibrary(d.str(lib, "library")); existing == name {
			indexes = append(indexes, i)
		}
	}
	return indexes, at
}

// texts are the libraries at indexes, as written.
func (d *manifestDoc) texts(indexes []int) []string {
	out := make([]string, len(indexes))
	for i, at := range indexes {
		out[i] = string(d.data[d.libs[at].open:d.libs[at].close])
	}
	return out
}

// addLibrary returns the file with a library object holding fields appended
// to the libraries array, and with the top-level members in setDefault
// inserted before libraries. It copies the layout of the libraries already
// there (indentation, line endings, spacing around colons, objects on one
// line or several), and for an empty array the layout libman writes.
func (d *manifestDoc) addLibrary(fields, setDefault [][2]string) ([]byte, error) {
	return d.addLibraryFiles(fields, nil, setDefault)
}

// addLibraryFiles is addLibrary for a library whose "files" names files,
// written after fields.
func (d *manifestDoc) addLibraryFiles(fields [][2]string, files []string, setDefault [][2]string) ([]byte, error) {
	data := d.data
	nl := newline(data)
	multiline := strings.Contains(string(data[d.root.open:d.root.close]), "\n")
	members := d.root.members
	// unit is one level of indentation: what the top-level members have.
	unit := "  "
	colon := ": "
	if len(members) > 0 {
		if ind := lineIndent(data, members[0].keyStart); ind != "" {
			unit = ind
		}
		colon = string(data[members[0].keyEnd:members[0].value.start])
	}
	if !multiline {
		unit = ""
	}
	// memberSep separates top-level members.
	memberSep := ","
	if multiline {
		memberSep = "," + nl + unit
	}
	if len(members) >= 2 {
		memberSep = string(data[members[0].value.end:members[1].keyStart])
	}

	var defaults strings.Builder
	for _, kv := range setDefault {
		defaults.WriteString(quoteJSON(kv[0]) + colon + quoteJSON(kv[1]) + memberSep)
	}
	// newArray is a libraries array holding only the new library, for a
	// libraries key at keyIndent.
	newArray := func(keyIndent string) string {
		entry := d.renderLibrary(fields, files, keyIndent, unit, colon, nl, multiline)
		if !multiline {
			return "[" + entry + "]"
		}
		return "[" + nl + keyIndent + unit + entry + nl + keyIndent + "]"
	}
	var out strings.Builder
	if d.libraries == nil {
		if len(members) == 0 {
			return nil, errors.New("libman.json has no settings; run libman init first")
		}
		last := members[len(members)-1].value.end
		out.Write(data[:last])
		out.WriteString(memberSep + defaults.String() + quoteJSON("libraries") + colon + newArray(unit))
		out.Write(data[last:])
		return []byte(out.String()), nil
	}
	libs, _ := d.root.get("libraries")
	keyIndent := lineIndent(data, libs.keyStart)
	out.Write(data[:libs.keyStart])
	out.WriteString(defaults.String())
	elems := d.libraries.elems
	if len(elems) == 0 {
		out.Write(data[libs.keyStart:d.libraries.open])
		out.WriteString(newArray(keyIndent))
		out.Write(data[d.libraries.close+1:])
		return []byte(out.String()), nil
	}
	lastEnd := elems[len(elems)-1].end
	sep := "," + string(data[d.libraries.open+1:elems[0].start])
	if len(elems) >= 2 {
		sep = string(data[elems[len(elems)-2].end:elems[len(elems)-1].start])
	}
	out.Write(data[libs.keyStart:lastEnd])
	out.WriteString(sep + d.renderLibrary(fields, files, keyIndent, unit, colon, nl, multiline))
	out.Write(data[lastEnd:])
	return []byte(out.String()), nil
}

// renderLibrary writes one library object, with files as its "files"
// array when there are any. When libraries exist, the first one with
// properties is the template; otherwise the object goes one level below
// the libraries key (at keyIndent) and its properties one per line a level
// further, as libman writes them. The array follows the object: one file a
// line, a level below its key, in an object laid out over several lines.
func (d *manifestDoc) renderLibrary(fields [][2]string, files []string, keyIndent, unit, colon, nl string, multiline bool) string {
	data := d.data
	for _, lib := range d.libs {
		if len(lib.members) == 0 {
			continue
		}
		first := lib.members[0]
		colon := string(data[first.keyEnd:first.value.start])
		open := string(data[lib.open+1 : first.keyStart])
		last := lib.members[len(lib.members)-1]
		closing := string(data[last.value.end:lib.close])
		between := "," + open
		if len(lib.members) >= 2 {
			between = string(data[first.value.end:lib.members[1].keyStart])
		}
		// A trailing comma after the last property is not copied.
		if trimmed := strings.TrimLeft(closing, " \t"); strings.HasPrefix(trimmed, ",") {
			closing = strings.TrimPrefix(strings.TrimLeft(closing, " \t"), ",")
		}
		propIndent := ""
		if strings.Contains(open, "\n") {
			propIndent = lineIndent(data, first.keyStart)
		}
		return "{" + open + joinFields(fields, files, colon, between, propIndent, unit, nl) + closing + "}"
	}
	if !multiline {
		return "{" + joinFields(fields, files, colon, ",", "", unit, nl) + "}"
	}
	ind := keyIndent + unit
	return "{" + nl + ind + unit + joinFields(fields, files, colon, ","+nl+ind+unit, ind+unit, unit, nl) + nl + ind + "}"
}

// joinFields writes fields, then files as "files" when there are any:
// over several lines when propIndent, the properties' indentation, is set,
// otherwise on one.
func joinFields(fields [][2]string, files []string, colon, between, propIndent, unit, nl string) string {
	parts := make([]string, 0, len(fields)+1)
	for _, kv := range fields {
		parts = append(parts, quoteJSON(kv[0])+colon+quoteJSON(kv[1]))
	}
	if len(files) > 0 {
		quoted := make([]string, len(files))
		for i, f := range files {
			quoted[i] = quoteJSON(f)
		}
		if propIndent == "" {
			sep := ","
			if strings.HasSuffix(colon, " ") {
				sep = ", "
			}
			parts = append(parts, quoteJSON("files")+colon+"["+strings.Join(quoted, sep)+"]")
		} else {
			inner := propIndent + unit
			parts = append(parts, quoteJSON("files")+colon+"["+nl+inner+strings.Join(quoted, ","+nl+inner)+nl+propIndent+"]")
		}
	}
	return strings.Join(parts, between)
}

// removeLibrary returns the file without the nth library, removing the
// separator before it when it is the last and the one after it otherwise.
func (d *manifestDoc) removeLibrary(nth int) []byte {
	data := d.data
	elems := d.libraries.elems
	var from, to int
	switch {
	case len(elems) == 1:
		from, to = d.libraries.open+1, d.libraries.close
	case nth == len(elems)-1:
		from, to = elems[nth-1].end, elems[nth].end
	default:
		from, to = elems[nth].start, elems[nth+1].start
	}
	out := make([]byte, 0, len(data))
	out = append(out, data[:from]...)
	return append(out, data[to:]...)
}
