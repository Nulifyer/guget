package cargo

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/nulifyer/guget/internal/toml"
)

// This file reads Cargo's configuration the way Cargo does
// (https://doc.rust-lang.org/cargo/reference/config.html, and
// src/cargo/util/context/mod.rs at cargo 0.101.0): .cargo/config.toml in the
// project's folder and every folder above it, then $CARGO_HOME, each with the
// files its `include` names, and environment variables over all of them.

type registryConfig struct {
	Index string `toml:"index"`
	Token string `toml:"token"`
	// MinPublishAge holds back versions published more recently.
	MinPublishAge string `toml:"min-publish-age"`
	// CredentialProvider is a string ("cargo:token") or an array of the
	// program and its arguments.
	CredentialProvider any `toml:"credential-provider"`
}

type sourceConfig struct {
	ReplaceWith   string `toml:"replace-with"`
	Registry      string `toml:"registry"`
	Directory     string `toml:"directory"`
	LocalRegistry string `toml:"local-registry"`
}

// configFile is what guget reads from one configuration file.
type configFile struct {
	Registries map[string]registryConfig `toml:"registries"`
	Sources    map[string]sourceConfig   `toml:"source"`
	Registry   struct {
		Default                   string   `toml:"default"`
		GlobalCredentialProviders []string `toml:"global-credential-providers"`
		GlobalMinPublishAge       string   `toml:"global-min-publish-age"`
	} `toml:"registry"`
	// Patch and Paths change where Cargo takes packages from.
	Patch map[string]any `toml:"patch"`
	Paths []string       `toml:"paths"`
	// CredentialAlias values are strings or arrays, as credential-provider.
	CredentialAlias map[string]any `toml:"credential-alias"`
	HTTP            struct {
		Proxy  *string `toml:"proxy"`
		CAInfo string  `toml:"cainfo"`
	} `toml:"http"`
	Resolver struct {
		IncompatibleRustVersions string `toml:"incompatible-rust-versions"`
	} `toml:"resolver"`
	Include any `toml:"include"`
}

// provider is a credential provider as configured.
type provider struct {
	// raw is the first word as written, which [credential-alias] matches.
	raw string
	// argv is the program and its arguments. A program written with a path
	// separator is relative to the folder that holds the .cargo folder
	// defining it, as Cargo's ConfigRelativePath resolves it.
	argv []string
	// projectFile is the project-level config file that defines the
	// provider, or "" when it comes from $CARGO_HOME or the environment.
	// guget does not run a program a project names: opening a cloned
	// repository must not run code from it.
	projectFile string
}

// cargoConfig is the part of Cargo's configuration guget reads, merged.
type cargoConfig struct {
	Registries map[string]registryConfig
	Sources    map[string]sourceConfig
	Registry   struct {
		// Default is the registry cargo add, cargo search, and cargo
		// publish use when none is named.
		Default string
	}
	// credentialTokens are the tokens in $CARGO_HOME/credentials.toml, by
	// registry name. They override tokens in configuration files.
	credentialTokens map[string]string
	// providers are registries.NAME.credential-provider by registry name.
	providers map[string]provider
	// global is registry.global-credential-providers, lowest priority
	// first: Cargo joins the lists of every file and tries the last entry
	// first.
	global  []provider
	aliases map[string]provider
	// proxy is http.proxy, nil when unset; an empty proxy turns proxies off.
	proxy *string
	// cainfo is the absolute path of http.cainfo, or empty.
	cainfo string
	// incompatibleRustVersions is resolver.incompatible-rust-versions.
	incompatibleRustVersions string
	// lockBlocker is a setting that stops guget writing Cargo.lock: a
	// [patch] or paths override, a min-publish-age.
	lockBlocker string
	// minPublishAge is registry.global-min-publish-age as written.
	minPublishAge string
	// origin records the file each registry, source, and registry.default
	// came from, for Registries; keys are "registries.NAME",
	// "source.NAME", and "registry.default".
	origin map[string]string
	// files are every configuration file read, includes too.
	files []string
	// warnings describe files Cargo would warn about or refuse.
	warnings []string
}

// replacement follows name's replace-with chain to the source Cargo uses.
func (c cargoConfig) replacement(name string) (string, bool) {
	current := name
	for range 16 { // a cycle is a configuration error; stop rather than spin
		next := c.Sources[current].ReplaceWith
		if next == "" {
			break
		}
		current = next
	}
	return current, current != name
}

// cargoHome is $CARGO_HOME, or ~/.cargo.
func (a *Adapter) cargoHome() string {
	if home := a.env("CARGO_HOME"); home != "" {
		return home
	}
	if a.home == "" {
		return ""
	}
	return filepath.Join(a.home, ".cargo")
}

// configPath is the file Cargo reads for name ("config", "credentials") in
// dir: the name without an extension when it exists, else name.toml.
// Cargo warns when both exist and are not the same file, and when only the
// old name does.
func configPath(dir, name string) (path, warning string) {
	plain := filepath.Join(dir, name)
	withExt := plain + ".toml"
	plainInfo, err := os.Stat(plain)
	if err != nil || plainInfo.IsDir() {
		if fileExists(withExt) {
			return withExt, ""
		}
		return "", ""
	}
	if extInfo, err := os.Stat(withExt); err == nil {
		if !os.SameFile(plainInfo, extInfo) {
			warning = fmt.Sprintf("both %s and %s exist; Cargo reads %s only, and so does guget", plain, withExt, plain)
		}
	} else {
		warning = fmt.Sprintf("%s is deprecated in favor of %s.toml; Cargo still reads it, and so does guget", plain, name)
	}
	return plain, warning
}

// cargoConfig merges the configuration that applies in dir as Cargo does: a
// directory's file overrides its parents', every one overrides
// $CARGO_HOME's, a file overrides the files it includes, and environment
// variables override files. Tokens in $CARGO_HOME/credentials.toml override
// tokens in configuration files.
func (a *Adapter) cargoConfig(dir string) cargoConfig {
	a.loadingMu.Lock()
	cfg, ok := a.loading[dir]
	a.loadingMu.Unlock()
	if ok {
		return cfg
	}
	cfg = a.readCargoConfig(dir)
	a.loadingMu.Lock()
	if a.loading != nil {
		a.loading[dir] = cfg
	}
	a.loadingMu.Unlock()
	return cfg
}

func (a *Adapter) readCargoConfig(dir string) cargoConfig {
	merged := cargoConfig{
		Registries: map[string]registryConfig{}, Sources: map[string]sourceConfig{},
		credentialTokens: map[string]string{}, providers: map[string]provider{}, aliases: map[string]provider{},
		origin: map[string]string{},
	}
	var files []string // nearest first
	seenDirs := map[string]bool{}
	for d := dir; ; d = filepath.Dir(d) {
		cargoDir := filepath.Join(d, ".cargo")
		if path, warning := configPath(cargoDir, "config"); path != "" {
			files = append(files, path)
			merged.warn(warning)
		}
		seenDirs[cleanPath(cargoDir)] = true
		if filepath.Dir(d) == d {
			break
		}
	}
	home := a.cargoHome()
	if home != "" && !seenDirs[cleanPath(home)] {
		if path, warning := configPath(home, "config"); path != "" {
			files = append(files, path)
			merged.warn(warning)
		}
	}
	homeConfig := ""
	if home != "" {
		homeConfig, _ = configPath(home, "config")
	}
	for i := len(files) - 1; i >= 0; i-- {
		merged.load(files[i], map[string]bool{}, sameFile(files[i], homeConfig))
	}
	if home != "" {
		if path, _ := configPath(home, "credentials"); path != "" {
			merged.loadCredentials(path)
		}
	}
	a.applyEnv(&merged, dir)
	return merged
}

// sameFile reports whether a and b name the same file, through symlinks
// and, on Windows, differences in letter case.
func sameFile(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	if a == b {
		return true
	}
	ai, errA := os.Stat(a)
	bi, errB := os.Stat(b)
	return errA == nil && errB == nil && os.SameFile(ai, bi)
}

func cleanPath(p string) string {
	if resolved, err := filepath.EvalSymlinks(p); err == nil {
		return resolved
	}
	return filepath.Clean(p)
}

func (c *cargoConfig) warn(warning string) {
	if warning != "" {
		c.warnings = append(c.warnings, warning)
	}
}

// load merges the file at path over c, after the files it includes, which
// it overrides. seen holds the files already loaded from the same top-level
// file: Cargo refuses an include cycle. user is true for $CARGO_HOME's
// config and the files it includes.
func (c *cargoConfig) load(path string, seen map[string]bool, user bool) {
	if seen[path] {
		c.warn(fmt.Sprintf("%s includes itself through `include`; Cargo refuses the cycle", path))
		return
	}
	seen[path] = true
	c.files = append(c.files, path)
	data, err := os.ReadFile(path)
	if err != nil {
		c.warn(describeErr(path, err))
		return
	}
	var f configFile
	if err := toml.Decode(data, &f); err != nil {
		c.warn(describeErr(path, err))
		return
	}
	includes, err := includePaths(f.Include, path)
	if err != nil {
		c.warn(fmt.Sprintf("%s: %v", path, err))
	}
	for _, inc := range includes {
		if !fileExists(inc.path) {
			if !inc.optional {
				c.warn(fmt.Sprintf("%s includes %s, which does not exist; Cargo refuses to run until it does", path, inc.path))
				c.files = append(c.files, inc.path) // watched, so creating it reloads
			}
			continue
		}
		c.load(inc.path, seen, user)
	}
	c.apply(f, path, user)
}

type include struct {
	path     string
	optional bool
}

// includePaths reads a file's `include`: an array of paths, or of tables
// with a path and an optional flag. Paths are relative to the including
// file's folder and must end in .toml.
func includePaths(v any, file string) ([]include, error) {
	if v == nil {
		return nil, nil
	}
	list, ok := v.([]any)
	if !ok {
		return nil, fmt.Errorf("`include` must be an array of paths or of tables")
	}
	var out []include
	for i, item := range list {
		var inc include
		switch item := item.(type) {
		case string:
			inc.path = item
		case map[string]any:
			p, ok := item["path"].(string)
			if !ok {
				return out, fmt.Errorf("include[%d] has no path", i)
			}
			inc.path = p
			if opt, ok := item["optional"]; ok {
				b, ok := opt.(bool)
				if !ok {
					return out, fmt.Errorf("include[%d].optional must be a boolean", i)
				}
				inc.optional = b
			}
		default:
			return out, fmt.Errorf("include[%d] must be a path or a table", i)
		}
		if filepath.Ext(inc.path) != ".toml" {
			return out, fmt.Errorf("include %q must end with .toml", inc.path)
		}
		if strings.ContainsAny(inc.path, "*?[]{}") {
			return out, fmt.Errorf("include %q must not use glob patterns or braces", inc.path)
		}
		if !filepath.IsAbs(inc.path) {
			inc.path = filepath.Join(filepath.Dir(file), filepath.FromSlash(inc.path))
		}
		out = append(out, inc)
	}
	return out, nil
}

// apply merges one file's values over c. user is true for $CARGO_HOME's
// config and the files it includes.
func (c *cargoConfig) apply(f configFile, path string, user bool) {
	root := filepath.Dir(filepath.Dir(path))
	parseProvider := func(v any, root string) (provider, bool) {
		p, ok := parseProvider(v, root)
		if !user {
			p.projectFile = path
		}
		return p, ok
	}
	for name, r := range f.Registries {
		prev := c.Registries[name]
		if r.Index != "" {
			prev.Index = r.Index
			c.origin["registries."+name] = path
		}
		if r.Token != "" {
			prev.Token = r.Token
		}
		c.Registries[name] = prev
		if p, ok := parseProvider(r.CredentialProvider, root); ok {
			c.providers[name] = p // the nearest list wins whole
		}
	}
	for name, src := range f.Sources {
		c.Sources[name] = src // a nearer file's definition wins whole
		c.origin["source."+name] = path
	}
	if f.Registry.Default != "" {
		c.Registry.Default = f.Registry.Default
		c.origin["registry.default"] = path
	}
	for _, s := range f.Registry.GlobalCredentialProviders {
		if p, ok := parseProvider(s, root); ok {
			c.global = append(c.global, p)
		}
	}
	for name, v := range f.CredentialAlias {
		if p, ok := parseProvider(v, root); ok {
			c.aliases[name] = p
		}
	}
	if f.HTTP.Proxy != nil {
		c.proxy = f.HTTP.Proxy
	}
	if f.HTTP.CAInfo != "" {
		c.cainfo = resolveConfigPath(f.HTTP.CAInfo, root)
	}
	if f.Resolver.IncompatibleRustVersions != "" {
		c.incompatibleRustVersions = f.Resolver.IncompatibleRustVersions
	}
	switch {
	case len(f.Patch) > 0:
		c.lockBlocker = path + " has a [patch] table"
	case len(f.Paths) > 0:
		c.lockBlocker = path + " sets paths overrides"
	case f.Registry.GlobalMinPublishAge != "":
		c.lockBlocker = "a min-publish-age is set"
	}
	if f.Registry.GlobalMinPublishAge != "" {
		c.minPublishAge = f.Registry.GlobalMinPublishAge
	}
	for _, r := range f.Registries {
		if r.MinPublishAge != "" {
			c.lockBlocker = "a min-publish-age is set"
		}
	}
}

// loadCredentials merges $CARGO_HOME/credentials.toml, which Cargo lays
// over the rest of the configuration when it needs a token. The old layout
// kept crates.io's token at the top level, which guget does not need.
func (c *cargoConfig) loadCredentials(path string) {
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}
	var f configFile
	if toml.Decode(data, &f) != nil {
		return
	}
	root := filepath.Dir(filepath.Dir(path))
	for name, r := range f.Registries {
		if r.Token != "" {
			c.credentialTokens[name] = r.Token
		}
		if p, ok := parseProvider(r.CredentialProvider, root); ok {
			c.providers[name] = p
		}
	}
}

// applyEnv lays the CARGO_* variables guget reads over c. A relative path in
// a variable is relative to dir, as Cargo takes it relative to the folder
// it runs in.
func (a *Adapter) applyEnv(c *cargoConfig, dir string) {
	if v := a.env("CARGO_HTTP_PROXY"); v != "" {
		c.proxy = &v
	}
	if v := a.env("CARGO_HTTP_CAINFO"); v != "" {
		c.cainfo = resolveConfigPath(v, dir)
	}
	if v := a.env("CARGO_RESOLVER_INCOMPATIBLE_RUST_VERSIONS"); v != "" {
		c.incompatibleRustVersions = v
	}
	// An environment list joins the files' lists, after them.
	for _, word := range strings.Fields(a.env("CARGO_REGISTRY_GLOBAL_CREDENTIAL_PROVIDERS")) {
		if p, ok := parseProvider(word, dir); ok {
			c.global = append(c.global, p)
		}
	}
}

// resolveConfigPath is a path value from configuration, made absolute
// against root.
func resolveConfigPath(p, root string) string {
	if filepath.IsAbs(p) {
		return p
	}
	return filepath.Join(root, filepath.FromSlash(p))
}

// parseProvider reads a credential provider value: a string split on
// whitespace into the program and its arguments, or an array of them.
func parseProvider(v any, root string) (provider, bool) {
	var words []string
	switch v := v.(type) {
	case string:
		words = strings.Fields(v)
	case []any:
		for _, w := range v {
			s, ok := w.(string)
			if !ok {
				return provider{}, false
			}
			words = append(words, s)
		}
	}
	if len(words) == 0 {
		return provider{}, false
	}
	p := provider{raw: words[0], argv: append([]string(nil), words...)}
	p.argv[0] = resolveProgram(words[0], root)
	return p, true
}

// resolveProgram is a program named in configuration: a bare name is
// looked up on PATH when run, and a name with a path separator is relative
// to root.
func resolveProgram(name, root string) string {
	if strings.Contains(name, "/") || (runtime.GOOS == "windows" && strings.Contains(name, `\`)) {
		return resolveConfigPath(name, root)
	}
	return name
}

// registryToken is the token cargo:token gives a named registry: from
// CARGO_REGISTRIES_<NAME>_TOKEN, credentials.toml, or the configuration.
func (a *Adapter) registryToken(cfg cargoConfig, name string) string {
	if name == "" {
		return ""
	}
	if token := a.env("CARGO_REGISTRIES_" + envName(name) + "_TOKEN"); token != "" {
		return token
	}
	if token := cfg.credentialTokens[name]; token != "" {
		return token
	}
	return cfg.Registries[name].Token
}

// envName is a registry name as Cargo spells it in environment variables.
func envName(name string) string {
	return strings.ToUpper(strings.ReplaceAll(name, "-", "_"))
}

// registryIndexOf is the index URL configured for a named registry.
func (a *Adapter) registryIndexOf(cfg cargoConfig, name string) string {
	if index := a.env("CARGO_REGISTRIES_" + envName(name) + "_INDEX"); index != "" {
		return index
	}
	return cfg.Registries[name].Index
}

// registryNameOf is the name Cargo gives the registry whose index is index,
// to find its credentials: a CARGO_REGISTRIES_<NAME>_INDEX variable naming
// it, else a [registries] entry. It is empty when none or several do.
func (a *Adapter) registryNameOf(cfg cargoConfig, index string) string {
	want := canonicalIndex(index)
	var names []string
	for _, kv := range a.environ() {
		key, value, _ := strings.Cut(kv, "=")
		upper, ok := strings.CutPrefix(key, "CARGO_REGISTRIES_")
		if !ok {
			continue
		}
		if upper, ok = strings.CutSuffix(upper, "_INDEX"); ok && upper != "" && canonicalIndex(value) == want {
			names = append(names, strings.ToLower(upper))
		}
	}
	if len(names) == 0 {
		for name, r := range cfg.Registries {
			if r.Index != "" && canonicalIndex(r.Index) == want {
				names = append(names, name)
			}
		}
	}
	if len(names) != 1 {
		return ""
	}
	return names[0]
}

// canonicalIndex compares index URLs as Cargo's CanonicalUrl does, without
// a trailing slash.
func canonicalIndex(index string) string {
	return strings.TrimSuffix(strings.TrimSpace(index), "/")
}
