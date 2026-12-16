package cargo

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
)

var _ ecosystem.SourceChooser = (*Adapter)(nil)

// AddSources are the registries a new dependency of project can come from,
// by the names cargo add --registry takes: the one cargo add uses without
// --registry first (registry.default, or crates-io, which stands for
// crates.io or the source that replaces it), then crates-io when it is not
// the default, then every other registry with an index in the Cargo
// configuration or a CARGO_REGISTRIES_<NAME>_INDEX variable, by name.
func (a *Adapter) AddSources(project ecosystem.Project) []string {
	dir := filepath.Dir(project.Manifest)
	cfg := a.cargoConfig(dir)
	def := a.defaultRegistry(dir)
	if def == "" {
		def = "crates-io"
	}
	out := []string{def}
	if def != "crates-io" {
		out = append(out, "crates-io")
	}
	names := map[string]bool{}
	byEnv := map[string]bool{}
	for name, r := range cfg.Registries {
		if r.Index != "" || a.env("CARGO_REGISTRIES_"+envName(name)+"_INDEX") != "" {
			names[name] = true
			byEnv[envName(name)] = true
		}
	}
	byEnv[envName(def)] = true
	for _, kv := range a.environ() {
		key, value, _ := strings.Cut(kv, "=")
		upper, ok := strings.CutPrefix(key, "CARGO_REGISTRIES_")
		if !ok || value == "" {
			continue
		}
		if upper, ok = strings.CutSuffix(upper, "_INDEX"); !ok || upper == "" || byEnv[upper] {
			continue
		}
		// Cargo reads CARGO_REGISTRIES_MY_REG_INDEX for both my-reg and
		// my_reg; offer the spelling with dashes.
		names[strings.ToLower(strings.ReplaceAll(upper, "_", "-"))] = true
	}
	for _, name := range sortedKeys(names) {
		if !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	return out
}

// chosenRegistry is the registry key cargo add --registry source writes:
// empty for crates.io, which Cargo writes no key for, and the registry's
// name otherwise. The empty source is the registry cargo add uses without
// --registry.
func (a *Adapter) chosenRegistry(project ecosystem.Project, source string) (string, error) {
	if source == "" {
		return a.defaultRegistry(filepath.Dir(project.Manifest)), nil
	}
	if source == "crates-io" {
		return "", nil
	}
	if !slices.Contains(a.AddSources(project), source) {
		return "", fmt.Errorf("no registry named %q is configured; add [registries.%s] with an index to .cargo/config.toml, or set CARGO_REGISTRIES_%s_INDEX", source, source, envName(source))
	}
	return source, nil
}

// sourceNamed is the Source of the registry cargo add --registry source
// would use, the default for the empty source.
func (a *Adapter) sourceNamed(project ecosystem.Project, source string) (string, error) {
	registry, err := a.chosenRegistry(project, source)
	if err != nil {
		return "", err
	}
	return a.sourceFor(filepath.Dir(project.Manifest), &depEntry{registry: registry}), nil
}

// SearchSource is Search in the registry named source: its web API, with
// its token, or an exact-name lookup in its index when it has none. The
// query goes to that registry alone.
func (a *Adapter) SearchSource(ctx context.Context, project ecosystem.Project, source, query string, limit int) ([]ecosystem.SearchResult, error) {
	if source == "" {
		return a.Search(ctx, project, query, limit)
	}
	s, err := a.sourceNamed(project, source)
	if err != nil {
		return nil, err
	}
	return a.searchIn(ctx, s, query, limit)
}

// PackageSource is Package from the registry named source, whatever
// registry the project declares name from. name goes to that registry
// alone, and to crates.io's web API only when source is crates.io itself.
func (a *Adapter) PackageSource(ctx context.Context, project ecosystem.Project, source, name string) (ecosystem.PackageInfo, error) {
	if source == "" {
		return a.Package(ctx, project, name)
	}
	s, err := a.sourceNamed(project, source)
	if err != nil {
		return ecosystem.PackageInfo{}, err
	}
	return a.packageIn(ctx, project, s, name)
}
