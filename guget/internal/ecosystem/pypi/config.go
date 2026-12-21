package pypi

import (
	"bufio"
	"bytes"
	"github.com/nulifyer/guget/internal/ecosystem"
	"os"
	"path/filepath"
	"strings"
	"time"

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
	// addBounds is the add-bounds setting: how uv add writes a version.
	addBounds string
	// keyringProvider, indexStrategy, and excludeNewer are the settings of
	// those names, empty when unset; pip* are the [pip] section's, which
	// only uv pip uses. excludeNewer is "false" when set to false.
	keyringProvider, indexStrategy, excludeNewer          string
	pipKeyringProvider, pipIndexStrategy, pipExcludeNewer string
	// excludeNewerPackage is exclude-newer-package: a date or duration by
	// normalized name, or "false" to exempt the package.
	excludeNewerPackage map[string]string
	// from is the file the settings come from.
	from string
}

// settingString reads a string setting, or "false" for a false boolean.
func settingString(v any) string {
	switch v := v.(type) {
	case string:
		return v
	case bool:
		if !v {
			return "false"
		}
	}
	return ""
}

// intsOf reads an array of TOML integers.
func intsOf(v any) []int {
	items, _ := v.([]any)
	var out []int
	for _, item := range items {
		if n, ok := item.(int64); ok {
			out = append(out, int(n))
		}
	}
	return out
}

func uvConfigFrom(m map[string]any) uvConfig {
	var c uvConfig
	for _, entry := range tablesOf(m["index"]) {
		url, _ := entry["url"].(string)
		name, _ := entry["name"].(string)
		def, _ := entry["default"].(bool)
		explicit, _ := entry["explicit"].(bool)
		authenticate, _ := entry["authenticate"].(string)
		format, _ := entry["format"].(string)
		c.indexes = append(c.indexes, namedIndex{name: name, url: url, isDefault: def, explicit: explicit, authenticate: authenticate, format: format,
			ignoreCodes: intsOf(entry["ignore-error-codes"])})
	}
	c.indexURL, _ = m["index-url"].(string)
	c.extraURLs = stringsOf(m["extra-index-url"])
	c.addBounds, _ = m["add-bounds"].(string)
	c.keyringProvider, _ = m["keyring-provider"].(string)
	c.indexStrategy, _ = m["index-strategy"].(string)
	c.excludeNewer = settingString(m["exclude-newer"])
	if pkgs, ok := m["exclude-newer-package"].(map[string]any); ok {
		c.excludeNewerPackage = map[string]string{}
		for name, v := range pkgs {
			if s := settingString(v); s != "" {
				c.excludeNewerPackage[normalize(name)] = s
			}
		}
	}
	if pip, ok := m["pip"].(map[string]any); ok {
		c.pipIndexURL, _ = pip["index-url"].(string)
		c.pipExtraURLs = stringsOf(pip["extra-index-url"])
		c.pipKeyringProvider, _ = pip["keyring-provider"].(string)
		c.pipIndexStrategy, _ = pip["index-strategy"].(string)
		c.pipExcludeNewer = settingString(pip["exclude-newer"])
	}
	return c
}

// uvSetting is a uv setting's value from the first source that sets it:
// env, then cfgs in priority order. forPip prefers each source's [pip]
// value, as uv pip does.
func (a *Adapter) uvSetting(env string, cfgs []uvConfig, forPip bool, get func(uvConfig) (top, pip string)) string {
	if v := a.env(env); v != "" {
		return v
	}
	for _, c := range cfgs {
		top, pip := get(c)
		if forPip && pip != "" {
			return pip
		}
		if top != "" {
			return top
		}
	}
	return ""
}

// uvOptions are the uv settings beyond indexes that change what guget
// reports for a uv project.
type uvOptions struct {
	keyring  bool // keyring-provider = "subprocess"
	strategy string
	limit    uploadLimit
}

// uvOptionsFor reads keyring-provider, index-strategy, exclude-newer, and
// exclude-newer-package from the environment and cfgs (highest priority
// first). Exclude-newer-package entries merge across sources, the higher
// priority source winning per package.
func (a *Adapter) uvOptionsFor(cfgs []uvConfig, forPip bool) uvOptions {
	var o uvOptions
	o.keyring = a.uvSetting("UV_KEYRING_PROVIDER", cfgs, forPip, func(c uvConfig) (string, string) {
		return c.keyringProvider, c.pipKeyringProvider
	}) == "subprocess"
	o.strategy = a.uvSetting("UV_INDEX_STRATEGY", cfgs, forPip, func(c uvConfig) (string, string) {
		return c.indexStrategy, c.pipIndexStrategy
	})
	now := timeNow()
	if v := a.uvSetting("UV_EXCLUDE_NEWER", cfgs, forPip, func(c uvConfig) (string, string) {
		return c.excludeNewer, c.pipExcludeNewer
	}); v != "" && v != "false" {
		o.limit.cutoff, _ = parseUVCutoff(v, now)
		o.limit.text = v
	}
	for i := len(cfgs) - 1; i >= 0; i-- {
		for name, v := range cfgs[i].excludeNewerPackage {
			if o.limit.packages == nil {
				o.limit.packages = map[string]time.Time{}
			}
			if o.limit.texts == nil {
				o.limit.texts = map[string]string{}
			}
			if v == "false" {
				o.limit.packages[name] = time.Time{}
				o.limit.texts[name] = v
			} else if t, ok := parseUVCutoff(v, now); ok {
				o.limit.packages[name] = t
				o.limit.texts[name] = v
			}
		}
	}
	return o
}

// merges reports whether a uv index strategy searches every index for
// every package rather than stopping at the first index that has it.
func merges(strategy string) bool {
	return strategy == "unsafe-first-match" || strategy == "unsafe-best-match"
}

// settings is the machine-wide index configuration Load reads once: pip's
// configuration files and uv's user and system uv.toml.
type settings struct {
	pipIndex  string
	pipExtras []string
	// pipIndexFrom and pipExtrasFrom are the files that set them.
	pipIndexFrom, pipExtrasFrom string
	// pipKeyring and pipUploadedPriorTo are pip's keyring-provider and
	// uploaded-prior-to from its configuration files.
	pipKeyring, pipUploadedPriorTo string
	uv                             []uvConfig // user, then system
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
				s.pipIndex, s.pipIndexFrom = strings.TrimSpace(v), path
			}
			if v, ok := ini[section]["extra-index-url"]; ok {
				s.pipExtras, s.pipExtrasFrom = strings.Fields(v), path
			}
			if v, ok := ini[section]["keyring-provider"]; ok {
				s.pipKeyring = strings.TrimSpace(v)
			}
			if v, ok := ini[section]["uploaded-prior-to"]; ok {
				s.pipUploadedPriorTo = strings.TrimSpace(v)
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
		warn("%s", ecosystem.UnreadableWarning(path, err))
		return uvConfig{}, false
	}
	c := uvConfigFrom(doc)
	c.from = path
	return c, true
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

// indexRef is one index a project's tool searches, with where it is
// configured.
type indexRef struct {
	url string // as configured, credentials included
	// name is the index's name in the configuration, if it has one.
	name string
	// from is the file or environment variable that configures it, or
	// empty for the built-in default.
	from string
	// explicit marks an index that serves only the packages that name it
	// (a uv explicit index, a Poetry explicit source); the search order
	// leaves it out.
	explicit bool
	// scope says which packages the tool takes from it, when that is not
	// every package.
	scope string
	// include and exclude are PDM's include_packages and exclude_packages.
	include, exclude []string
	// flat marks an index that is one page listing every file (a uv flat
	// index, a PDM find_links source) rather than a simple API.
	flat bool
	// always is uv's authenticate = "always": ask the keyring even without
	// a username.
	always bool
	// ignoreCodes are the statuses uv's ignore-error-codes reads as "not
	// on this index".
	ignoreCodes []int
	// user and pass are credentials the tool's settings give for it
	// outside its URL (a PDM source's username and password).
	user, pass string
}

// scopeExplicit is the scope of an index that serves only the packages
// that name it.
const scopeExplicit = "only packages that name it"

// urlsOf lists the URLs of the refs that take part in the search order.
func urlsOf(refs []indexRef) []string {
	var out []string
	for _, r := range refs {
		if !r.explicit {
			out = append(out, r.url)
		}
	}
	return out
}

// firstRef is the first ref with a URL, or the zero ref.
func firstRef(refs ...indexRef) indexRef {
	for _, r := range refs {
		if r.url != "" {
			return r
		}
	}
	return indexRef{}
}

// envRef is an index named by an environment variable.
func (a *Adapter) envRef(name string) indexRef {
	return indexRef{url: a.env(name), from: name}
}

// pipPlan lists the indexes pip resolves a requirement from: the primary
// (the file's --index-url, PIP_INDEX_URL, pip.conf, or the default) and the
// extras (the file's --extra-index-url plus PIP_EXTRA_INDEX_URL or
// pip.conf's). pip asks every index for every package; private ones are
// listed first so a private name is looked up there before PyPI. file is
// the requirements file that sets fileIndex and fileExtras.
func (a *Adapter) pipPlan(s settings, file, fileIndex string, fileExtras []string) []indexRef {
	primary := firstRef(indexRef{url: fileIndex, from: file}, a.envRef("PIP_INDEX_URL"),
		indexRef{url: s.pipIndex, from: s.pipIndexFrom}, indexRef{url: a.index})
	refs := []indexRef{primary}
	if extras := strings.Fields(a.env("PIP_EXTRA_INDEX_URL")); len(extras) > 0 {
		for _, e := range extras {
			refs = append(refs, indexRef{url: e, from: "PIP_EXTRA_INDEX_URL"})
		}
	} else {
		for _, e := range s.pipExtras {
			refs = append(refs, indexRef{url: e, from: s.pipExtrasFrom})
		}
	}
	for _, e := range fileExtras {
		refs = append(refs, indexRef{url: e, from: file})
	}
	return privateFirstRefs(refs)
}

// uvPlan lists the indexes uv searches, in its first-index order: indexes
// from UV_INDEX and UV_EXTRA_INDEX_URL, then the configured non-explicit
// indexes (project uv.toml, [tool.uv], the workspace root's, user, system),
// then the default index. forPip adds the [pip] settings uv pip reads.
// Explicit indexes follow, marked, for Registries.
func (a *Adapter) uvPlan(s settings, cfgs []uvConfig, forPip bool) []indexRef {
	var extras, explicit []indexRef
	for _, f := range strings.Fields(a.env("UV_INDEX")) {
		// Entries may be name=url.
		name := ""
		if eq := strings.IndexByte(f, '='); eq > 0 && !strings.Contains(f[:eq], "/") {
			name, f = f[:eq], f[eq+1:]
		}
		extras = append(extras, indexRef{url: f, name: name, from: "UV_INDEX"})
	}
	for _, f := range strings.Fields(a.env("UV_EXTRA_INDEX_URL")) {
		extras = append(extras, indexRef{url: f, from: "UV_EXTRA_INDEX_URL"})
	}
	all := append(append([]uvConfig(nil), cfgs...), s.uv...)
	def := firstRef(a.envRef("UV_DEFAULT_INDEX"), a.envRef("UV_INDEX_URL"))
	for _, c := range all {
		for _, idx := range c.indexes {
			ref := indexRef{url: idx.url, name: idx.name, from: c.from, flat: idx.format == "flat", always: idx.authenticate == "always", ignoreCodes: idx.ignoreCodes}
			switch {
			case idx.url == "":
			case idx.explicit:
				ref.explicit, ref.scope = true, scopeExplicit
				explicit = append(explicit, ref)
			case idx.isDefault:
				def = firstRef(def, ref)
			default:
				extras = append(extras, ref)
			}
		}
		for _, e := range c.extraURLs {
			extras = append(extras, indexRef{url: e, from: c.from})
		}
		def = firstRef(def, indexRef{url: c.indexURL, from: c.from})
		if forPip {
			for _, e := range c.pipExtraURLs {
				extras = append(extras, indexRef{url: e, from: c.from})
			}
			def = firstRef(def, indexRef{url: c.pipIndexURL, from: c.from})
		}
	}
	return append(append(extras, firstRef(def, indexRef{url: a.index})), explicit...)
}

// poetryPlan lists Poetry's sources in its search order: primary sources
// (or PyPI when there are none), then supplemental ones. Explicit sources
// serve only the packages that name them and come last, marked.
func (a *Adapter) poetryPlan(p *pyproject) []indexRef {
	var primary, supplemental, explicit []indexRef
	for _, src := range p.poetrySources {
		ref := indexRef{url: src.url, name: src.name, from: p.path}
		if ref.url == "" && strings.EqualFold(src.name, "pypi") {
			ref.url = a.index
		}
		if ref.url == "" {
			continue
		}
		switch src.priority {
		case "explicit":
			ref.explicit, ref.scope = true, scopeExplicit
			explicit = append(explicit, ref)
		case "supplemental", "secondary":
			ref.scope = "packages the primary sources do not have"
			supplemental = append(supplemental, ref)
		default:
			if src.isDefault || src.priority == "default" {
				primary = append([]indexRef{ref}, primary...)
			} else {
				primary = append(primary, ref)
			}
		}
	}
	if len(primary) == 0 {
		primary = []indexRef{{url: a.index}}
	}
	return append(append(primary, supplemental...), explicit...)
}

// pdmPlan lists PDM's sources (see pdmSources), private first: PDM
// searches them together unless respect-source-order is set, and guget
// asks a private one before PyPI so that a private name stays private.
func (a *Adapter) pdmPlan(p *pyproject, warn func(string, ...any)) []indexRef {
	var refs []indexRef
	for _, src := range a.pdmSources(p, warn) {
		ref := indexRef{url: src.url, name: src.name, from: src.from, include: src.include, exclude: src.exclude,
			flat: src.format == "find_links", user: src.user, pass: src.pass}
		if len(ref.include) > 0 {
			ref.scope = "packages matching " + strings.Join(ref.include, ", ")
		}
		if len(ref.exclude) > 0 {
			ref.scope = strings.TrimPrefix(ref.scope+"; not "+strings.Join(ref.exclude, ", "), "; ")
		}
		refs = append(refs, ref)
	}
	return privateFirstRefs(refs)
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

// privateFirstRefs is privateFirst for refs.
func privateFirstRefs(refs []indexRef) []indexRef {
	var private, public []indexRef
	for _, r := range refs {
		if publicIndex(r.url) {
			public = append(public, r)
		} else {
			private = append(private, r)
		}
	}
	return append(private, public...)
}
