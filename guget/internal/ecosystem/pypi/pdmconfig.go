package pypi

import (
	"github.com/nulifyer/guget/internal/ecosystem"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/nulifyer/guget/internal/toml"
)

// PDM reads sources from three places, merged by name: [[tool.pdm.source]]
// in pyproject.toml, then [pypi.<name>] tables in the project's pdm.toml
// and the user's config.toml, each filling only what the earlier ones left
// unset. Sources named only in a config file are used too, unless
// pypi.ignore_stored_index is set. [pypi] url, username, and password
// configure the source named pypi. See pdm/project/core.py get_sources
// (PDM 2.29).

// pdmSource reads one source table: a [[tool.pdm.source]] entry or a
// [pypi.<name>] table.
func pdmSource(entry map[string]any) namedIndex {
	src := namedIndex{}
	src.name, _ = entry["name"].(string)
	src.url, _ = entry["url"].(string)
	src.user, _ = entry["username"].(string)
	src.pass, _ = entry["password"].(string)
	src.format, _ = entry["type"].(string)
	src.include = stringsOf(entry["include_packages"])
	src.exclude = stringsOf(entry["exclude_packages"])
	return src
}

// pdmConfig is one PDM configuration file: its [pypi] settings and its
// [pypi.<name>] sources in file order.
type pdmConfig struct {
	path     string
	settings map[string]string // url, username, password, ignore_stored_index
	sources  []namedIndex
}

// pdmSettingKeys are the [pypi] keys that are settings rather than sources.
var pdmSettingKeys = map[string]bool{
	"url": true, "verify_ssl": true, "username": true, "password": true, "ca_certs": true,
	"ignore_stored_index": true, "client_cert": true, "client_key": true, "json_api": true,
}

func readPDMConfig(path string, warn func(string, ...any)) (pdmConfig, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return pdmConfig{}, false
	}
	var doc map[string]any
	if err := toml.Decode(data, &doc); err != nil {
		warn("%s", ecosystem.UnreadableWarning(path, err))
		return pdmConfig{}, false
	}
	cfg := pdmConfig{path: path, settings: map[string]string{}}
	pypi, _ := doc["pypi"].(map[string]any)
	for key, v := range pypi {
		if pdmSettingKeys[key] {
			switch v := v.(type) {
			case string:
				cfg.settings[key] = v
			case bool:
				if v {
					cfg.settings[key] = "true"
				}
			}
		}
	}
	// Sources in the order the file names them, as PDM keeps them.
	parsed, err := toml.Parse(data)
	if err != nil {
		return cfg, true
	}
	seen := map[string]bool{}
	for _, v := range parsed.Values {
		if len(v.Path) < 3 || v.Path[0] != "pypi" || pdmSettingKeys[v.Path[1]] || seen[v.Path[1]] {
			continue
		}
		name := v.Path[1]
		seen[name] = true
		if t, ok := pypi[name].(map[string]any); ok && len(t) > 0 {
			src := pdmSource(t)
			src.name, src.from = name, path
			cfg.sources = append(cfg.sources, src)
		}
	}
	return cfg, true
}

// pdmGlobalConfig is PDM's user configuration file: PDM_CONFIG_FILE, or
// config.toml in platformdirs' user configuration directory for "pdm".
func (a *Adapter) pdmGlobalConfig() string {
	if f := a.env("PDM_CONFIG_FILE"); f != "" {
		return f
	}
	switch a.goos {
	case "windows":
		if dir := a.env("LOCALAPPDATA"); dir != "" {
			return filepath.Join(dir, "pdm", "pdm", "config.toml")
		}
		return ""
	case "darwin":
		if a.home == "" {
			return ""
		}
		return filepath.Join(a.home, "Library", "Application Support", "pdm", "config.toml")
	}
	if dir := a.userConfigDir(); dir != "" {
		return filepath.Join(dir, "pdm", "config.toml")
	}
	return ""
}

// pdmConfigFiles are the files PDM reads for a project in dir, highest
// priority first: the legacy .pdm.toml, pdm.toml, then the user's.
func (a *Adapter) pdmConfigFiles(dir string) []string {
	files := []string{filepath.Join(dir, ".pdm.toml"), filepath.Join(dir, "pdm.toml")}
	if g := a.pdmGlobalConfig(); g != "" {
		files = append(files, g)
	}
	return files
}

// pdmSources lists a PDM project's sources the way PDM merges them, with
// URLs expanded.
func (a *Adapter) pdmSources(p *pyproject, warn func(string, ...any)) []namedIndex {
	var cfgs []pdmConfig
	for _, path := range a.pdmConfigFiles(p.dir) {
		if c, ok := readPDMConfig(path, warn); ok {
			cfgs = append(cfgs, c)
		}
	}
	// A setting: the environment (for the project scope), then the files.
	setting := func(key, env string) (string, string) {
		if env != "" {
			if v := a.env(env); v != "" {
				return v, env
			}
		}
		for _, c := range cfgs {
			if v := c.settings[key]; v != "" {
				return v, c.path
			}
		}
		return "", ""
	}
	ignored, _ := setting("ignore_stored_index", "PDM_IGNORE_STORED_INDEX")
	includeStored := ignored == "" || ignored == "false" || ignored == "0" || ignored == "no"

	var order []string
	byName := map[string]*namedIndex{}
	for _, src := range p.pdmSources {
		src := src
		src.from = p.path
		if byName[src.name] == nil {
			order = append(order, src.name)
		}
		byName[src.name] = &src
	}
	fill := func(dst *namedIndex, src namedIndex) {
		if dst.url == "" {
			dst.url = src.url
			if src.from != "" {
				dst.from = src.from
			}
		}
		if dst.user == "" {
			dst.user = src.user
		}
		if dst.pass == "" {
			dst.pass = src.pass
		}
		if dst.format == "" {
			dst.format = src.format
		}
	}
	for _, c := range cfgs {
		for _, src := range c.sources {
			if dst := byName[src.name]; dst != nil {
				fill(dst, src)
			} else if includeStored {
				src := src
				byName[src.name] = &src
				order = append(order, src.name)
			}
		}
	}
	defURL, defFrom := setting("url", "PDM_PYPI_URL")
	defUser, _ := setting("username", "PDM_PYPI_USERNAME")
	defPass, _ := setting("password", "PDM_PYPI_PASSWORD")
	def := namedIndex{name: "pypi", url: firstNonEmpty(defURL, a.index), user: defUser, pass: defPass, from: defFrom}
	if dst := byName["pypi"]; dst != nil {
		fill(dst, def)
	} else if includeStored {
		byName["pypi"] = &def
		order = append([]string{"pypi"}, order...)
	}
	var out []namedIndex
	for _, name := range order {
		src := *byName[name]
		if src.url == "" {
			continue
		}
		src.url = expandPDMURL(src.url, p.dir, a.env)
		out = append(out, src)
	}
	return out
}

var pdmEnvVar = regexp.MustCompile(`\$\{(.+?)\}`)

// expandPDMURL expands a PDM source URL as PDM does: ${VAR} in the user
// information, URL-quoted, then file:///${PROJECT_ROOT} and every other
// ${VAR} in the whole URL. An unset variable expands to nothing.
func expandPDMURL(raw, dir string, env func(string) string) string {
	expand := func(s string, quote bool) string {
		return pdmEnvVar.ReplaceAllStringFunc(s, func(m string) string {
			v := env(m[2 : len(m)-1])
			if quote {
				return quoteAll(v)
			}
			return v
		})
	}
	if scheme, rest, ok := strings.Cut(raw, "://"); ok {
		host, tail := rest, ""
		if i := strings.IndexAny(rest, "/?#"); i >= 0 {
			host, tail = rest[:i], rest[i:]
		}
		if at := strings.LastIndexByte(host, '@'); at >= 0 {
			host = expand(host[:at], true) + host[at:]
		}
		raw = scheme + "://" + host + tail
	}
	if strings.Contains(raw, "file:///${PROJECT_ROOT}") {
		root := (&url.URL{Scheme: "file", Path: filepath.ToSlash(dir)}).String()
		raw = strings.ReplaceAll(raw, "file:///${PROJECT_ROOT}", root)
	}
	return expand(raw, false)
}

// quoteAll is Python's urllib.parse.quote(s, safe=""): every byte but
// letters, digits, and _.-~ percent-encoded.
func quoteAll(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("_.-~", c) >= 0 {
			b.WriteByte(c)
		} else {
			b.WriteString("%" + strings.ToUpper(hex2(c)))
		}
	}
	return b.String()
}

func hex2(c byte) string {
	const digits = "0123456789abcdef"
	return string([]byte{digits[c>>4], digits[c&15]})
}

var pdmPatternSep = regexp.MustCompile(`[^A-Za-z0-9?*\[\]-]+`)

// pdmPatternMatches reports whether a PDM include_packages or
// exclude_packages pattern matches the normalized name, as fnmatch does
// after PDM normalizes the pattern (which turns a "!" into "-").
func pdmPatternMatches(pattern, name string) bool {
	pattern = strings.ToLower(pdmPatternSep.ReplaceAllString(pattern, "-"))
	ok, err := path.Match(pattern, name)
	return err == nil && ok
}

// routeRefs is PDM's filtered_sources: the sources whose include_packages
// match name, when any does; otherwise every source whose exclude_packages
// do not. Refs without patterns pass through.
func routeRefs(refs []indexRef, name string) []indexRef {
	key := normalize(name)
	matches := func(patterns []string) bool {
		for _, p := range patterns {
			if pdmPatternMatches(p, key) {
				return true
			}
		}
		return false
	}
	var included, neutral []indexRef
	for _, r := range refs {
		switch {
		case matches(r.include):
			included = append(included, r)
		case matches(r.exclude):
		default:
			neutral = append(neutral, r)
		}
	}
	if len(included) > 0 {
		return included
	}
	return neutral
}
