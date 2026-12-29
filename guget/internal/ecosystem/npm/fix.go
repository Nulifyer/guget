package npm

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/npm/npmsemver"
	"github.com/nulifyer/guget/internal/edit"
)

// Fixes: npm and yarn 2+ move a transitive package in the lockfile; every
// tool reads a top-level override (npm and bun overrides, pnpm overrides,
// yarn resolutions).
func (a *Adapter) Fixes() []ecosystem.FixKind {
	return []ecosystem.FixKind{ecosystem.FixLockMove, ecosystem.FixBumpParent, ecosystem.FixOverride}
}

// LockMove is the tool's own update of one package wherever it is in the
// tree, run in the lockfile's directory: npm update name
// --package-lock-only for npm, yarn up -R name --mode=update-lockfile for
// yarn 2 and later. Neither takes a version: each moves the package to the
// newest version every package requiring it allows, which is the version a
// fix plan's lock move names. pnpm, bun, and yarn 1 update only the
// packages a project declares, so they refuse.
func (a *Adapter) LockMove(project ecosystem.Project, name, version string) ([]ecosystem.Command, error) {
	if project.Lockfile == "" {
		return nil, fmt.Errorf("%s has no lockfile to move %s in", project.Name, name)
	}
	if err := validatePackageName(name); err != nil {
		return nil, err
	}
	if strings.HasPrefix(name, "-") {
		// The name comes from the lockfile; the tool would take it as a flag.
		return nil, fmt.Errorf("%q is not an npm package name: it starts with -", name)
	}
	if _, err := npmsemver.Parse(version); err != nil {
		return nil, fmt.Errorf("%q is not a version: %w", version, err)
	}
	dir := filepath.Dir(project.Lockfile)
	switch flavor := a.client.projectFlavor(project); flavor {
	case flavorNPM:
		switch filepath.Base(project.Lockfile) {
		case "package-lock.json", "npm-shrinkwrap.json":
		default:
			return nil, fmt.Errorf("npm cannot move a package in %s", filepath.Base(project.Lockfile))
		}
		return []ecosystem.Command{npmCommand(dir, "update", name, "--package-lock-only", "--ignore-scripts", "--no-save")}, nil
	case flavorYarnBerry:
		return []ecosystem.Command{{Dir: dir, Argv: []string{"yarn", "up", "-R", name, "--mode=update-lockfile"}, Env: quietEnv("yarn")}}, nil
	case flavorYarn:
		return nil, ecosystem.UnsupportedFix("yarn 1 upgrades only the packages a project declares; use a resolution")
	default:
		return nil, ecosystem.UnsupportedFix("%s updates only the packages a project declares; use an override", toolName(project.Tool))
	}
}

// LockMovesToNewest is true where LockMove runs npm update or yarn up -R,
// which take no version.
func (a *Adapter) LockMovesToNewest(project ecosystem.Project) bool {
	switch a.client.projectFlavor(project) {
	case flavorNPM, flavorYarnBerry:
		return true
	}
	return false
}

// Override sets name to version in the top-level overrides the project's
// tool reads, in the workspace root beside the lockfile: package.json's
// overrides (npm, bun), resolutions (yarn), pnpm-workspace.yaml's
// overrides or package.json's pnpm.overrides (pnpm before 11, whichever
// already holds overrides, the workspace file first), pnpm-workspace.yaml
// (pnpm 11), which must already exist. An existing plain entry for name is rewritten; one with
// nested rules is refused, since rewriting it would drop them. The files
// are read as pending leaves them.
func (a *Adapter) Override(_ context.Context, pending []edit.Change, project ecosystem.Project, name, version string) ([]edit.Change, error) {
	if err := validatePackageName(name); err != nil {
		return nil, err
	}
	if _, err := npmsemver.Parse(version); err != nil {
		return nil, fmt.Errorf("%q is not a version: %w", version, err)
	}
	rootDir := overrideRoot(project)
	tool := overrideTool(project)
	sources := overrideSources[tool]
	if len(sources) == 0 {
		return nil, ecosystem.UnsupportedFix("guget knows no overrides %s reads", toolName(project.Tool))
	}
	// The entry name already has, else the first source that already holds
	// overrides, else the first whose file exists.
	chosen, key := -1, name
	ov, overridden := loadOverrides(rootDir, tool)[name]
	if overridden {
		last := len(ov.path) - 1
		key = ov.path[last] // "**/name" too, in resolutions
		chosen = slices.IndexFunc(sources, func(s overrideSource) bool {
			return filepath.Join(rootDir, s.file) == ov.owner && slices.Equal(s.path, ov.path[:last])
		})
	}
	for i, source := range sources {
		if overridden {
			break
		}
		data, err := edit.ReadAfter(pending, filepath.Join(rootDir, source.file))
		if err != nil {
			continue
		}
		if chosen < 0 {
			chosen = i
		}
		if source.file == "pnpm-workspace.yaml" {
			if node := parseYAMLite(data).get(source.path...); node != nil && node.isMap {
				chosen = i
				break
			}
		} else if jsonAt(data, source.path) != nil {
			chosen = i
			break
		}
	}
	if chosen < 0 {
		// pnpm 11 reads overrides from pnpm-workspace.yaml alone; guget
		// edits files and does not create them.
		beside := cmp.Or(project.Lockfile, project.WorkspaceRoot, project.Manifest)
		return nil, ecosystem.UnsupportedFix("no %s beside %s to write the override in", sources[0].file, filepath.Base(beside))
	}
	source := sources[chosen]
	file := filepath.Join(rootDir, source.file)
	before, err := edit.ReadBefore(pending, file)
	if err != nil {
		return nil, err
	}
	data, err := edit.ReadAfter(pending, file)
	if err != nil {
		return nil, err
	}
	takes, err := ecosystem.PendingTakes(file, strings.Join(source.path, ".")+"."+key, overrideAt(source, before, key), overrideAt(source, data, key), version)
	if err != nil {
		return nil, err
	}
	after := data
	if takes {
		if source.file == "pnpm-workspace.yaml" {
			after, err = writeYAMLOverride(data, source.path, key, version)
		} else {
			after, err = writeJSONMember(data, source.path, key, version, detectJSONStyle(data))
		}
		if err != nil {
			return nil, fmt.Errorf("%s: %w", source.file, err)
		}
	}
	c, err := edit.NewChange(file, before, after)
	if err != nil {
		return nil, err
	}
	return []edit.Change{c}, nil
}

// overrideRoot is the folder whose files hold project's overrides: the
// workspace root, beside the lockfile.
func overrideRoot(project ecosystem.Project) string {
	switch {
	case project.Lockfile != "":
		return filepath.Dir(project.Lockfile)
	case project.WorkspaceRoot != "":
		return filepath.Dir(project.WorkspaceRoot)
	}
	return filepath.Dir(project.Manifest)
}

// Overridden is name as the project's top-level overrides set it
// (loadOverrides).
func (a *Adapter) Overridden(project ecosystem.Project, name string) (ecosystem.GraphNode, bool) {
	ov, ok := loadOverrides(overrideRoot(project), overrideTool(project))[name]
	if !ok {
		return ecosystem.GraphNode{}, false
	}
	return ecosystem.GraphNode{Name: name, Version: ov.spec, Source: a.client.projectConfig(project).registryFor(name)}, true
}

// overrideAt is the plain version source's file, with the bytes data, gives
// name, or "" when it gives none.
func overrideAt(source overrideSource, data []byte, name string) string {
	if source.file == "pnpm-workspace.yaml" {
		return parseYAMLite(data).get(source.path...).str(name)
	}
	var version string
	_ = json.Unmarshal(jsonAt(data, append(slices.Clone(source.path), name)), &version)
	return version
}

// writeYAMLOverride sets name to version in the mapping at path of a
// pnpm-workspace.yaml.
func writeYAMLOverride(data []byte, path []string, name, version string) ([]byte, error) {
	if node := parseYAMLite(data).get(path...); node != nil && node.isMap {
		if child, ok := node.values[name]; ok {
			if child.isMap || child.items != nil {
				return nil, fmt.Errorf("%s.%s has nested rules; change it by hand", strings.Join(path, "."), name)
			}
			return replaceYAMLEntry(data, path, name, version)
		}
	}
	return insertYAMLCatalogEntry(data, path, name, version)
}

// writeJSONMember sets key to the string value in the object at path of a
// package.json, creating the objects on the way when they are missing. A
// new member goes last; an existing one must hold a string.
func writeJSONMember(data []byte, path []string, key, value string, st jsonStyle) ([]byte, error) {
	obj, err := jsonRoot(data)
	if err != nil {
		return nil, err
	}
	for depth, k := range path {
		i := obj.member(k)
		if i < 0 {
			text := jsonNested(memberIndent(data, obj, st), path[depth+1:], key, jsonQuote(value), st)
			return jsonInsertMember(data, obj, k, text, nil, st), nil
		}
		if obj, err = parseJSONObject(data, obj.members[i].valueStart); err != nil {
			return nil, fmt.Errorf("%s is not an object", strings.Join(path[:depth+1], "."))
		}
	}
	if j := obj.member(key); j >= 0 {
		m := obj.members[j]
		if data[m.valueStart] != '"' {
			return nil, fmt.Errorf("%s.%s has nested rules; change it by hand", strings.Join(path, "."), key)
		}
		return splice(data, m.valueStart, m.valueEnd, jsonQuote(value)), nil
	}
	return jsonInsertMember(data, obj, key, jsonQuote(value), nil, st), nil
}

// jsonNested is the text of objects nested along path, laid out as a
// member indented by indent, the innermost holding key: rawValue.
func jsonNested(indent string, path []string, key, rawValue string, st jsonStyle) string {
	if len(path) == 0 {
		return jsonNewObject(indent, key, rawValue, st)
	}
	return jsonNewObject(indent, path[0], jsonNested(indent+st.unit, path[1:], key, rawValue, st), st)
}
