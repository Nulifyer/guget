package libman

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"errors"
	"fmt"
	"hash"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/fetch"
	"github.com/nulifyer/guget/internal/edit"
)

// Adopting brings two kinds of library LibMan cannot manage under
// libman.json:
//   - a folder copied into wwwroot/lib with no entry, as the ASP.NET Core
//     templates ship Bootstrap and jQuery: guget finds the provider that
//     serves exactly these files at the banner's version and adds an entry
//     naming them, so a later restore adds nothing and overwrites nothing;
//   - an entry that names no version ("jquery"): guget writes the version
//     of the installed files ("jquery@3.7.1").
//
// Either way the files on disk must be the provider's, byte for byte apart
// from line endings: adopting a file someone edited would let a later
// restore overwrite the edit. Nothing is sent anywhere until Adopt runs,
// which the user starts on one row.

var _ ecosystem.Adopter = (*Adapter)(nil)

// adoptTimeout bounds asking the providers about one library and fetching
// the files that need comparing.
const adoptTimeout = 2 * time.Minute

// maxDownloads bounds the files fetched at once to compare.
const maxDownloads = 6

// providerNames is how a refusal names the providers asked.
const providerNames = "cdnjs, jsDelivr and unpkg"

// AdoptOffer offers to add a vendored copy to libman.json, at its banner's
// version, or to write the installed files' version into an entry that
// names none. It reads only what Load read.
func (a *Adapter) AdoptOffer(project ecosystem.Project, index int) (ecosystem.AdoptOffer, bool) {
	if index < 0 || index >= len(project.Dependencies) {
		return ecosystem.AdoptOffer{}, false
	}
	dep := project.Dependencies[index]
	switch {
	case dep.Source == ProviderVendored:
		offer := ecosystem.AdoptOffer{Version: dep.Resolved}
		if dep.Resolved != "" {
			offer.Detail = fmt.Sprintf("u adds %s %s to libman.json, keeping these files as they are. It first asks %s for %s and checks that one of them serves exactly these files, unedited; only then is the folder's name sent to them.",
				dep.Name, dep.Resolved, providerNames, dep.Name)
		} else {
			offer.Detail = fmt.Sprintf("The files show no version. v chooses one; guget then asks %s for %s at that version and adds it to libman.json only if one of them serves exactly these files, unedited.",
				providerNames, dep.Name)
		}
		return offer, true
	case dep.Kind == kindLibrary && dep.Spec == "" && isCDN(dep.Source):
		offer := ecosystem.AdoptOffer{Version: dep.Resolved}
		if dep.Resolved != "" {
			offer.Detail = fmt.Sprintf("The installed files are %s. u writes %s@%s into libman.json after checking with %s that the files are its own, unedited.",
				dep.Resolved, dep.Name, dep.Resolved, dep.Source)
		} else {
			offer.Detail = fmt.Sprintf("No installed file shows a version. v chooses one to write into libman.json; guget first checks with %s that the installed files match it.", dep.Source)
		}
		return offer, true
	}
	return ecosystem.AdoptOffer{}, false
}

// Adopt plans the adoption of project.Dependencies[index] at version, or
// at the version its files show when version is empty.
func (a *Adapter) Adopt(ctx context.Context, project ecosystem.Project, index int, version string) (ecosystem.Adoption, error) {
	offer, ok := a.AdoptOffer(project, index)
	if !ok {
		if index >= 0 && index < len(project.Dependencies) {
			return ecosystem.Adoption{}, fmt.Errorf("%s is already managed by libman.json", project.Dependencies[index].Name)
		}
		return ecosystem.Adoption{}, fmt.Errorf("%s has no dependency %d", project.Manifest, index)
	}
	dep := project.Dependencies[index]
	version = strings.TrimSpace(version)
	if version == "" {
		version = offer.Version
	}
	if version == "" {
		return ecosystem.Adoption{}, fmt.Errorf("no file of %s shows its version; choose one", dep.Name)
	}
	ctx, cancel := context.WithTimeout(ctx, adoptTimeout)
	defer cancel()
	if dep.Source == ProviderVendored {
		return a.adoptVendored(ctx, project, dep, version)
	}
	return a.adoptVersionless(ctx, project, index, version)
}

// localFile is one file of a library on disk.
type localFile struct {
	rel  string // below the library's folder, with forward slashes
	path string
}

// localFiles lists the regular files below folder.
func localFiles(folder string) ([]localFile, error) {
	var out []localFile
	err := filepath.WalkDir(folder, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.Type().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(folder, path)
		if err != nil {
			return err
		}
		out = append(out, localFile{rel: filepath.ToSlash(rel), path: path})
		return nil
	})
	sort.Slice(out, func(i, j int) bool { return out[i].rel < out[j].rel })
	return out, err
}

// candidate is one provider's answer for a library version.
type candidate struct {
	provider string
	listing  fileListing
	missing  []string // local files the provider does not have
}

// adoptVendored adds the folder wwwroot/lib/<name> to libman.json.
func (a *Adapter) adoptVendored(ctx context.Context, project ecosystem.Project, dep ecosystem.Dependency, version string) (ecosystem.Adoption, error) {
	dir := filepath.Dir(project.Manifest)
	folder := filepath.Join(dir, "wwwroot", "lib", dep.Name)
	files, err := localFiles(folder)
	if err != nil {
		return ecosystem.Adoption{}, err
	}
	if len(files) == 0 {
		return ecosystem.Adoption{}, fmt.Errorf("%s holds no files", folder)
	}
	path := libmanPath(project)
	before, readErr := os.ReadFile(path)
	exists := readErr == nil
	if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
		return ecosystem.Adoption{}, readErr
	}
	var doc *manifestDoc
	defaultProvider := ""
	if exists {
		if doc, err = scanManifest(path, before); err != nil {
			return ecosystem.Adoption{}, err
		}
		for _, lib := range doc.libs {
			if existing, _ := splitLibrary(doc.str(lib, "library")); existing == dep.Name {
				return ecosystem.Adoption{}, fmt.Errorf("%s is already in %s; LibMan allows one definition of a library", dep.Name, path)
			}
		}
		defaultProvider = doc.str(doc.root, "defaultProvider")
	}

	// Every provider is asked; the one whose layout has every local file
	// wins, the defaultProvider first when more than one does.
	order := providerOrder(defaultProvider)
	candidates := make([]candidate, len(order))
	errs := make([]error, len(order))
	var wg sync.WaitGroup
	for i, provider := range order {
		wg.Add(1)
		go func() {
			defer wg.Done()
			listing, err := a.libraryListing(ctx, provider, dep.Name, version)
			candidates[i], errs[i] = candidate{provider: provider, listing: listing}, err
		}()
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return ecosystem.Adoption{}, err
	}
	var found []candidate
	var failures []string
	for i, c := range candidates {
		switch {
		case errs[i] == nil:
			have := map[string]bool{}
			for _, f := range c.listing.files {
				have[f] = true
			}
			for _, f := range files {
				if !have[f.rel] {
					c.missing = append(c.missing, f.rel)
				}
			}
			found = append(found, c)
		case fetch.IsNotFound(errs[i]):
		default:
			failures = append(failures, errs[i].Error())
		}
	}
	if len(found) == 0 {
		if len(failures) > 0 {
			return ecosystem.Adoption{}, fmt.Errorf("couldn't ask every provider about %s %s: %s", dep.Name, version, strings.Join(failures, "; "))
		}
		return ecosystem.Adoption{}, fmt.Errorf("no provider has %s %s (%s were asked); if the library has another name, / searches for it", dep.Name, version, providerNames)
	}
	var complete []candidate
	for _, c := range found {
		if len(c.missing) == 0 {
			complete = append(complete, c)
		}
	}
	if len(complete) == 0 {
		best := found[0]
		for _, c := range found[1:] {
			if len(c.missing) < len(best.missing) {
				best = c
			}
		}
		return ecosystem.Adoption{}, fmt.Errorf("%s has files that no provider's %s %s has: %s does not have %s; a renamed folder, a hand-made bundle, or two libraries in one folder cannot be restored as they are",
			relTo(dir, folder), dep.Name, version, best.provider, listFiles(best.missing))
	}
	if len(failures) > 0 && complete[0].provider != order[0] {
		// The provider that would have come first did not answer.
		return ecosystem.Adoption{}, fmt.Errorf("couldn't ask every provider about %s %s: %s", dep.Name, version, strings.Join(failures, "; "))
	}
	var chosen *candidate
	var notes []string
	var firstDiff, leftOut []string
	for i := range complete {
		c := &complete[i]
		diff, crlf, err := a.compareFiles(ctx, c.provider, dep.Name, version, c.listing, files)
		if err != nil {
			return ecosystem.Adoption{}, err
		}
		// A licence file the copy changed, as the ASP.NET Core templates
		// change jQuery's and Bootstrap's, is left out of "files": LibMan
		// then never writes it, so no edit is lost, and the code files
		// still must match.
		licences, code := splitLicences(diff)
		if len(code) == 0 {
			chosen, leftOut = c, licences
			if len(crlf) > 0 {
				notes = append(notes, lineEndingNote(crlf, c.provider))
			}
			if len(licences) > 0 {
				notes = append(notes, fmt.Sprintf("%s differs from %s's copy, so libman.json leaves it out and it stays as it is", listFiles(licences), c.provider))
			}
			break
		}
		if firstDiff == nil {
			firstDiff = code
		}
	}
	if chosen == nil {
		return ecosystem.Adoption{}, fmt.Errorf("%s differs from %s %s on %s in %s; adding it would let a restore overwrite those edits",
			relTo(dir, folder), dep.Name, version, complete[0].provider, listFiles(firstDiff))
	}

	var rels []string
	for _, f := range files {
		if !slices.Contains(leftOut, f.rel) {
			rels = append(rels, f.rel)
		}
	}
	if len(rels) == 0 {
		// No "files" would take every file of the library.
		return ecosystem.Adoption{}, fmt.Errorf("%s holds only %s, which differs from %s %s on %s", relTo(dir, folder), listFiles(leftOut), dep.Name, version, chosen.provider)
	}
	destination := filepath.ToSlash(relTo(dir, folder))
	var change edit.Change
	if !exists {
		change, err = edit.NewCreation(path, newManifest(chosen.provider, dep.Name+"@"+version, destination, rels))
	} else {
		if d := destinationFor(doc, dir, dep.Name); strings.TrimRight(d, `/\`) == destination {
			destination = d // the project's own way of writing it
		}
		var fields [][2]string
		if defaultProvider != "" && chosen.provider != defaultProvider {
			fields = append(fields, [2]string{"provider", chosen.provider})
		}
		fields = append(fields, [2]string{"library", dep.Name + "@" + version}, [2]string{"destination", destination})
		var setDefault [][2]string
		if defaultProvider == "" {
			setDefault = append(setDefault, [2]string{"defaultProvider", chosen.provider})
		}
		var after []byte
		after, err = doc.addLibraryFiles(fields, rels, setDefault)
		if err != nil {
			return ecosystem.Adoption{}, fmt.Errorf("%s: %w", path, err)
		}
		change, err = edit.NewChange(path, before, after)
	}
	if err != nil {
		return ecosystem.Adoption{}, err
	}
	return ecosystem.Adoption{
		Name: dep.Name, Version: version, Source: chosen.provider, Changes: []edit.Change{change}, Notes: notes,
		Question: fmt.Sprintf("Add %s %s to libman.json from %s? The files stay as they are.", dep.Name, version, chosen.provider),
		Done:     fmt.Sprintf("Added %s %s to libman.json from %s; the files stayed as they were", dep.Name, version, chosen.provider),
	}, nil
}

// adoptVersionless writes version into the libraries entry Load read
// project.Dependencies[index] from, once the installed files prove to be
// that version's.
func (a *Adapter) adoptVersionless(ctx context.Context, project ecosystem.Project, index int, version string) (ecosystem.Adoption, error) {
	dep := project.Dependencies[index]
	m, entry, err := libraryAt(project, index)
	if err != nil {
		return ecosystem.Adoption{}, err
	}
	listing, err := a.libraryListing(ctx, dep.Source, dep.Name, version)
	if fetch.IsNotFound(err) {
		return ecosystem.Adoption{}, fmt.Errorf("%s has no %s %s", dep.Source, dep.Name, version)
	}
	if err != nil {
		return ecosystem.Adoption{}, err
	}
	mappings := entry.mappings(entry.destination(m.DefaultDestination, dep.Name, version))
	if missing := missingFiles(mappings, listing.files); len(missing) > 0 {
		return ecosystem.Adoption{}, fmt.Errorf("%s %s does not have %s, which libman.json names (LibMan refuses it with LIB018)", dep.Name, version, listFiles(missing))
	}
	// The files the entry installs that are on disk, under the names the
	// provider gives them.
	dir := filepath.Dir(dep.VersionOwner)
	var files []localFile
	for _, mp := range mappings {
		for _, f := range expandFiles(mp.filters(), listing.files) {
			rel := f
			if mp.root != "" {
				rel = strings.TrimPrefix(f, mp.root+"/")
			}
			target := filepath.Join(dir, filepath.FromSlash(mp.destination), filepath.FromSlash(rel))
			if !under(target, dir) {
				continue
			}
			if info, err := os.Lstat(target); err == nil && info.Mode().IsRegular() {
				files = append(files, localFile{rel: f, path: target})
			}
		}
	}
	if len(files) == 0 {
		return ecosystem.Adoption{}, fmt.Errorf("none of the files %s %s installs is on disk, so nothing shows which version is installed; run libman restore after choosing one", dep.Name, version)
	}
	diff, crlf, err := a.compareFiles(ctx, dep.Source, dep.Name, version, listing, files)
	if err != nil {
		return ecosystem.Adoption{}, err
	}
	if len(diff) > 0 {
		return ecosystem.Adoption{}, fmt.Errorf("the installed files differ from %s %s on %s in %s; writing that version would let a restore overwrite those edits",
			dep.Name, version, dep.Source, listFiles(diff))
	}
	var notes []string
	if len(crlf) > 0 {
		notes = append(notes, lineEndingNote(crlf, dep.Source))
	}
	before, err := os.ReadFile(dep.VersionOwner)
	if err != nil {
		return ecosystem.Adoption{}, err
	}
	doc, err := scanManifest(dep.VersionOwner, before)
	if err != nil {
		return ecosystem.Adoption{}, err
	}
	nth := 0
	for _, d := range project.Dependencies[:index] {
		if d.Kind == kindLibrary && d.VersionOwner == dep.VersionOwner {
			nth++
		}
	}
	if nth >= len(doc.libs) || doc.str(doc.libs[nth], "library") != dep.Name {
		return ecosystem.Adoption{}, fmt.Errorf("%s changed since it was read; reload and try again", dep.VersionOwner)
	}
	member, _ := doc.libs[nth].get("library")
	after := slices.Concat(before[:member.value.start], []byte(quoteJSON(dep.Name+"@"+version)), before[member.value.end:])
	change, err := edit.NewChange(dep.VersionOwner, before, after)
	if err != nil {
		return ecosystem.Adoption{}, err
	}
	return ecosystem.Adoption{
		Name: dep.Name, Version: version, Source: dep.Source, Changes: []edit.Change{change}, Notes: notes,
		Question: fmt.Sprintf("Write %s@%s into libman.json? The files stay as they are.", dep.Name, version),
		Done:     fmt.Sprintf("Wrote %s@%s into libman.json; the files stayed as they were", dep.Name, version),
	}, nil
}

// splitLicences splits files into licence and notice files at the top of
// a library (LICENSE, LICENCE.txt, COPYING.md, NOTICE) and the rest.
func splitLicences(files []string) (licences, rest []string) {
	for _, f := range files {
		base := strings.ToUpper(f)
		if ext := filepath.Ext(base); ext == ".TXT" || ext == ".MD" {
			base = strings.TrimSuffix(base, ext)
		}
		switch base {
		case "LICENSE", "LICENCE", "COPYING", "NOTICE", "LICENSE-MIT":
			licences = append(licences, f)
		default:
			rest = append(rest, f)
		}
	}
	return licences, rest
}

// providerOrder is the order providers are preferred in: defaultProvider
// first, then cdnjs, jsDelivr, and unpkg.
func providerOrder(defaultProvider string) []string {
	order := slices.Clone(cdnProviders)
	if i := slices.Index(order, defaultProvider); i > 0 {
		order = slices.Concat([]string{defaultProvider}, order[:i], order[i+1:])
	}
	return order
}

// compareFiles compares each local file with the provider's copy: by the
// hash the provider publishes when it has one, otherwise by fetching the
// file. diff lists the files whose content differs; crlf lists those that
// differ only in line endings, which do not count.
func (a *Adapter) compareFiles(ctx context.Context, provider, name, version string, listing fileListing, files []localFile) (diff, crlf []string, err error) {
	type result struct {
		same, lineEndings bool
		err               error
	}
	results := make([]result, len(files))
	sem := make(chan struct{}, maxDownloads)
	var wg sync.WaitGroup
	for i, f := range files {
		local, err := os.ReadFile(f.path)
		if err != nil {
			return nil, nil, err
		}
		if sri := listing.hashes[f.rel]; sri != "" {
			if match, known := matchesSRI(sri, local); known && match {
				results[i].same = true
				continue
			} else if known && bytes.Contains(local, []byte("\r\n")) {
				if match, _ := matchesSRI(sri, toLF(local)); match {
					results[i].same, results[i].lineEndings = true, true
					continue
				}
			}
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				results[i].err = ctx.Err()
				return
			}
			defer func() { <-sem }()
			resp, err := a.fetch.Do(ctx, fetch.Request{URL: a.fileURL(provider, name, version, f.rel)})
			if err != nil {
				results[i].err = fmt.Errorf("couldn't fetch %s from %s to compare it: %w", f.rel, provider, err)
				return
			}
			switch {
			case bytes.Equal(resp.Body, local):
				results[i].same = true
			case bytes.Equal(toLF(resp.Body), toLF(local)):
				results[i].same, results[i].lineEndings = true, true
			}
		}()
	}
	wg.Wait()
	for i, r := range results {
		switch {
		case r.err != nil:
			return nil, nil, r.err
		case !r.same:
			diff = append(diff, files[i].rel)
		case r.lineEndings:
			crlf = append(crlf, files[i].rel)
		}
	}
	return diff, crlf, nil
}

// matchesSRI checks data against a Subresource Integrity hash
// ("sha384-<base64>"). known is false for an algorithm it does not know.
func matchesSRI(sri string, data []byte) (match, known bool) {
	algo, want, ok := strings.Cut(sri, "-")
	if !ok {
		return false, false
	}
	var h hash.Hash
	switch algo {
	case "sha256":
		h = sha256.New()
	case "sha384":
		h = sha512.New384()
	case "sha512":
		h = sha512.New()
	default:
		return false, false
	}
	h.Write(data)
	return base64.StdEncoding.EncodeToString(h.Sum(nil)) == want, true
}

// toLF is data with CRLF line endings made LF.
func toLF(data []byte) []byte {
	return bytes.ReplaceAll(data, []byte("\r\n"), []byte("\n"))
}

// lineEndingNote says that files differed from provider's only in line
// endings, which the check ignored.
func lineEndingNote(files []string, provider string) string {
	return fmt.Sprintf("%s differ from %s's only in line endings (CRLF and LF), which the check ignored; a restore writes %s's", listFiles(files), provider, provider)
}

// maxListed bounds the files a refusal or note names.
const maxListed = 8

// listFiles names files for a message, at most maxListed of them.
func listFiles(files []string) string {
	if len(files) > maxListed {
		return strings.Join(files[:maxListed], ", ") + " and " + strconv.Itoa(len(files)-maxListed) + " more"
	}
	return strings.Join(files, ", ")
}

// relTo is path relative to dir, or path when it is not below dir.
func relTo(dir, path string) string {
	if rel, err := filepath.Rel(dir, path); err == nil {
		return rel
	}
	return path
}

// newManifest is a libman.json holding one library, laid out as libman
// init and libman install write it.
func newManifest(provider, library, destination string, files []string) []byte {
	var b strings.Builder
	b.WriteString("{\n  \"version\": \"1.0\",\n  \"defaultProvider\": " + quoteJSON(provider) + ",\n  \"libraries\": [\n    {\n")
	b.WriteString("      \"library\": " + quoteJSON(library) + ",\n")
	b.WriteString("      \"destination\": " + quoteJSON(destination) + ",\n")
	b.WriteString("      \"files\": [\n")
	for i, f := range files {
		b.WriteString("        " + quoteJSON(f))
		if i < len(files)-1 {
			b.WriteString(",")
		}
		b.WriteString("\n")
	}
	b.WriteString("      ]\n    }\n  ]\n}")
	return []byte(b.String())
}
