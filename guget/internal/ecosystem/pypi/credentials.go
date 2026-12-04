package pypi

import (
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem/fetch"
	"github.com/nulifyer/guget/internal/toml"
)

// Credentials come from the places pip, uv and Poetry read them, in this
// order: the index URL itself, the tool's own settings for a named index
// (uv's UV_INDEX_<NAME>_USERNAME and _PASSWORD; Poetry's http-basic entries
// in POETRY_HTTP_BASIC_<NAME>_* or its config.toml and auth.toml), then
// .netrc. A keyring is not read. Credentials are sent only to the host of
// the index they belong to.

// namedCredentials finds credentials for the named indexes in refs that
// carry none in their URL, the way tool does, and keeps them for the
// index. configInputs lists the files it reads.
func (a *Adapter) namedCredentials(tool string, refs []indexRef) {
	var lookup func(name string) (user, pass string, ok bool)
	switch tool {
	case "uv":
		lookup = a.uvIndexCredentials
	case "poetry":
		cfg := a.readPoetryAuth()
		lookup = func(name string) (string, string, bool) { return a.poetryCredentials(cfg, name) }
	default:
		return
	}
	for _, ref := range refs {
		if ref.name == "" || ref.url == "" {
			continue
		}
		if u, err := url.Parse(ref.url); err != nil || u.User != nil {
			continue
		}
		user, pass, ok := lookup(ref.name)
		if !ok {
			continue
		}
		clean := a.source(ref.url)
		a.mu.Lock()
		a.auth[clean] = fetch.BasicAuth(user, pass)
		a.mu.Unlock()
	}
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

// uvIndexCredentials reads UV_INDEX_<NAME>_USERNAME and _PASSWORD. uv needs
// the password from here; a username alone leaves it to .netrc.
func (a *Adapter) uvIndexCredentials(name string) (user, pass string, ok bool) {
	prefix := "UV_INDEX_" + uvEnvName(name)
	pass = a.env(prefix + "_PASSWORD")
	if pass == "" {
		return "", "", false
	}
	return a.env(prefix + "_USERNAME"), pass, true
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
// when set there, else from the files. Poetry sends whichever of the two
// it has, the other empty; a missing password it would otherwise take
// from a keyring, which guget does not read.
func (a *Adapter) poetryCredentials(cfg poetryAuth, name string) (user, pass string, ok bool) {
	field := func(f string) string {
		if v := a.env(poetryEnvName("http-basic", name, f)); v != "" {
			return v
		}
		return cfg[name][f]
	}
	user, pass = field("username"), field("password")
	if user == "" && pass == "" {
		return "", "", false
	}
	return user, pass, true
}

// netrcPath is the file pip, uv and Poetry read: NETRC, else ~/.netrc,
// else ~/_netrc.
func (a *Adapter) netrcPath() string {
	if p := a.env("NETRC"); p != "" {
		return p
	}
	if a.home == "" {
		return ""
	}
	path := filepath.Join(a.home, ".netrc")
	if !fileExists(path) {
		if alt := filepath.Join(a.home, "_netrc"); fileExists(alt) {
			return alt
		}
	}
	return path
}

// netrc is a parsed .netrc: login and password by machine, and the default
// entry's.
type netrc struct {
	hosts map[string][2]string
	def   *[2]string
}

// netrcCache keeps the parsed file until it changes.
type netrcCache struct {
	path string
	mod  time.Time
	size int64
	n    netrc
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
		c = &netrcCache{path: path, mod: info.ModTime(), size: info.Size(), n: parseNetrc(data)}
		a.mu.Lock()
		a.netrc = c
		a.mu.Unlock()
	}
	entry, ok := c.n.hosts[strings.ToLower(host)]
	if !ok && withDefault && c.n.def != nil {
		entry, ok = *c.n.def, true
	}
	if !ok || entry[1] == "" {
		return ""
	}
	return fetch.BasicAuth(entry[0], entry[1])
}

// parseNetrc reads a .netrc the way Python's netrc module does: tokens
// separated by white space, "quoted" tokens, backslash escapes, # comments,
// and macdef bodies skipped up to a blank line. A later entry for a machine
// replaces an earlier one. The login falls back to the account, as
// requests does.
func parseNetrc(data []byte) netrc {
	n := netrc{hosts: map[string][2]string{}}
	text := string(data)
	i := 0
	next := func() (string, bool) {
		for {
			for i < len(text) && strings.IndexByte(" \t\r\n", text[i]) >= 0 {
				i++
			}
			if i >= len(text) {
				return "", false
			}
			if text[i] != '#' {
				break
			}
			for i < len(text) && text[i] != '\n' {
				i++
			}
		}
		var b strings.Builder
		if text[i] == '"' {
			i++
			for i < len(text) && text[i] != '"' {
				if text[i] == '\\' && i+1 < len(text) {
					i++
				}
				b.WriteByte(text[i])
				i++
			}
			i++
			return b.String(), true
		}
		for i < len(text) && strings.IndexByte(" \t\r\n", text[i]) < 0 {
			if text[i] == '\\' && i+1 < len(text) {
				i++
			}
			b.WriteByte(text[i])
			i++
		}
		return b.String(), true
	}
	var (
		host               string
		isDefault, inEntry bool
		login, account     string
		password           string
	)
	flush := func() {
		if !inEntry {
			return
		}
		if login == "" {
			login = account
		}
		entry := [2]string{login, password}
		if isDefault {
			n.def = &entry
		} else {
			n.hosts[strings.ToLower(host)] = entry
		}
		inEntry, isDefault, host, login, account, password = false, false, "", "", "", ""
	}
	for {
		tok, ok := next()
		if !ok {
			break
		}
		switch tok {
		case "machine":
			flush()
			host, _ = next()
			inEntry = true
		case "default":
			flush()
			isDefault, inEntry = true, true
		case "login", "user":
			login, _ = next()
		case "account":
			account, _ = next()
		case "password":
			password, _ = next()
		case "macdef":
			flush()
			next()
			// The body runs to the first empty line.
			if end := strings.Index(text[i:], "\n\n"); end >= 0 {
				i += end + 2
			} else {
				i = len(text)
			}
		}
	}
	flush()
	return n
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
