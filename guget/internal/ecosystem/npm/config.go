package npm

import (
	"bufio"
	"encoding/base64"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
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
)

// registryConfig is the registry configuration that applies to one project
// directory for one package manager: the default registry, per-scope
// registries, credentials per registry path, and the release-age gate.
//
// Sources, lowest precedence first:
//
//   - npm, pnpm, deno: the built-in default, ~/.npmrc (or the file
//     npm_config_userconfig names), the nearest project .npmrc found by
//     searching upward, then npm_config_registry. npm's own order puts
//     environment variables above every .npmrc.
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
	gate     releaseGate
}

func newRegistryConfig() *registryConfig {
	return &registryConfig{registry: DefaultRegistry, scopes: map[string]string{}, auth: map[string]string{}}
}

func (c *registryConfig) registryFor(name string) string {
	if scope := scopeOf(name); scope != "" {
		if reg, ok := c.scopes[scope]; ok {
			return reg
		}
	}
	return c.registry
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
// configured "//host/path/" prefix of the URL without its scheme.
func (c *registryConfig) authorization(registry string) string {
	key := registryKey(registry)
	if key == "" {
		return ""
	}
	best := ""
	for prefix := range c.auth {
		if strings.HasPrefix(key, prefix) && len(prefix) > len(best) {
			best = prefix
		}
	}
	return c.auth[best]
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
	return c.config(filepath.Dir(project.Manifest), c.projectFlavor(project))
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
	if flavor == flavorYarnBerry {
		c.applyYarnrcYML(cfg, dir)
	} else {
		npmMinAge := c.applyNpmrcFiles(cfg, dir)
		switch flavor {
		case flavorNPM:
			cfg.gate.min = npmMinAge
		case flavorPnpm:
			applyPnpmGate(cfg, dir)
		case flavorYarn:
			c.applyYarnrc(cfg, dir)
		case flavorBun:
			c.applyBunfig(cfg, dir)
		}
	}
	c.configs[key] = cfg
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
	userrc := firstEnv(c.env, "NPM_CONFIG_USERCONFIG", "npm_config_userconfig")
	if userrc == "" && c.home != "" {
		userrc = filepath.Join(c.home, ".npmrc")
	}
	if userrc != "" {
		out = append(out, userrc)
	}
	inAncestors(".npmrc")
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

// applyNpmrcFiles applies the user .npmrc, the nearest project .npmrc, and
// npm_config_* variables. It returns npm's min-release-age, which is in days.
func (c *registryClient) applyNpmrcFiles(cfg *registryConfig, dir string) time.Duration {
	var minAge time.Duration
	userrc := c.env("NPM_CONFIG_USERCONFIG")
	if userrc == "" {
		userrc = c.env("npm_config_userconfig")
	}
	if userrc == "" && c.home != "" {
		userrc = filepath.Join(c.home, ".npmrc")
	}
	if userrc != "" {
		c.applyNpmrc(cfg, userrc, &minAge)
	}
	for d := dir; ; d = filepath.Dir(d) {
		path := filepath.Join(d, ".npmrc")
		if path != userrc && fileExists(path) {
			c.applyNpmrc(cfg, path, &minAge)
			break
		}
		if filepath.Dir(d) == d {
			break
		}
	}
	if reg := firstEnv(c.env, "npm_config_registry", "NPM_CONFIG_REGISTRY"); reg != "" {
		cfg.registry = withSlash(reg)
	}
	if days := firstEnv(c.env, "npm_config_min_release_age", "NPM_CONFIG_MIN_RELEASE_AGE"); days != "" {
		minAge = parseCount(days, 24*time.Hour)
	}
	return minAge
}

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

func (c *registryClient) applyNpmrc(cfg *registryConfig, path string, minAge *time.Duration) {
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || line[0] == '#' || line[0] == ';' {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		value = expandBraces(strings.Trim(strings.TrimSpace(value), `"'`), c.env)
		switch {
		case key == "registry":
			cfg.registry = withSlash(value)
		case key == "min-release-age":
			*minAge = parseCount(value, 24*time.Hour)
		case strings.HasPrefix(key, "@") && strings.HasSuffix(key, ":registry"):
			cfg.scopes[strings.TrimSuffix(key, ":registry")] = withSlash(value)
		case strings.HasPrefix(key, "//"):
			prefix, setting, ok := strings.Cut(key[2:], ":")
			if !ok {
				continue
			}
			prefix = "//" + withSlash(prefix)
			switch setting {
			case "_authToken":
				cfg.auth[prefix] = "Bearer " + value
			case "_auth":
				cfg.auth[prefix] = "Basic " + value
			case "_password":
				// Paired with username; decoded password per npm.
				if decoded, err := base64.StdEncoding.DecodeString(value); err == nil {
					if user := cfg.auth[prefix+"\x00user"]; user != "" {
						cfg.auth[prefix] = basicAuth(user, string(decoded))
					}
				}
			case "username":
				cfg.auth[prefix+"\x00user"] = value
			}
		}
	}
}

func basicAuth(user, password string) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+password))
}

// expandBraces replaces ${VAR} with the environment value, as npm does in
// .npmrc.
func expandBraces(value string, env func(string) string) string {
	for {
		start := strings.Index(value, "${")
		if start < 0 {
			return value
		}
		end := strings.IndexByte(value[start:], '}')
		if end < 0 {
			return value
		}
		value = value[:start] + env(value[start+2:start+end]) + value[start+end+1:]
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
	var files []string
	if c.home != "" {
		files = append(files, filepath.Join(c.home, ".yarnrc"))
	}
	for _, d := range ancestors(dir) {
		if path := filepath.Join(d, ".yarnrc"); len(files) == 0 || path != files[0] {
			files = append(files, path)
		}
	}
	for _, path := range files {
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
				cfg.registry = withSlash(value)
			case strings.HasPrefix(key, "@") && strings.HasSuffix(key, ":registry") && value != "":
				cfg.scopes[strings.TrimSuffix(key, ":registry")] = withSlash(value)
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
// variables.
func (c *registryClient) applyYarnrcYML(cfg *registryConfig, dir string) {
	var files []string
	homeRC := ""
	if c.home != "" {
		homeRC = filepath.Join(c.home, ".yarnrc.yml")
		files = append(files, homeRC)
	}
	for _, d := range ancestors(dir) {
		if path := filepath.Join(d, ".yarnrc.yml"); path != homeRC {
			files = append(files, path)
		}
	}
	expand := func(s string) string { return expandYarn(s, c.env) }
	type scopeConf struct{ server, auth string }
	var (
		explicit   bool
		globalAuth string
		scopes     = map[string]*scopeConf{}
		registries = map[string]string{}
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
			cfg.registry, explicit = withSlash(expand(server)), true
		}
		if auth := authFrom(doc); auth != "" {
			globalAuth = auth
		}
		if node := doc.get("npmScopes"); node != nil && node.isMap {
			for _, name := range node.keys {
				entry := node.values[name]
				sc := scopes["@"+strings.TrimPrefix(name, "@")]
				if sc == nil {
					sc = &scopeConf{}
					scopes["@"+strings.TrimPrefix(name, "@")] = sc
				}
				if server := entry.str("npmRegistryServer"); server != "" {
					sc.server = withSlash(expand(server))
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
			cfg.gate.min = parseYarnDuration(expand(gate))
		}
		if doc.get("npmPreapprovedPackages") != nil {
			cfg.gate.exclude = doc.list("npmPreapprovedPackages")
		}
	}
	if server := c.env("YARN_NPM_REGISTRY_SERVER"); server != "" {
		cfg.registry, explicit = withSlash(server), true
	}
	if token := c.env("YARN_NPM_AUTH_TOKEN"); token != "" {
		globalAuth = "Bearer " + token
	} else if ident := c.env("YARN_NPM_AUTH_IDENT"); ident != "" {
		globalAuth = identAuth(ident)
	}
	if gate := c.env("YARN_NPM_MINIMAL_AGE_GATE"); gate != "" {
		cfg.gate.min = parseYarnDuration(gate)
	}

	for key, auth := range registries {
		cfg.auth[key] = auth
	}
	for scope, sc := range scopes {
		server := sc.server
		if server != "" {
			cfg.scopes[scope] = server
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
		return basicAuth(user, password)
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
	var files []string
	if xdg := c.env("XDG_CONFIG_HOME"); filepath.IsAbs(xdg) {
		files = append(files, filepath.Join(xdg, ".bunfig.toml"))
	} else if c.home != "" {
		files = append(files, filepath.Join(c.home, ".bunfig.toml"))
	}
	for d := dir; ; d = filepath.Dir(d) {
		if path := filepath.Join(d, "bunfig.toml"); fileExists(path) {
			files = append(files, path)
			break
		}
		if filepath.Dir(d) == d {
			break
		}
	}
	for _, path := range files {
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
				cfg.registry = reg
				if auth != "" {
					cfg.auth[registryKey(reg)] = auth
				}
			}
		}
		if scopes, ok := install["scopes"].(map[string]any); ok {
			for name, value := range scopes {
				if reg, auth := c.bunRegistry(value); reg != "" {
					cfg.scopes["@"+strings.TrimPrefix(name, "@")] = reg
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
		cfg.registry = withSlash(reg)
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
			auth = basicAuth(expand(user), expand(password))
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
			auth = basicAuth(u.User.Username(), password)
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
