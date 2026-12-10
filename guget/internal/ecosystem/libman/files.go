package libman

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem/fetch"
)

// The files a library installs, worked out as LibMan 3.0 works them out
// (BaseProvider.GenerateGoalState in Microsoft.Web.LibraryManager): its
// "files" into its destination, each "fileMappings" entry into that entry's
// destination, or every file into its destination when it has neither.

// UnpkgURL is unpkg's base URL, which lists a version's files.
const UnpkgURL = "https://unpkg.com/"

// libraryEntry is one entry of libman.json's libraries.
type libraryEntry struct {
	Library      string        `json:"library"`
	Provider     string        `json:"provider"`
	Destination  string        `json:"destination"`
	Files        []string      `json:"files"`
	FileMappings []fileMapping `json:"fileMappings"`
}

// fileMapping is one "fileMappings" entry (LibMan 3.0.67 and later): the
// files below root, or every file below it, copied into destination.
type fileMapping struct {
	Root        string   `json:"root"`
	Destination *string  `json:"destination"`
	Files       []string `json:"files"`
}

// mapping is a fileMapping with its destination worked out.
type mapping struct {
	root, destination string
	files             []string
}

// expandDestination is LibMan's PathTemplateUtility.ExpandPathTemplate,
// which it applies to defaultDestination only: [Name] is the library name
// after its last slash ("signalr" for "@microsoft/signalr") and [Version] is
// its version.
func expandDestination(template, name, version string) string {
	if !strings.Contains(template, "[") {
		return template
	}
	if cut := strings.LastIndexAny(name, `/\`); cut >= 0 {
		name = name[cut+1:]
	}
	return strings.ReplaceAll(strings.ReplaceAll(template, "[Name]", name), "[Version]", version)
}

// destination is where lib goes: its own destination, as written, or
// defaultDestination with its templates expanded.
func (lib libraryEntry) destination(defaultDestination, name, version string) string {
	if lib.Destination != "" {
		return lib.Destination
	}
	return expandDestination(defaultDestination, name, version)
}

// mappings lists where lib's files go, as GenerateGoalState does: each
// fileMappings entry (inheriting dest when it names no destination), then
// "files" into dest, or every file into dest when there is neither. A
// mapping with no destination is left out; LibMan reports it as an error.
func (lib libraryEntry) mappings(dest string) []mapping {
	var out []mapping
	add := func(root string, destination *string, files []string) {
		d := dest
		if destination != nil {
			d = *destination
		}
		if d != "" {
			out = append(out, mapping{root: root, destination: d, files: files})
		}
	}
	for _, m := range lib.FileMappings {
		add(m.Root, m.Destination, m.Files)
	}
	switch {
	case len(lib.Files) > 0:
		add("", nil, lib.Files)
	case len(lib.FileMappings) == 0:
		add("", nil, nil)
	}
	return out
}

// filters are the patterns m selects files with, each below its root:
// "**" when it names no files.
func (m mapping) filters() []string {
	files := m.files
	if len(files) == 0 {
		files = []string{"**"}
	}
	if m.root == "" {
		return files
	}
	out := make([]string, len(files))
	for i, f := range files {
		out[i] = m.root + "/" + f
	}
	return out
}

// isGlob is LibMan's test for a pattern: one with *, ? or [. Anything else,
// braces included, names a file literally.
func isGlob(pattern string) bool { return strings.ContainsAny(pattern, "*?[") }

// expandFiles is LibMan's FileGlobbingUtility.ExpandFileGlobs: a literal
// file is taken as written whether or not the library has it, a glob adds
// the library files it matches (none is not an error), and a "!" pattern
// drops the files already chosen that match the rest of it.
func expandFiles(filters, libraryFiles []string) []string {
	var out []string
	has := map[string]bool{}
	for _, f := range filters {
		switch {
		case strings.HasPrefix(f, "!"):
			out = slices.DeleteFunc(out, func(file string) bool {
				if matchGlob(f[1:], file) {
					delete(has, file)
					return true
				}
				return false
			})
		case isGlob(f):
			for _, file := range libraryFiles {
				if !has[file] && matchGlob(f, file) {
					has[file] = true
					out = append(out, file)
				}
			}
		case !has[f]:
			has[f] = true
			out = append(out, f)
		}
	}
	return out
}

// matchGlob matches a path against a pattern as the minimatch port LibMan
// uses does with its default options: "/" separates segments, "**" spans
// any number of them, *, ? and [...] match within one, {a,b} alternates,
// and a segment starting with "." is matched only by a pattern segment that
// starts with "." too.
func matchGlob(pattern, file string) bool {
	names := strings.Split(file, "/")
	for _, p := range braceExpand(pattern) {
		if matchSegments(strings.Split(p, "/"), names) {
			return true
		}
	}
	return false
}

func matchSegments(patterns, names []string) bool {
	if len(patterns) == 0 {
		return len(names) == 0
	}
	if patterns[0] == "**" {
		for i := 0; i <= len(names); i++ {
			if matchSegments(patterns[1:], names[i:]) {
				return true
			}
			if i < len(names) && strings.HasPrefix(names[i], ".") {
				return false
			}
		}
		return false
	}
	if len(names) == 0 || !matchSegment(patterns[0], names[0]) {
		return false
	}
	return matchSegments(patterns[1:], names[1:])
}

func matchSegment(pattern, name string) bool {
	if strings.HasPrefix(name, ".") && !strings.HasPrefix(pattern, ".") {
		return false
	}
	ok, err := path.Match(strings.ReplaceAll(pattern, "[!", "[^"), name)
	return err == nil && ok
}

// braceExpand expands the first {a,b} group of pattern, recursively.
func braceExpand(pattern string) []string {
	open := strings.IndexByte(pattern, '{')
	if open < 0 {
		return []string{pattern}
	}
	depth, start := 0, open+1
	var parts []string
	for i := open; i < len(pattern); i++ {
		switch pattern[i] {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				parts = append(parts, pattern[start:i])
				if len(parts) < 2 {
					return []string{pattern} // "{a}" is not a group
				}
				var out []string
				for _, part := range parts {
					out = append(out, braceExpand(pattern[:open]+part+pattern[i+1:])...)
				}
				return out
			}
		case ',':
			if depth == 1 {
				parts = append(parts, pattern[start:i])
				start = i + 1
			}
		}
	}
	return []string{pattern}
}

// fileListTimeout bounds asking a provider for a version's files from
// UpdateVersion and RemoveDependency, which take no context: a CDN that does
// not answer refuses the edit rather than holding it up.
const fileListTimeout = 15 * time.Second

// fileListing is a provider's list of one version's files, without the
// leading slash, as LibMan's catalogs give them, and the hashes it
// publishes of them in Subresource Integrity form ("sha256-<base64>"):
// jsDelivr's and unpkg's for every file, cdnjs's for its scripts and
// styles. A file jsDelivr minifies on request has none.
type fileListing struct {
	files  []string
	hashes map[string]string
}

// libraryFiles lists the files of name@version as provider serves them,
// with the URLs LibMan uses: cdnjs's API ("files"), jsDelivr's flat listing
// with the minified files it makes on request, and unpkg's ?meta listing.
// Answers are cached like the version lists.
func (a *Adapter) libraryFiles(ctx context.Context, provider, name, version string) ([]string, error) {
	listing, err := a.libraryListing(ctx, provider, name, version)
	return listing.files, err
}

// libraryListing is libraryFiles with the hashes the provider publishes.
func (a *Adapter) libraryListing(ctx context.Context, provider, name, version string) (fileListing, error) {
	var req fetch.Request
	switch provider {
	case ProviderCdnjs:
		req.URL = a.cdnjsAPI + "libraries/" + url.PathEscape(name) + "/" + url.PathEscape(version) + "?fields=files,sri"
	case ProviderJsDelivr:
		kind, repo := "npm", name
		if r, ok := strings.CutPrefix(name, "gh/"); ok {
			kind, repo = "gh", r
		}
		req.URL = a.jsdelivrAPI + "v1/package/" + kind + "/" + escapeName(repo) + "@" + url.PathEscape(version) + "/flat"
	case ProviderUnpkg:
		req.URL = a.unpkgURL + escapeName(name) + "@" + url.PathEscape(version) + "/?meta"
	default:
		return fileListing{}, fmt.Errorf("unknown provider %q", provider)
	}
	listing, err := fetch.Get(ctx, a.fetch, a.fileLists, req, func(resp *fetch.Response) (fileListing, error) {
		return parseFileList(provider, resp.Body)
	})
	if err != nil && !fetch.IsContext(err) {
		return fileListing{}, fmt.Errorf("%s %s@%s: %w", provider, name, version, err)
	}
	return listing, err
}

// fileURL is where provider serves file of name@version, as LibMan
// downloads it.
func (a *Adapter) fileURL(provider, name, version, file string) string {
	switch provider {
	case ProviderCdnjs:
		return a.cdnjsCDN + url.PathEscape(name) + "/" + url.PathEscape(version) + "/" + escapeName(file)
	case ProviderJsDelivr:
		kind, repo := "npm/", name
		if r, ok := strings.CutPrefix(name, "gh/"); ok {
			kind, repo = "gh/", r
		}
		return a.jsdelivrCDN + kind + escapeName(repo) + "@" + url.PathEscape(version) + "/" + escapeName(file)
	default: // unpkg
		return a.unpkgURL + escapeName(name) + "@" + url.PathEscape(version) + "/" + escapeName(file)
	}
}

// parseFileList reads a provider's list of a version's files, without the
// leading slash, as LibMan's catalogs do, and the hashes it gives.
func parseFileList(provider string, body []byte) (fileListing, error) {
	out := fileListing{hashes: map[string]string{}}
	switch provider {
	case ProviderCdnjs:
		var doc struct {
			Files []string          `json:"files"`
			SRI   map[string]string `json:"sri"`
		}
		if err := json.Unmarshal(body, &doc); err != nil {
			return out, err
		}
		if doc.Files == nil {
			return out, errors.New("cdnjs listed no files")
		}
		out.files = doc.Files
		for file, sri := range doc.SRI {
			out.hashes[file] = sri
		}
		return out, nil
	case ProviderJsDelivr:
		var doc struct {
			Files []struct {
				Name string `json:"name"`
				Hash string `json:"hash"`
			} `json:"files"`
		}
		if err := json.Unmarshal(body, &doc); err != nil {
			return out, err
		}
		seen := map[string]bool{}
		add := func(f string) {
			if !seen[f] {
				seen[f] = true
				out.files = append(out.files, f)
			}
		}
		for _, f := range doc.Files {
			name := strings.TrimLeft(f.Name, "/")
			if name == "" {
				continue
			}
			add(name)
			if f.Hash != "" {
				out.hashes[name] = "sha256-" + f.Hash
			}
			// jsDelivr minifies a .js or .css file on request, so LibMan
			// lists the .min file too (JsDelivrCatalog.GetFiles).
			lower := strings.ToLower(name)
			switch {
			case strings.HasSuffix(lower, ".js") && !strings.HasSuffix(lower, ".min.js"):
				add(name[:len(name)-3] + ".min.js")
			case strings.HasSuffix(lower, ".css") && !strings.HasSuffix(lower, ".min.css"):
				add(name[:len(name)-4] + ".min.css")
			}
		}
		return out, nil
	default: // unpkg
		type entry struct {
			Path      string  `json:"path"`
			Type      string  `json:"type"`
			Integrity string  `json:"integrity"`
			Files     []entry `json:"files"`
		}
		var doc entry
		if err := json.Unmarshal(body, &doc); err != nil {
			return out, err
		}
		// The listing is flat; older unpkg nested directories, which are
		// read too.
		var walk func(entries []entry)
		walk = func(entries []entry) {
			for _, e := range entries {
				if e.Type == "directory" || len(e.Files) > 0 {
					walk(e.Files)
					continue
				}
				if p := strings.TrimPrefix(e.Path, "/"); p != "" {
					out.files = append(out.files, p)
					if e.Integrity != "" {
						out.hashes[p] = e.Integrity
					}
				}
			}
		}
		walk(doc.Files)
		return out, nil
	}
}

// literalFiles are the files mappings name literally, below their roots.
func literalFiles(mappings []mapping) []string {
	var out []string
	for _, m := range mappings {
		for _, f := range m.filters() {
			if !strings.HasPrefix(f, "!") && !isGlob(f) && !slices.Contains(out, f) {
				out = append(out, f)
			}
		}
	}
	return out
}

// missingFiles are the files mappings name that libraryFiles does not
// have, which LibMan refuses with LIB018. Globs that match nothing are not
// missing.
func missingFiles(mappings []mapping, libraryFiles []string) []string {
	have := make(map[string]bool, len(libraryFiles))
	for _, f := range libraryFiles {
		have[f] = true
	}
	var out []string
	for _, m := range mappings {
		for _, f := range expandFiles(m.filters(), libraryFiles) {
			if !have[f] && !slices.Contains(out, f) {
				out = append(out, f)
			}
		}
	}
	return out
}

// checkFilesExist refuses moving the library in entry to version when
// version lacks a file libman.json names literally, as LibMan's LIB018 does
// (BaseProvider.GenerateGoalState). A library naming no file literally takes
// every file or globs, which cannot be missing, so no provider is asked.
func (a *Adapter) checkFilesExist(ctx context.Context, m manifestFile, entry libraryEntry, provider, name, version string) error {
	dest := entry.destination(m.DefaultDestination, name, version)
	mappings := entry.mappings(dest)
	if len(literalFiles(mappings)) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, fileListTimeout)
	defer cancel()
	files, err := a.libraryFiles(ctx, provider, name, version)
	if err != nil {
		return fmt.Errorf("couldn't check that %s %s has the files libman.json names: %w", name, version, err)
	}
	missing := missingFiles(mappings, files)
	if len(missing) == 0 {
		return nil
	}
	return fmt.Errorf("%s %s does not have %s, which libman.json names (LibMan refuses it with LIB018); its files include %s",
		name, version, strings.Join(missing, ", "), validFiles(files, missing))
}

// maxValidFiles bounds the files a LIB018 refusal lists; a library can have
// hundreds.
const maxValidFiles = 20

// validFiles lists files for a refusal: those with the base name of a
// missing file first (a file that moved), then the rest in order.
func validFiles(files, missing []string) string {
	bases := map[string]bool{}
	for _, f := range missing {
		bases[path.Base(f)] = true
	}
	sorted := slices.Clone(files)
	sort.SliceStable(sorted, func(i, j int) bool {
		bi, bj := bases[path.Base(sorted[i])], bases[path.Base(sorted[j])]
		if bi != bj {
			return bi
		}
		return sorted[i] < sorted[j]
	})
	if len(sorted) == 0 {
		return "nothing"
	}
	if len(sorted) > maxValidFiles {
		return fmt.Sprintf("%s and %d more", strings.Join(sorted[:maxValidFiles], ", "), len(sorted)-maxValidFiles)
	}
	return strings.Join(sorted, ", ")
}

// installedFiles are the files of the library in entry that are on disk in
// dir, the folder holding libman.json: the files libman uninstall deletes.
// They are worked out from the library's file list, which a CDN provider is
// asked for only when a mapping takes every file or uses a glob, and only
// when one of the library's destination folders exists.
func (a *Adapter) installedFiles(dir string, m manifestFile, entry libraryEntry) ([]string, error) {
	name, version := splitLibrary(entry.Library)
	provider := entry.Provider
	if provider == "" {
		provider = m.DefaultProvider
	}
	mappings := entry.mappings(entry.destination(m.DefaultDestination, name, version))
	present, globs := false, false
	for _, mp := range mappings {
		if info, err := os.Stat(filepath.Join(dir, filepath.FromSlash(mp.destination))); err == nil && info.IsDir() {
			present = true
		}
		for _, f := range mp.filters() {
			globs = globs || isGlob(f)
		}
	}
	if !present {
		return nil, nil
	}
	var files []string
	singleFile := false
	switch {
	case provider == ProviderFileSystem:
		files, singleFile = filesystemFiles(dir, name)
	case globs:
		ctx, cancel := context.WithTimeout(context.Background(), fileListTimeout)
		defer cancel()
		var err error
		if files, err = a.libraryFiles(ctx, provider, name, version); err != nil {
			return nil, fmt.Errorf("couldn't list the files of %s %s to delete them, as libman uninstall does: %w", name, version, err)
		}
	}
	var out []string
	seen := map[string]bool{}
	for _, mp := range mappings {
		expanded := expandFiles(mp.filters(), files)
		for _, f := range expanded {
			rel := f
			switch {
			case singleFile && len(expanded) == 1:
				// FileSystemProvider.GetFileMappings: one file, which the
				// one filter may rename.
			case mp.root != "":
				rel = strings.TrimPrefix(f, mp.root+"/")
			}
			target := filepath.Join(dir, filepath.FromSlash(mp.destination), filepath.FromSlash(rel))
			if !under(target, dir) || seen[target] {
				continue
			}
			seen[target] = true
			if info, err := os.Lstat(target); err == nil && info.Mode().IsRegular() {
				out = append(out, target)
			}
		}
	}
	return out, nil
}

// filesystemFiles is what LibMan's filesystem provider lists for a library:
// the files directly in a folder, or the one file a path or URL names.
func filesystemFiles(dir, name string) (files []string, singleFile bool) {
	if strings.Contains(name, "://") {
		return []string{path.Base(name)}, true
	}
	source := filepath.FromSlash(name)
	if !filepath.IsAbs(source) {
		source = filepath.Join(dir, source)
	}
	entries, err := os.ReadDir(source)
	if err != nil {
		return []string{filepath.Base(source)}, true
	}
	for _, e := range entries {
		if !e.IsDir() {
			files = append(files, e.Name())
		}
	}
	return files, false
}

// under reports whether path is inside dir, as LibMan requires of every
// file it writes or deletes.
func under(path, dir string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}
