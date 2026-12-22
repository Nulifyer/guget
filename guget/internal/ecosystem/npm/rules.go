package npm

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/npm/npmsemver"
)

// depRule is one entry of a workspace's overrides or resolutions, as the
// graphs read them: the dependencies on name it matches ask for spec
// instead. loadOverrides reads the plain ones that can be edited; the
// lockfile writers refuse the forms they do not write exactly. This reads
// every form it knows and passes over the rest.
type depRule struct {
	key                 string // as the file has it
	parent, parentRange string // "" for every dependent
	name, nameRange     string // nameRange "" for every range
	spec                string
	exact               bool // nameRange is matched as written, as yarn does
}

// dropped is the spec of a dependency pnpm's "-" removes.
const dropped = "-"

// depRules are tool's rules for the workspace at rootDir.
func depRules(rootDir, tool string) []depRule {
	root, _ := os.ReadFile(filepath.Join(rootDir, "package.json"))
	var out []depRule
	reads := tool
	if tool == flavorYarnBerry {
		reads = "yarn"
	}
	for _, source := range overrideSources[reads] {
		if source.file == "pnpm-workspace.yaml" {
			data, err := os.ReadFile(filepath.Join(rootDir, source.file))
			if err != nil {
				continue
			}
			if node := parseYAMLite(data).get(source.path...); node != nil && node.isMap {
				for _, key := range node.keys {
					out = appendRule(out, tool, key, node.values[key].scalar)
				}
			}
			continue
		}
		if body := jsonAt(root, source.path); body != nil {
			out = append(out, objectRules(tool, body, "", "")...)
		}
	}
	if len(out) == 0 {
		return nil
	}
	// "$name" is the root's own spec of name.
	if m, err := parseManifest(filepath.Join(rootDir, "package.json"), root); err == nil {
		for i, r := range out {
			if name, ok := strings.CutPrefix(r.spec, "$"); ok {
				out[i].spec = ""
				for _, section := range dependencySections {
					if spec := m.sections[section][name]; spec != "" {
						out[i].spec = spec
						break
					}
				}
			}
		}
	}
	seen := map[string]bool{}
	out = slices.DeleteFunc(out, func(r depRule) bool {
		id := r.parent + "@" + r.parentRange + ">" + r.key
		again := seen[id] // the source read first wins
		seen[id] = true
		return again || r.spec == ""
	})
	if tool != flavorYarn {
		// The rule that says most wins. yarn 1 takes the first.
		weight := func(r depRule) int {
			n := 0
			for i, s := range []string{r.nameRange, r.parentRange, r.parent} {
				if s != "" {
					n += 1 << i
				}
			}
			return n
		}
		slices.SortStableFunc(out, func(a, b depRule) int { return weight(b) - weight(a) })
	}
	return out
}

// projectRules are the rules for project's workspace at rootDir. was are
// the overrides its lockfile records, or nil: a project that pins no pnpm
// may be pnpm 10's or 11's, which read other files, and the lockfile tells.
func (a *Adapter) projectRules(project ecosystem.Project, rootDir string, was map[string]string) []depRule {
	flavor := a.client.configFlavor(project)
	switch flavor {
	case flavorPnpmUnpinned:
		rules := depRules(rootDir, flavorPnpm11)
		if len(was) > 0 && changedOverride(rules, was, flavorPnpm) != "" {
			if older := depRules(rootDir, flavorPnpm); len(older) > 0 {
				return older
			}
		}
		return rules
	}
	return depRules(rootDir, flavor)
}

// objectRules reads an overrides object, npm's nested ones too: below a
// package, "." is the package itself and the rest its dependencies.
func objectRules(tool string, body json.RawMessage, parent, parentRange string) []depRule {
	var values map[string]json.RawMessage
	names, ok := objectKeys(body)
	if !ok || json.Unmarshal(body, &values) != nil {
		return nil
	}
	var out []depRule
	for _, key := range names {
		var spec string
		if json.Unmarshal(values[key], &spec) == nil {
			if key == "." {
				out = append(out, depRule{key: key, name: parent, nameRange: parentRange, spec: spec})
				continue
			}
			before := len(out)
			out = appendRule(out, tool, key, spec)
			if parent != "" && len(out) > before {
				out[before].parent, out[before].parentRange = parent, parentRange
			}
			continue
		}
		if tool == flavorNPM || tool == flavorBun {
			name, rng := splitDescriptor(key)
			out = append(out, objectRules(tool, values[key], name, rng)...)
		}
	}
	return out
}

// objectKeys are the keys of a JSON object in file order.
func objectKeys(body json.RawMessage) ([]string, bool) {
	dec := json.NewDecoder(bytes.NewReader(body))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return nil, false
	}
	var names []string
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return nil, false
		}
		name, _ := tok.(string)
		var skip json.RawMessage
		if err := dec.Decode(&skip); err != nil {
			return nil, false
		}
		names = append(names, name)
	}
	return names, true
}

// appendRule adds the rule key: spec states: "name", "name@range", pnpm's
// "parent>name", and the resolutions "parent/name", "**/name", and
// "**/parent/name".
func appendRule(rules []depRule, tool, key, spec string) []depRule {
	r := depRule{key: key, spec: spec, exact: tool == flavorYarn || tool == flavorYarnBerry}
	if rng, ok := strings.CutPrefix(spec, "npm:"); ok && tool == flavorYarnBerry && !strings.Contains(rng, "@") {
		if _, err := npmsemver.ParseRangeLoose(rng); err == nil {
			r.spec = rng // yarn 2+ writes every registry range so
		}
	}
	split := func(s string) (string, string) {
		name, rng := splitDescriptor(strings.TrimSpace(s))
		return name, strings.TrimPrefix(rng, "npm:")
	}
	switch tool {
	case flavorYarn, flavorYarnBerry, flavorBun:
		rest := key
		if name, _ := splitDescriptor(rest); name == rest || strings.HasSuffix(name, "/") || !strings.Contains(rest[len(name):], "/") {
			var segs []string
			for _, seg := range yarnPackagePath(rest) {
				if seg != "**" {
					segs = append(segs, seg)
				}
			}
			switch len(segs) {
			case 1:
				r.name, r.nameRange = split(segs[0])
			case 2:
				r.parent, r.parentRange = split(segs[0])
				r.name, r.nameRange = split(segs[1])
			default:
				return rules
			}
		} else {
			r.name, r.nameRange = split(rest) // a range with a slash in it
		}
	default:
		parent, name, nested := strings.Cut(key, ">")
		if nested && !strings.HasSuffix(parent, "@") && !strings.Contains(name, ">") && !strings.HasPrefix(name, "=") {
			r.parent, r.parentRange = split(parent)
			r.name, r.nameRange = split(name)
		} else {
			r.name, r.nameRange = split(key)
		}
	}
	if r.name == "" || strings.ContainsAny(r.name, "*") {
		return rules
	}
	return append(rules, r)
}

// under reports whether the rule's parent is name at version.
func (r depRule) under(name, version string) bool {
	return r.parent == name && (r.parentRange == "" || satisfiesRange(r.parentRange, version))
}

func (r depRule) above() string { return r.parent + "@" + r.parentRange }

// underRules are the rules' parents that each node, by name@version, is
// below, directly or not.
func underRules[N comparable](rules []depRule, nodes []N, read func(N) (name, version string, requires []N)) map[string]map[string]bool {
	out := map[string]map[string]bool{}
	done := map[string]bool{}
	for _, rule := range rules {
		if rule.parent == "" || done[rule.above()] {
			continue
		}
		done[rule.above()] = true
		seen := map[N]bool{}
		var queue []N
		for _, n := range nodes {
			if name, version, _ := read(n); rule.under(name, version) {
				seen[n] = true
				queue = append(queue, n)
			}
		}
		for ; len(queue) > 0; queue = queue[1:] {
			name, version, requires := read(queue[0])
			id := name + "@" + version
			if out[id] == nil {
				out[id] = map[string]bool{}
			}
			out[id][rule.above()] = true
			for _, to := range requires {
				if !seen[to] {
					seen[to] = true
					queue = append(queue, to)
				}
			}
		}
	}
	return out
}

// ruleFor is the spec rules give a dependency on name, which its
// dependent parent at version asks for with spec. below are the parents
// (depRule.above) the dependent is somewhere below, which count for npm.
func ruleFor(rules []depRule, parent, version, name, spec string, below map[string]bool) (string, bool) {
	for _, r := range rules {
		if r.name != name || r.parent != "" && !r.under(parent, version) && !below[r.above()] {
			continue
		}
		if r.nameRange != "" {
			if bare := strings.TrimPrefix(spec, "npm:"); bare != r.nameRange && (r.exact || !satisfiesRange(r.nameRange, lowest(bare))) {
				continue
			}
		}
		return r.spec, true
	}
	return "", false
}

// lowest is the lowest version rng allows, or "".
func lowest(rng string) string {
	r, err := npmsemver.ParseRangeLoose(rng)
	if err != nil {
		return ""
	}
	v, ok := r.MinVersion()
	if !ok {
		return ""
	}
	return v.String()
}
