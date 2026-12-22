package pypi

import (
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// inputs are what a project's tool resolves: its requirements and what
// narrows them.
type inputs struct {
	decls []declared
	// limits are specifiers that narrow a package without requiring it,
	// and overrides those that replace every requirement on one.
	limits        map[string][]string
	overrides     map[string]override
	name, version string
	// whole is set when decls are all there is: no build backend adds to
	// them.
	whole bool
}

// declared is one requirement of a project.
type declared struct {
	decl
	// extra is the project's own extra it belongs to, or "".
	extra string
	// elsewhere says what it comes from when that is no index, member is
	// set when that is a workspace member, and unsure when it depends on
	// the platform.
	elsewhere string
	member    bool
	unsure    bool
}

// projectInputs are what the tool of p resolves, root being its uv
// workspace's root when that is another project. uv does not read the
// tables of other tools.
func projectInputs(p, root *pyproject, tool string) inputs {
	in := inputs{name: p.name, version: p.version, limits: p.limits, overrides: p.overrides, whole: !p.dynamic || len(p.dynamicDeps) > 0 || len(p.dynamicOptional) > 0}
	if root != nil {
		in.limits, in.overrides = root.limits, root.overrides
	}
	source := func(key string) uvSource {
		if s, ok := p.uvSources[key]; ok || root == nil {
			return s
		}
		return root.uvSources[key]
	}
	add := func(d decl, extra string) {
		q := declared{decl: d, extra: extra, elsewhere: d.reason}
		if !d.local {
			q.elsewhere = ""
		}
		if len(d.loc) > 1 && d.loc[0] == "dependency-groups" {
			q.marker = bothMarkers(q.marker, p.groupPythons[normalize(d.loc[1])])
		}
		src := source(normalize(d.name))
		q.unsure = src.several
		dir := d.dir
		if src.path != "" {
			dir = src.path
		}
		if q.dir = ""; dir != "" {
			q.dir = filepath.Join(p.dir, filepath.FromSlash(dir))
		}
		switch src.kind {
		case "workspace":
			q.member = true
		case "path", "git":
			q.elsewhere = src.kind + " dependency"
		case "url":
			q.elsewhere = "URL dependency"
		}
		in.decls = append(in.decls, q)
	}
	for _, d := range p.decls {
		if tool == "uv" && p.hasProject && len(d.loc) > 1 && d.loc[0] == "tool" && d.loc[1] != "uv" {
			continue
		}
		extra := ""
		if d.kind == "optional" && len(d.loc) > 2 {
			extra = normalize(d.loc[2])
		}
		add(d, extra)
	}
	file := func(rel, kind, extra string) {
		data, err := os.ReadFile(filepath.Join(p.dir, filepath.FromSlash(rel)))
		if err != nil {
			return
		}
		for _, d := range parseRequirements(data, func(string) string { return "" }).decls {
			d.kind = kind
			add(d, extra)
		}
	}
	for _, rel := range p.dynamicDeps {
		file(rel, "dependencies", "")
	}
	for _, extra := range sortedKeys(p.dynamicOptional) {
		for _, rel := range p.dynamicOptional[extra] {
			file(rel, "optional", normalize(extra))
		}
	}
	return in
}

// compiledInputs are in as run compiles them: the dependencies, and those
// of the extras it selects. ok is false for a run guget does not read.
func compiledInputs(in inputs, run compileRun, ok bool) inputs {
	all, extras := false, map[string]bool{}
	for _, a := range run.args {
		switch a.name {
		case "--extra":
			for _, e := range strings.Split(a.value, ",") {
				extras[normalize(strings.TrimSpace(e))] = true
			}
		case "--all-extras":
			all = true
		case "--group", "--all-build-deps", "--build-deps-for", "--only-build-deps":
			ok = false
		}
	}
	in.whole = in.whole && ok && filepath.Base(run.input) == "pyproject.toml"
	in.decls = slices.DeleteFunc(in.decls, func(d declared) bool {
		return d.kind != "dependencies" && !(d.kind == "optional" && (all || extras[d.extra]))
	})
	return in
}

// treeInputs are the requirements of a requirements file, with those of
// the files it includes.
func treeInputs(t reqTree) inputs {
	in := inputs{limits: t.constraints, whole: true}
	for _, d := range t.decls {
		q := declared{decl: d.decl}
		if d.local {
			q.elsewhere = d.reason
		}
		in.decls = append(in.decls, q)
	}
	return in
}

// inputsOf reads project's inputs from disk.
func (a *Adapter) inputsOf(project ecosystem.Project) inputs {
	manifest, alone := project.Manifest, project.Manifest == project.Lockfile && len(project.LockIncludes) > 0
	if alone {
		manifest = project.LockIncludes[0]
	}
	if filepath.Base(manifest) != "pyproject.toml" {
		data, err := os.ReadFile(manifest)
		if err != nil {
			return inputs{}
		}
		return treeInputs(a.readRequirementsTree(manifest, data))
	}
	p := readPyprojectAt(manifest)
	if p == nil {
		return inputs{}
	}
	var root *pyproject
	if project.WorkspaceRoot != "" {
		root = readPyprojectAt(project.WorkspaceRoot)
	}
	in := projectInputs(p, root, project.Tool)
	if alone || filepath.Ext(project.Lockfile) == ".txt" {
		run, ok := compiledRun(project.Lockfile)
		in = compiledInputs(in, run, ok)
	}
	return in
}

// readPyprojectAt is the pyproject.toml at path, or nil when it does not
// read.
func readPyprojectAt(path string) *pyproject {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	p, err := parsePyproject(path, data)
	if err != nil {
		return nil
	}
	p.dir = filepath.Dir(path)
	return p
}
