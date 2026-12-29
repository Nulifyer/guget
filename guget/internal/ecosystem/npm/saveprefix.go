package npm

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/toml"
)

// savePrefix is the range operator project's package manager writes before
// the version of a dependency it adds: "^" unless configured otherwise, and
// "" when it saves exact versions. Each tool reads its own settings:
//
//   - npm: save-exact and save-prefix in ~/.npmrc and the project .npmrc,
//     overridden by npm_config_save_exact and npm_config_save_prefix.
//   - pnpm 11 and later: saveExact and savePrefix in pnpm-workspace.yaml or
//     the global config.yaml, overridden by PNPM_CONFIG_SAVE_EXACT and
//     PNPM_CONFIG_SAVE_PREFIX. pnpm 10 and earlier (a packageManager field
//     of pnpm@10 or older) also reads save-exact and save-prefix from .npmrc.
//   - yarn 1: save-prefix in .yarnrc; save-exact in .yarnrc or .npmrc.
//   - yarn 2+: defaultSemverRangePrefix in .yarnrc.yml or
//     YARN_DEFAULT_SEMVER_RANGE_PREFIX.
//   - bun: exact under [install] in bunfig.toml, or save-exact in .npmrc.
func (c *registryClient) savePrefix(project ecosystem.Project) string {
	dir := filepath.Dir(project.Manifest)
	prefix, exact := "^", false
	set := func(p string, ok bool) {
		if ok {
			prefix = p
		}
	}
	setExact := func(value string, ok bool) {
		if ok {
			exact = value == "true"
		}
	}
	switch c.projectFlavor(project) {
	case flavorPnpm:
		if pnpmMajor(project) <= 10 {
			rc := c.npmrcValues(dir)
			set(rc.get("save-prefix"))
			setExact(rc.get("save-exact"))
		}
		for _, doc := range []*yamlNode{c.pnpmGlobalConfig(), nearestYAML(dir, "pnpm-workspace.yaml")} {
			if doc == nil {
				continue
			}
			if node := doc.get("savePrefix"); node != nil {
				prefix = node.scalar
			}
			if node := doc.get("saveExact"); node != nil {
				exact = node.scalar == "true"
			}
		}
		set(envValue(c.env, "PNPM_CONFIG_SAVE_PREFIX", "pnpm_config_save_prefix"))
		setExact(envValue(c.env, "PNPM_CONFIG_SAVE_EXACT", "pnpm_config_save_exact"))
	case flavorYarn:
		if v, ok := c.npmrcValues(dir).get("save-exact"); ok {
			exact = v == "true"
		}
		for _, path := range c.yarnrcFiles(dir) {
			values := readYarnrc(path)
			if v, ok := values["save-prefix"]; ok {
				prefix = v
			}
			if v, ok := values["save-exact"]; ok {
				exact = v == "true"
			}
		}
	case flavorYarnBerry:
		for _, path := range c.yarnrcYMLFiles(dir) {
			if data, err := os.ReadFile(path); err == nil {
				if node := parseYAMLite(data).get("defaultSemverRangePrefix"); node != nil {
					prefix = node.scalar
				}
			}
		}
		set(envValue(c.env, "YARN_DEFAULT_SEMVER_RANGE_PREFIX"))
	case flavorBun:
		setExact(c.npmrcValues(dir).get("save-exact"))
		for _, path := range c.bunfigFiles(dir) {
			data, err := os.ReadFile(path)
			if err != nil {
				continue
			}
			var doc map[string]any
			if toml.Decode(data, &doc) != nil {
				continue
			}
			if install, ok := doc["install"].(map[string]any); ok {
				if v, ok := install["exact"].(bool); ok {
					exact = v
				}
			}
		}
	default: // npm, deno
		rc := c.npmrcValues(dir)
		set(rc.get("save-prefix"))
		setExact(rc.get("save-exact"))
		set(envValue(c.env, "npm_config_save_prefix", "NPM_CONFIG_SAVE_PREFIX"))
		setExact(envValue(c.env, "npm_config_save_exact", "NPM_CONFIG_SAVE_EXACT"))
	}
	if exact {
		return ""
	}
	return prefix
}

func envValue(env func(string) string, names ...string) (string, bool) {
	for _, name := range names {
		if v := env(name); v != "" {
			return v, true
		}
	}
	return "", false
}

// pnpmMajor is the pnpm major version project pins, or a large number when
// it pins none, so that current behavior applies. The pin is the
// packageManager field ("pnpm@10.4.0") of the project's or the workspace
// root's package.json, or else its devEngines.packageManager entry named
// pnpm, whose version range counts as the lowest major it allows ("^10.2.0"
// and ">=10" are 10).
func pnpmMajor(project ecosystem.Project) int {
	for _, version := range pinnedVersions(project, "pnpm") {
		if n, ok := leadingMajor(strings.TrimLeft(version, "^~>=v ")); ok {
			return n
		}
	}
	return pnpmUnpinned
}

// pinnedVersions are the versions project's or its workspace root's
// package.json pins tool to, first the one that counts: the packageManager
// field's, then the version or range of devEngines.packageManager.
func pinnedVersions(project ecosystem.Project, tool string) []string {
	var out []string
	paths := []string{project.Manifest, project.WorkspaceRoot}
	if filepath.Base(project.WorkspaceRoot) == "pnpm-workspace.yaml" {
		paths[1] = filepath.Join(filepath.Dir(project.WorkspaceRoot), "package.json")
	}
	for _, path := range paths {
		if filepath.Base(path) != "package.json" {
			continue
		}
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		var m struct {
			PackageManager string `json:"packageManager"`
			DevEngines     struct {
				PackageManager json.RawMessage `json:"packageManager"`
			} `json:"devEngines"`
		}
		if json.Unmarshal(data, &m) != nil {
			continue
		}
		if version, ok := strings.CutPrefix(m.PackageManager, tool+"@"); ok {
			out = append(out, version)
		}
		type engine struct{ Name, Version string }
		var engines []engine
		if one := (engine{}); json.Unmarshal(m.DevEngines.PackageManager, &one) == nil && one.Name != "" {
			engines = []engine{one}
		} else {
			json.Unmarshal(m.DevEngines.PackageManager, &engines)
		}
		for _, e := range engines {
			if e.Name == tool {
				out = append(out, e.Version)
			}
		}
	}
	return out
}

// pnpmUnpinned is pnpmMajor's answer for a project that pins no pnpm
// version: larger than any real major, so current behaviour applies.
const pnpmUnpinned = 1 << 30

// leadingMajor reads the major version a version string starts with.
func leadingMajor(version string) (int, bool) {
	end := 0
	for end < len(version) && version[end] >= '0' && version[end] <= '9' {
		end++
	}
	n, err := strconv.Atoi(version[:end])
	return n, err == nil
}

// npmrcSettings are the settings of the .npmrc files npm reads for a
// directory, the later file winning.
type npmrcSettings map[string]string

func (s npmrcSettings) get(key string) (string, bool) {
	v, ok := s[key]
	return v, ok
}

// npmrcValues reads every key of the user .npmrc and the nearest project
// .npmrc above dir, the same files applyNpmrcFiles reads.
func (c *registryClient) npmrcValues(dir string) npmrcSettings {
	out := npmrcSettings{}
	read := func(path string) {
		for _, e := range c.readNpmrc(path).entries {
			out[e.key] = e.value
		}
	}
	userrc := c.npmUserconfig()
	if userrc != "" {
		read(userrc)
	}
	for d := dir; ; d = filepath.Dir(d) {
		if path := filepath.Join(d, ".npmrc"); path != userrc && fileExists(path) {
			read(path)
			break
		}
		if filepath.Dir(d) == d {
			break
		}
	}
	return out
}

// pnpmGlobalConfig is pnpm's global config.yaml, or nil.
func (c *registryClient) pnpmGlobalConfig() *yamlNode {
	dir := c.pnpmConfigDir()
	if dir == "" {
		return nil
	}
	data, err := os.ReadFile(filepath.Join(dir, "config.yaml"))
	if err != nil {
		return nil
	}
	return parseYAMLite(data)
}

// nearestYAML parses the nearest file called name at or above dir, or nil.
func nearestYAML(dir, name string) *yamlNode {
	for d := dir; ; d = filepath.Dir(d) {
		if data, err := os.ReadFile(filepath.Join(d, name)); err == nil {
			return parseYAMLite(data)
		}
		if filepath.Dir(d) == d {
			return nil
		}
	}
}

// yarnrcFiles are yarn 1's .yarnrc files for dir, lowest precedence first.
func (c *registryClient) yarnrcFiles(dir string) []string {
	var files []string
	if c.home != "" {
		files = append(files, filepath.Join(c.home, ".yarnrc"))
	}
	for _, d := range ancestors(dir) {
		if path := filepath.Join(d, ".yarnrc"); len(files) == 0 || path != files[0] {
			files = append(files, path)
		}
	}
	return files
}

// readYarnrc reads a yarn 1 .yarnrc as key-value pairs.
func readYarnrc(path string) map[string]string {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	out := map[string]string{}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || line[0] == '#' {
			continue
		}
		key, value := splitYarnrcLine(line)
		out[key] = value
	}
	return out
}

// yarnrcYMLFiles are yarn 2+'s .yarnrc.yml files for dir, lowest precedence
// first.
func (c *registryClient) yarnrcYMLFiles(dir string) []string {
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
	return files
}

// bunfigFiles are the global .bunfig.toml and the nearest bunfig.toml, the
// files applyBunfig reads.
func (c *registryClient) bunfigFiles(dir string) []string {
	var files []string
	if xdg := c.env("XDG_CONFIG_HOME"); filepath.IsAbs(xdg) {
		files = append(files, filepath.Join(xdg, ".bunfig.toml"))
	} else if c.home != "" {
		files = append(files, filepath.Join(c.home, ".bunfig.toml"))
	}
	for d := dir; ; d = filepath.Dir(d) {
		if path := filepath.Join(d, "bunfig.toml"); fileExists(path) {
			return append(files, path)
		}
		if filepath.Dir(d) == d {
			return files
		}
	}
}
