package pypi

import (
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem/creds"
	"github.com/nulifyer/guget/internal/ecosystem/fetch"
	"github.com/nulifyer/guget/internal/toml"
)

// Credentials come from the places pip, uv, Poetry, and PDM read them. The
// index URL itself wins, then the tool's own settings for a named index
// (uv's UV_INDEX_<NAME>_USERNAME and _PASSWORD; Poetry's http-basic entries
// in POETRY_HTTP_BASIC_<NAME>_* or its config.toml and auth.toml; PDM's
// username and password for a source). When those give no password, each
// tool goes on in its own order:
//
//   - uv: .netrc, the uv auth login store, then the keyring when
//     keyring-provider = "subprocess" and a username is known (or the index
//     has authenticate = "always").
//   - pip: .netrc, then the keyring unless keyring-provider = "disabled";
//     with the default provider, pip asks the keyring only after the index
//     answers 401.
//   - Poetry: the keyring (unless keyring.enabled is false), then .netrc.
//   - PDM: the keyring, then .netrc.
//
// The keyring is the keyring command on PATH, as uv's subprocess provider
// runs it. Credentials are sent only to the host of the index they belong
// to, and never to PyPI.

// keyringAsk is when a tool asks the keyring for an index's credentials.
type keyringAsk int

const (
	askNever keyringAsk = iota
	askAlways
	askOn401
)

// indexAuth is what Load learned about an index's credentials besides a
// complete username and password.
type indexAuth struct {
	// user is a username known without a password.
	user string
	// keyring is how the tool asks the keyring, or nil.
	keyring *keyringPlan
	// uvStore is set for an index of a uv project: uv reads the uv auth
	// login store.
	uvStore bool
}

// credentialPlan records, for each index in refs, the credentials tool's
// settings give it and how tool asks the keyring for the rest. configInputs
// lists the files it reads.
func (a *Adapter) credentialPlan(tool string, refs []indexRef, ask keyringAsk) {
	var lookup func(ref indexRef) (user, pass string)
	switch tool {
	case "uv":
		lookup = func(ref indexRef) (string, string) { return a.uvIndexCredentials(ref.name) }
	case "poetry":
		cfg := a.readPoetryAuth()
		lookup = func(ref indexRef) (string, string) { return a.poetryCredentials(cfg, ref.name) }
	case "pdm":
		lookup = func(ref indexRef) (string, string) { return ref.user, ref.pass }
	default:
		lookup = func(indexRef) (string, string) { return "", "" }
	}
	for _, ref := range refs {
		if ref.url == "" {
			continue
		}
		clean := a.source(ref.url)
		if publicIndex(clean) {
			continue
		}
		u, err := url.Parse(ref.url)
		if err != nil {
			continue
		}
		a.mu.Lock()
		ia := a.indexAuth[clean]
		a.mu.Unlock()
		if u.User == nil {
			user, pass := "", ""
			if ref.name != "" || tool == "pdm" {
				user, pass = lookup(ref)
			}
			switch {
			case pass != "":
				a.mu.Lock()
				a.auth[clean] = fetch.BasicAuth(user, pass)
				a.mu.Unlock()
			case user != "":
				ia.user = user
			}
		}
		ia.uvStore = tool == "uv"
		ia.keyring = nil
		if ask != askNever {
			u.User = nil
			ia.keyring = &keyringPlan{tool: tool, name: ref.name, url: u.String(), always: ref.always, on401: ask == askOn401}
		}
		a.mu.Lock()
		a.indexAuth[clean] = ia
		a.mu.Unlock()
	}
}

// pipKeyringAsk is when pip asks the keyring: PIP_KEYRING_PROVIDER or
// pip.conf's keyring-provider, "auto" by default. pip's auto provider is
// used only on a 401, and only when pip may prompt, which an interactive
// pip install does.
func (a *Adapter) pipKeyringAsk(s settings) keyringAsk {
	switch firstNonEmpty(a.env("PIP_KEYRING_PROVIDER"), s.pipKeyring, "auto") {
	case "disabled":
		return askNever
	case "import", "subprocess":
		// guget asks before the first request: the keyring holds the
		// credentials pip would send after its 401.
		return askAlways
	}
	return askOn401
}

// poetryKeyringEnabled is Poetry's keyring.enabled setting:
// POETRY_KEYRING_ENABLED, or [keyring] enabled in config.toml; on by
// default.
func (a *Adapter) poetryKeyringEnabled() bool {
	if v := strings.ToLower(a.env("POETRY_KEYRING_ENABLED")); v != "" {
		return v != "false" && v != "0" && v != "no"
	}
	dir := a.poetryConfigDir()
	if dir == "" {
		return true
	}
	data, err := os.ReadFile(filepath.Join(dir, "config.toml"))
	if err != nil {
		return true
	}
	var doc map[string]any
	if toml.Decode(data, &doc) != nil {
		return true
	}
	if kr, ok := doc["keyring"].(map[string]any); ok {
		if enabled, ok := kr["enabled"].(bool); ok {
			return enabled
		}
	}
	return true
}

// uvEnvName is uv's form of an index name in an environment variable:
// upper case, with every character other than a letter or digit as "_".
func uvEnvName(name string) string {
	b := []byte(name)
	for i, c := range b {
		switch {
		case c >= 'a' && c <= 'z':
			b[i] = c - 'a' + 'A'
		case c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		default:
			b[i] = '_'
		}
	}
	return string(b)
}

// uvIndexCredentials reads UV_INDEX_<NAME>_USERNAME and _PASSWORD. A
// username alone leaves the password to .netrc, the uv auth login store,
// or the keyring.
func (a *Adapter) uvIndexCredentials(name string) (user, pass string) {
	prefix := "UV_INDEX_" + uvEnvName(name)
	return a.env(prefix + "_USERNAME"), a.env(prefix + "_PASSWORD")
}

// poetryAuth is the http-basic table of Poetry's config.toml and auth.toml,
// by repository name; auth.toml's fields win.
type poetryAuth map[string]map[string]string

// poetryConfigDir is where Poetry keeps config.toml and auth.toml:
// POETRY_CONFIG_DIR, or the platform's user configuration directory.
func (a *Adapter) poetryConfigDir() string {
	if dir := a.env("POETRY_CONFIG_DIR"); dir != "" {
		return dir
	}
	switch a.goos {
	case "windows":
		if dir := a.env("APPDATA"); dir != "" {
			return filepath.Join(dir, "pypoetry")
		}
		return ""
	case "darwin":
		if a.home == "" {
			return ""
		}
		return filepath.Join(a.home, "Library", "Application Support", "pypoetry")
	}
	if dir := a.userConfigDir(); dir != "" {
		return filepath.Join(dir, "pypoetry")
	}
	return ""
}

// poetryAuthFiles are Poetry's config.toml and auth.toml, in the order it
// merges them.
func (a *Adapter) poetryAuthFiles() []string {
	dir := a.poetryConfigDir()
	if dir == "" {
		return nil
	}
	return []string{filepath.Join(dir, "config.toml"), filepath.Join(dir, "auth.toml")}
}

func (a *Adapter) readPoetryAuth() poetryAuth {
	out := poetryAuth{}
	for _, path := range a.poetryAuthFiles() {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		var doc map[string]any
		if toml.Decode(data, &doc) != nil {
			continue
		}
		basic, _ := doc["http-basic"].(map[string]any)
		for name, v := range basic {
			entry, _ := v.(map[string]any)
			for _, field := range []string{"username", "password"} {
				if s, ok := entry[field].(string); ok {
					if out[name] == nil {
						out[name] = map[string]string{}
					}
					out[name][field] = s
				}
			}
		}
	}
	return out
}

// poetryEnvName is Poetry's environment variable for a setting given as
// its keys: POETRY_ and the keys joined with "_", upper case, with "-" as
// "_". A repository name keeps its dots, as Poetry 2 does.
func poetryEnvName(keys ...string) string {
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = strings.ReplaceAll(strings.ToUpper(k), "-", "_")
	}
	return "POETRY_" + strings.Join(parts, "_")
}

// poetryCredentials is http-basic.<name>: each field from the environment
// when set there, else from the files. A missing password Poetry takes
// from the keyring.
func (a *Adapter) poetryCredentials(cfg poetryAuth, name string) (user, pass string) {
	field := func(f string) string {
		if v := a.env(poetryEnvName("http-basic", name, f)); v != "" {
			return v
		}
		return cfg[name][f]
	}
	return field("username"), field("password")
}

// netrcPath is the file pip, uv and Poetry read: NETRC, else ~/.netrc,
// else ~/_netrc.
func (a *Adapter) netrcPath() string {
	return creds.Path(a.env("NETRC"), a.home, ".netrc", "_netrc")
}

// netrcCache keeps the parsed file until it changes.
type netrcCache struct {
	path string
	mod  time.Time
	size int64
	n    creds.Lookup
}

// netrcAuth is the Authorization header .netrc gives for host, or "".
// withDefault also uses the default entry, which applies to any host.
func (a *Adapter) netrcAuth(host string, withDefault bool) string {
	path := a.netrcPath()
	if path == "" || host == "" {
		return ""
	}
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return ""
	}
	a.mu.Lock()
	c := a.netrc
	a.mu.Unlock()
	if c == nil || c.path != path || !c.mod.Equal(info.ModTime()) || c.size != info.Size() {
		data, err := os.ReadFile(path)
		if err != nil {
			return ""
		}
		c = &netrcCache{path: path, mod: info.ModTime(), size: info.Size(), n: creds.Python.Parse(data)}
		a.mu.Lock()
		a.netrc = c
		a.mu.Unlock()
	}
	user, pass, ok := c.n.Machine(host)
	if !ok && withDefault {
		user, pass, ok = c.n.Default()
	}
	if !ok || pass == "" {
		return ""
	}
	return fetch.BasicAuth(user, pass)
}

// hostOf is the host name of an index or file URL, without a port, which
// is how .netrc names machines.
func hostOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return u.Hostname()
}
