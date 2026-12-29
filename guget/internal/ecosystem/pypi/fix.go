package pypi

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/edit"
)

// Fixes: uv and Poetry move one locked package; uv and PDM read
// overrides. pip has neither.
func (a *Adapter) Fixes() []ecosystem.FixKind {
	return []ecosystem.FixKind{ecosystem.FixLockMove, ecosystem.FixBumpParent, ecosystem.FixOverride}
}

// LockMove is uv lock --upgrade-package name==version, which moves the
// package to exactly that version and keeps every other locked version,
// or poetry update name --lock, which takes no version and moves it to
// the newest version every requirement allows: the version a fix plan's
// lock move names, or pdm update name --no-sync, which moves it to the
// newest version allowed too. pip keeps no lockfile, so it refuses.
func (a *Adapter) LockMove(project ecosystem.Project, name, version string) ([]ecosystem.Command, error) {
	if !validName.MatchString(name) {
		return nil, fmt.Errorf("%q is not a Python package name", name)
	}
	if _, err := ParseVersion(version); err != nil {
		return nil, fmt.Errorf("%q is not a version: %w", version, err)
	}
	if project.Lockfile == "" {
		return nil, ecosystem.UnsupportedFix("%s keeps no lockfile to move %s in", toolOf(project), name)
	}
	dir := filepath.Dir(project.Lockfile)
	switch filepath.Base(project.Lockfile) {
	case "uv.lock":
		return []ecosystem.Command{{Dir: dir, Argv: []string{"uv", "lock", "--upgrade-package", name + "==" + version}}}, nil
	case "poetry.lock":
		return []ecosystem.Command{{Dir: dir, Argv: []string{"poetry", "update", name, "--lock"}}}, nil
	case "pdm.lock":
		return []ecosystem.Command{{Dir: dir, Argv: []string{"pdm", "update", name, "--no-sync"}}}, nil
	}
	return nil, ecosystem.UnsupportedFix("%s is compiled from its .in file; pin %s there or in a constraints file", filepath.Base(project.Lockfile), name)
}

// LockMovesToNewest is true for poetry and PDM, whose update takes no
// version.
func (a *Adapter) LockMovesToNewest(project ecosystem.Project) bool {
	base := filepath.Base(project.Lockfile)
	return base == "poetry.lock" || base == "pdm.lock"
}

// Override forces name to version for the whole resolution, in the
// workspace root's pyproject.toml: uv's [tool.uv] override-dependencies
// ("name==version"), or PDM's [tool.pdm.resolution.overrides]. An existing
// entry for name is rewritten. Poetry and pip have no override. The file is
// read as pending leaves it.
func (a *Adapter) Override(_ context.Context, pending []edit.Change, project ecosystem.Project, name, version string) ([]edit.Change, error) {
	if !validName.MatchString(name) {
		return nil, fmt.Errorf("%q is not a Python package name", name)
	}
	v, err := ParseVersion(version)
	if err != nil {
		return nil, fmt.Errorf("%q is not a version: %w", version, err)
	}
	file := project.Manifest
	if project.WorkspaceRoot != "" {
		file = project.WorkspaceRoot
	}
	switch project.Tool {
	case "uv", "pdm":
	case "poetry":
		return nil, ecosystem.UnsupportedFix("Poetry has no override; declare %s yourself with guget add to raise its floor", name)
	default:
		return nil, ecosystem.UnsupportedFix("pip has no override; pin %s in a constraints file (-c)", name)
	}
	if filepath.Base(file) != "pyproject.toml" {
		return nil, ecosystem.UnsupportedFix("%s overrides are written in pyproject.toml, and %s is not one", project.Tool, filepath.Base(file))
	}
	before, err := edit.ReadBefore(pending, file)
	if err != nil {
		return nil, err
	}
	data, err := edit.ReadAfter(pending, file)
	if err != nil {
		return nil, err
	}
	doc, err := scanTOML(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	takes := true
	if len(pending) > 0 {
		disk, err := scanTOML(before)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", file, err)
		}
		if takes, err = ecosystem.PendingTakes(file, name, overriddenSpec(disk, project.Tool, name), overriddenSpec(doc, project.Tool, name), "=="+v.raw); err != nil {
			return nil, err
		}
	}
	after := data
	if takes {
		if project.Tool == "uv" {
			after, err = uvOverride(doc, name, name+"=="+v.raw)
		} else {
			after, err = pdmOverride(doc, name, "=="+v.raw)
		}
		if err != nil {
			return nil, fmt.Errorf("%s: %w", file, err)
		}
	}
	c, err := edit.NewChange(file, before, after)
	if err != nil {
		return nil, err
	}
	return []edit.Change{c}, nil
}

// Overridden is name as [tool.uv] override-dependencies or
// [tool.pdm.resolution.overrides] sets it. One with a marker is left out:
// Override does not rewrite it.
func (a *Adapter) Overridden(project ecosystem.Project, name string) (ecosystem.GraphNode, bool) {
	if project.Tool != "uv" && project.Tool != "pdm" {
		return ecosystem.GraphNode{}, false
	}
	data, err := os.ReadFile(cmp.Or(project.WorkspaceRoot, project.Manifest))
	if err != nil {
		return ecosystem.GraphNode{}, false
	}
	doc, err := scanTOML(data)
	if err != nil {
		return ecosystem.GraphNode{}, false
	}
	spec := overriddenSpec(doc, project.Tool, name)
	if spec == "" {
		return ecosystem.GraphNode{}, false
	}
	nodes := []ecosystem.GraphNode{{Name: name, Version: strings.TrimPrefix(spec, "==")}}
	a.graphSources(project, nodes)
	return nodes[0], true
}

// overriddenSpec is the specifier tool's override in doc gives name, or ""
// when it has none.
func overriddenSpec(doc *tomlDoc, tool, name string) string {
	if tool == "pdm" {
		table := []string{"tool", "pdm", "resolution", "overrides"}
		for _, st := range doc.tableKeys(table...) {
			if len(st.path) == len(table)+1 && normalize(st.path[len(table)]) == normalize(name) {
				spec, _ := decodeTOMLString(string(doc.data[st.valStart:st.valEnd]))
				return spec
			}
		}
		return ""
	}
	st, ok := doc.kv("tool", "uv", "override-dependencies")
	if !ok {
		return ""
	}
	arr, err := parseTEArray(string(doc.data[st.valStart:st.valEnd]))
	if err != nil {
		return ""
	}
	for _, it := range arr.items {
		if s, ok := it.strValue(); ok {
			if r, err := parseRequirement(s); err == nil && normalize(r.name) == normalize(name) && r.marker == "" {
				return r.spec
			}
		}
	}
	return ""
}

// uvOverride sets name's entry of [tool.uv] override-dependencies to req.
func uvOverride(doc *tomlDoc, name, req string) ([]byte, error) {
	path := []string{"tool", "uv", "override-dependencies"}
	if st, ok := doc.kv(path...); ok {
		raw := string(doc.data[st.valStart:st.valEnd])
		if arr, err := parseTEArray(raw); err == nil {
			for i, it := range arr.items {
				s, ok := it.strValue()
				if !ok {
					continue
				}
				if r, err := parseRequirement(s); err == nil && normalize(r.name) == normalize(name) {
					if r.marker != "" || r.url != "" {
						return nil, fmt.Errorf("override-dependencies already overrides %s with %q; change it by hand", name, s)
					}
					arr.items[i].raw = quoteTOML(req)
					return checked(splice(doc.data, st.valStart, st.valEnd, fixNL(arr.render(), doc.nl)))
				}
			}
		}
	}
	return addToArray(doc, path, name, req, styleTomlEdit)
}

// pdmOverride sets name in [tool.pdm.resolution.overrides] to spec.
func pdmOverride(doc *tomlDoc, name, spec string) ([]byte, error) {
	table := []string{"tool", "pdm", "resolution", "overrides"}
	for _, st := range doc.tableKeys(table...) {
		if len(st.path) == len(table)+1 && normalize(st.path[len(table)]) == normalize(name) {
			return checked(splice(doc.data, st.valStart, st.valEnd, quoteTOML(spec)))
		}
	}
	return insertKV(doc, table, keyTOML(name)+" = "+quoteTOML(spec), styleTomlEdit, false)
}

// toolOf names the project's tool for messages.
func toolOf(project ecosystem.Project) string {
	if project.Tool == "" {
		return "pip"
	}
	return project.Tool
}

// graphSources gives each node the Source Load gives a declaration of the
// same package: the index the lockfile says served it, nothing for a git,
// path, or workspace package, and otherwise the project's indexes, a
// private one first, all of which Assess then searches. A project Load
// has not seen gets none, so nothing is asked about its packages.
func (a *Adapter) graphSources(project ecosystem.Project, nodes []ecosystem.GraphNode) {
	a.mu.Lock()
	refs, ok := a.plans[project.Manifest]
	a.mu.Unlock()
	if !ok {
		return
	}
	var lk lock
	if data, err := os.ReadFile(project.Lockfile); err == nil {
		lk, _ = parseTOMLLock(project.Lockfile, data)
	}
	all := a.redactAll(urlsOf(refs))
	for i := range nodes {
		n := &nodes[i]
		cands := all
		if project.Tool == "pdm" {
			cands = a.redactAll(urlsOf(routeRefs(refs, n.Name)))
		}
		entry, locked := lk.resolved(n.Name, "=="+n.Version)
		guessed := false
		switch {
		case locked && entry.known && entry.registry != "":
			n.Source = a.source(entry.registry)
		case locked && entry.known:
		case len(cands) > 0:
			n.Source = cands[0]
			for _, c := range cands {
				if !publicIndex(c) {
					n.Source = c
					break
				}
			}
			guessed = len(cands) > 1
		}
		if guessed {
			a.mu.Lock()
			a.guesses[guessKey{project.Manifest, normalize(n.Name), n.Source}] = cands
			a.mu.Unlock()
		}
	}
}
