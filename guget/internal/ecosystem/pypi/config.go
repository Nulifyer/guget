package pypi

import (
	"bufio"
	"bytes"
	"os"
	"path/filepath"
	"strings"

	"github.com/nulifyer/guget/internal/toml"
)

// uvConfig is the index configuration of one uv settings source: a
// pyproject.toml [tool.uv] table or a uv.toml file.
type uvConfig struct {
	indexes   []namedIndex
	indexURL  string
	extraURLs []string
	// pipURLs are the [pip] section's indexes, which only uv pip uses.
	pipIndexURL  string
	pipExtraURLs []string
}

func uvConfigFrom(m map[string]any) uvConfig {
	var c uvConfig
	for _, entry := range tablesOf(m["index"]) {
		url, _ := entry["url"].(string)
		name, _ := entry["name"].(string)
		def, _ := entry["default"].(bool)
		explicit, _ := entry["explicit"].(bool)
		c.indexes = append(c.indexes, namedIndex{name: name, url: url, isDefault: def, explicit: explicit})
	}
	c.indexURL, _ = m["index-url"].(string)
	c.extraURLs = stringsOf(m["extra-index-url"])
	if pip, ok := m["pip"].(map[string]any); ok {
		c.pipIndexURL, _ = pip["index-url"].(string)
		c.pipExtraURLs = stringsOf(pip["extra-index-url"])
	}
	return c
}

// settings is the machine-wide index configuration Load reads once: pip's
// configuration files and uv's user and system uv.toml.
type settings struct {
	pipIndex  string
	pipExtras []string
	uv        []uvConfig // user, then system
}

func (a *Adapter) readSettings(warn func(string, ...any)) settings {
	var s settings
	for _, path := range a.pipConfigFiles() {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		ini := parseINI(data)
		// [install] overrides [global] for pip install; later files
		// override earlier ones.
		for _, section := range []string{"global", "install"} {
			if v, ok := ini[section]["index-url"]; ok {
				s.pipIndex = strings.TrimSpace(v)
			}
			if v, ok := ini[section]["extra-index-url"]; ok {
				s.pipExtras = strings.Fields(v)
			}
		}
	}
	for _, path := range a.uvConfigFiles() {
		if c, ok := readUVToml(path, warn); ok {
			s.uv = append(s.uv, c)
		}
	}
	return s
}

func readUVToml(path string, warn func(string, ...any)) (uvConfig, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return uvConfig{}, false
	}
	var doc map[string]any
	if err := toml.Decode(data, &doc); err != nil {
		warn("couldn't read %s: %v", path, err)
		return uvConfig{}, false
	}
	return uvConfigFrom(doc), true
}

func (a *Adapter) userConfigDir() string {
	if a.goos == "windows" {
		return a.env("APPDATA")
	}
	if dir := a.env("XDG_CONFIG_HOME"); dir != "" {
		return dir
	}
	if a.home == "" {
		return ""
	}
	return filepath.Join(a.home, ".config")
}

func (a *Adapter) systemConfigDirs() []string {
	if a.goos == "windows" {
		if dir := a.env("ProgramData"); dir != "" {
			return []string{dir}
		}
		return nil
	}
	var dirs []string
	if xdg := a.env("XDG_CONFIG_DIRS"); xdg != "" {
		dirs = filepath.SplitList(xdg)
	} else {
		dirs = []string{filepath.Join(a.sysdir, "xdg")}
	}
	return append(dirs, a.sysdir)
}

// pipConfigFiles lists pip's configuration files in the order pip applies
// them, later ones overriding: global, user, site, then PIP_CONFIG_FILE.
func (a *Adapter) pipConfigFiles() []string {
	envFile := a.env("PIP_CONFIG_FILE")
	if envFile == os.DevNull {
		return nil
	}
	name := "pip.conf"
	if a.goos == "windows" {
		name = "pip.ini"
	}
	var files []string
	for _, dir := range a.systemConfigDirs() {
		files = append(files, filepath.Join(dir, "pip", name))
		if a.goos != "windows" && dir == a.sysdir {
			files = append(files, filepath.Join(dir, name))
		}
	}
	if a.goos == "darwin" {
		files = append(files, "/Library/Application Support/pip/pip.conf")
	}
	// pip skips the user files when PIP_CONFIG_FILE names a file.
	if envFile == "" || !fileExists(envFile) {
		if a.home != "" {
			legacy := filepath.Join(a.home, ".pip", name)
			if a.goos == "windows" {
				legacy = filepath.Join(a.home, "pip", name)
			}
			files = append(files, legacy)
			if a.goos == "darwin" {
				files = append(files, filepath.Join(a.home, "Library", "Application Support", "pip", name))
			}
		}
		if dir := a.userConfigDir(); dir != "" {
			files = append(files, filepath.Join(dir, "pip", name))
		}
	}
	if venv := a.env("VIRTUAL_ENV"); venv != "" {
		files = append(files, filepath.Join(venv, name))
	}
	if envFile != "" {
		files = append(files, envFile)
	}
	return files
}

// uvConfigFiles lists uv's user and system uv.toml, highest priority first.
func (a *Adapter) uvConfigFiles() []string {
	var files []string
	if f := a.env("UV_CONFIG_FILE"); f != "" {
		files = append(files, f)
	}
	if dir := a.userConfigDir(); dir != "" {
		files = append(files, filepath.Join(dir, "uv", "uv.toml"))
	}
	for _, dir := range a.systemConfigDirs() {
		files = append(files, filepath.Join(dir, "uv", "uv.toml"))
	}
	return files
}

// parseINI reads a pip configuration file: [section] headers, key = value
// or key: value, indented continuation lines, and # or ; comments. Keys
// are lower-cased with _ spelled -.
func parseINI(data []byte) map[string]map[string]string {
	out := map[string]map[string]string{}
	section, key := "", ""
	scanner := bufio.NewScanner(bytes.NewReader(data))
	for scanner.Scan() {
		raw := scanner.Text()
		line := strings.TrimSpace(raw)
		switch {
		case line == "" || line[0] == '#' || line[0] == ';':
			continue
		case (raw[0] == ' ' || raw[0] == '\t') && key != "":
			out[section][key] += "\n" + line
			continue
		case line[0] == '[' && strings.HasSuffix(line, "]"):
			section, key = strings.ToLower(strings.TrimSpace(line[1:len(line)-1])), ""
			if out[section] == nil {
				out[section] = map[string]string{}
			}
			continue
		}
		cut := strings.IndexAny(line, "=:")
		if cut < 0 || section == "" {
			key = ""
			continue
		}
		key = strings.ReplaceAll(strings.ToLower(strings.TrimSpace(line[:cut])), "_", "-")
		out[section][key] = strings.TrimSpace(line[cut+1:])
	}
	return out
}

// pipPlan lists the indexes pip resolves a requirement from: the primary
// (the file's --index-url, PIP_INDEX_URL, pip.conf, or the default) and the
// extras (the file's --extra-index-url plus PIP_EXTRA_INDEX_URL or
// pip.conf's). pip asks every index for every package; private ones are
// listed first so a private name is looked up there before PyPI.
func (a *Adapter) pipPlan(s settings, fileIndex string, fileExtras []string) []string {
	primary := firstNonEmpty(fileIndex, a.env("PIP_INDEX_URL"), s.pipIndex, a.index)
	extras := strings.Fields(a.env("PIP_EXTRA_INDEX_URL"))
	if len(extras) == 0 {
		extras = s.pipExtras
	}
	return privateFirst(append(append([]string{primary}, extras...), fileExtras...))
}

// uvPlan lists the indexes uv searches, in its first-index order: indexes
// from UV_INDEX and UV_EXTRA_INDEX_URL, then the configured non-explicit
// indexes (project uv.toml, [tool.uv], the workspace root's, user, system),
// then the default index. forPip adds the [pip] settings uv pip reads.
func (a *Adapter) uvPlan(s settings, cfgs []uvConfig, forPip bool) []string {
	var extras []string
	for _, f := range strings.Fields(a.env("UV_INDEX")) {
		// Entries may be name=url.
		if eq := strings.IndexByte(f, '='); eq > 0 && !strings.Contains(f[:eq], "/") {
			f = f[eq+1:]
		}
		extras = append(extras, f)
	}
	extras = append(extras, strings.Fields(a.env("UV_EXTRA_INDEX_URL"))...)
	all := append(append([]uvConfig(nil), cfgs...), s.uv...)
	def := firstNonEmpty(a.env("UV_DEFAULT_INDEX"), a.env("UV_INDEX_URL"))
	for _, c := range all {
		for _, idx := range c.indexes {
			switch {
			case idx.explicit || idx.url == "":
			case idx.isDefault:
				def = firstNonEmpty(def, idx.url)
			default:
				extras = append(extras, idx.url)
			}
		}
		extras = append(extras, c.extraURLs...)
		def = firstNonEmpty(def, c.indexURL)
		if forPip {
			extras = append(extras, c.pipExtraURLs...)
			def = firstNonEmpty(def, c.pipIndexURL)
		}
	}
	return append(extras, firstNonEmpty(def, a.index))
}

// poetryPlan lists Poetry's sources in its search order: primary sources
// (or PyPI when there are none), then supplemental ones. Explicit sources
// serve only the packages that name them.
func (a *Adapter) poetryPlan(p *pyproject) []string {
	var primary, supplemental []string
	for _, src := range p.poetrySources {
		url := src.url
		if url == "" && strings.EqualFold(src.name, "pypi") {
			url = a.index
		}
		if url == "" {
			continue
		}
		switch src.priority {
		case "explicit":
		case "supplemental", "secondary":
			supplemental = append(supplemental, url)
		default:
			if src.isDefault || src.priority == "default" {
				primary = append([]string{url}, primary...)
			} else {
				primary = append(primary, url)
			}
		}
	}
	if len(primary) == 0 {
		primary = []string{a.index}
	}
	return append(primary, supplemental...)
}

// pdmPlan lists PDM's sources: the one named pypi (or PDM_PYPI_URL, or the
// default) and every other, which PDM searches together; private first.
func (a *Adapter) pdmPlan(p *pyproject) []string {
	primary := a.env("PDM_PYPI_URL")
	var extras []string
	for _, src := range p.pdmSources {
		switch {
		case src.url == "":
		case src.name == "pypi":
			primary = firstNonEmpty(primary, src.url)
		default:
			extras = append(extras, src.url)
		}
	}
	return privateFirst(append([]string{firstNonEmpty(primary, a.index)}, extras...))
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// privateFirst moves indexes other than PyPI ahead of PyPI, keeping order.
func privateFirst(indexes []string) []string {
	var private, public []string
	for _, idx := range indexes {
		if publicIndex(idx) {
			public = append(public, idx)
		} else {
			private = append(private, idx)
		}
	}
	return append(private, public...)
}
