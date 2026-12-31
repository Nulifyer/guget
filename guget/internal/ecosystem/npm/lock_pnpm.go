package npm

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/npm/arbor"
	"github.com/nulifyer/guget/internal/ecosystem/npm/npmsemver"
	"github.com/nulifyer/guget/internal/ecosystem/npm/pnpmlock"
)

func init() {
	lockFormats["pnpm-lock.yaml"] = writePnpmLock
}

// pnpmLockSettings are .npmrc and config.yaml settings that change what
// pnpm writes in its lockfile; the writer models none of them.
var pnpmLockSettings = []string{
	"auto-install-peers", "exclude-links-from-lockfile", "resolution-mode", "dedupe-peer-dependents",
	"dedupe-peers", "dedupe-direct-deps", "lockfile-include-tarball-url", "peers-suffix-max-length",
	"inject-workspace-packages", "link-workspace-packages", "prefer-workspace-packages",
	"shared-workspace-lockfile", "lockfile", "pnpmfile", "global-pnpmfile",
	"resolve-peers-from-workspace-root", "trust-policy", "ignored-optional-dependencies",
	"prefer-frozen-lockfile",
}

// pnpmLockDefaults are pnpm's defaults for the settings above: one set to
// its default changes nothing.
var pnpmLockDefaults = map[string]string{
	"auto-install-peers": "true", "exclude-links-from-lockfile": "false", "resolution-mode": "highest",
	"dedupe-peer-dependents": "true", "dedupe-peers": "false", "dedupe-direct-deps": "false",
	"lockfile-include-tarball-url": "false", "peers-suffix-max-length": "1000",
	"inject-workspace-packages": "false", "link-workspace-packages": "false",
	"prefer-workspace-packages": "false", "shared-workspace-lockfile": "true", "lockfile": "true",
	"resolve-peers-from-workspace-root": "true", "prefer-frozen-lockfile": "true",
}

// pnpmLinkSettings link a project's dependency on a workspace project's
// name to that project when set to true; the writer follows them where no
// dependency names one (pnpmlock.Input.LinkWorkspace).
var pnpmLinkSettings = []string{"link-workspace-packages", "prefer-workspace-packages"}

// pnpmLockSetting reports whether the writer follows the setting key (in
// kebab case) at value.
func pnpmLockSetting(key, value string, in *pnpmlock.Input) bool {
	if value == pnpmLockDefaults[key] {
		return true
	}
	if key == "prefer-frozen-lockfile" && in.Major < 11 {
		// Only pnpm 11 and later edit the lockfile without resolving it.
		return true
	}
	if value == "true" && slices.Contains(pnpmLinkSettings, key) {
		in.LinkWorkspace = true
		return true
	}
	return false
}

// pnpmWorkspaceKeys are the pnpm-workspace.yaml keys the writer reads or
// knows to leave the lockfile alone; any other is refused.
var pnpmWorkspaceKeys = []string{
	"packages", "catalog", "catalogs", "overrides", "onlyBuiltDependencies", "onlyBuiltDependenciesFile",
	"neverBuiltDependencies", "ignoredBuiltDependencies", "allowBuilds", "allowedDeprecatedVersions",
	"minimumReleaseAge", "minimumReleaseAgeExclude", "catalogMode", "saveCatalogName", "savePrefix",
	"saveExact", "nodeLinker", "shamefullyHoist", "hoist", "hoistPattern", "publicHoistPattern",
	"strictPeerDependencies", "engineStrict", "enablePrePostScripts", "ignoreScripts", "sideEffectsCache",
	"packageImportMethod", "storeDir", "virtualStoreDir", "modulesDir", "verifyStoreIntegrity",
	"strictDepBuilds", "dangerouslyAllowAllBuilds", "supportedArchitectures", "blockExoticSubdeps",
	"registry", "registries", "shellEmulator", "ignoreWorkspaceRootCheck", "ignoreWorkspaceCycles",
	"updateNotifier", "verifyDepsBeforeRun", "confirmModulesPurge", "fetchRetries", "nodeOptions",
	"updateConfig", "saveWorkspaceProtocol", "hoistWorkspacePackages", "symlink",
	"minimumReleaseAgeExcludePrune", "dlxCacheMaxAge", "permissions", "ignoreCompatibilityDb",
}

// pnpmManifestKeys are the keys of package.json's pnpm field likewise.
var pnpmManifestKeys = []string{
	"overrides", "onlyBuiltDependencies", "onlyBuiltDependenciesFile", "neverBuiltDependencies",
	"ignoredBuiltDependencies", "allowedDeprecatedVersions",
}

// writePnpmLock writes pnpm-lock.yaml as pnpm install --lockfile-only
// would after an edit, pnpm 9 to 12 (pnpmlock), with pins made as pnpm
// add name@version makes them. It reads the workspace's projects,
// catalogs and overrides, and asks the registries the project's
// configuration names; it runs no pnpm. Patches, hooks, settings off
// pnpm's defaults that change the lockfile, and peers it cannot resolve as
// pnpm does are left to pnpm.
func writePnpmLock(ctx context.Context, a *Adapter, lockfile string, read func(string) ([]byte, error), moves []ecosystem.LockMove) ([]byte, []string, bool, string, error) {
	lockData, err := read(lockfile)
	if err != nil {
		return nil, nil, false, "", err
	}
	dir := filepath.Dir(lockfile)
	rootManifest := filepath.Join(dir, "package.json")
	if len(outerWorkspace(dir, []string{rootManifest})) > 0 {
		// Its catalogs and overrides are the workspace's.
		return nil, nil, false, "pnpm-workspace.yaml sets sharedWorkspaceLockfile", nil
	}
	rootData, err := read(rootManifest)
	if err != nil {
		return nil, nil, false, "the workspace root has no package.json", nil
	}
	major := pnpmMajor(ecosystem.Project{Manifest: rootManifest})
	flavor := flavorPnpm
	switch {
	case major == pnpmUnpinned:
		flavor = flavorPnpmUnpinned
	case major >= 11:
		flavor = flavorPnpm11
	}
	in := pnpmlock.Input{Lockfile: lockData, Major: major, Version: pnpmPinnedVersion(rootData),
		Catalogs: map[string]map[string]string{}, Pins: map[string]string{}, Picked: map[string]map[string]string{}}
	if major == pnpmUnpinned {
		// pnpm 10 and 11 write the same lockfile for every change the
		// writer covers; pnpm 12 is compared below.
		in.Major = 11
	}
	for _, m := range moves {
		if m.Refresh {
			return nil, nil, false, "pnpm moves a dependency of a dependency only through an override", nil
		}
		if at, picked := pickedDir(dir, m); picked {
			if at == "" {
				at = "."
			}
			if in.Picked[at] == nil {
				in.Picked[at] = map[string]string{}
			}
			in.Picked[at][m.Name] = m.Version
			continue
		}
		if v, ok := in.Pins[m.Name]; ok && v != m.Version {
			return nil, nil, false, fmt.Sprintf("%s is pinned to two versions", m.Name), nil
		}
		in.Pins[m.Name] = m.Version
	}

	why, err := pnpmLockConfig(a, dir, rootData, flavor, read, &in)
	if err != nil || why != "" {
		return nil, nil, false, why, err
	}

	_, lockDoc := pnpmlock.SplitEnv(lockData)
	doc, err := pnpmlock.Parse(lockDoc)
	if err != nil {
		return nil, nil, false, strings.TrimPrefix(err.Error(), "yaml: "), nil
	}
	// pnpm drops the projects that are gone and adds those the lockfile does
	// not have yet.
	ids := slices.Clone(doc.Get("importers").KeyList())
	if ws, err := read(filepath.Join(dir, "pnpm-workspace.yaml")); err == nil {
		for _, manifest := range expandWorkspaceGlobs(dir, parseYAMLite(ws).list("packages")) {
			rel, err := filepath.Rel(dir, filepath.Dir(manifest))
			if err != nil {
				continue
			}
			if id := filepath.ToSlash(rel); !slices.Contains(ids, id) {
				ids = append(ids, id)
			}
		}
	}
	for _, id := range ids {
		path := filepath.Join(dir, filepath.FromSlash(id), "package.json")
		data, err := read(path)
		if err != nil && !fileExists(path) {
			continue
		}
		if err != nil {
			return nil, nil, false, fmt.Sprintf("workspace %s has a package.json guget cannot read", id), nil
		}
		in.Projects = append(in.Projects, pnpmlock.Project{Dir: id, Manifest: data})
	}

	cfg := a.client.config(dir, flavor)
	in.StrictPeers = cfg.peers.refused || flavor == flavorPnpmUnpinned && a.client.config(dir, flavorPnpm).peers.refused
	reg := &pnpmRegistry{lr: &lockRegistry{c: a.client, cfg: cfg}}
	res, err := pnpmlock.Build(ctx, reg, in)
	if errors.Is(err, pnpmlock.ErrUnsupported) {
		return nil, nil, false, strings.TrimPrefix(err.Error(), pnpmlock.ErrUnsupported.Error()+": "), nil
	}
	if err != nil {
		return nil, nil, false, "", fmt.Errorf("%s: %w", filepath.Base(lockfile), err)
	}
	if major == pnpmUnpinned {
		// Whichever pnpm runs next must write the same.
		in.Major, in.Version = 12, pnpmlock.Newest12
		res12, err := pnpmlock.Build(ctx, reg, in)
		if err != nil && !errors.Is(err, pnpmlock.ErrUnsupported) {
			return nil, nil, false, "", fmt.Errorf("%s: %w", filepath.Base(lockfile), err)
		}
		if err != nil && in.StrictPeers {
			// pnpm add fails over peers from pnpm 12 on.
			return nil, nil, false, strings.TrimPrefix(err.Error(), pnpmlock.ErrUnsupported.Error()+": "), nil
		}
		if err != nil || string(res12.Lockfile) != string(res.Lockfile) {
			return nil, nil, false, "the project does not pin pnpm, and pnpm 12 may write it otherwise", nil
		}
	}
	if ws, err := read(filepath.Join(dir, "pnpm-workspace.yaml")); err == nil {
		if why := pnpmExcludePrune(parseYAMLite(ws), res.Lockfile); why != "" {
			return nil, nil, false, why, nil
		}
	}
	ecosystem.NoteRebuilt(ctx, lockfile, res.Rebuilt)
	if !res.Changed {
		return lockData, res.Held, true, "", nil
	}
	return res.Lockfile, res.Held, true, "", nil
}

// pnpmExcludePrune reports why the writer leaves the lockfile to pnpm when
// minimumReleaseAgeExcludePrune would have pnpm drop entries of
// minimumReleaseAgeExclude that the lockfile no longer holds: Guget would
// leave pnpm-workspace.yaml as it was.
func pnpmExcludePrune(ws *yamlNode, lockfile []byte) string {
	if n := ws.get("minimumReleaseAgeExcludePrune"); n == nil || n.scalar != "true" {
		if n != nil && n.scalar != "false" {
			return "pnpm-workspace.yaml sets minimumReleaseAgeExcludePrune"
		}
		return ""
	}
	n := ws.get("minimumReleaseAgeExclude")
	if n == nil {
		return ""
	}
	_, lockDoc := pnpmlock.SplitEnv(lockfile)
	doc, err := pnpmlock.Parse(lockDoc)
	if err != nil {
		return "pnpm-workspace.yaml sets minimumReleaseAgeExcludePrune"
	}
	resolved := map[string]map[string]bool{}
	for _, id := range doc.Get("packages").KeyList() {
		at := strings.LastIndex(id, "@")
		if at <= 0 {
			continue
		}
		if resolved[id[:at]] == nil {
			resolved[id[:at]] = map[string]bool{}
		}
		resolved[id[:at]][id[at+1:]] = true
	}
	for _, entry := range n.items {
		if strings.Contains(entry, "*") {
			continue
		}
		name, versions := entry, ""
		if at := strings.LastIndex(entry, "@"); at > 0 {
			name, versions = entry[:at], entry[at+1:]
		}
		if versions == "" {
			if resolved[name] == nil {
				return "pnpm prunes " + name + " from minimumReleaseAgeExclude"
			}
			continue
		}
		for _, v := range strings.Split(versions, "||") {
			v = strings.TrimSpace(v)
			if _, err := npmsemver.Parse(v); err != nil || !resolved[name][v] {
				return "pnpm prunes " + entry + " from minimumReleaseAgeExclude"
			}
		}
	}
	return ""
}

// pnpmLockConfig reads into in the catalogs and overrides pnpm reads for
// the workspace at dir, and why the writer leaves it to pnpm, if it does.
func pnpmLockConfig(a *Adapter, dir string, rootData []byte, flavor string, read func(string) ([]byte, error), in *pnpmlock.Input) (string, error) {
	for _, hook := range []string{".pnpmfile.cjs", ".pnpmfile.mjs"} {
		if fileExists(filepath.Join(dir, hook)) {
			return "it has " + hook, nil
		}
	}
	npmrcs := []string{filepath.Join(dir, ".npmrc")}
	if user := a.client.npmUserconfig(); user != "" {
		npmrcs = append(npmrcs, user)
	}
	for _, path := range npmrcs {
		f := a.client.readNpmrc(path)
		for _, key := range pnpmLockSettings {
			if v := f.last(key); v != "" {
				if !pnpmLockSetting(key, v, in) {
					return fmt.Sprintf("%s sets %s", filepath.Base(path), key), nil
				}
			}
		}
	}
	for _, path := range npmrcs {
		// The project's .npmrc is read first; pnpm 11 and later do not read
		// this from one.
		v := a.client.readNpmrc(path).last("ignore-compatibility-db")
		if v == "" || in.Major >= 11 && flavor != flavorPnpmUnpinned {
			continue
		}
		if flavor == flavorPnpmUnpinned && v == "true" {
			return filepath.Base(path) + " sets ignore-compatibility-db, which pnpm 11 does not read", nil
		}
		in.IgnoreCompat = v == "true"
		break
	}
	if global := a.client.pnpmGlobalConfig(); global != nil {
		for _, key := range pnpmLockSettings {
			if n := global.get(kebabToCamel(key)); n != nil {
				if n.isMap || n.items != nil || !pnpmLockSetting(key, n.scalar, in) {
					return "pnpm's config.yaml sets " + kebabToCamel(key), nil
				}
			}
		}
	}

	var root struct {
		Resolutions json.RawMessage            `json:"resolutions"`
		Pnpm        map[string]json.RawMessage `json:"pnpm"`
	}
	if err := json.Unmarshal(rootData, &root); err != nil {
		return "", fmt.Errorf("package.json: %w", err)
	}
	if len(root.Resolutions) > 0 && string(root.Resolutions) != "null" {
		return "package.json sets resolutions", nil
	}
	var manifestOverrides []pnpmlock.Override
	if flavor != flavorPnpm11 {
		for key, raw := range root.Pnpm {
			if !slices.Contains(pnpmManifestKeys, key) {
				return "package.json sets pnpm." + key, nil
			}
			if key != "overrides" {
				continue
			}
			obj, err := arbor.ParseObject(raw)
			if err != nil {
				return "package.json's pnpm.overrides is not a map of versions", nil
			}
			for _, name := range obj.Keys() {
				spec, ok := obj.Get(name).(string)
				if !ok {
					return "package.json's pnpm.overrides is not a map of versions", nil
				}
				manifestOverrides = append(manifestOverrides, pnpmlock.Override{Key: name, Spec: spec})
			}
		}
		if len(manifestOverrides) > 0 && flavor == flavorPnpmUnpinned {
			return "package.json sets pnpm.overrides, which only pnpm 10 reads", nil
		}
	}
	in.Overrides = manifestOverrides

	data, err := read(filepath.Join(dir, "pnpm-workspace.yaml"))
	if err != nil {
		return "", nil
	}
	doc := parseYAMLite(data)
	for _, key := range doc.keys {
		if i := slices.IndexFunc(pnpmLockSettings, func(k string) bool { return kebabToCamel(k) == key }); i >= 0 {
			n := doc.get(key)
			if n.isMap || n.items != nil || !pnpmLockSetting(pnpmLockSettings[i], n.scalar, in) {
				return "pnpm-workspace.yaml sets " + key, nil
			}
			continue
		}
		if !slices.Contains(pnpmWorkspaceKeys, key) {
			return "pnpm-workspace.yaml sets " + key, nil
		}
	}
	// pnpm 9, and 10 before 10.5.0, read only packages and catalogs from it.
	settings := in.Major > 9
	if v, err := npmsemver.Parse(in.Version); in.Major == 10 && err == nil {
		settings = npmsemver.Compare(v, npmsemver.MustParse("10.5.0")) >= 0
	}
	if !settings {
		for _, key := range []string{"overrides", "minimumReleaseAge", "minimumReleaseAgeExclude"} {
			if doc.get(key) != nil {
				return "pnpm " + cmp.Or(in.Version, "9") + " does not read " + key + " from pnpm-workspace.yaml", nil
			}
		}
	}
	if n := doc.get("ignoreCompatibilityDb"); n != nil && settings {
		in.IgnoreCompat = n.scalar == "true"
	}
	if n := doc.get("supportedArchitectures"); n != nil && n.values["libc"] != nil {
		// pnpm then reads every package's full manifest, and records
		// every libc.
		return "pnpm-workspace.yaml sets supportedArchitectures.libc", nil
	}
	catalog := func(n *yamlNode) (map[string]string, bool) {
		out := map[string]string{}
		for _, name := range n.keys {
			v := n.values[name]
			if v.isMap || v.items != nil {
				return nil, false
			}
			out[name] = v.scalar
		}
		return out, true
	}
	if n := doc.get("catalog"); n != nil {
		c, ok := catalog(n)
		if !ok {
			return "pnpm-workspace.yaml's catalog is not a map of versions", nil
		}
		in.Catalogs["default"] = c
	}
	if n := doc.get("catalogs"); n != nil {
		for _, name := range n.keys {
			c, ok := catalog(n.values[name])
			if !ok {
				return "pnpm-workspace.yaml's catalogs are not maps of versions", nil
			}
			if _, dup := in.Catalogs[name]; dup && name == "default" {
				return "pnpm-workspace.yaml has catalog and catalogs.default", nil
			}
			in.Catalogs[name] = c
		}
	}
	if n := doc.get("overrides"); n != nil {
		if len(manifestOverrides) > 0 {
			return "overrides are set in both pnpm-workspace.yaml and package.json", nil
		}
		for _, name := range n.keys {
			v := n.values[name]
			if v.isMap || v.items != nil {
				return "pnpm-workspace.yaml's overrides are not a map of versions", nil
			}
			in.Overrides = append(in.Overrides, pnpmlock.Override{Key: name, Spec: v.scalar})
		}
	}
	return "", nil
}

// pnpmPinnedVersion is the exact pnpm version the root package.json's
// packageManager names, or "" when it names none.
func pnpmPinnedVersion(rootData []byte) string {
	var m struct {
		PackageManager string `json:"packageManager"`
	}
	if json.Unmarshal(rootData, &m) != nil {
		return ""
	}
	v, ok := strings.CutPrefix(m.PackageManager, "pnpm@")
	if !ok {
		return ""
	}
	if i := strings.IndexAny(v, "+("); i >= 0 {
		v = v[:i]
	}
	return v
}

func kebabToCamel(s string) string {
	parts := strings.Split(s, "-")
	for i := 1; i < len(parts); i++ {
		parts[i] = strings.ToUpper(parts[i][:1]) + parts[i][1:]
	}
	return strings.Join(parts, "")
}

// pnpmRegistry is pnpmlock's Registry over lockRegistry.
type pnpmRegistry struct{ lr *lockRegistry }

// Packument hides the versions the release-age gate holds back. Where the
// document changed since, pnpm holds back a version with no publish time
// too.
func (r *pnpmRegistry) Packument(ctx context.Context, name string) (*pnpmlock.Packument, error) {
	if err := validatePackageName(name); err != nil {
		return nil, err
	}
	gate, now := r.lr.cfg.gateFor(name), timeNow()
	doc, err := r.lr.c.packument(ctx, r.lr.cfg, r.lr.cfg.registryFor(name), name, gate != nil)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	allowed := gateFilter(doc, name, gate, now)
	timed := gate != nil && len(doc.Time) > 0
	if modified := doc.publishTime("modified"); timed && !modified.IsZero() {
		timed = now.Sub(modified) < gate.min
	}
	out := &pnpmlock.Packument{DistTags: doc.DistTags}
	for v, meta := range doc.Versions {
		pv := pnpmlock.PackumentVersion{Version: v, Deprecated: meta.isDeprecated(), Hidden: !allowed(v)}
		pv.Undeprecated = !pv.Deprecated && len(meta.Deprecated) > 0 && string(meta.Deprecated) != "null"
		if timed && doc.publishTime(v).IsZero() && !gate.exempt(name, v) {
			pv.Hidden = true
		}
		out.Versions = append(out.Versions, pv)
	}
	return out, nil
}

// Deprecations reads the abbreviated document, which carries each
// version's deprecation and is much smaller than the full one.
func (r *pnpmRegistry) Deprecations(ctx context.Context, name string) (map[string]string, error) {
	if err := validatePackageName(name); err != nil {
		return nil, err
	}
	doc, err := r.lr.c.packument(ctx, r.lr.cfg, r.lr.cfg.registryFor(name), name, false)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	out := map[string]string{}
	for v, meta := range doc.Versions {
		if meta.isDeprecated() {
			out[v] = meta.deprecation()
		}
	}
	return out, nil
}

func (r *pnpmRegistry) Manifest(ctx context.Context, name, version string) (*pnpmlock.Manifest, error) {
	m, err := r.lr.Manifest(ctx, name, version)
	if err != nil {
		return nil, err
	}
	data, err := json.Marshal(plainJSON(m))
	if err != nil {
		return nil, err
	}
	return pnpmlock.ParseManifest(data, r.lr.cfg.registryFor(name))
}

// plainJSON is v with arbor's objects turned into maps, for encoding/json.
func plainJSON(v any) any {
	switch t := v.(type) {
	case *arbor.Object:
		out := make(map[string]any, t.Len())
		for _, k := range t.Keys() {
			out[k] = plainJSON(t.Get(k))
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, e := range t {
			out[i] = plainJSON(e)
		}
		return out
	}
	return v
}
