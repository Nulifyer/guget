package npm

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem/npm/npmsemver"
)

// override is a top-level override that sets the version of one package
// everywhere in a workspace, direct dependencies included: npm's overrides,
// yarn's resolutions, pnpm's overrides, bun's overrides and resolutions.
type override struct {
	owner string   // the file holding it
	path  []string // where: a JSON path in package.json, or ["overrides", key] in pnpm-workspace.yaml
	spec  string
}

// overrideSource is one place a package manager reads overrides from.
type overrideSource struct {
	file string   // "package.json" or "pnpm-workspace.yaml"
	path []string // the object or mapping holding them
	glob bool     // whether "**/name" also means every name (yarn's resolutions)
}

// overrideSources lists where each tool reads overrides, highest precedence
// first. Deno and unknown tools have none guget reads.
var overrideSources = map[string][]overrideSource{
	"npm":  {{"package.json", []string{"overrides"}, false}},
	"pnpm": {{"pnpm-workspace.yaml", []string{"overrides"}, false}, {"package.json", []string{"pnpm", "overrides"}, false}, {"package.json", []string{"resolutions"}, false}},
	"yarn": {{"package.json", []string{"resolutions"}, true}},
	"bun":  {{"package.json", []string{"overrides"}, false}, {"package.json", []string{"resolutions"}, true}},

	// pnpm 11 no longer reads the pnpm field of package.json.
	flavorPnpm11: {{"pnpm-workspace.yaml", []string{"overrides"}, false}},
}

// loadOverrides reads the top-level overrides that tool honours in the
// workspace (or standalone project) rooted at rootDir, by package name. Only
// an override keyed by a bare package name ("foo", or "**/foo" for
// resolutions) whose value is a semver range counts: version selectors
// ("foo@1"), paths ("a>b", "a/b"), nested objects, references ("$foo"),
// removals ("-"), and non-registry values leave the dependency to its own
// spec.
func loadOverrides(rootDir, tool string) map[string]override {
	out := map[string]override{}
	for _, source := range overrideSources[tool] {
		file := filepath.Join(rootDir, source.file)
		data, err := os.ReadFile(file)
		if err != nil {
			continue
		}
		var keys []string
		values := map[string]string{}
		if source.file == "pnpm-workspace.yaml" {
			node := parseYAMLite(data).get(source.path...)
			if node == nil || !node.isMap {
				continue
			}
			for _, key := range node.keys {
				if child := node.values[key]; !child.isMap && child.items == nil {
					keys = append(keys, key)
					values[key] = child.scalar
				}
			}
		} else {
			body := jsonAt(data, source.path)
			if body == nil {
				continue
			}
			if keys, values, err = orderedStringObject(body); err != nil {
				continue
			}
		}
		for _, key := range keys {
			name, ok := overrideName(key, source.glob)
			if _, seen := out[name]; !ok || seen || !plainOverrideSpec(values[key]) {
				continue
			}
			path := append(append([]string{}, source.path...), key)
			out[name] = override{owner: file, path: path, spec: values[key]}
		}
	}
	return out
}

// jsonAt returns the raw JSON value at path in data, or nil.
func jsonAt(data []byte, path []string) json.RawMessage {
	raw := json.RawMessage(data)
	for _, key := range path {
		var obj map[string]json.RawMessage
		if json.Unmarshal(raw, &obj) != nil {
			return nil
		}
		next, ok := obj[key]
		if !ok {
			return nil
		}
		raw = next
	}
	return raw
}

// overrideName returns the package an override key applies to everywhere,
// or ok false for a key with a selector or a parent path.
func overrideName(key string, glob bool) (string, bool) {
	if glob {
		key = strings.TrimPrefix(key, "**/")
	}
	if key == "" || strings.ContainsAny(key, "> ") {
		return "", false
	}
	if name, _ := splitDescriptor(key); name != key {
		return "", false // foo@1
	}
	slashes := strings.Count(key, "/")
	if strings.HasPrefix(key, "@") {
		return key, slashes == 1
	}
	return key, slashes == 0
}

func plainOverrideSpec(spec string) bool {
	if spec == "" || strings.HasPrefix(spec, "$") || !registryPackage(spec) {
		return false
	}
	_, err := npmsemver.ParseRange(spec)
	return err == nil
}
