package pypi

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/toml"
)

// lockCheck compares projects with one lockfile, without asking an index.
// It says nothing about a change it cannot judge.
type lockCheck struct {
	tree *lockTree
	// load is the pyproject.toml at a path when it is one of the uv
	// workspace's, else nil, and root the workspace's root.
	load func(path string) *pyproject
	root *pyproject
	dir  string // the lockfile's
	own  map[string]string
}

// outdatedUV says how uv.lock no longer fits p or a workspace member it
// needs: "it lacks serde". It is empty when it fits.
func (c *lockCheck) outdatedUV(p *pyproject) string {
	if p.unmanaged {
		return ""
	}
	seen := map[int]bool{}
	rel, err := filepath.Rel(c.dir, p.dir)
	if err != nil {
		return ""
	}
	at := c.tree.at(filepath.ToSlash(rel))
	if at < 0 {
		if !p.hasProject {
			return "" // a workspace root that is no package
		}
		return "it does not list " + p.name
	}
	if c.root != nil {
		for _, name := range sortedKeys(c.root.limits) {
			if why := c.tree.unfit(name, c.tree.byName[name], strings.Join(c.root.limits[name], ","), c.root.overrides); why != "" {
				return why
			}
		}
		for _, name := range sortedKeys(c.root.overrides) {
			if why := c.tree.unfit(name, c.tree.byName[name], c.root.overrides[name].spec, nil); why != "" {
				return why
			}
		}
	}
	for queue := []int{at}; len(queue) > 0; queue = queue[1:] {
		i := queue[0]
		if seen[i] {
			continue
		}
		seen[i] = true
		dir := c.tree.pkgs[i].dir
		m := c.load(filepath.Join(c.dir, filepath.FromSlash(dir), "pyproject.toml"))
		if m == nil {
			continue
		}
		why, ok := c.own[dir]
		if !ok {
			why = c.compareUV(m, i)
			c.own[dir] = why
		}
		if why != "" {
			return why
		}
		for _, e := range c.tree.pkgs[i].edges {
			if e.to >= 0 && c.tree.pkgs[e.to].dir != "" {
				queue = append(queue, e.to)
			}
		}
	}
	return ""
}

// compareUV is outdatedUV for the package at i alone.
func (c *lockCheck) compareUV(p *pyproject, i int) string {
	pkg := &c.tree.pkgs[i]
	root := c.root
	if root == p {
		root = nil
	}
	in := projectInputs(p, root, "uv")
	python := lowerBound(p.requiresPython)
	self := normalize(p.name)
	declares, elsewhere, asked := map[string]bool{}, map[string]string{}, map[string]map[string]bool{}
	for _, d := range pkg.declares {
		if !declares[d.name] {
			elsewhere[d.name] = d.elsewhere
		} else if elsewhere[d.name] != d.elsewhere {
			elsewhere[d.name] = "?"
		}
		declares[d.name] = true
		if asked[d.name] == nil {
			asked[d.name] = map[string]bool{}
		}
		for _, e := range d.extras {
			asked[d.name][normalize(e)] = true
		}
	}
	now := map[string]bool{self: true}
	for _, d := range in.decls {
		key := normalize(d.name)
		if d.kind == "build-system" || key == self {
			continue
		}
		now[key] = true
		if pkg.declared && p.hasProject {
			if !declares[key] {
				return "it lacks " + d.name
			}
			local := d.elsewhere != "" || d.member
			switch was := elsewhere[key]; {
			case d.unsure || was == "?":
			case !local && was != "":
				return "it has " + d.name + " from " + article(was)
			case local && was == "":
				return "it has " + d.name + " from an index"
			}
		}
		if d.elsewhere != "" || d.member || holds(d.marker, python) == no {
			continue
		}
		at := c.tree.byName[key]
		if to := edgesTo(pkg, key, c.tree); len(to) > 0 {
			at = to
		}
		if why := c.tree.unfit(d.name, at, d.spec, in.overrides); why != "" {
			return why
		}
		for _, extra := range d.extras {
			if pkg.declared && p.hasProject && !asked[key][normalize(extra)] {
				return fmt.Sprintf("it has %s without %s", d.name, extra)
			}
		}
	}
	if pkg.declared && p.hasProject && in.whole {
		for _, d := range pkg.declares {
			if !now[d.name] {
				return "it still has " + d.name
			}
		}
	}
	return ""
}

func (p *lockPkg) hasExtra(extra string) bool {
	return slices.ContainsFunc(p.extras, func(e string) bool { return normalize(e) == normalize(extra) })
}

func article(elsewhere string) string {
	switch elsewhere {
	case "url":
		return "a URL"
	case "path":
		return "a path"
	}
	return elsewhere
}

// edgesTo are the versions pkg's dependency on name was locked at.
func edgesTo(pkg *lockPkg, name string, t *lockTree) []int {
	var out []int
	for _, e := range pkg.edges {
		if e.to >= 0 && t.pkgs[e.to].key == name && !slices.Contains(out, e.to) {
			out = append(out, e.to)
		}
	}
	return out
}

// unfit is how none of the locked versions at fits spec: "it has zod 1.0,
// not >=2". A package from git or a path has the version it has.
func (t *lockTree) unfit(name string, at []int, spec string, overrides map[string]override) string {
	if _, ok := overrides[normalize(name)]; ok || strings.TrimSpace(spec) == "" {
		return ""
	}
	c, err := parseConstraint(spec)
	if err != nil {
		return ""
	}
	first := ""
	for _, i := range at {
		v, err := ParseVersion(t.pkgs[i].version)
		if err != nil || t.pkgs[i].elsewhere != "" || c.allows(v) {
			return ""
		}
		if first == "" {
			first = t.pkgs[i].version
		}
	}
	if first == "" {
		return ""
	}
	return fmt.Sprintf("it has %s %s, not %s", name, first, spec)
}

// outdatedNamed is outdatedUV for a poetry.lock or pdm.lock of p, which
// keep a hash of what they locked: guget looks for what changed only when
// that says something did.
func (t *lockTree) outdatedNamed(p *pyproject, data []byte) string {
	if t.hash != "" && slices.Contains(manifestHashes(t.kind, data), t.hash) {
		return ""
	}
	in := projectInputs(p, nil, "")
	python := lowerBound(p.requiresPython)
	declared := map[string]bool{normalize(p.name): true}
	for _, d := range in.decls {
		key := normalize(d.name)
		if d.kind == "build-system" || key == normalize(p.name) || !t.locksGroup(d) {
			continue
		}
		declared[key] = true
		if d.elsewhere != "" || holds(d.marker, python) == no {
			continue
		}
		at := t.byName[key]
		if len(at) == 0 {
			if d.marker != "" && holds(d.marker, python) != yes {
				continue // perhaps for a Python the project does not run on
			}
			return "it lacks " + d.name
		}
		if why := t.unfit(d.name, at, d.spec, in.overrides); why != "" {
			return why
		}
		for _, extra := range d.extras {
			lacks := t.kind == "pdm.lock" && !slices.ContainsFunc(at, func(i int) bool { return t.pkgs[i].hasExtra(extra) }) ||
				t.kind == "poetry.lock" && !slices.ContainsFunc(at, func(i int) bool { return t.knows(i, normalize(extra)) })
			if lacks {
				return fmt.Sprintf("it has %s without %s", d.name, extra)
			}
		}
	}
	if !in.whole {
		return ""
	}
	required := map[string]bool{}
	for _, pkg := range t.pkgs {
		for _, e := range pkg.edges {
			required[normalize(e.name)] = true
		}
	}
	for _, pkg := range t.pkgs {
		if !declared[pkg.key] && !required[pkg.key] {
			return "it still has " + pkg.name
		}
	}
	return ""
}

// manifestHashes are the hashes of the pyproject.toml in data that a
// lockfile of kind can hold: Poetry 1 leaves [project] out of its own.
func manifestHashes(kind string, data []byte) []string {
	var doc map[string]any
	if toml.Decode(data, &doc) != nil {
		return nil
	}
	if kind == "pdm.lock" {
		if p, _, err := readPDMProject(data); err == nil && p != nil {
			return []string{p.hash}
		}
		return nil
	}
	var out []string
	if h, why := poetryContentHash(doc); why == "" {
		out = append(out, h)
	}
	if doc["project"] != nil {
		delete(doc, "project")
		if h, why := poetryContentHash(doc); why == "" {
			out = append(out, h)
		}
	}
	return out
}

// unsafePackages are those pip-compile leaves out of its output unless
// told to keep them (--allow-unsafe).
var unsafePackages = map[string]bool{"setuptools": true, "pip": true, "distribute": true}

// outdatedCompiled is outdatedUV for a compiled requirements file of the
// requirements in, read from the files named inputs. pip-compile judges
// markers on the machine it runs on, so one without the package says
// nothing.
func (t *lockTree) outdatedCompiled(in inputs, text []byte, names map[string]bool) string {
	leaves := strings.Contains(string(text), "--no-emit-package") || strings.Contains(string(text), "--unsafe-package")
	strips := strings.Contains(string(text), "--strip-extras")
	declared := map[string]bool{}
	for _, d := range in.decls {
		key := normalize(d.name)
		declared[key] = true
		if d.elsewhere != "" {
			continue
		}
		at := t.byName[key]
		if len(at) == 0 {
			if strings.TrimSpace(d.marker) != "" || t.leavesOut[key] || leaves {
				continue
			}
			return "it lacks " + d.name
		}
		if why := t.unfit(d.name, at, withConstraints(d.spec, in.limits[key]), in.overrides); why != "" {
			return why
		}
		for _, extra := range d.extras {
			if t.pip && !strips && !slices.ContainsFunc(at, func(i int) bool { return t.pkgs[i].hasExtra(extra) }) {
				return fmt.Sprintf("it has %s without %s", d.name, extra)
			}
		}
	}
	if !in.whole {
		return ""
	}
	for _, pkg := range t.pkgs {
		if declared[pkg.key] || len(pkg.inputs) == 0 {
			continue
		}
		if !slices.ContainsFunc(pkg.inputs, func(s string) bool { return !names[filepath.Base(filepath.FromSlash(s))] }) {
			return "it still has " + pkg.name
		}
	}
	return ""
}
