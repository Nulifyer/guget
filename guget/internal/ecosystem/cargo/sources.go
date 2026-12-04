package cargo

import (
	"path/filepath"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// Registries lists the sources Cargo uses for project: crates.io, or the
// source that replaces it, first; then every registry the Cargo
// configuration names or a dependency asks for by name or by index URL.
// Tokens are never returned, only whether guget has one: one cargo:token
// finds, or one a credential provider program gave earlier. Registries runs
// no provider itself.
func (a *Adapter) Registries(project ecosystem.Project) []ecosystem.Registry {
	dir := filepath.Dir(project.Manifest)
	cfg := a.cargoConfig(dir)
	def := a.defaultRegistry(dir)
	defaultNote := func(name string) string {
		if name == def {
			return "; the default for cargo add and cargo search"
		}
		return ""
	}

	var out []ecosystem.Registry
	if target, replaced := cfg.replacement("crates-io"); replaced {
		r := ecosystem.Registry{Name: target, URL: target, Scope: "replaces crates.io" + defaultNote(""), ConfiguredIn: cfg.origin["source."+target]}
		if src := cfg.Sources[target]; src.Registry != "" {
			r.URL = strings.TrimPrefix(src.Registry, "sparse+")
			r.Authenticated = a.authenticated(a.credentialPlan(cfg, dir, src.Registry, a.registryNameOf(cfg, src.Registry)))
		} else if index := a.registryIndexOf(cfg, target); index != "" {
			r.URL = strings.TrimPrefix(index, "sparse+")
			r.Authenticated = a.authenticated(a.credentialPlan(cfg, dir, index, target))
		} else if src.Directory != "" || src.LocalRegistry != "" {
			r.URL = src.Directory + src.LocalRegistry
		}
		out = append(out, r)
	} else {
		out = append(out, ecosystem.Registry{Name: "crates-io", URL: a.index, Public: true, Scope: "crates with no registry key" + defaultNote("")})
	}

	names := map[string]bool{}
	for name := range cfg.Registries {
		names[name] = true
	}
	if def != "" {
		names[def] = true
	}
	indexes := map[string]bool{}
	manifests := []string{project.Manifest}
	if project.WorkspaceRoot != "" && project.WorkspaceRoot != project.Manifest {
		manifests = append(manifests, project.WorkspaceRoot)
	}
	for _, path := range manifests {
		m, err := readManifest(path)
		if err != nil && m == nil {
			continue
		}
		for _, e := range append(append([]*depEntry(nil), m.deps...), m.wsDeps...) {
			switch {
			case e.registry != "" && e.registry != "crates-io":
				names[e.registry] = true
			case e.registryIndex != "":
				indexes[e.registryIndex] = true
			}
		}
	}
	for _, name := range sortedKeys(names) {
		r := ecosystem.Registry{Name: name, Scope: `registry = "` + name + `"` + defaultNote(name)}
		key := "CARGO_REGISTRIES_" + envName(name) + "_INDEX"
		if index := a.env(key); index != "" {
			r.URL, r.ConfiguredIn = index, key
		} else if index := cfg.Registries[name].Index; index != "" {
			r.URL, r.ConfiguredIn = index, cfg.origin["registries."+name]
		}
		r.Authenticated = a.authenticated(a.credentialPlan(cfg, dir, r.URL, name))
		r.URL = strings.TrimPrefix(r.URL, "sparse+")
		out = append(out, r)
	}
	for _, index := range sortedKeys(indexes) {
		out = append(out, ecosystem.Registry{
			URL: strings.TrimPrefix(index, "sparse+"), Scope: `registry-index = "` + index + `"`, ConfiguredIn: project.Manifest,
			Authenticated: a.authenticated(a.credentialPlan(cfg, dir, index, a.registryNameOf(cfg, index))),
		})
	}
	return out
}
