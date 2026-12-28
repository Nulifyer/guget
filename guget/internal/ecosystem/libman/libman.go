// Package libman is guget's adapter for client-side libraries in .NET web
// projects: libraries a LibMan manifest (libman.json) restores, and libraries
// copied into wwwroot/lib with no manifest, as the ASP.NET Core templates do
// for Bootstrap and jQuery.
package libman

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/fetch"
	"github.com/nulifyer/guget/internal/ecosystem/npm"
	"github.com/nulifyer/guget/internal/edit"
)

// Providers LibMan supports. jsDelivr and unpkg serve npm packages, so their
// metadata and advisories come from the npm registry.
const (
	ProviderCdnjs      = "cdnjs"
	ProviderJsDelivr   = "jsdelivr"
	ProviderUnpkg      = "unpkg"
	ProviderFileSystem = "filesystem"
	// ProviderVendored marks files copied into wwwroot/lib with no manifest.
	ProviderVendored = "vendored"
)

// CdnjsAPI is cdnjs's metadata API.
const CdnjsAPI = "https://api.cdnjs.com/"

// CdnjsCDN and JsDelivrCDN are where cdnjs and jsDelivr serve files, as
// LibMan downloads them.
const (
	CdnjsCDN    = "https://cdnjs.cloudflare.com/ajax/libs/"
	JsDelivrCDN = "https://cdn.jsdelivr.net/"
)

type Adapter struct {
	npm          *npm.Registry
	fetch        *fetch.Client
	cdnjsAPI     string
	cdnjs        *fetch.Cache[cdnjsDoc]
	jsdelivrAPI  string
	jsdelivr     *fetch.Cache[jsdelivrDoc]
	npmSearchAPI string
	unpkgURL     string
	// fileLists holds the files of one version, from any provider.
	fileLists *fetch.Cache[fileListing]
	// cdnjsCDN and jsdelivrCDN serve the files themselves.
	cdnjsCDN, jsdelivrCDN string

	mu sync.Mutex
	// confirmed holds the vendored libraries (by VersionOwner) whose name
	// npm's public registry knows as a package, so they may be audited and
	// linked. A name only a private registry knows is not confirmed.
	confirmed map[string]bool
}

type Options struct {
	// NPM answers for jsDelivr, unpkg, and vendored libraries.
	NPM *npm.Registry
	// HTTP performs cdnjs, jsDelivr, and search requests; nil uses a
	// default client.
	HTTP ecosystem.HTTPDoer
	// CdnjsAPI overrides the cdnjs API base URL, for tests.
	CdnjsAPI string
	// JsDelivrAPI overrides jsDelivr's data API base URL, for tests.
	JsDelivrAPI string
	// NPMSearchAPI overrides the npm registry searched for jsDelivr and
	// unpkg libraries, for tests.
	NPMSearchAPI string
	// UnpkgURL overrides unpkg's base URL, which lists a version's files,
	// for tests.
	UnpkgURL string
	// CdnjsCDN and JsDelivrCDN override where cdnjs and jsDelivr serve
	// files, for tests.
	CdnjsCDN, JsDelivrCDN string
}

func New(opts Options) *Adapter {
	return &Adapter{npm: opts.NPM, fetch: fetch.New(fetch.Options{HTTP: opts.HTTP}),
		cdnjsAPI: withDefault(opts.CdnjsAPI, CdnjsAPI), cdnjs: fetch.NewCache[cdnjsDoc](cdnjsTTL),
		jsdelivrAPI: withDefault(opts.JsDelivrAPI, JsDelivrAPI), jsdelivr: fetch.NewCache[jsdelivrDoc](cdnjsTTL),
		npmSearchAPI: withDefault(opts.NPMSearchAPI, NPMSearchAPI), unpkgURL: withDefault(opts.UnpkgURL, UnpkgURL),
		cdnjsCDN: withDefault(opts.CdnjsCDN, CdnjsCDN), jsdelivrCDN: withDefault(opts.JsDelivrCDN, JsDelivrCDN),
		fileLists: fetch.NewCache[fileListing](cdnjsTTL), confirmed: map[string]bool{}}
}

func withDefault(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

func (a *Adapter) ID() ecosystem.ID { return ecosystem.LibMan }

// Versioning is exact versions under node-semver ordering: libman.json pins
// every library to one version.
func (a *Adapter) Versioning() ecosystem.Versioning { return npm.ExactVersioning{} }

func (a *Adapter) Wants(name string) bool {
	if name == "libman.json" {
		return true
	}
	switch strings.ToLower(filepath.Ext(name)) {
	case ".csproj", ".fsproj", ".vbproj":
		return true // checked for wwwroot/lib
	}
	return false
}

type manifestFile struct {
	DefaultProvider    string         `json:"defaultProvider"`
	DefaultDestination string         `json:"defaultDestination"`
	Libraries          []libraryEntry `json:"libraries"`
}

// readManifest reads libman.json at path as LibMan does.
func readManifest(path string) (manifestFile, error) {
	var m manifestFile
	data, err := os.ReadFile(path)
	if err != nil {
		return m, err
	}
	return parseManifest(data)
}

func parseManifest(data []byte) (manifestFile, error) {
	var m manifestFile
	err := json.Unmarshal(stripJSONC(data), &m)
	return m, err
}

// libraryAt is the libraries entry Load read project.Dependencies[index]
// from: Load reads one library per entry, in file order. It fails when the
// file has changed since.
func libraryAt(project ecosystem.Project, index int) (manifestFile, libraryEntry, error) {
	dep := project.Dependencies[index]
	nth := 0
	for _, d := range project.Dependencies[:index] {
		if d.Kind == kindLibrary && d.VersionOwner == dep.VersionOwner {
			nth++
		}
	}
	m, err := readManifest(dep.VersionOwner)
	if err != nil {
		return m, libraryEntry{}, err
	}
	if nth < len(m.Libraries) {
		if name, version := splitLibrary(m.Libraries[nth].Library); name == dep.Name && version == dep.Spec {
			return m, m.Libraries[nth], nil
		}
	}
	return m, libraryEntry{}, fmt.Errorf("%s changed since it was read; reload and try again", dep.VersionOwner)
}

func (a *Adapter) Load(_ string, files []string) ([]ecosystem.Project, []string) {
	if a.npm != nil {
		// .npmrc may have changed since the last load.
		a.npm.ResetConfig()
	}
	var warnings []string
	byDir := map[string]*ecosystem.Project{}
	destinations := map[string][]string{} // project dir -> libman destinations
	for _, file := range files {
		if filepath.Base(file) != "libman.json" {
			continue
		}
		dir := filepath.Dir(file)
		project, dests, err := loadManifest(file)
		if err != nil {
			warnings = append(warnings, ecosystem.UnreadableWarning(file, err))
			continue
		}
		byDir[dir] = project
		destinations[dir] = dests
	}
	for _, file := range files {
		if filepath.Base(file) == "libman.json" {
			continue
		}
		dir := filepath.Dir(file)
		vendored := vendoredLibraries(dir, destinations[dir])
		if len(vendored) == 0 {
			continue
		}
		project := byDir[dir]
		if project == nil {
			project = &ecosystem.Project{Ecosystem: ecosystem.LibMan, Manifest: file, Name: filepath.Base(dir), Tool: "none"}
			byDir[dir] = project
		}
		project.Dependencies = append(project.Dependencies, vendored...)
	}
	dirs := make([]string, 0, len(byDir))
	for dir := range byDir {
		dirs = append(dirs, dir)
	}
	sort.Strings(dirs)
	projects := make([]ecosystem.Project, 0, len(dirs))
	for _, dir := range dirs {
		byDir[dir].Inputs = a.projectInputs(byDir[dir])
		projects = append(projects, *byDir[dir])
	}
	return projects, warnings
}

func loadManifest(path string) (*ecosystem.Project, []string, error) {
	m, err := readManifest(path)
	if err != nil {
		return nil, nil, err
	}
	dir := filepath.Dir(path)
	project := &ecosystem.Project{Ecosystem: ecosystem.LibMan, Manifest: path, Name: filepath.Base(dir), Tool: "libman", Dependencies: []ecosystem.Dependency{}}
	var dests []string
	for _, lib := range m.Libraries {
		provider := lib.Provider
		if provider == "" {
			provider = m.DefaultProvider
		}
		name, version := splitLibrary(lib.Library)
		// Every folder the library's files go to, so that they are not
		// taken for a vendored copy.
		for _, mp := range lib.mappings(lib.destination(m.DefaultDestination, name, version)) {
			dests = append(dests, filepath.Clean(filepath.Join(dir, filepath.FromSlash(mp.destination))))
		}
		dep := ecosystem.Dependency{
			Name: name, Kind: "library", Spec: version, EffectiveSpec: version, Resolved: version,
			VersionOwner: path, Source: provider,
		}
		switch {
		case provider == ProviderFileSystem:
			dep.Edit.Reason = "filesystem libraries have no registry versions"
		case version == "":
			dep.Edit.Reason = "the library has no version"
			if isCDN(provider) {
				// The installed files' banner says which version is
				// there; u writes it (see Adopt).
				dep.Resolved = installedBanner(dir, m, lib, name)
			}
		case provider == ProviderCdnjs || provider == ProviderJsDelivr || provider == ProviderUnpkg:
			dep.Edit.Supported = true
		default:
			dep.Edit.Reason = fmt.Sprintf("unknown provider %q", provider)
		}
		project.Dependencies = append(project.Dependencies, dep)
	}
	return project, dests, nil
}

// installedBanner is the banner version of the library in lib as installed
// below dir: read from the first of its destination folders that exists.
func installedBanner(dir string, m manifestFile, lib libraryEntry, name string) string {
	for _, mp := range lib.mappings(lib.destination(m.DefaultDestination, name, "")) {
		folder := filepath.Join(dir, filepath.FromSlash(mp.destination))
		if info, err := os.Stat(folder); err != nil || !info.IsDir() || !under(folder, dir) {
			continue
		}
		if version, _ := readBanner(folder, path.Base(name)); version != "" {
			return version
		}
	}
	return ""
}

// splitLibrary splits "name@version" at the last @, so scoped names such as
// "@microsoft/signalr@6.0.0" keep their scope.
func splitLibrary(library string) (name, version string) {
	at := strings.LastIndex(library, "@")
	if at <= 0 {
		return library, ""
	}
	return library[:at], library[at+1:]
}

// bannerVersion matches the version in a library's license banner:
// "jQuery v3.7.1", "Bootstrap  v5.3.3", "Plugin - v1.21.0", "@version v4.0.0".
var bannerVersion = regexp.MustCompile(`(?:\bv|@version\s+v?)(\d+\.\d+\.\d+(?:-[0-9A-Za-z.]+)?)\b`)

// vendoredLibraries finds libraries copied into dir/wwwroot/lib that no
// LibMan destination covers, reading each one's version from its banner.
func vendoredLibraries(dir string, libmanDests []string) []ecosystem.Dependency {
	lib := filepath.Join(dir, "wwwroot", "lib")
	entries, err := os.ReadDir(lib)
	if err != nil {
		return nil
	}
	var out []ecosystem.Dependency
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		libDir := filepath.Join(lib, entry.Name())
		if coveredBy(libDir, libmanDests) {
			continue
		}
		version, file := readBanner(libDir, entry.Name())
		dep := ecosystem.Dependency{
			Name: entry.Name(), Kind: "vendored", Role: ecosystem.RoleVendored, Resolved: version, VersionOwner: file, Source: ProviderVendored,
			Edit: ecosystem.EditSupport{Reason: "files copied into wwwroot/lib with no manifest; add the library to libman.json to manage it"},
		}
		if file == "" {
			dep.VersionOwner = libDir
		}
		out = append(out, dep)
	}
	return out
}

func coveredBy(dir string, dests []string) bool {
	for _, dest := range dests {
		if dir == dest || strings.HasPrefix(dest, dir+string(filepath.Separator)) || strings.HasPrefix(dir, dest+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

// readBanner returns the banner version of the library in libDir and the
// file it came from. It prefers dist/<name>.js, then other unminified
// JavaScript, then CSS, reading only each file's first 4 KB.
func readBanner(libDir, name string) (string, string) {
	var candidates []string
	_ = filepath.WalkDir(libDir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		switch strings.ToLower(filepath.Ext(path)) {
		case ".js", ".css":
			candidates = append(candidates, path)
		}
		return nil
	})
	rank := func(path string) int {
		base := strings.ToLower(filepath.Base(path))
		switch {
		case base == name+".js":
			return 0
		case strings.HasSuffix(base, ".js") && !strings.Contains(base, ".min."):
			return 1
		case strings.HasSuffix(base, ".js"):
			return 2
		}
		return 3
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		if ri, rj := rank(candidates[i]), rank(candidates[j]); ri != rj {
			return ri < rj
		}
		return candidates[i] < candidates[j]
	})
	for _, path := range candidates {
		f, err := os.Open(path)
		if err != nil {
			continue
		}
		head := make([]byte, 4096)
		n, _ := io.ReadFull(f, head)
		f.Close()
		head = head[:n]
		// Only the leading comment is a banner.
		if end := bytes.Index(head, []byte("*/")); end >= 0 {
			head = head[:end]
		}
		if m := bannerVersion.FindSubmatch(head); m != nil {
			return string(m[1]), path
		}
	}
	return "", ""
}

// cdnjsTTL is how long a cdnjs or jsDelivr answer is reused.
const cdnjsTTL = 15 * time.Minute

// lookupCdnjs asks cdnjs about name once however many callers ask
// concurrently. An answer is reused for cdnjsTTL; a failure is not kept, so
// the next caller asks again.
func (a *Adapter) lookupCdnjs(ctx context.Context, name string) (string, []string, error) {
	doc, err := a.cdnjsLibrary(ctx, name)
	return doc.Version, doc.Versions, err
}

// cdnjsLibrary is lookupCdnjs's whole answer, with the description Package
// shows.
func (a *Adapter) cdnjsLibrary(ctx context.Context, name string) (cdnjsDoc, error) {
	req := fetch.Request{URL: a.cdnjsAPI + "libraries/" + url.PathEscape(name) + "?fields=" + cdnjsFields}
	doc, err := fetch.Get(ctx, a.fetch, a.cdnjs, req, func(resp *fetch.Response) (cdnjsDoc, error) {
		var doc cdnjsDoc
		err := json.Unmarshal(resp.Body, &doc)
		return doc, err
	})
	if err != nil {
		if fetch.IsContext(err) {
			return cdnjsDoc{}, err
		}
		return cdnjsDoc{}, fmt.Errorf("cdnjs %s: %w", name, err)
	}
	return doc, nil
}

// namesFiles reports, for each dependency of project, whether its libraries
// entry names a file literally: an update must then check the new version
// has it.
func namesFiles(project ecosystem.Project) []bool {
	out := make([]bool, len(project.Dependencies))
	if filepath.Base(project.Manifest) != "libman.json" {
		return out // only vendored copies
	}
	m, err := readManifest(project.Manifest)
	if err != nil {
		return out
	}
	nth := 0
	for j, dep := range project.Dependencies {
		if dep.Kind != kindLibrary || dep.VersionOwner != project.Manifest {
			continue
		}
		if nth < len(m.Libraries) {
			lib := m.Libraries[nth]
			name, version := splitLibrary(lib.Library)
			out[j] = len(literalFiles(lib.mappings(lib.destination(m.DefaultDestination, name, version)))) > 0
		}
		nth++
	}
	return out
}

func (a *Adapter) Assess(ctx context.Context, projects []ecosystem.Project, emit func(project, dep int, assessment ecosystem.Assessment)) {
	ecosystem.EmitAll(a.assessAll(ctx, projects), emit)
}

// assessAll is Assess's answers for every dependency at once: result[i][j]
// describes projects[i].Dependencies[j].
func (a *Adapter) assessAll(ctx context.Context, projects []ecosystem.Project) [][]ecosystem.Assessment {
	out := make([][]ecosystem.Assessment, len(projects))
	// npmNames[i][j] is the npm package cdnjs says it publishes
	// projects[i].Dependencies[j] from.
	npmNames := make([][]string, len(projects))
	// Every dependency on the same library from the same place shares one
	// version list.
	var listMu sync.Mutex
	lists := map[string][]ecosystem.PublishedVersion{}
	sharedList := func(key string, versions []string, deprecated map[string]string) []ecosystem.PublishedVersion {
		listMu.Lock()
		defer listMu.Unlock()
		list, ok := lists[key]
		if !ok {
			list = publishedVersions(versions, deprecated, nil)
			lists[key] = list
		}
		return list
	}
	var wg sync.WaitGroup
	for i, project := range projects {
		out[i] = make([]ecosystem.Assessment, len(project.Dependencies))
		npmNames[i] = make([]string, len(project.Dependencies))
		dir := filepath.Dir(project.Manifest)
		literal := namesFiles(project)
		for j, dep := range project.Dependencies {
			out[i][j].Advisories = []ecosystem.Advisory{}
			if err := ctx.Err(); err != nil {
				out[i][j].Err = err.Error()
				continue
			}
			wg.Add(1)
			go func(result *ecosystem.Assessment, npmName *string, dep ecosystem.Dependency, literal bool) {
				defer wg.Done()
				// latest is the provider's current version: cdnjs's
				// version, or npm's latest dist-tag.
				var latest string
				if literal && dep.Edit.Supported {
					// Fetch the latest version's file list now, so that an
					// update to it checks the files libman.json names
					// without waiting on the CDN.
					defer func() {
						if latest != "" && latest != dep.Resolved {
							_, _ = a.libraryFiles(ctx, dep.Source, dep.Name, latest)
						}
					}()
				}
				switch dep.Source {
				case ProviderCdnjs:
					doc, err := a.cdnjsLibrary(ctx, dep.Name)
					if err != nil {
						result.Err = err.Error()
						return
					}
					latest = doc.Version
					result.Recommended = latest
					result.Versions = sharedList(ProviderCdnjs+"\x00"+dep.Name, doc.Versions, nil)
					*npmName = doc.npmName()
				case ProviderJsDelivr, ProviderUnpkg, ProviderVendored:
					if strings.HasPrefix(dep.Name, "gh/") && dep.Source == ProviderJsDelivr {
						// A GitHub repository's tags, from jsDelivr.
						doc, err := a.lookupJsDelivr(ctx, dep.Name)
						if err != nil {
							result.Err = err.Error()
							return
						}
						result.Versions = sharedList(ProviderJsDelivr+"\x00"+dep.Name, doc.versionList(), nil)
						for _, v := range result.Versions {
							if !v.Prerelease {
								latest = v.Version
								break
							}
						}
						return
					}
					if a.npm == nil {
						result.Err = "no npm registry configured"
						return
					}
					pkg, err := a.npm.Lookup(ctx, dir, dep.Name)
					if dep.Source == ProviderVendored {
						// Only npm's public registry vouches that a folder
						// name is a public package; a private registry
						// knowing it says the opposite.
						a.mu.Lock()
						a.confirmed[dep.VersionOwner] = err == nil && pkg.Public
						a.mu.Unlock()
						if err == nil && !pkg.Public && dep.Resolved != "" {
							result.AdvisoryErr = fmt.Sprintf("%sonly %s knows %s, so its name is not sent to a public advisory service", ecosystem.NotChecked, pkg.Registry, dep.Name)
						}
					}
					if err != nil {
						result.Err = err.Error()
						if dep.Source == ProviderVendored {
							// The folder name was a guess at a package;
							// say where it was looked for.
							result.Source = a.npm.RegistryFor(dir, dep.Name)
						}
						return
					}
					latest = pkg.Latest
					// Like libman update, u and a stop at the tag: a newer
					// release the tag passes over may be another line of the
					// package (codemirror 6.65.7 is CodeMirror 5).
					result.Recommended = latest
					result.Versions = sharedList("npm\x00"+pkg.Registry+"\x00"+dep.Name, pkg.Versions, pkg.Deprecated)
					result.Deprecated = pkg.Deprecated[dep.Resolved]
				}
			}(&out[i][j], &npmNames[i][j], dep, literal[j])
		}
	}
	wg.Wait()
	// npm advisories name npm packages. A cdnjs library is matched to the
	// npm package cdnjs publishes it from; one cdnjs takes from elsewhere,
	// and a vendored library, is matched by name, which holds for the
	// common libraries (jquery, bootstrap) but is an approximation.
	audit := map[string][]string{}
	for i, project := range projects {
		for j, dep := range project.Dependencies {
			if a.auditable(dep) {
				name := advisoryName(dep, npmNames[i][j])
				audit[name] = appendUnique(audit[name], dep.Resolved)
			}
		}
	}
	var lookup func(name, version string) []ecosystem.Advisory
	var auditErr error
	switch {
	case ctx.Err() != nil:
		auditErr = ctx.Err()
	case a.npm == nil:
	case len(audit) > 0:
		lookup, auditErr = a.npm.Audit(ctx, filepath.Dir(projects[0].Manifest), audit)
	}
	for i, project := range projects {
		for j, dep := range project.Dependencies {
			switch {
			case !a.auditable(dep):
				if out[i][j].AdvisoryErr == "" {
					out[i][j].AdvisoryErr = ecosystem.NotChecked + skipReason(dep)
				}
			case auditErr != nil:
				out[i][j].AdvisoryErr = auditErr.Error()
			case lookup == nil:
				out[i][j].AdvisoryErr = ecosystem.NotChecked + "no npm registry is configured for advisories"
			default:
				out[i][j].Advisories = lookup(advisoryName(dep, npmNames[i][j]), dep.Resolved)
			}
		}
	}
	return out
}

// skipReason says why dep's advisories are deliberately not checked.
func skipReason(dep ecosystem.Dependency) string {
	switch {
	case dep.Source == ProviderFileSystem:
		return "filesystem libraries are local files"
	case strings.HasPrefix(dep.Name, "gh/"):
		return "jsDelivr GitHub libraries have no advisory source"
	case dep.Resolved == "":
		return "the version is unknown"
	case dep.Source == ProviderVendored:
		return "npm's public registry does not know a package named " + dep.Name
	}
	return "unknown provider " + dep.Source
}

// auditable reports whether dep's name may be sent for an advisory check,
// which can reach OSV, a public service. Libraries from the public CDNs have
// public names. A vendored folder's name could be anything, so it is sent
// only once npm's public registry knows a package by that name; filesystem
// libraries are local files and never sent.
func (a *Adapter) auditable(dep ecosystem.Dependency) bool {
	if dep.Resolved == "" || strings.HasPrefix(dep.Name, "gh/") {
		return false
	}
	switch dep.Source {
	case ProviderCdnjs, ProviderJsDelivr, ProviderUnpkg:
		return true
	case ProviderVendored:
		return a.isConfirmed(dep)
	}
	return false
}

func (a *Adapter) isConfirmed(dep ecosystem.Dependency) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.confirmed[dep.VersionOwner]
}

// cdnjsNpmNames maps cdnjs library names to the npm package that advisories
// name, for the common libraries whose names differ. It answers when cdnjs
// does not name an npm package (see cdnjsDoc.npmName).
var cdnjsNpmNames = map[string]string{
	"twitter-bootstrap": "bootstrap",
	"jquery-validate":   "jquery-validation",
	"aspnet-signalr":    "@aspnet/signalr",
	"jqueryui":          "jquery-ui",
	"moment.js":         "moment",
	"lodash.js":         "lodash",
	"underscore.js":     "underscore",
	"handlebars.js":     "handlebars",
	"toastr.js":         "toastr",
	"Chart.js":          "chart.js",
	"datatables":        "datatables.net",
	"dompurify":         "dompurify",
}

// advisoryName is the npm package whose advisories apply to dep: for a
// cdnjs library, npmName, the package cdnjs's autoupdate says it publishes
// the library from, when it names one.
func advisoryName(dep ecosystem.Dependency, npmName string) string {
	if dep.Source == ProviderCdnjs {
		if npmName != "" {
			return npmName
		}
		if name, ok := cdnjsNpmNames[dep.Name]; ok {
			return name
		}
	}
	return dep.Name
}

func appendUnique(values []string, v string) []string {
	for _, existing := range values {
		if existing == v {
			return values
		}
	}
	return append(values, v)
}

// UpdateVersion rewrites "name@old" to "name@version" for
// project.Dependencies[index] in libman.json, keeping every other byte.
// Running libman restore then fetches the files. When the same library is
// declared more than once (into different destinations), the index picks
// which occurrence changes, counting in file order. It refuses a version
// that lacks a file the entry names, as libman update does (LIB018).
func (a *Adapter) UpdateVersion(ctx context.Context, project ecosystem.Project, index int, version string) (ecosystem.Update, error) {
	return a.UpdateVersionWith(ctx, nil, project, index, version)
}

var _ ecosystem.PendingUpdater = (*Adapter)(nil)

// UpdateVersionWith is UpdateVersion planned from the files as pending
// leaves them.
func (a *Adapter) UpdateVersionWith(ctx context.Context, pending []edit.Change, project ecosystem.Project, index int, version string) (ecosystem.Update, error) {
	change, err := a.editVersion(ctx, pending, project, index, version)
	if err != nil {
		return ecosystem.Update{}, err
	}
	return ecosystem.Update{Changes: []edit.Change{change}}, nil
}

// editVersion is UpdateVersion's manifest edit.
func (a *Adapter) editVersion(ctx context.Context, pending []edit.Change, project ecosystem.Project, index int, version string) (edit.Change, error) {
	if index < 0 || index >= len(project.Dependencies) {
		return edit.Change{}, fmt.Errorf("%s has no dependency %d", project.Manifest, index)
	}
	dep := project.Dependencies[index]
	if !dep.Edit.Supported {
		return edit.Change{}, errors.New(dep.Edit.Reason)
	}
	before, err := edit.ReadBefore(pending, dep.VersionOwner)
	if err != nil {
		return edit.Change{}, err
	}
	same := func(d ecosystem.Dependency) bool {
		return d.Name == dep.Name && d.Spec == dep.Spec && d.VersionOwner == dep.VersionOwner && d.Kind == dep.Kind
	}
	nth, total := 0, 0
	for i, d := range project.Dependencies {
		if same(d) {
			if i < index {
				nth++
			}
			total++
		}
	}
	start, end, err := librarySpan(dep.VersionOwner, before, dep.Name+"@"+dep.Spec, nth, total)
	if err != nil {
		return edit.Change{}, err
	}
	// libman update refuses a version that lacks a file the entry names,
	// and so does guget. The latest version's file list is usually cached
	// by Assess; any other version is asked for here, with a time limit.
	m, entry, err := libraryAt(project, index)
	if err != nil {
		return edit.Change{}, err
	}
	if err := a.checkFilesExist(ctx, m, entry, dep.Source, dep.Name, version); err != nil {
		return edit.Change{}, err
	}
	data := before
	if len(pending) > 0 {
		if data, err = edit.ReadAfter(pending, dep.VersionOwner); err != nil {
			return edit.Change{}, err
		}
		now := ""
		if now, start, end, err = pendingLibrary(dep, before, data, nth); err != nil {
			return edit.Change{}, err
		}
		takes, err := ecosystem.PendingTakes(dep.VersionOwner, dep.Name, dep.Spec, now, version)
		if err != nil {
			return edit.Change{}, err
		}
		if !takes {
			return edit.NewChange(dep.VersionOwner, before, data)
		}
	}
	after := make([]byte, 0, len(data)+len(version))
	after = append(after, data[:start]...)
	after = append(after, strconv.Quote(dep.Name+"@"+version)...)
	after = append(after, data[end:]...)
	return edit.NewChange(dep.VersionOwner, before, after)
}

// librarySpan is where the nth of total entries of library ("name@version")
// is written in the libman.json data, quotes included.
func librarySpan(path string, data []byte, library string, nth, total int) (int, int, error) {
	quoted := []byte(strconv.Quote(library))
	if bytes.Count(data, quoted) != total {
		return 0, 0, fmt.Errorf("%s: expected %d of %s", path, total, quoted)
	}
	at := 0
	for range nth {
		at += bytes.Index(data[at:], quoted) + len(quoted)
	}
	at += bytes.Index(data[at:], quoted)
	return at, at + len(quoted), nil
}

// pendingLibrary finds in data, a libman.json as edits not written yet
// leave it, the entry that is the nth of dep's name and version in before,
// the file on disk: the entries of one library keep their order whatever
// their versions. It returns the version there and where it is written.
func pendingLibrary(dep ecosystem.Dependency, before, data []byte, nth int) (version string, start, end int, err error) {
	was, err := parseManifest(before)
	if err != nil {
		return "", 0, 0, err
	}
	is, err := parseManifest(data)
	if err != nil {
		return "", 0, 0, err
	}
	versions := func(m manifestFile) (out []string) {
		for _, l := range m.Libraries {
			if name, version := splitLibrary(l.Library); name == dep.Name {
				out = append(out, version)
			}
		}
		return out
	}
	old, now := versions(was), versions(is)
	at := -1
	for i, v := range old {
		if v == dep.Spec {
			if nth == 0 {
				at = i
				break
			}
			nth--
		}
	}
	if at < 0 || len(old) != len(now) {
		return "", 0, 0, fmt.Errorf("%s: the edits not written yet add or remove %s", dep.VersionOwner, dep.Name)
	}
	version = now[at]
	earlier, total := 0, 0
	for i, v := range now {
		if v == version {
			if i < at {
				earlier++
			}
			total++
		}
	}
	start, end, err = librarySpan(dep.VersionOwner, data, dep.Name+"@"+version, earlier, total)
	return version, start, end, err
}
