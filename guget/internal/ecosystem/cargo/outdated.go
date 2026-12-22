package cargo

import (
	"path/filepath"
	"slices"
	"strings"
)

// lockCheck compares manifests with one Cargo.lock.
type lockCheck struct {
	lock *lockfile
	// root is the workspace's root, or nil for a package on its own.
	root *manifest
	// member reports whether the manifest at a path is one the lockfile is
	// written for, rather than a path dependency from elsewhere.
	member func(path string) bool
	load   func(string) *manifest
	// anySource is set when [patch], [replace] or Cargo's configuration
	// can have a crate come from elsewhere than its declaration says.
	anySource bool

	byName map[string][]*lockPackage
	own    map[string]checked   // by manifest path
	shared map[string]*depEntry // [workspace.dependencies] of root, by key
}

// checked is what the lockfile lacks of one manifest, and the manifests of
// its path dependencies.
type checked struct {
	why  string
	next []string
}

func newLockCheck(lock *lockfile, root *manifest, anySource bool, member func(string) bool, load func(string) *manifest) *lockCheck {
	c := &lockCheck{lock: lock, root: root, member: member, load: load, anySource: anySource || root != nil && root.patched,
		byName: map[string][]*lockPackage{}, own: map[string]checked{}, shared: map[string]*depEntry{}}
	for i := range lock.Package {
		p := &lock.Package[i]
		c.byName[p.Name] = append(c.byName[p.Name], p)
	}
	if root != nil {
		for _, w := range slices.Backward(root.wsDeps) {
			c.shared[w.key] = w
		}
	}
	return c
}

// outdated says how the lockfile no longer fits what the packages at
// paths, and the path dependencies they reach, declare: "it lacks serde".
// It is empty when the lockfile fits, or when only the registry could
// tell: a feature turned on that needs another crate.
func (c *lockCheck) outdated(paths ...string) string {
	seen := map[string]bool{}
	for len(paths) > 0 {
		path := paths[0]
		paths = paths[1:]
		if seen[path] {
			continue
		}
		seen[path] = true
		own, ok := c.own[path]
		if !ok {
			own = c.check(path)
			c.own[path] = own
		}
		if own.why != "" {
			return own.why
		}
		paths = append(paths, own.next...)
	}
	return ""
}

func (c *lockCheck) check(path string) checked {
	m := c.load(path)
	if m == nil || !m.hasPackage {
		return checked{}
	}
	out := checked{why: c.compare(m)}
	for _, d := range m.deps {
		if at, d := c.declared(m, d); d != nil && d.path != "" && c.locks(m, d) {
			out.next = append(out.next, filepath.Join(filepath.Dir(at.path), filepath.FromSlash(d.path), "Cargo.toml"))
		}
	}
	return out
}

// declared is d with what it inherits, and the manifest that says so; nil
// when the workspace does not declare it.
func (c *lockCheck) declared(m *manifest, d *depEntry) (*manifest, *depEntry) {
	if !d.workspace {
		return m, d
	}
	root := c.root
	if m.hasWorkspace {
		root = m
	} else if !c.member(m.path) {
		return nil, nil
	}
	if root == nil {
		return nil, nil
	}
	w := c.shared[d.key]
	if root != c.root {
		w = nil
		if i := slices.IndexFunc(root.wsDeps, func(w *depEntry) bool { return w.key == d.key }); i >= 0 {
			w = root.wsDeps[i]
		}
	}
	if w == nil {
		return nil, nil
	}
	full := *w
	full.kind, full.optional = d.kind, d.optional
	return root, &full
}

// locks reports whether the lockfile is to have m's dependency d: of a
// path dependency from elsewhere it leaves out what only a feature or a
// test needs.
func (c *lockCheck) locks(m *manifest, d *depEntry) bool {
	return c.member(m.path) || !d.optional && d.kind != "dev-dependencies"
}

// compare is outdated for one manifest.
func (c *lockCheck) compare(m *manifest) string {
	var entry *lockPackage
	for _, p := range c.byName[m.name] {
		if p.Source != "" {
			continue
		}
		if entry != nil {
			return "" // two of that name: which is m's is not clear
		}
		entry = p
	}
	if entry == nil {
		return "it does not list " + m.name
	}
	listed := map[string][]*lockPackage{}
	var order []string
	for _, line := range entry.Dependencies {
		f := strings.Fields(line)
		if len(f) == 0 {
			continue
		}
		if _, ok := listed[f[0]]; !ok {
			order = append(order, f[0])
			listed[f[0]] = nil
		}
		for _, p := range c.byName[f[0]] {
			if (len(f) < 2 || p.Version == f[1]) && (len(f) < 3 || "("+p.Source+")" == f[2]) {
				listed[f[0]] = append(listed[f[0]], p)
			}
		}
	}
	names := map[string]bool{}
	for _, d := range m.deps {
		if d.workspace {
			if _, full := c.declared(m, d); full != nil {
				d = full
			} else {
				return "" // an inherited dependency guget does not see
			}
		}
		names[d.crate()] = true
		if !c.locks(m, d) {
			continue
		}
		locked, ok := listed[d.crate()]
		if !ok {
			return "it lacks " + d.crate()
		}
		if why := c.unfit(d, locked); why != "" {
			return why
		}
	}
	for _, name := range order {
		if !names[name] {
			return "it still has " + name
		}
	}
	return ""
}

// unfit says how none of the locked packages is what d asks for.
func (c *lockCheck) unfit(d *depEntry, locked []*lockPackage) string {
	if len(locked) == 0 || d.path != "" && c.anySource {
		return ""
	}
	r, err := parseReq(d.version)
	why := ""
	for _, p := range locked {
		switch {
		case d.path != "":
			if p.Source == "" {
				return ""
			}
			why = "it has " + p.Name + " from elsewhere than " + d.path
		case c.anySource:
			if d.version == "" || err != nil || versionFits(r, p.Version) {
				return ""
			}
			why = "it has " + p.Name + " " + p.Version + ", not " + d.version
		case d.git != "":
			want := "git+" + d.git
			if d.gitAt != "" {
				want += "?" + d.gitAt
			}
			if strings.HasPrefix(p.Source, "git+") && sameRepo(want, lockedSource(p.Source)) {
				return ""
			}
			why = "it has " + p.Name + " from elsewhere than " + strings.TrimPrefix(want, "git+")
		case !fromRegistry.matches(p.Source):
			why = "it has " + p.Name + " from elsewhere than its registry"
		case d.version == "" || err != nil || versionFits(r, p.Version):
			return ""
		default:
			why = "it has " + p.Name + " " + p.Version + ", not " + d.version
		}
	}
	return why
}

func versionFits(r req, locked string) bool {
	v, err := parseVersion(locked)
	return err != nil || r.matches(v)
}

// sameRepo compares git sources as Cargo does: letter case, a final
// slash and .git aside.
func sameRepo(a, b string) bool {
	ra, at, _ := strings.Cut(a, "?")
	rb, bt, _ := strings.Cut(b, "?")
	return at == bt && strings.EqualFold(patchKey(ra), patchKey(rb))
}
