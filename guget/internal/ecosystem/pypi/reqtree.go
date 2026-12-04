package pypi

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// reqTree is a requirements file with every file it includes, read the way
// pip reads them.
type reqTree struct {
	// decls are the requirements of the file and of every file it includes
	// with -r, in pip's order, each with the file that declares it.
	decls []ownedDecl
	// constraints are the version specifiers that -c files put on each
	// project, by normalized name. They narrow a requirement's choice but
	// do not make a dependency.
	constraints map[string][]string
	// index is the last --index-url pip reads, across all the files.
	index indexRef
	// extras are every --extra-index-url, in pip's order.
	extras []indexRef
	// inputs are every file read or named, including missing ones.
	inputs []string
	// compile is the compile command in the top file's header.
	compile  []string
	warnings []string
}

// ownedDecl is a requirement and the file that declares it.
type ownedDecl struct {
	decl
	owner string
}

// readRequirementsTree reads the requirements file at path, whose content
// is data, and follows its -r/--requirement and -c/--constraint options as
// pip does: a relative path is relative to the file that names it, and
// everything inside a constraints file, including the files it includes,
// is a constraint. A file already being read is skipped, so a cycle ends;
// a file reached twice is read once.
func (a *Adapter) readRequirementsTree(path string, data []byte) reqTree {
	t := reqTree{constraints: map[string][]string{}}
	top := path
	type key struct {
		path       string
		constraint bool
	}
	seen := map[key]bool{}
	reading := map[string]bool{}
	var visit func(path string, data []byte, constraint bool, from string)
	visit = func(path string, data []byte, constraint bool, from string) {
		k := key{path, constraint}
		if reading[path] {
			t.warnings = append(t.warnings, fmt.Sprintf("%s: skipped including %s, which is already being read (a -r or -c cycle)", from, path))
			return
		}
		if seen[k] {
			return
		}
		seen[k] = true
		if data == nil {
			var err error
			if data, err = os.ReadFile(path); err != nil {
				t.warnings = append(t.warnings, fmt.Sprintf("%s: couldn't read %s: %v", from, path, err))
				return
			}
		}
		reading[path] = true
		defer delete(reading, path)
		f := parseRequirements(data, a.env)
		if path == top {
			t.compile = f.compile
		}
		for _, w := range f.warnings {
			t.warnings = append(t.warnings, fmt.Sprintf("%s: %s", path, w))
		}
		// Requirements and options in file order.
		type item struct {
			at  int
			d   *decl
			opt *reqOption
		}
		var items []item
		for i := range f.decls {
			items = append(items, item{at: f.decls[i].lineStart, d: &f.decls[i]})
		}
		for i := range f.options {
			items = append(items, item{at: f.options[i].at, opt: &f.options[i]})
		}
		sort.SliceStable(items, func(i, j int) bool { return items[i].at < items[j].at })
		for _, it := range items {
			if it.d != nil {
				d := *it.d
				switch {
				case !constraint:
					t.decls = append(t.decls, ownedDecl{d, path})
				case d.spec != "" && d.url == "" && d.marker == "":
					// A constraint with a marker applies only where the
					// marker holds, which guget cannot tell; it is left out.
					key := normalize(d.name)
					t.constraints[key] = append(t.constraints[key], d.spec)
				}
				continue
			}
			switch o := it.opt; o.kind {
			case optIndex:
				t.index = indexRef{url: o.value, from: path}
			case optExtraIndex:
				t.extras = append(t.extras, indexRef{url: o.value, from: path})
			case optRequirement, optConstraint:
				if strings.Contains(o.value, "://") {
					t.warnings = append(t.warnings, fmt.Sprintf("%s: line %d: guget does not follow %s, which is a URL", path, o.line, o.value))
					continue
				}
				next := o.value
				if !filepath.IsAbs(next) {
					next = filepath.Join(filepath.Dir(path), filepath.FromSlash(next))
				}
				next = filepath.Clean(next)
				t.inputs = append(t.inputs, next)
				visit(next, nil, constraint || o.kind == optConstraint, path)
			}
		}
	}
	t.inputs = append(t.inputs, path)
	visit(path, data, false, path)
	return t
}

// withConstraints is spec narrowed by the constraints on its project, as
// pip applies both: the specifiers joined with commas.
func withConstraints(spec string, constraints []string) string {
	parts := make([]string, 0, 1+len(constraints))
	if spec != "" {
		parts = append(parts, spec)
	}
	parts = append(parts, constraints...)
	return strings.Join(parts, ",")
}
