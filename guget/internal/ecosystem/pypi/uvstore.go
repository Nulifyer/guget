package pypi

import (
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem/fetch"
	"github.com/nulifyer/guget/internal/toml"
)

// uv auth login keeps credentials in a plain TOML file, credentials.toml,
// in UV_CREDENTIALS_DIR or the credentials folder of uv's state directory:
//
//	[[credential]]
//	service = "https://corp.example/simple"
//	username = "alice"
//	password = "..."          # scheme = "basic", the default
//	# or: scheme = "bearer" with token = "..."
//
// uv reads it after .netrc and before the keyring (uv-auth store.rs and
// middleware.rs, uv 0.13). With uv's preview native-auth feature it uses
// the system store instead, which guget does not read.

// uvCredentialsFile is the file uv auth login writes.
func (a *Adapter) uvCredentialsFile() string {
	if dir := a.env("UV_CREDENTIALS_DIR"); dir != "" {
		return filepath.Join(dir, "credentials.toml")
	}
	if dir := a.uvStateDir(); dir != "" {
		return filepath.Join(dir, "credentials", "credentials.toml")
	}
	return ""
}

// uvStateDir is uv's state directory: the platform's legacy location when
// it exists (%APPDATA%\uv\data, ~/Library/Application Support/uv), else
// $XDG_DATA_HOME/uv or ~/.local/share/uv (%APPDATA%\uv on Windows).
func (a *Adapter) uvStateDir() string {
	switch a.goos {
	case "windows":
		appdata := a.env("APPDATA")
		if appdata == "" && a.home != "" {
			appdata = filepath.Join(a.home, "AppData", "Roaming")
		}
		if appdata == "" {
			return ""
		}
		if legacy := filepath.Join(appdata, "uv", "data"); dirExists(legacy) {
			return legacy
		}
		return filepath.Join(appdata, "uv")
	case "darwin":
		if a.home != "" {
			if legacy := filepath.Join(a.home, "Library", "Application Support", "uv"); dirExists(legacy) {
				return legacy
			}
		}
	}
	// Not Windows here: uv takes a Unix absolute path. The host's own test
	// also counts, so a platform's rules can run on any host (tests).
	if dir := a.env("XDG_DATA_HOME"); path.IsAbs(dir) || filepath.IsAbs(dir) {
		return filepath.Join(dir, "uv")
	}
	if a.home == "" {
		return ""
	}
	return filepath.Join(a.home, ".local", "share", "uv")
}

func dirExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

// uvCredential is one [[credential]] entry.
type uvCredential struct {
	service             *url.URL
	username, password  string
	token               string
	bearer, hasPassword bool
}

// uvStoreCache keeps the parsed file until it changes.
type uvStoreCache struct {
	path  string
	mod   time.Time
	size  int64
	creds []uvCredential
}

func (a *Adapter) uvStore() []uvCredential {
	path := a.uvCredentialsFile()
	if path == "" {
		return nil
	}
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return nil
	}
	a.mu.Lock()
	c := a.uvCreds
	a.mu.Unlock()
	if c != nil && c.path == path && c.mod.Equal(info.ModTime()) && c.size == info.Size() {
		return c.creds
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	c = &uvStoreCache{path: path, mod: info.ModTime(), size: info.Size(), creds: parseUVStore(data)}
	a.mu.Lock()
	a.uvCreds = c
	a.mu.Unlock()
	return c.creds
}

// parseUVStore reads credentials.toml. uv refuses the whole file when an
// entry is malformed; guget skips that entry.
func parseUVStore(data []byte) []uvCredential {
	var raw map[string]any
	if toml.Decode(data, &raw) != nil {
		return nil
	}
	var out []uvCredential
	for _, entry := range tablesOf(raw["credential"]) {
		service, _ := entry["service"].(string)
		if !strings.Contains(service, "://") {
			service = "https://" + service
		}
		u, err := url.Parse(service)
		if err != nil || u.Host == "" {
			continue
		}
		c := uvCredential{service: u}
		c.username, _ = entry["username"].(string)
		scheme, _ := entry["scheme"].(string)
		switch scheme {
		case "", "basic":
			if c.username == "" {
				continue
			}
			c.password, c.hasPassword = entry["password"].(string)
		case "bearer":
			c.token, _ = entry["token"].(string)
			if c.token == "" || c.username != "" {
				continue
			}
			c.bearer = true
		default:
			continue
		}
		out = append(out, c)
	}
	return out
}

// uvStoreAuth is the Authorization header uv's credential store gives for
// an index: the entry in the index's realm (scheme, host, port) whose
// service path is the longest path-segment prefix of the index's, with the
// given username when one is known. Two equally specific entries with
// different usernames are ambiguous, and uv uses neither.
func (a *Adapter) uvStoreAuth(index, user string) string {
	target, err := url.Parse(index)
	if err != nil {
		return ""
	}
	var best *uvCredential
	bestLen, ambiguous := -1, false
	creds := a.uvStore()
	for i, c := range creds {
		s := c.service
		if !strings.EqualFold(s.Scheme, target.Scheme) || !strings.EqualFold(s.Hostname(), target.Hostname()) || portOf(s) != portOf(target) {
			continue
		}
		if !pathPrefix(s.Path, target.Path) {
			continue
		}
		if user != "" && c.username != user {
			continue
		}
		switch n := len(s.Path); {
		case n > bestLen:
			best, bestLen, ambiguous = &creds[i], n, false
		case n == bestLen:
			ambiguous = true
		}
	}
	if best == nil || ambiguous {
		return ""
	}
	if best.bearer {
		return "Bearer " + best.token
	}
	if !best.hasPassword || best.password == "" {
		return ""
	}
	return fetch.BasicAuth(best.username, best.password)
}

// portOf is the URL's port, or the scheme's default.
func portOf(u *url.URL) string {
	if p := u.Port(); p != "" {
		return p
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		return "443"
	case "http":
		return "80"
	}
	return ""
}

// pathPrefix reports whether prefix is a whole-segment prefix of path, as
// uv's is_path_prefix decides: /simple matches /simple/ and /simple/x but
// not /simpleevil.
func pathPrefix(prefix, path string) bool {
	if prefix == path || prefix == "" {
		return true
	}
	rest, ok := strings.CutPrefix(path, prefix)
	if !ok {
		return false
	}
	return strings.HasSuffix(prefix, "/") || strings.HasPrefix(rest, "/")
}
