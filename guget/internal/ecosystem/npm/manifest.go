package npm

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// dependencySections are the package.json sections that declare
// dependencies, in the order npm reports them.
var dependencySections = []string{"dependencies", "devDependencies", "peerDependencies", "optionalDependencies"}

// manifest is the part of a package.json guget reads.
type manifest struct {
	path           string
	Name           string                       `json:"name"`
	Version        string                       `json:"version"`
	PackageManager string                       `json:"packageManager"`
	Workspaces     json.RawMessage              `json:"workspaces"`
	Catalog        map[string]string            `json:"catalog"`
	Catalogs       map[string]map[string]string `json:"catalogs"`
	Engines        json.RawMessage              `json:"engines"`
	PeerMeta       map[string]struct {
		Optional bool `json:"optional"`
	} `json:"peerDependenciesMeta"`
	sections map[string]map[string]string
	order    map[string][]string // section -> names in file order
}

// workspaceConfig is the workspaces field in either form: an array of globs,
// or an object with packages and (bun) catalogs.
type workspaceConfig struct {
	Packages []string                     `json:"packages"`
	Catalog  map[string]string            `json:"catalog"`
	Catalogs map[string]map[string]string `json:"catalogs"`
}

// optionalPeers are the peers an install leaves to the consumer.
func (m *manifest) optionalPeers() map[string]bool {
	var out map[string]bool
	for name, meta := range m.PeerMeta {
		if meta.Optional {
			if out == nil {
				out = map[string]bool{}
			}
			out[name] = true
		}
	}
	return out
}

func readManifest(path string) (*manifest, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return parseManifest(path, data)
}

func parseManifest(path string, data []byte) (*manifest, error) {
	m := &manifest{path: path, sections: map[string]map[string]string{}, order: map[string][]string{}}
	if err := json.Unmarshal(data, m); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	for _, section := range dependencySections {
		body, ok := raw[section]
		if !ok {
			continue
		}
		names, values, err := orderedStringObject(body)
		if err != nil {
			return nil, fmt.Errorf("%s: %s: %w", path, section, err)
		}
		m.sections[section] = values
		m.order[section] = names
	}
	return m, nil
}

// orderedStringObject decodes a JSON object of strings, keeping key order so
// output follows the file. Non-string values are skipped.
func orderedStringObject(body json.RawMessage) ([]string, map[string]string, error) {
	dec := json.NewDecoder(bytes.NewReader(body))
	tok, err := dec.Token()
	if err != nil {
		return nil, nil, err
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return nil, nil, fmt.Errorf("not an object")
	}
	var names []string
	values := map[string]string{}
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return nil, nil, err
		}
		key, _ := keyTok.(string)
		var value any
		if err := dec.Decode(&value); err != nil {
			return nil, nil, err
		}
		text, ok := value.(string)
		if !ok {
			continue
		}
		if _, seen := values[key]; !seen {
			names = append(names, key)
		}
		values[key] = text
	}
	return names, values, nil
}

func (m *manifest) workspaces() workspaceConfig {
	var cfg workspaceConfig
	if len(m.Workspaces) == 0 {
		return cfg
	}
	if err := json.Unmarshal(m.Workspaces, &cfg.Packages); err == nil {
		return cfg
	}
	_ = json.Unmarshal(m.Workspaces, &cfg)
	return cfg
}

// catalog returns the named catalog ("" for the default) that bun declares
// in package.json, either at the top level or under workspaces.
func (m *manifest) catalog(name string) map[string]string {
	ws := m.workspaces()
	if name == "" || name == "default" {
		if ws.Catalog != nil {
			return ws.Catalog
		}
		if m.Catalog != nil {
			return m.Catalog
		}
		if c := ws.Catalogs["default"]; c != nil {
			return c
		}
		return m.Catalogs["default"]
	}
	if c := ws.Catalogs[name]; c != nil {
		return c
	}
	return m.Catalogs[name]
}

// expandWorkspaceGlobs returns the package.json files that the workspace
// patterns of the root directory select. Patterns follow npm: a directory
// glob relative to the root, "*" within one segment, "**" across segments,
// and a leading "!" excluding earlier matches.
func expandWorkspaceGlobs(rootDir string, patterns []string) []string {
	selected := map[string]bool{}
	for _, pattern := range patterns {
		negate := strings.HasPrefix(pattern, "!")
		pattern = strings.TrimPrefix(pattern, "!")
		pattern = strings.TrimPrefix(filepath.ToSlash(pattern), "./")
		pattern = strings.TrimSuffix(pattern, "/")
		pattern = strings.TrimSuffix(pattern, "/package.json")
		for _, dir := range globDirs(rootDir, strings.Split(pattern, "/")) {
			manifest := filepath.Join(dir, "package.json")
			if negate {
				delete(selected, manifest)
				continue
			}
			if _, err := os.Stat(manifest); err == nil {
				selected[manifest] = true
			}
		}
	}
	out := make([]string, 0, len(selected))
	for path := range selected {
		out = append(out, path)
	}
	sort.Strings(out)
	return out
}

func globDirs(dir string, segments []string) []string {
	if len(segments) == 0 || (len(segments) == 1 && segments[0] == "") {
		return []string{dir}
	}
	segment, rest := segments[0], segments[1:]
	if segment == "**" {
		out := globDirs(dir, rest)
		for _, child := range childDirs(dir) {
			out = append(out, globDirs(child, segments)...)
		}
		return out
	}
	if !strings.ContainsAny(segment, "*?[") {
		child := filepath.Join(dir, segment)
		if info, err := os.Stat(child); err == nil && info.IsDir() {
			return globDirs(child, rest)
		}
		return nil
	}
	var out []string
	for _, child := range childDirs(dir) {
		if ok, _ := filepath.Match(segment, filepath.Base(child)); ok {
			out = append(out, globDirs(child, rest)...)
		}
	}
	return out
}

func childDirs(dir string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, entry := range entries {
		if entry.IsDir() && entry.Name() != "node_modules" && !strings.HasPrefix(entry.Name(), ".") {
			out = append(out, filepath.Join(dir, entry.Name()))
		}
	}
	return out
}
