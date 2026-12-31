package npm

import (
	"bufio"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/fetch"
	"github.com/nulifyer/guget/internal/ecosystem/npm/npmsemver"
	"github.com/nulifyer/guget/internal/toml"
)

// Flavors name whose configuration files apply to a project. They are the
// project's Tool, except that yarn splits into classic (1.x) and berry (2+),
// which read entirely different files.
const (
	flavorNPM       = "npm"
	flavorPnpm      = "pnpm"
	flavorBun       = "bun"
	flavorYarn      = "yarn"       // yarn 1.x
	flavorYarnBerry = "yarn-berry" // yarn 2 and later
	flavorDeno      = "deno"
)

// registryConfig is the registry configuration that applies to one project
// directory for one package manager: the default registry, per-scope
// registries, credentials per registry path, and the release-age gate.
//
// Sources, lowest precedence first:
//
//   - npm, pnpm 10 and earlier, deno: the built-in default, npm's global
//     npmrc (npm and pnpm only), ~/.npmrc (or the file
//     npm_config_userconfig names), the nearest project .npmrc found by
//     searching upward, then npm_config_registry. npm's own order puts
//     environment variables above every .npmrc.
//   - pnpm 11 and later: see applyPnpm11.
//   - yarn 1.x: the npm sources above, then ~/.yarnrc, then each .yarnrc from
//     the filesystem root down to the project, nearer files winning. Yarn 1
//     prefers its own registry settings to npm's; credentials stay in .npmrc.
//   - yarn 2+: .npmrc is ignored, as yarn ignores it. ~/.yarnrc.yml, then each
//     .yarnrc.yml from the filesystem root down to the project, then
//     YARN_NPM_* environment variables. The top-level npmAuthToken or
//     npmAuthIdent is sent to the registries the configuration names
//     (npmRegistryServer and scopes without their own credential), never to
//     the public default.
//   - bun: the npm sources above, then the global .bunfig.toml, then the
//     nearest bunfig.toml, then BUN_CONFIG_REGISTRY. bunfig settings win over
//     .npmrc.
//
// yarn 2+ defaults to registry.yarnpkg.com, which serves npmjs.org's
// packages; guget keeps registry.npmjs.org so the two share one cache.
type registryConfig struct {
	registry string
	scopes   map[string]string // "@scope" -> registry URL
	auth     map[string]string // "//host/path/" -> Authorization header value
	// scopedAuth and helpers are pnpm 11's per-scope credentials and token
	// helpers, keyed like auth or as "//host/path/\x00@scope".
	scopedAuth map[string]string
	helpers    map[string]*tokenHelper
	// named maps a pnpm 11 named-registry prefix ("work", "gh") to its URL.
	named map[string]string
	gate  releaseGate
	// scopeGates are the gates of yarn's npmScopes ("@scope"), each in
	// place of gate for the scope's packages (gateFor).
	scopeGates map[string]*releaseGate
	// peers are the settings that accept a peer dependency that does not
	// match (peerRules).
	peers peerRules
	// origin names the file or environment variable that set the default
	// registry (key ""), a scope's registry (key "@scope"), or a named
	// registry (key "work:").
	origin map[string]string
}

func newRegistryConfig() *registryConfig {
	return &registryConfig{registry: DefaultRegistry, scopes: map[string]string{}, auth: map[string]string{},
		scopedAuth: map[string]string{}, helpers: map[string]*tokenHelper{}, origin: map[string]string{}}
}

// setRegistry sets the default registry, recording where it came from.
func (c *registryConfig) setRegistry(registry, from string) {
	c.registry = withSlash(registry)
	c.origin[""] = from
}

// setScope sets the registry of scope ("@corp"), recording where it came
// from.
func (c *registryConfig) setScope(scope, registry, from string) {
	c.scopes[scope] = withSlash(registry)
	c.origin[scope] = from
}

func (c *registryConfig) registryFor(name string) string {
	if scope := scopeOf(name); scope != "" {
		if reg, ok := c.scopes[scope]; ok {
			return reg
		}
	}
	return c.registry
}

// gateFor is the release-age gate that may hold back a version of name, nil
// when none does. It is the same pointer for every name under one gate.
func (c *registryConfig) gateFor(name string) *releaseGate {
	gate := &c.gate
	if own, ok := c.scopeGates[scopeOf(name)]; ok {
		gate = own
	}
	if !gate.active() || gate.exempt(name, "") {
		return nil
	}
	return gate
}

func scopeOf(name string) string {
	if strings.HasPrefix(name, "@") {
		if slash := strings.IndexByte(name, '/'); slash > 0 {
			return name[:slash]
		}
	}
	return ""
}

// authorization finds the credential for a registry URL: the longest
// configured "//host/path/" prefix of the URL without its scheme. It may
// run a pnpm token helper, once.
func (c *registryConfig) authorization(registry string) string { return c.authFor(registry, "") }

// authFor is authorization for package name, which may have a credential
// of its own scope on that registry (pnpm 11's "//host/:@scope:_authToken").
func (c *registryConfig) authFor(registry, name string) string {
	static, helper := c.credential(registry, name)
	if helper != nil {
		return helper.header()
	}
	return static
}

// hasCredential reports whether a request for name to registry would carry
// a credential, without running a token helper: a helper counts until it
// has failed.
func (c *registryConfig) hasCredential(registry, name string) bool {
	static, helper := c.credential(registry, name)
	if helper != nil {
		return !helper.hasFailed()
	}
	return static != ""
}

// credential finds the static credential or token helper that applies to
// name on registry: the longest matching "//host/path/" prefix, a
// credential for name's scope before one for the whole registry at the same
// prefix, and a token helper before a static credential, as pnpm does.
func (c *registryConfig) credential(registry, name string) (string, *tokenHelper) {
	key := registryKey(registry)
	if key == "" {
		return "", nil
	}
	scope := scopeOf(name)
	bestLen, bestScoped := -1, false
	static, helper := "", (*tokenHelper)(nil)
	consider := func(stored string, value string, h *tokenHelper) {
		prefix, sc, _ := strings.Cut(stored, "\x00")
		if (sc != "" && sc != scope) || !strings.HasPrefix(key, prefix) {
			return
		}
		scoped := sc != ""
		switch {
		case len(prefix) > bestLen, len(prefix) == bestLen && scoped && !bestScoped:
			bestLen, bestScoped, static, helper = len(prefix), scoped, value, h
		case len(prefix) == bestLen && scoped == bestScoped:
			if h != nil {
				helper = h
			} else {
				static = value
			}
		}
	}
	for stored, value := range c.auth {
		consider(stored, value, nil)
	}
	for stored, value := range c.scopedAuth {
		consider(stored, value, nil)
	}
	for stored, h := range c.helpers {
		consider(stored, "", h)
	}
	return static, helper
}

// registryKey is a registry URL as .npmrc keys credentials: "//host/path/".
// It accepts "https://host/path" and "//host/path".
func registryKey(registry string) string {
	if strings.HasPrefix(registry, "//") {
		registry = "https:" + registry
	}
	u, err := url.Parse(registry)
	if err != nil || u.Host == "" {
		return ""
	}
	return "//" + withSlash(u.Host+u.Path)
}

// releaseGate is a package manager's minimum release age: versions published
// more recently than min are not installed, unless exempt.
type releaseGate struct {
	min time.Duration
	// exclude lists exempt packages: a name or glob ("@acme/*") exempts every
	// version; "name@range" ("lodash@4.17.21 || 4.17.22") only the versions
	// the range allows.
	exclude []string
	// byDefault names the tool whose default min is, "" when a setting
	// gives it.
	byDefault string
}

// set is a configured minimum age, in place of the tool's default.
func (g *releaseGate) set(min time.Duration) { g.min, g.byDefault = min, "" }

// reason says why the gate holds version back.
func (g releaseGate) reason(version string) string {
	if g.byDefault != "" {
		return fmt.Sprintf("%s is less than %s old: %s hold new versions back that long by default.", version, ageText(g.min), g.byDefault)
	}
	return fmt.Sprintf("%s is less than %s old: the configured minimum release age holds it back.", version, ageText(g.min))
}

// ageText writes a minimum age in its largest whole unit: "1 day", "36 hours".
func ageText(d time.Duration) string {
	unit, name := time.Second, "second"
	switch {
	case d%(24*time.Hour) == 0:
		unit, name = 24*time.Hour, "day"
	case d%time.Hour == 0:
		unit, name = time.Hour, "hour"
	case d%time.Minute == 0:
		unit, name = time.Minute, "minute"
	case d%time.Second != 0:
		return d.String()
	}
	if d == unit {
		return "1 " + name
	}
	return fmt.Sprintf("%d %ss", d/unit, name)
}

func (g releaseGate) active() bool { return g.min > 0 }

// exempt reports whether version of name is exempt from the gate. With an
// empty version it reports whether every version is.
func (g releaseGate) exempt(name, version string) bool {
	for _, pattern := range g.exclude {
		pname, versions := splitDescriptor(pattern)
		if !globMatch(pname, name) {
			continue
		}
		if versions == "" {
			return true
		}
		if version == "" {
			continue
		}
		r, err := npmsemver.ParseRange(strings.TrimPrefix(versions, "npm:"))
		if err != nil {
			continue
		}
		if v, err := npmsemver.Parse(version); err == nil && r.Satisfies(v) {
			return true
		}
	}
	return false
}

// splitDescriptor splits "name@range" (name may be scoped) into its parts.
func splitDescriptor(s string) (name, rangeText string) {
	from := 0
	if strings.HasPrefix(s, "@") {
		from = 1
	}
	if at := strings.IndexByte(s[from:], '@'); at >= 0 {
		return s[:from+at], s[from+at+1:]
	}
	return s, ""
}

// globMatch matches name against pattern, where * matches any run of
// characters, as pnpm's and yarn's package-name patterns do.
func globMatch(pattern, name string) bool {
	parts := strings.Split(pattern, "*")
	if len(parts) == 1 {
		return pattern == name
	}
	if !strings.HasPrefix(name, parts[0]) {
		return false
	}
	rest := name[len(parts[0]):]
	for _, part := range parts[1 : len(parts)-1] {
		at := strings.Index(rest, part)
		if at < 0 {
			return false
		}
		rest = rest[at+len(part):]
	}
	return strings.HasSuffix(rest, parts[len(parts)-1])
}

// projectFlavor names the configuration that applies to project.
func (c *registryClient) projectFlavor(project ecosystem.Project) string {
	if project.Tool == "yarn" {
		if c.yarnBerry(project) {
			return flavorYarnBerry
		}
		return flavorYarn
	}
	return project.Tool
}

// projectConfig is the configuration that applies to project.
func (c *registryClient) projectConfig(project ecosystem.Project) *registryConfig {
	dir, flavor := filepath.Dir(project.Manifest), c.configFlavor(project)
	if flavor == flavorYarnBerry {
		return c.yarnConfig(dir, c.yarnGates(project))
	}
	return c.config(dir, flavor)
}

// yarnBerry decides whether a yarn project uses yarn 2 or later: from its
// lockfile when it has one (a berry lockfile has a __metadata entry), then
// from the packageManager field, then from a .yarnrc.yml above it.
func (c *registryClient) yarnBerry(project ecosystem.Project) bool {
	c.mu.Lock()
	known, ok := c.berry[project.Manifest]
	c.mu.Unlock()
	if ok {
		return known
	}
	berry := detectYarnBerry(project)
	c.mu.Lock()
	c.berry[project.Manifest] = berry
	c.mu.Unlock()
	return berry
}

func detectYarnBerry(project ecosystem.Project) bool {
	if filepath.Base(project.Lockfile) == "yarn.lock" {
		return isYarnBerryLock(project.Lockfile)
	}
	for _, path := range []string{project.Manifest, project.WorkspaceRoot} {
		if filepath.Base(path) != "package.json" {
			continue
		}
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		var m struct {
			PackageManager string `json:"packageManager"`
		}
		if json.Unmarshal(data, &m) == nil && strings.HasPrefix(m.PackageManager, "yarn@") {
			major, _, _ := strings.Cut(strings.TrimPrefix(m.PackageManager, "yarn@"), ".")
			n, err := strconv.Atoi(major)
			return err == nil && n >= 2
		}
	}
	for dir := filepath.Dir(project.Manifest); ; dir = filepath.Dir(dir) {
		if fileExists(filepath.Join(dir, ".yarnrc.yml")) {
			return true
		}
		if fileExists(filepath.Join(dir, ".yarnrc")) || filepath.Dir(dir) == dir {
			return false
		}
	}
}

// isYarnBerryLock reports whether a yarn.lock was written by yarn 2 or later,
// whose first entry is __metadata.
func isYarnBerryLock(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	for lines := 0; scanner.Scan() && lines < 64; lines++ {
		if strings.HasPrefix(scanner.Text(), "__metadata:") {
			return true
		}
	}
	return false
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

// config returns the configuration for dir and flavor, cached.
func (c *registryClient) config(dir, flavor string) *registryConfig {
	key := dir + "\x00" + flavor
	c.mu.Lock()
	defer c.mu.Unlock()
	if cfg, ok := c.configs[key]; ok {
		return cfg
	}
	cfg := newRegistryConfig()
	switch flavor {
	case flavorYarnBerry:
		c.applyYarnrcYML(cfg, dir, yarnGates{})
	case flavorPnpm11:
		c.applyPnpm11(cfg, dir)
	case flavorPnpmUnpinned:
		c.applyPnpm11(cfg, dir)
		alt := newRegistryConfig()
		c.applyNpmrcFiles(alt, dir, true)
		applyPnpmGate(alt, dir)
		keepPrivateRoutes(cfg, alt)
	default:
		npmMinAge := c.applyNpmrcFiles(cfg, dir, flavor == flavorNPM || flavor == flavorPnpm)
		switch flavor {
		case flavorNPM:
			cfg.gate.min = max(npmMinAge, 0)
		case flavorDeno:
			cfg.applyDenoGate(dir, npmMinAge)
		case flavorPnpm:
			applyPnpmGate(cfg, dir)
		case flavorYarn:
			c.applyYarnrc(cfg, dir)
		case flavorBun:
			c.applyBunfig(cfg, dir)
		}
	}
	// deno asks npm.jsr.io for the @jsr scope unless .npmrc names a
	// registry for it.
	if _, ok := cfg.scopes["@jsr"]; flavor == "deno" && !ok {
		cfg.setScope("@jsr", "https://npm.jsr.io/", "deno")
	}
	// legacy-peer-deps is npm's setting alone: the other tools that read
	// .npmrc do not act on it.
	switch flavor {
	case flavorNPM:
		cfg.peers.refused, cfg.peers.deep = !cfg.peers.force, cfg.peers.strict && !cfg.peers.force
	case flavorPnpm: // its .npmrc may set strict-peer-dependencies
		cfg.peers.legacy = false
	default:
		cfg.peers.legacy, cfg.peers.refused = false, false
	}
	switch flavor {
	case flavorPnpm, flavorPnpmUnpinned:
		applyPnpmPeerRules(cfg, dir, true)
	case flavorPnpm11:
		applyPnpmPeerRules(cfg, dir, false)
	}
	if flavor != flavorNPM {
		cfg.peers.deep = cfg.peers.refused
	}
	c.configs[key] = cfg
	return cfg
}

// yarnConfig is config for yarn 2+ with the gates of the yarn that installs
// the project.
func (c *registryClient) yarnConfig(dir string, gates yarnGates) *registryConfig {
	if gates == (yarnGates{}) {
		return c.config(dir, flavorYarnBerry)
	}
	key := fmt.Sprintf("%s\x00%s %v", dir, flavorYarnBerry, gates)
	c.mu.Lock()
	defer c.mu.Unlock()
	cfg, ok := c.configs[key]
	if !ok {
		cfg = newRegistryConfig()
		c.applyYarnrcYML(cfg, dir, gates)
		c.configs[key] = cfg
	}
	return cfg
}

// configInputs lists every configuration file config(dir, flavor) reads or
// would read if it existed, and for yarn the files that decide between yarn 1
// and yarn 2+.
func (c *registryClient) configInputs(dir, flavor string) []string {
	var out []string
	inAncestors := func(name string) {
		for _, d := range ancestors(dir) {
			out = append(out, filepath.Join(d, name))
		}
	}
	if flavor == flavorYarn || flavor == flavorYarnBerry {
		inAncestors(".yarnrc.yml")
		inAncestors(".yarnrc")
		if c.home != "" {
			out = append(out, filepath.Join(c.home, ".yarnrc.yml"))
		}
		if flavor == flavorYarnBerry {
			return out
		}
	}
	if flavor == flavorPnpm11 {
		return c.pnpm11Inputs(dir)
	}
	if flavor == flavorPnpmUnpinned {
		return append(c.pnpm11Inputs(dir), c.configInputs(dir, flavorPnpm)...)
	}
	userrc := c.npmUserconfig()
	if userrc != "" {
		out = append(out, userrc)
	}
	inAncestors(".npmrc")
	if flavor == flavorNPM || flavor == flavorPnpm {
		project := npmrcFile{}
		for d := dir; ; d = filepath.Dir(d) {
			if path := filepath.Join(d, ".npmrc"); path != userrc && fileExists(path) {
				project = c.readNpmrc(path)
				break
			}
			if filepath.Dir(d) == d {
				break
			}
		}
		if global := c.npmGlobalconfig(c.readNpmrc(userrc), project); global != "" {
			out = append(out, global)
		}
	}
	switch flavor {
	case flavorPnpm:
		inAncestors("pnpm-workspace.yaml")
	case flavorYarn:
		if c.home != "" {
			out = append(out, filepath.Join(c.home, ".yarnrc"))
		}
	case flavorBun:
		if xdg := c.env("XDG_CONFIG_HOME"); filepath.IsAbs(xdg) {
			out = append(out, filepath.Join(xdg, ".bunfig.toml"))
		} else if c.home != "" {
			out = append(out, filepath.Join(c.home, ".bunfig.toml"))
		}
		inAncestors("bunfig.toml")
	}
	return out
}

// ancestors lists dir and each parent up to the filesystem root, root first.
func ancestors(dir string) []string {
	var out []string
	for d := dir; ; d = filepath.Dir(d) {
		out = append(out, d)
		if filepath.Dir(d) == d {
			break
		}
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out
}

// applyNpmrcFiles applies npm's global npmrc (for npm and pnpm 10 and
// earlier, withGlobal), the user .npmrc, the nearest project .npmrc, and
// npm_config_* variables. It returns npm's min-release-age, which is in
// days.
func (c *registryClient) applyNpmrcFiles(cfg *registryConfig, dir string, withGlobal bool) time.Duration {
	minAge := time.Duration(-1)
	userrc := c.npmUserconfig()
	var user, project npmrcFile
	if userrc != "" {
		user = c.readNpmrc(userrc)
	}
	for d := dir; ; d = filepath.Dir(d) {
		path := filepath.Join(d, ".npmrc")
		if path != userrc && fileExists(path) {
			project = c.readNpmrc(path)
			break
		}
		if filepath.Dir(d) == d {
			break
		}
	}
	files := []npmrcFile{user, project}
	if withGlobal {
		if global := c.npmGlobalconfig(user, project); global != "" && global != userrc && global != project.path {
			files = append([]npmrcFile{c.readNpmrc(global)}, files...)
		}
	}
	creds := map[string]*npmrcCreds{}
	for _, f := range files {
		applyNpmrcEntries(cfg, f, creds, &minAge)
	}
	for prefix, cr := range creds {
		if auth := cr.header(); auth != "" {
			cfg.auth[prefix] = auth
		}
	}
	for _, name := range []string{"npm_config_registry", "NPM_CONFIG_REGISTRY"} {
		if reg := c.env(name); reg != "" {
			cfg.setRegistry(reg, name)
			break
		}
	}
	if days := firstEnv(c.env, "npm_config_min_release_age", "NPM_CONFIG_MIN_RELEASE_AGE"); days != "" {
		minAge = parseCount(days, 24*time.Hour)
	}
	if legacy := firstEnv(c.env, "npm_config_legacy_peer_deps", "NPM_CONFIG_LEGACY_PEER_DEPS"); legacy != "" {
		cfg.peers.legacy = npmOn(legacy)
	}
	if force := firstEnv(c.env, "npm_config_force", "NPM_CONFIG_FORCE"); force != "" {
		cfg.peers.force = npmOn(force)
	}
	if strict := firstEnv(c.env, "npm_config_strict_peer_deps", "NPM_CONFIG_STRICT_PEER_DEPS"); strict != "" {
		cfg.peers.strict = npmOn(strict)
	}
	return minAge
}

// npmOn reports whether npm acts on a true-or-false setting with value: it
// takes any but these for true, 0 included.
func npmOn(value string) bool { return value != "false" && value != "null" }

func firstEnv(env func(string) string, names ...string) string {
	for _, name := range names {
		if v := env(name); v != "" {
			return v
		}
	}
	return ""
}

// parseCount parses a non-negative number of units; anything else is zero.
func parseCount(s string, unit time.Duration) time.Duration {
	f, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil || f <= 0 {
		return 0
	}
	return time.Duration(f * float64(unit))
}

// npmUserconfig is the user .npmrc npm reads: npm_config_userconfig, or
// ~/.npmrc.
func (c *registryClient) npmUserconfig() string {
	if userrc := firstEnv(c.env, "NPM_CONFIG_USERCONFIG", "npm_config_userconfig"); userrc != "" {
		return userrc
	}
	if c.home != "" {
		return filepath.Join(c.home, ".npmrc")
	}
	return ""
}

// npmGlobalconfig is npm's global npmrc, as @npmcli/config finds it: the
// globalconfig setting from the environment, the project .npmrc, or the
// user .npmrc; otherwise etc/npmrc under the prefix those set; otherwise
// under the default prefix, which is $PREFIX or the folder above the bin
// folder of the node on PATH (the node folder itself on Windows). It is
// empty when none of these is known.
func (c *registryClient) npmGlobalconfig(user, project npmrcFile) string {
	setting := func(key string) string {
		if v := firstEnv(c.env, "npm_config_"+key, "NPM_CONFIG_"+strings.ToUpper(key)); v != "" {
			return v
		}
		if v := project.last(key); v != "" {
			return v
		}
		return user.last(key)
	}
	if global := setting("globalconfig"); global != "" {
		return global
	}
	prefix := setting("prefix")
	if prefix == "" {
		prefix = c.env("PREFIX")
	}
	if prefix == "" {
		node := c.lookPath("node")
		if node == "" {
			return ""
		}
		if real, err := filepath.EvalSymlinks(node); err == nil {
			node = real
		}
		prefix = filepath.Dir(node)
		if runtime.GOOS != "windows" {
			prefix = filepath.Dir(prefix)
			if destdir := c.env("DESTDIR"); destdir != "" {
				prefix = filepath.Join(destdir, prefix)
			}
		}
	}
	return filepath.Join(prefix, "etc", "npmrc")
}

// lookPath finds program in the PATH c.env names, or returns empty.
func (c *registryClient) lookPath(program string) string {
	names := []string{program}
	if runtime.GOOS == "windows" {
		names = []string{program + ".exe", program + ".cmd"}
	}
	for _, dir := range filepath.SplitList(c.env("PATH")) {
		if !filepath.IsAbs(dir) {
			continue
		}
		for _, name := range names {
			if path := filepath.Join(dir, name); fileExists(path) {
				return path
			}
		}
	}
	return ""
}

// npmrcFile is one .npmrc's settings in file order, with environment
// references already replaced.
type npmrcFile struct {
	path    string
	entries []npmrcEntry
}

type npmrcEntry struct {
	key, value string
	// unresolved is set when value still holds a reference to an unset
	// environment variable.
	unresolved bool
	// raw is the value as written, and refs reports whether it has a ${...}
	// reference.
	raw  string
	refs bool
}

// last is the value of the last line setting key, or empty.
func (f npmrcFile) last(key string) string {
	for i := len(f.entries) - 1; i >= 0; i-- {
		if f.entries[i].key == key {
			return f.entries[i].value
		}
	}
	return ""
}

// readNpmrc reads an .npmrc. A missing or unreadable file has no entries.
func (c *registryClient) readNpmrc(path string) npmrcFile {
	out := npmrcFile{path: path}
	data, err := os.ReadFile(path)
	if err != nil {
		return out
	}
	for _, line := range strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || line[0] == '#' || line[0] == ';' {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			// npm takes a setting without a value for true.
			if line == "force" || line == "legacy-peer-deps" {
				out.entries = append(out.entries, npmrcEntry{key: line, value: "true", raw: "true"})
			}
			continue
		}
		key, _ = expandNpmrc(strings.TrimSpace(key), c.env)
		raw := strings.Trim(strings.TrimSpace(value), `"'`)
		value, unresolved := expandNpmrc(raw, c.env)
		out.entries = append(out.entries, npmrcEntry{key: key, value: value, unresolved: unresolved, raw: raw, refs: strings.Contains(raw, "${")})
	}
	return out
}

// npmrcCreds are the credential settings for one "//host/path/" prefix,
// gathered across every .npmrc before any is used, so that username and
// _password pair up whatever their order and whichever file holds each. A
// later file's value replaces an earlier one's.
type npmrcCreds struct {
	token, auth, username, password npmrcEntry
}

// header is the Authorization header npm sends, choosing as
// getCredentialsByURI does: _authToken, then username with _password, then
// _auth. A setting that still holds an unset ${VAR}, or is empty, is not a
// credential, so the registry gets no header rather than a placeholder.
func (cr *npmrcCreds) header() string {
	usable := func(e npmrcEntry) bool { return e.value != "" && !e.unresolved }
	switch {
	case cr.token.value != "":
		if usable(cr.token) {
			return "Bearer " + cr.token.value
		}
	case cr.username.value != "" && cr.password.value != "":
		if usable(cr.username) && usable(cr.password) {
			if password, ok := decodeBase64(cr.password.value); ok {
				return fetch.BasicAuth(cr.username.value, password)
			}
		}
	case cr.auth.value != "":
		if usable(cr.auth) {
			return "Basic " + cr.auth.value
		}
	}
	return ""
}

// decodeBase64 decodes a base64 credential, with or without padding.
func decodeBase64(s string) (string, bool) {
	s = strings.TrimSpace(s)
	if b, err := base64.StdEncoding.DecodeString(s); err == nil {
		return string(b), true
	}
	if b, err := base64.RawStdEncoding.DecodeString(strings.TrimRight(s, "=")); err == nil {
		return string(b), true
	}
	return "", false
}

// applyNpmrcEntries applies one .npmrc's registry settings to cfg and adds
// its credential settings to creds.
func applyNpmrcEntries(cfg *registryConfig, f npmrcFile, creds map[string]*npmrcCreds, minAge *time.Duration) {
	for _, e := range f.entries {
		switch key := e.key; {
		case key == "registry":
			cfg.setRegistry(e.value, f.path)
		case key == "min-release-age":
			*minAge = parseCount(e.value, 24*time.Hour)
		case key == "legacy-peer-deps":
			cfg.peers.legacy = npmOn(e.value)
		case key == "force":
			cfg.peers.force = npmOn(e.value)
		case key == "strict-peer-deps":
			cfg.peers.strict = npmOn(e.value)
		case key == "strict-peer-dependencies":
			cfg.peers.refused = e.value == "true"
		case strings.HasPrefix(key, "@") && strings.HasSuffix(key, ":registry"):
			cfg.setScope(strings.TrimSuffix(key, ":registry"), e.value, f.path)
		case strings.HasPrefix(key, "//"):
			// The setting follows the last colon: the host may carry a
			// port, as in "//localhost:4873/:_authToken".
			i := strings.LastIndexByte(key, ':')
			if i < 2 {
				continue
			}
			prefix, setting := "//"+withSlash(key[2:i]), key[i+1:]
			cr := creds[prefix]
			if cr == nil {
				cr = &npmrcCreds{}
				creds[prefix] = cr
			}
			switch setting {
			case "_authToken":
				cr.token = e
			case "_auth":
				cr.auth = e
			case "username":
				cr.username = e
			case "_password":
				cr.password = e
			}
		}
	}
}

// expandNpmrc replaces environment references in an .npmrc value as npm
// does (@npmcli/config lib/env-replace.js): ${NAME} becomes the variable's
// value and is left as written when the variable is unset, ${NAME?} becomes
// empty when it is unset, and a backslash before the $ keeps the reference
// as text (two backslashes make one). unresolved reports that a reference
// to an unset variable was left in place. An empty variable counts as
// unset, since the environment lookup cannot tell them apart.
func expandNpmrc(value string, env func(string) string) (out string, unresolved bool) {
	var b strings.Builder
	i := 0
	for {
		j := strings.Index(value[i:], "${")
		if j < 0 {
			b.WriteString(value[i:])
			return b.String(), unresolved
		}
		j += i
		end := strings.IndexByte(value[j+2:], '}')
		if end < 0 {
			b.WriteString(value[i:])
			return b.String(), unresolved
		}
		end += j + 2
		name := value[j+2 : end]
		optional := strings.HasSuffix(name, "?")
		name = strings.TrimSuffix(name, "?")
		if name == "" || strings.ContainsAny(name, "${}?") {
			b.WriteString(value[i : j+2])
			i = j + 2
			continue
		}
		k := j
		for k > i && value[k-1] == '\\' {
			k--
		}
		escapes := j - k
		b.WriteString(value[i:k])
		if escapes%2 == 1 {
			b.WriteString(strings.Repeat(`\`, (escapes-1)/2))
			b.WriteString(value[j : end+1])
		} else {
			b.WriteString(strings.Repeat(`\`, escapes/2))
			switch v := env(name); {
			case v != "":
				b.WriteString(v)
			case !optional:
				b.WriteString(value[j : end+1])
				unresolved = true
			}
		}
		i = end + 1
	}
}

// expandYarn interpolates environment variables as yarn 2+ does in
// .yarnrc.yml: ${NAME}, ${NAME:-fallback}, and ${NAME-fallback}. An empty
// variable counts as unset.
func expandYarn(value string, env func(string) string) string {
	var b strings.Builder
	for {
		start := strings.Index(value, "${")
		if start < 0 {
			return b.String() + value
		}
		end := strings.IndexByte(value[start:], '}')
		if end < 0 {
			return b.String() + value
		}
		b.WriteString(value[:start])
		expr := value[start+2 : start+end]
		name, fallback := expr, ""
		if i := strings.Index(expr, ":-"); i >= 0 {
			name, fallback = expr[:i], expr[i+2:]
		} else if i := strings.IndexByte(expr, '-'); i >= 0 {
			name, fallback = expr[:i], expr[i+1:]
		}
		if v := env(name); v != "" {
			b.WriteString(v)
		} else {
			b.WriteString(fallback)
		}
		value = value[start+end+1:]
	}
}

// expandDollar interpolates $NAME and ${NAME}, as bunfig.toml does.
func expandDollar(value string, env func(string) string) string {
	return os.Expand(value, env)
}

// applyYarnrc applies yarn 1.x's .yarnrc files: registry and
// "@scope:registry" lines of the form `key "value"`.
func (c *registryClient) applyYarnrc(cfg *registryConfig, dir string) {
	for _, path := range c.yarnrcFiles(dir) {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(data), "\n") {
			line = strings.TrimSpace(line)
			if line == "" || line[0] == '#' {
				continue
			}
			key, value := splitYarnrcLine(line)
			switch {
			case key == "registry" && value != "":
				cfg.setRegistry(value, path)
			case strings.HasPrefix(key, "@") && strings.HasSuffix(key, ":registry") && value != "":
				cfg.setScope(strings.TrimSuffix(key, ":registry"), value, path)
			}
		}
	}
}

// splitYarnrcLine splits `key value` where either may be double-quoted.
func splitYarnrcLine(line string) (key, value string) {
	if strings.HasPrefix(line, `"`) {
		if end := strings.IndexByte(line[1:], '"'); end >= 0 {
			key, value = line[1:end+1], line[end+2:]
		}
	} else if sp := strings.IndexAny(line, " \t"); sp > 0 {
		key, value = line[:sp], line[sp:]
	} else {
		return line, ""
	}
	value = strings.TrimSpace(value)
	if unq, err := strconv.Unquote(value); err == nil {
		value = unq
	}
	return key, value
}

// applyYarnrcYML applies yarn 2+'s .yarnrc.yml files and YARN_NPM_*
// variables, over the defaults gates names.
func (c *registryClient) applyYarnrcYML(cfg *registryConfig, dir string, gates yarnGates) {
	if gates.byDefault {
		cfg.gate = releaseGate{min: yarnDefaultReleaseAge, byDefault: "yarn 4.15 and later"}
	}
	files := c.yarnrcYMLFiles(dir)
	expand := func(s string) string { return expandYarn(s, c.env) }
	type scopeConf struct{ server, auth, from string }
	var (
		explicit   bool
		globalAuth string
		scopes     = map[string]*scopeConf{}
		registries = map[string]string{}
		scopeGates = map[string]string{} // by scope as written; "" for one with no gate
	)
	authFrom := func(node *yamlNode) string {
		if token := node.str("npmAuthToken"); token != "" {
			return "Bearer " + expand(token)
		}
		if ident := node.str("npmAuthIdent"); ident != "" {
			return identAuth(expand(ident))
		}
		return ""
	}
	for _, path := range files {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		doc := parseYAMLite(data)
		if server := doc.str("npmRegistryServer"); server != "" {
			cfg.setRegistry(expand(server), path)
			explicit = true
		}
		if auth := authFrom(doc); auth != "" {
			globalAuth = auth
		}
		if node := doc.get("npmScopes"); node != nil && node.isMap {
			for _, name := range node.keys {
				entry := node.values[name]
				if gate := entry.str("npmMinimalAgeGate"); gate != "" || scopeGates[name] == "" {
					scopeGates[name] = expand(gate)
				}
				sc := scopes["@"+strings.TrimPrefix(name, "@")]
				if sc == nil {
					sc = &scopeConf{}
					scopes["@"+strings.TrimPrefix(name, "@")] = sc
				}
				if server := entry.str("npmRegistryServer"); server != "" {
					sc.server, sc.from = withSlash(expand(server)), path
				}
				if auth := authFrom(entry); auth != "" {
					sc.auth = auth
				}
			}
		}
		if node := doc.get("npmRegistries"); node != nil && node.isMap {
			for _, name := range node.keys {
				if key := registryKey(expand(name)); key != "" {
					if auth := authFrom(node.values[name]); auth != "" {
						registries[key] = auth
					}
				}
			}
		}
		if gate := doc.str("npmMinimalAgeGate"); gate != "" {
			cfg.gate.set(parseYarnDuration(expand(gate)))
		}
		if doc.get("npmPreapprovedPackages") != nil {
			cfg.gate.exclude = doc.list("npmPreapprovedPackages")
		}
	}
	if server := c.env("YARN_NPM_REGISTRY_SERVER"); server != "" {
		cfg.setRegistry(server, "YARN_NPM_REGISTRY_SERVER")
		explicit = true
	}
	if token := c.env("YARN_NPM_AUTH_TOKEN"); token != "" {
		globalAuth = "Bearer " + token
	} else if ident := c.env("YARN_NPM_AUTH_IDENT"); ident != "" {
		globalAuth = identAuth(ident)
	}
	if gate := c.env("YARN_NPM_MINIMAL_AGE_GATE"); gate != "" {
		cfg.gate.set(parseYarnDuration(gate))
	}
	if gates.scopes {
		cfg.setYarnScopeGates(scopeGates, gates.unsure)
	}

	for key, auth := range registries {
		cfg.auth[key] = auth
	}
	for scope, sc := range scopes {
		server := sc.server
		if server != "" {
			cfg.setScope(scope, server, sc.from)
		} else {
			server = cfg.registry
		}
		auth := sc.auth
		if auth == "" && server != DefaultRegistry {
			auth = globalAuth
		}
		if key := registryKey(server); auth != "" && key != "" {
			if _, set := cfg.auth[key]; !set || sc.auth != "" {
				cfg.auth[key] = auth
			}
		}
	}
	if key := registryKey(cfg.registry); explicit && globalAuth != "" && key != "" {
		if _, set := cfg.auth[key]; !set {
			cfg.auth[key] = globalAuth
		}
	}
}

// identAuth is yarn's npmAuthIdent header: "user:password" is encoded,
// anything else is taken as already encoded.
func identAuth(ident string) string {
	if user, password, ok := strings.Cut(ident, ":"); ok {
		return fetch.BasicAuth(user, password)
	}
	return "Basic " + ident
}

// parseYarnDuration reads yarn's npmMinimalAgeGate: a bare number is minutes;
// a number with a unit (ms, s, m, h, d, w) is that long.
func parseYarnDuration(s string) time.Duration {
	s = strings.TrimSpace(s)
	units := []struct {
		suffix string
		unit   time.Duration
	}{{"ms", time.Millisecond}, {"s", time.Second}, {"m", time.Minute}, {"h", time.Hour}, {"d", 24 * time.Hour}, {"w", 7 * 24 * time.Hour}}
	for _, u := range units {
		if number, ok := strings.CutSuffix(s, u.suffix); ok {
			if _, err := strconv.ParseFloat(number, 64); err == nil {
				return parseCount(number, u.unit)
			}
		}
	}
	return parseCount(s, time.Minute)
}

// applyPnpmGate reads minimumReleaseAge (minutes) and
// minimumReleaseAgeExclude from the nearest pnpm-workspace.yaml.
func applyPnpmGate(cfg *registryConfig, dir string) {
	for d := dir; ; d = filepath.Dir(d) {
		data, err := os.ReadFile(filepath.Join(d, "pnpm-workspace.yaml"))
		if err == nil {
			doc := parseYAMLite(data)
			cfg.gate.min = parseCount(doc.str("minimumReleaseAge"), time.Minute)
			cfg.gate.exclude = doc.list("minimumReleaseAgeExclude")
			return
		}
		if filepath.Dir(d) == d {
			return
		}
	}
}

// applyBunfig applies the global .bunfig.toml and then the nearest
// bunfig.toml: [install] registry, [install.scopes], minimumReleaseAge
// (seconds), and minimumReleaseAgeExcludes.
func (c *registryClient) applyBunfig(cfg *registryConfig, dir string) {
	for _, path := range c.bunfigFiles(dir) {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		// Bun refuses a bunfig.toml that is not valid TOML, so guget
		// ignores it too.
		var doc map[string]any
		if toml.Decode(data, &doc) != nil {
			continue
		}
		install, _ := doc["install"].(map[string]any)
		if install == nil {
			continue
		}
		if value, ok := install["registry"]; ok {
			if reg, auth := c.bunRegistry(value); reg != "" {
				cfg.setRegistry(reg, path)
				if auth != "" {
					cfg.auth[registryKey(reg)] = auth
				}
			}
		}
		if scopes, ok := install["scopes"].(map[string]any); ok {
			for name, value := range scopes {
				if reg, auth := c.bunRegistry(value); reg != "" {
					cfg.setScope("@"+strings.TrimPrefix(name, "@"), reg, path)
					if auth != "" {
						cfg.auth[registryKey(reg)] = auth
					}
				}
			}
		}
		switch age := install["minimumReleaseAge"].(type) {
		case int64:
			cfg.gate.min = time.Duration(max(age, 0)) * time.Second
		case float64:
			cfg.gate.min = parseCount(strconv.FormatFloat(age, 'f', -1, 64), time.Second)
		}
		if excludes, ok := install["minimumReleaseAgeExcludes"].([]any); ok {
			cfg.gate.exclude = nil
			for _, item := range excludes {
				if s, ok := item.(string); ok {
					cfg.gate.exclude = append(cfg.gate.exclude, s)
				}
			}
		}
	}
	if reg := c.env("BUN_CONFIG_REGISTRY"); reg != "" {
		cfg.setRegistry(reg, "BUN_CONFIG_REGISTRY")
	}
}

// bunRegistry reads a bunfig registry value: a URL, which may carry
// "user:password@", or a table with url and token or username and password.
func (c *registryClient) bunRegistry(value any) (registry, auth string) {
	expand := func(s string) string { return expandDollar(s, c.env) }
	var raw string
	switch v := value.(type) {
	case string:
		raw = expand(v)
	case map[string]any:
		raw, _ = v["url"].(string)
		raw = expand(raw)
		if token, _ := v["token"].(string); token != "" {
			auth = "Bearer " + expand(token)
		} else if user, _ := v["username"].(string); user != "" {
			password, _ := v["password"].(string)
			auth = fetch.BasicAuth(expand(user), expand(password))
		}
	default:
		return "", ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "", ""
	}
	if u.User != nil {
		if auth == "" {
			password, _ := u.User.Password()
			auth = fetch.BasicAuth(u.User.Username(), password)
		}
		u.User = nil
	}
	return withSlash(u.String()), auth
}

func withSlash(s string) string {
	if !strings.HasSuffix(s, "/") {
		return s + "/"
	}
	return s
}
