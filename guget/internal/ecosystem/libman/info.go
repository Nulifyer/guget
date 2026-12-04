package libman

import (
	"net/url"
	"path/filepath"
	"sort"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/npm"
)

var _ ecosystem.Adapter = (*Adapter)(nil)

// projectInputs lists the files whose change alters what Load reports for
// project: its manifest, the libman.json beside it (which may not exist
// yet), the wwwroot/lib directory whose folders are vendored libraries, each
// vendored library's banner file, and the .npmrc files the npm lookups read.
func (a *Adapter) projectInputs(project *ecosystem.Project) []string {
	dir := filepath.Dir(project.Manifest)
	seen := map[string]bool{
		project.Manifest:                     true,
		filepath.Join(dir, "libman.json"):    true,
		filepath.Join(dir, "wwwroot", "lib"): true,
	}
	for _, dep := range project.Dependencies {
		if dep.Source == ProviderVendored {
			seen[dep.VersionOwner] = true
		}
	}
	if a.npm != nil {
		for _, path := range a.npm.ConfigInputs(dir) {
			seen[path] = true
		}
	}
	out := make([]string, 0, len(seen))
	for path := range seen {
		out = append(out, path)
	}
	sort.Strings(out)
	return out
}

func (a *Adapter) Info() ecosystem.Info {
	return ecosystem.Info{
		DisplayName: "LibMan",
		Manifests:   []string{"libman.json", "*.csproj", "*.fsproj", "*.vbproj"},
		Registries: map[string]string{
			"api.cdnjs.com":        "cdnjs",
			"cdnjs.cloudflare.com": "cdnjs",
			"cdn.jsdelivr.net":     "jsdelivr",
			"data.jsdelivr.com":    "jsdelivr",
			"unpkg.com":            "unpkg",
			"registry.npmjs.org":   "npmjs",
		},
		// A library names one exact version, and LibMan's own update
		// command moves it to any newer one.
		UpdatePastSpec: true,
	}
}

// PackageURL is the library's public page: cdnjs's library page, or the npm
// page for jsDelivr and unpkg, which serve npm packages. A filesystem
// library, a jsDelivr GitHub library, and a vendored folder the npm registry
// has not confirmed as a package have none.
func (a *Adapter) PackageURL(dep ecosystem.Dependency) string {
	switch dep.Source {
	case ProviderCdnjs:
		return "https://cdnjs.com/libraries/" + url.PathEscape(dep.Name)
	case ProviderJsDelivr, ProviderUnpkg:
		if strings.HasPrefix(dep.Name, "gh/") {
			return ""
		}
		return npm.PageURL(dep.Name)
	case ProviderVendored:
		if a.isConfirmed(dep) {
			return npm.PageURL(dep.Name)
		}
	}
	return ""
}
