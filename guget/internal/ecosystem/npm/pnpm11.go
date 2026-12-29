package npm

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/fetch"
)

// flavorPnpm11 is the configuration pnpm 11 and later read, which differs
// from pnpm 10's (https://pnpm.io/blog/releases/11.0): .npmrc holds only
// registries and credentials, and only the workspace root's .npmrc is read;
// pnpm-workspace.yaml and the global config.yaml can name registries;
// npm_config_* variables, npm's global npmrc, and the pnpm field of
// package.json are ignored; minimumReleaseAge defaults to a day.
const flavorPnpm11 = "pnpm11"

// pnpmDefaultReleaseAge is pnpm 11's minimumReleaseAge when none is
// configured: 1440 minutes.
const pnpmDefaultReleaseAge = 24 * time.Hour

// pnpmBuiltinPrefixes are the named-registry prefixes pnpm knows without
// configuration (https://pnpm.io/settings#namedregistries).
var pnpmBuiltinPrefixes = map[string]string{"gh": "https://npm.pkg.github.com/", "npmjs": DefaultRegistry}

// flavorPnpmUnpinned is a pnpm project that pins no pnpm version, so
// either pnpm 10 or pnpm 11 may install it. Its configuration is pnpm 11's,
// except that a package goes to a public registry only when pnpm 10's
// reading would send it there too: a corporate registry set where only
// pnpm 10 looks (npm_config_registry, npm's global npmrc) must not be
// skipped in favour of npmjs.
const flavorPnpmUnpinned = "pnpm-unpinned"

// pnpm11Like reports whether flavor reads pnpm 11's configuration files.
func pnpm11Like(flavor string) bool { return flavor == flavorPnpm11 || flavor == flavorPnpmUnpinned }

// pnpmFlavor is the pnpm configuration project reads: pnpm (10 or
// earlier), pnpm 11, or unpinned (see pnpmMajor).
func (c *registryClient) pnpmFlavor(project ecosystem.Project) string {
	c.mu.Lock()
	known, ok := c.pnpm[project.Manifest]
	c.mu.Unlock()
	if ok {
		return known
	}
	flavor := flavorPnpm
	switch major := pnpmMajor(project); {
	case major == pnpmUnpinned:
		flavor = flavorPnpmUnpinned
	case major >= 11:
		flavor = flavorPnpm11
	}
	c.mu.Lock()
	c.pnpm[project.Manifest] = flavor
	c.mu.Unlock()
	return flavor
}

// configFlavor is the configuration project's package manager reads:
// projectFlavor, with pnpm 11 and later told apart from earlier pnpm.
func (c *registryClient) configFlavor(project ecosystem.Project) string {
	flavor := c.projectFlavor(project)
	if flavor == flavorPnpm {
		return c.pnpmFlavor(project)
	}
	return flavor
}

// keepPrivateRoutes moves cfg's routes to alt's where cfg sends a name to a
// public registry and alt sends it to a private one, and adds alt's
// credentials and the stricter release-age gate.
func keepPrivateRoutes(cfg, alt *registryConfig) {
	const note = " (read as pnpm 10: no pnpm version is pinned)"
	// Scopes first: they are judged against cfg's routes as pnpm 11 reads
	// them, before the default registry changes.
	for scope, reg := range alt.scopes {
		if cur, ok := cfg.scopes[scope]; (!ok && isPublicRegistry(cfg.registryFor(scope+"/x"))) || (ok && isPublicRegistry(cur)) {
			if !isPublicRegistry(reg) {
				cfg.setScope(scope, reg, alt.origin[scope]+note)
			}
		}
	}
	if isPublicRegistry(cfg.registry) && !isPublicRegistry(alt.registry) {
		cfg.setRegistry(alt.registry, alt.origin[""]+note)
	}
	for key, value := range alt.auth {
		if _, ok := cfg.auth[key]; !ok {
			cfg.auth[key] = value
		}
	}
	if alt.gate.min > cfg.gate.min {
		cfg.gate.set(alt.gate.min)
	}
}

// overrideTool names where project's overrides come from: the tool, or
// "pnpm11", which reads them from pnpm-workspace.yaml alone.
func overrideTool(project ecosystem.Project) string {
	if project.Tool == "pnpm" && pnpmMajor(project) >= 11 {
		return flavorPnpm11
	}
	return project.Tool
}

// pnpmWorkspaceDir is the folder of the nearest pnpm-workspace.yaml at or
// above dir, which pnpm takes as the workspace root, or dir when there is
// none.
func pnpmWorkspaceDir(dir string) string {
	for d := dir; ; d = filepath.Dir(d) {
		if fileExists(filepath.Join(d, "pnpm-workspace.yaml")) {
			return d
		}
		if filepath.Dir(d) == d {
			return dir
		}
	}
}

// pnpmUserNpmrc is the user-level auth file pnpm 11 reads: the file
// PNPM_CONFIG_NPMRC_AUTH_FILE, PNPM_CONFIG_USERCONFIG, the global
// config.yaml's npmrcAuthFile, or NPM_CONFIG_USERCONFIG names, in that
// order, or else ~/.npmrc. A relative path is taken from the current
// directory, as pnpm takes it.
func (c *registryClient) pnpmUserNpmrc(global *yamlNode) string {
	path := firstEnv(c.env, "pnpm_config_npmrc_auth_file", "PNPM_CONFIG_NPMRC_AUTH_FILE",
		"pnpm_config_userconfig", "PNPM_CONFIG_USERCONFIG")
	if path == "" {
		path = global.str("npmrcAuthFile")
	}
	if path == "" {
		path = firstEnv(c.env, "npm_config_userconfig", "NPM_CONFIG_USERCONFIG")
	}
	if path == "" {
		if c.home == "" {
			return ""
		}
		return filepath.Join(c.home, ".npmrc")
	}
	if abs, err := filepath.Abs(path); err == nil {
		return abs
	}
	return path
}

// pnpmCreds are the credential settings of one registry prefix, or of one
// scope on it, across pnpm's auth files. A higher file's value replaces a
// lower one's.
type pnpmCreds struct {
	token, auth, username, password npmrcEntry
	helper                          string
}

// header is the static Authorization header, chosen as pnpm's
// creds_to_header does: _authToken, then _auth, then username with
// _password. A value with an unset ${VAR} is not a credential.
func (cr *pnpmCreds) header() string {
	usable := func(e npmrcEntry) bool { return e.value != "" && !e.unresolved }
	switch {
	case usable(cr.token):
		return "Bearer " + cr.token.value
	case usable(cr.auth):
		return "Basic " + cr.auth.value
	case usable(cr.username) && usable(cr.password):
		if password, ok := decodeBase64(cr.password.value); ok {
			return fetch.BasicAuth(cr.username.value, password)
		}
	}
	return ""
}

// pnpmLayers gathers what pnpm 11's sources say about registries, before
// precedence between them is decided.
type pnpmLayers struct {
	creds map[string]*pnpmCreds // "//host/path/" or "//host/path/\x00@scope"
	// Routes from the auth files: the default registry (key "") and scopes.
	npmrcRoutes map[string]string
	npmrcOrigin map[string]string
}

func (l *pnpmLayers) credsFor(key string) *pnpmCreds {
	cr := l.creds[key]
	if cr == nil {
		cr = &pnpmCreds{}
		l.creds[key] = cr
	}
	return cr
}

// applyPnpm11 applies pnpm 11's registry configuration for a project in dir.
// Registries, lowest precedence first: the public default; the auth files
// (~/.npmrc or the file npmrcAuthFile names, <pnpm config>/auth.ini, and
// the workspace root's .npmrc, the later winning); the global config.yaml's
// registry and registries where the auth files set none; the workspace
// root's pnpm-workspace.yaml; routes in pnpm_config__auth; and
// pnpm_config_registry. Routes in the global config.yaml's _auth apply only
// where nothing else chose a registry.
//
// Credentials come from the same auth files, then pnpm_config_//<host>/:...
// variables, then the _auth of the global config.yaml and of
// pnpm_config__auth. The project .npmrc is committed with the repository,
// so, as pnpm does, guget does not expand ${VAR} in its credentials and
// registry URLs (a credential that needs one is ignored, and a registry URL
// keeps the reference and cannot be reached) and does not run a tokenHelper
// it names, unless npmrcAuthFile names that file.
func (c *registryClient) applyPnpm11(cfg *registryConfig, dir string) {
	wsDir := pnpmWorkspaceDir(dir)
	global := c.pnpmGlobalConfig()
	userrc := c.pnpmUserNpmrc(global)
	confDir := c.pnpmConfigDir()

	layers := &pnpmLayers{creds: map[string]*pnpmCreds{}, npmrcRoutes: map[string]string{}, npmrcOrigin: map[string]string{}}
	type source struct {
		path    string
		trusted bool
	}
	sources := []source{{userrc, true}}
	if confDir != "" {
		sources = append(sources, source{filepath.Join(confDir, "auth.ini"), true})
	}
	if project := filepath.Join(wsDir, ".npmrc"); project != userrc {
		sources = append(sources, source{project, false})
	}
	for _, s := range sources {
		if s.path != "" {
			c.applyPnpmAuthFile(layers, c.readNpmrc(s.path), s.trusted)
		}
	}
	c.applyPnpmEnvCreds(layers)
	jsonRoutes := c.applyPnpmJSONAuth(layers, global)

	// Routes, lowest precedence first.
	set := map[string]bool{}
	route := func(key, url, from string) {
		if key == "" {
			cfg.setRegistry(normalizeRegistry(url), from)
		} else {
			cfg.setScope(key, normalizeRegistry(url), from)
		}
		set[key] = true
	}
	for key, url := range layers.npmrcRoutes {
		route(key, url, layers.npmrcOrigin[key])
	}
	globalPath := ""
	if confDir != "" {
		globalPath = filepath.Join(confDir, "config.yaml")
	}
	if global != nil {
		for key, url := range pnpmYAMLRoutes(global) {
			if !set[key] {
				route(key, url, globalPath)
			}
		}
	}
	wsPath := filepath.Join(wsDir, "pnpm-workspace.yaml")
	var workspace *yamlNode
	if data, err := os.ReadFile(wsPath); err == nil {
		workspace = parseYAMLite(data)
		for key, url := range pnpmYAMLRoutes(workspace) {
			route(key, url, wsPath)
		}
	}
	for key, url := range jsonRoutes.env {
		route(key, url, jsonRoutes.envName)
	}
	for _, name := range []string{"pnpm_config_registry", "PNPM_CONFIG_REGISTRY"} {
		if reg := c.env(name); reg != "" {
			route("", reg, name)
			break
		}
	}
	for key, url := range jsonRoutes.global {
		if !set[key] {
			route(key, url, globalPath)
		}
	}

	// Named registries: the built-in prefixes, then the global config.yaml,
	// then pnpm-workspace.yaml; in each file a registries entry's prefix
	// wins over namedRegistries.
	cfg.named = map[string]string{}
	for prefix, url := range pnpmBuiltinPrefixes {
		cfg.named[prefix] = url
	}
	for _, f := range []struct {
		doc  *yamlNode
		path string
	}{{global, globalPath}, {workspace, wsPath}} {
		for prefix, url := range pnpmNamedRegistries(f.doc) {
			cfg.named[prefix] = normalizeRegistry(url)
			cfg.origin[prefix+":"] = f.path
		}
	}

	// Credentials.
	for key, cr := range layers.creds {
		target := cfg.auth
		if strings.Contains(key, "\x00") {
			target = cfg.scopedAuth
		}
		if cr.helper != "" {
			cfg.helpers[key] = &tokenHelper{path: cr.helper, run: c.runHelper}
		}
		if auth := cr.header(); auth != "" {
			target[key] = auth
		}
	}

	// Release-age gate: a day unless configured.
	cfg.gate = releaseGate{min: pnpmDefaultReleaseAge, byDefault: "pnpm 11 and later"}
	for _, doc := range []*yamlNode{global, workspace} {
		if node := doc.get("minimumReleaseAge"); node != nil {
			cfg.gate.set(parseCount(node.scalar, time.Minute))
		}
		if doc.get("minimumReleaseAgeExclude") != nil {
			cfg.gate.exclude = doc.list("minimumReleaseAgeExclude")
		}
	}
	if age := firstEnv(c.env, "pnpm_config_minimum_release_age", "PNPM_CONFIG_MINIMUM_RELEASE_AGE"); age != "" {
		cfg.gate.set(parseCount(age, time.Minute))
	}
	if exclude := firstEnv(c.env, "pnpm_config_minimum_release_age_exclude", "PNPM_CONFIG_MINIMUM_RELEASE_AGE_EXCLUDE"); exclude != "" {
		var list []string
		if json.Unmarshal([]byte(exclude), &list) == nil {
			cfg.gate.exclude = list
		}
	}
}

// applyPnpmAuthFile adds one auth file's registry routes and credentials.
func (c *registryClient) applyPnpmAuthFile(layers *pnpmLayers, f npmrcFile, trusted bool) {
	// An unscoped credential belongs to the registry this same file names,
	// or to the public registry (pnpm's rescope_unscoped).
	entries := make([]npmrcEntry, len(f.entries))
	ownRegistry := DefaultRegistry
	for i, e := range f.entries {
		if !trusted && e.refs {
			// Not expanded in a committed file: a credential is ignored and
			// a registry keeps the reference as written.
			e.value, e.unresolved = e.raw, true
		}
		entries[i] = e
		if e.key == "registry" && e.value != "" {
			ownRegistry = e.value
		}
	}
	for _, e := range entries {
		key := e.key
		switch {
		case key == "registry":
			layers.npmrcRoutes[""], layers.npmrcOrigin[""] = e.value, f.path
			continue
		case strings.HasPrefix(key, "@") && strings.HasSuffix(key, ":registry"):
			scope := strings.TrimSuffix(key, ":registry")
			layers.npmrcRoutes[scope], layers.npmrcOrigin[scope] = e.value, f.path
			continue
		}
		var prefix, scope, setting string
		if strings.HasPrefix(key, "//") {
			i := strings.LastIndexByte(key, ':')
			if i < 2 {
				continue
			}
			uri, field := key[:i], key[i+1:]
			if j := strings.LastIndex(uri, ":@"); j > 0 {
				uri, scope = uri[:j], uri[j+1:]
			}
			prefix, setting = "//"+withSlash(strings.TrimPrefix(uri, "//")), field
		} else {
			prefix, setting = registryKey(ownRegistry), key
		}
		if prefix == "" || (!trusted && e.unresolved) {
			continue
		}
		credKey := prefix
		if scope != "" {
			credKey += "\x00" + scope
		}
		switch setting {
		case "_authToken":
			layers.credsFor(credKey).token = e
		case "_auth":
			layers.credsFor(credKey).auth = e
		case "username":
			layers.credsFor(credKey).username = e
		case "_password":
			layers.credsFor(credKey).password = e
		case "tokenHelper":
			// pnpm runs a helper only from a user-level file, and only an
			// absolute path with no arguments.
			if trusted && !e.unresolved && filepath.IsAbs(e.value) {
				layers.credsFor(credKey).helper = e.value
			}
		}
	}
}

// applyPnpmEnvCreds adds credentials from pnpm_config_//<host>/:_authToken
// style variables, and npm_config_// ones below them. Environment variables
// cannot set a tokenHelper.
func (c *registryClient) applyPnpmEnvCreds(layers *pnpmLayers) {
	for _, pass := range [][]string{{"npm_config_", "NPM_CONFIG_"}, {"pnpm_config_", "PNPM_CONFIG_"}} {
		for _, kv := range c.environ() {
			name, value, _ := strings.Cut(kv, "=")
			key := ""
			for _, p := range pass {
				if rest, ok := strings.CutPrefix(name, p); ok && strings.HasPrefix(rest, "//") {
					key = rest
				}
			}
			if key == "" || value == "" {
				continue
			}
			i := strings.LastIndexByte(key, ':')
			if i < 2 {
				continue
			}
			uri, field := key[:i], key[i+1:]
			scope := ""
			if j := strings.LastIndex(uri, ":@"); j > 0 {
				uri, scope = uri[:j], uri[j+1:]
			}
			credKey := "//" + withSlash(strings.TrimPrefix(uri, "//"))
			if scope != "" {
				credKey += "\x00" + scope
			}
			e := npmrcEntry{key: key, value: value}
			switch field {
			case "_authToken":
				layers.credsFor(credKey).token = e
			case "_auth":
				layers.credsFor(credKey).auth = e
			case "username":
				layers.credsFor(credKey).username = e
			case "_password":
				layers.credsFor(credKey).password = e
			}
		}
	}
}

// pnpmJSONRoutes are the registry routes the _auth setting implies: "@"
// routes the default registry and "@org" a scope to the entry's URL.
type pnpmJSONRoutes struct {
	global, env map[string]string
	envName     string
}

// applyPnpmJSONAuth adds the tokens of the global config.yaml's _auth and of
// pnpm_config__auth (which wins), and returns the routes each implies.
func (c *registryClient) applyPnpmJSONAuth(layers *pnpmLayers, global *yamlNode) pnpmJSONRoutes {
	out := pnpmJSONRoutes{global: map[string]string{}, env: map[string]string{}}
	add := func(registry, scope, token string, routes map[string]string) {
		key := registryKey(registry)
		if key == "" {
			return
		}
		routeKey := scope
		if scope == "@" {
			routeKey = ""
		}
		routes[routeKey] = withSlash(registry)
		value, unresolved := expandNpmrc(token, c.env)
		if token == "" {
			return
		}
		credKey := key
		if scope != "@" {
			credKey += "\x00" + scope
		}
		layers.credsFor(credKey).token = npmrcEntry{key: "_auth", value: value, unresolved: unresolved}
	}
	if node := global.get("_auth"); node != nil && node.isMap {
		for _, registry := range node.keys {
			entry := node.values[registry]
			if entry == nil || !entry.isMap {
				continue
			}
			for _, scope := range entry.keys {
				add(registry, scope, entry.str(scope, "authToken"), out.global)
			}
		}
	}
	for _, name := range []string{"pnpm_config__auth", "PNPM_CONFIG__AUTH"} {
		raw := c.env(name)
		if raw == "" {
			continue
		}
		var doc map[string]map[string]struct {
			AuthToken string `json:"authToken"`
		}
		if json.Unmarshal([]byte(raw), &doc) == nil {
			out.envName = name
			for registry, scopes := range doc {
				for scope, entry := range scopes {
					add(registry, scope, entry.AuthToken, out.env)
				}
			}
		}
		break
	}
	return out
}

// pnpmYAMLRoutes reads the default registry (key "") and scope routes of a
// pnpm-workspace.yaml or config.yaml: registry, and registries in either
// shape (https://pnpm.io/registries). Registry URLs are not expanded: pnpm
// refuses a ${...} in them, and guget keeps it as written, so it cannot be
// reached.
func pnpmYAMLRoutes(doc *yamlNode) map[string]string {
	out := map[string]string{}
	if reg := doc.str("registry"); reg != "" {
		out[""] = reg
	}
	node := doc.get("registries")
	if node == nil || !node.isMap {
		return out
	}
	for _, key := range node.keys {
		decl := pnpmRegistryDeclaration(node.values[key])
		if decl == nil {
			// The older shape: "default" or "@scope" to a URL.
			url := node.values[key].scalar
			switch {
			case url == "":
			case key == "default":
				out[""] = url
			case strings.HasPrefix(key, "@"):
				out[key] = url
			}
			continue
		}
		if eco := decl.str("ecosystem"); eco != "" && eco != "npm" {
			continue
		}
		for _, scope := range decl.list("scopes") {
			if scope == "@" {
				out[""] = key
			} else if strings.HasPrefix(scope, "@") {
				out[scope] = key
			}
		}
	}
	return out
}

// pnpmNamedRegistries reads the named-registry prefixes a pnpm-workspace.yaml
// or config.yaml declares: namedRegistries, then a registries entry's prefix,
// which wins.
func pnpmNamedRegistries(doc *yamlNode) map[string]string {
	out := map[string]string{}
	if node := doc.get("namedRegistries"); node != nil && node.isMap {
		for _, prefix := range node.keys {
			if url := node.values[prefix].scalar; url != "" {
				out[prefix] = url
			}
		}
	}
	if node := doc.get("registries"); node != nil && node.isMap {
		for _, key := range node.keys {
			decl := pnpmRegistryDeclaration(node.values[key])
			if decl == nil {
				continue
			}
			if eco := decl.str("ecosystem"); eco != "" && eco != "npm" {
				continue
			}
			if prefix := decl.str("prefix"); prefix != "" {
				out[prefix] = key
			}
		}
	}
	return out
}

// pnpmRegistryDeclaration is a registries entry in the declaration shape (a
// mapping, block or flow), or nil for the older URL-valued shape.
func pnpmRegistryDeclaration(node *yamlNode) *yamlNode {
	switch {
	case node == nil:
		return nil
	case node.isMap:
		return node
	case strings.HasPrefix(strings.TrimSpace(node.scalar), "{"):
		return parseFlowMapping(node.scalar)
	}
	return nil
}

// parseFlowMapping reads a one-line flow mapping such as
// {scopes: ["@acme"], prefix: work} into a mapping of scalars, which list
// reads as flow sequences.
func parseFlowMapping(text string) *yamlNode {
	text = strings.TrimSpace(text)
	text = strings.TrimSuffix(strings.TrimPrefix(text, "{"), "}")
	node := &yamlNode{isMap: true, values: map[string]*yamlNode{}}
	var parts []string
	depth, start := 0, 0
	var quote byte
	for i := 0; i < len(text); i++ {
		switch ch := text[i]; {
		case quote != 0:
			if ch == quote {
				quote = 0
			}
		case ch == '\'' || ch == '"':
			quote = ch
		case ch == '[' || ch == '{':
			depth++
		case ch == ']' || ch == '}':
			depth--
		case ch == ',' && depth == 0:
			parts = append(parts, text[start:i])
			start = i + 1
		}
	}
	parts = append(parts, text[start:])
	for _, part := range parts {
		key, value, ok := splitYAMLKey(strings.TrimSpace(part))
		if !ok {
			continue
		}
		if _, seen := node.values[key]; !seen {
			node.keys = append(node.keys, key)
		}
		node.values[key] = &yamlNode{scalar: unquoteYAML(value)}
	}
	return node
}

// normalizeRegistry is a registry URL as pnpm uses it: registry.npmjs.com
// is the public registry's other name.
func normalizeRegistry(url string) string {
	url = withSlash(url)
	if strings.EqualFold(url, "https://registry.npmjs.com/") {
		return DefaultRegistry
	}
	return url
}

// pnpmConfigDir is the folder of pnpm's global config.yaml and auth.ini:
// $PNPM_CONFIG_HOME, else $XDG_CONFIG_HOME/pnpm, else the platform's
// default (https://pnpm.io/npmrc#auth-file-locations).
func (c *registryClient) pnpmConfigDir() string {
	if dir := c.env("PNPM_CONFIG_HOME"); dir != "" {
		return dir
	}
	if xdg := c.env("XDG_CONFIG_HOME"); filepath.IsAbs(xdg) {
		return filepath.Join(xdg, "pnpm")
	}
	if c.home == "" {
		return ""
	}
	switch runtime.GOOS {
	case "windows":
		return filepath.Join(c.home, "AppData", "Local", "pnpm", "config")
	case "darwin":
		return filepath.Join(c.home, "Library", "Preferences", "pnpm")
	}
	return filepath.Join(c.home, ".config", "pnpm")
}

// pnpm11Inputs lists the files applyPnpm11 reads for dir, including ones
// that do not exist yet.
func (c *registryClient) pnpm11Inputs(dir string) []string {
	var out []string
	for _, d := range ancestors(dir) {
		out = append(out, filepath.Join(d, "pnpm-workspace.yaml"), filepath.Join(d, ".npmrc"))
	}
	if userrc := c.pnpmUserNpmrc(c.pnpmGlobalConfig()); userrc != "" {
		out = append(out, userrc)
	}
	if conf := c.pnpmConfigDir(); conf != "" {
		out = append(out, filepath.Join(conf, "auth.ini"), filepath.Join(conf, "config.yaml"))
	}
	return out
}
