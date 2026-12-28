package cargo

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/edit"
	"github.com/nulifyer/guget/internal/toml"
)

var (
	_ ecosystem.PackageManager = (*Adapter)(nil)
	_ ecosystem.Restorer       = (*Adapter)(nil)
)

// addKinds are the dependency tables cargo add writes to: its default, then
// --dev and --build.
var addKinds = []string{"dependencies", "dev-dependencies", "build-dependencies"}

// addKinds are Cargo's dependency tables for a package. A virtual workspace
// manifest has no package, and cargo add refuses it, so it has none.
// AddPlaces are addKinds in project's Cargo.toml.
func (a *Adapter) AddPlaces(project ecosystem.Project) []ecosystem.AddPlace {
	return ecosystem.PlacesIn(project.Manifest, a.addKinds(project)...)
}

func (a *Adapter) addKinds(project ecosystem.Project) []string {
	m, err := readManifest(project.Manifest)
	if err != nil || !m.hasPackage {
		return nil
	}
	return slices.Clone(addKinds)
}

// AddDependency plans what cargo add name@version (with --dev or --build
// for those kinds) writes to project's Cargo.toml, taking the crate from the
// registry cargo add uses without --registry. See AddDependencySource.
func (a *Adapter) AddDependency(ctx context.Context, pending []edit.Change, project ecosystem.Project, name, version, kind string) ([]edit.Change, error) {
	return a.AddDependencySource(ctx, pending, project, name, version, kind, "")
}

// AddDependencySource plans what cargo add --registry source name@version
// writes; the empty source is the registry cargo add uses without
// --registry (registry.default, or crates.io). Cargo reads "crates-io" as no
// registry at all, so:
//
//   - from crates.io (or its replacement): name.workspace = true when the
//     workspace declares name in [workspace.dependencies] at a requirement
//     version satisfies, as cargo add name does in a member, and
//     name = "version" otherwise;
//   - from any other registry: name = { version = "version", registry =
//     "source" }, whatever the workspace declares, as cargo add --registry
//     source name@version writes.
//
// The line goes into the table where cargo puts it: in key order when the
// table is sorted, at its end when not, and in a new table at the end of
// the file when there is none. Cargo.lock is not changed; Restore
// brings it up to date.
func (a *Adapter) AddDependencySource(_ context.Context, pending []edit.Change, project ecosystem.Project, name, version, kind, source string) ([]edit.Change, error) {
	if err := checkCrateName(name); err != nil {
		return nil, err
	}
	registry, err := a.chosenRegistry(project, source)
	if err != nil {
		return nil, err
	}
	v, err := parseVersion(version)
	if err != nil {
		return nil, fmt.Errorf("%q is not a version: %w", version, err)
	}
	before, err := edit.ReadBefore(pending, project.Manifest)
	if err != nil {
		return nil, err
	}
	data, err := edit.ReadAfter(pending, project.Manifest)
	if err != nil {
		return nil, err
	}
	m, err := parseManifest(project.Manifest, data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", project.Manifest, err)
	}
	if !m.hasPackage {
		return nil, fmt.Errorf("%s is a virtual workspace manifest with no [package]; add %s to one of the workspace's members", project.Manifest, name)
	}
	if !slices.Contains(addKinds, kind) {
		return nil, fmt.Errorf("Cargo has no %q table; use dependencies, dev-dependencies, or build-dependencies", kind)
	}
	inherits := registry == "" && a.inherits(pending, project, m, name, v)
	if e := declaredIn(m, kind, name); e != nil {
		disk, err := parseManifest(project.Manifest, before)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", project.Manifest, err)
		}
		if declaredIn(disk, kind, name) != nil {
			return nil, fmt.Errorf("%s already declares %s in [%s]", project.Manifest, name, kind)
		}
		wanted := depEntry{version: version, registry: registry}
		if inherits {
			wanted = depEntry{workspace: true}
		}
		if err := ecosystem.PendingAdded(project.Manifest, e.place(), e.source(), wanted.source()); err != nil {
			return nil, err
		}
		return oneChange(project.Manifest, before, data)
	}
	l := newLayout(data)
	if under := strings.ReplaceAll(kind, "-", "_"); under != kind && l.declares(under) {
		return nil, fmt.Errorf("%s uses the [%s] spelling, which cargo add no longer supports; rename it to [%s] first", project.Manifest, under, kind)
	}

	line := keyText(name) + " = " + toml.Quote(version)
	switch {
	case registry != "":
		line = keyText(name) + " = { version = " + toml.Quote(version) + ", registry = " + toml.Quote(registry) + " }"
	case inherits:
		line = keyText(name) + ".workspace = true"
	}
	after, err := l.insertKey([]string{kind}, name, line)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", project.Manifest, err)
	}
	return oneChange(project.Manifest, before, after)
}

func oneChange(path string, before, after []byte) ([]edit.Change, error) {
	change, err := edit.NewChange(path, before, after)
	if err != nil {
		return nil, err
	}
	return []edit.Change{change}, nil
}

// declaredIn is the entry that declares the crate name, or uses it as its
// key, in m's kind table, or nil.
func declaredIn(m *manifest, kind, name string) *depEntry {
	for _, e := range m.deps {
		if e.kind == kind && e.target == "" && (e.key == name || e.crate() == name) {
			return e
		}
	}
	return nil
}

// source is where the entry takes its version from, as a conflict names
// it: "1.0", "1.0 from my-registry", or "the workspace's version".
func (d *depEntry) source() string {
	switch {
	case d.workspace:
		return "the workspace's version"
	case d.registry != "":
		return d.version + " from " + d.registry
	}
	return d.version
}

// checkCrateName applies crates.io's naming rules, which every registry
// cargo talks to shares: ASCII letters, digits, - and _, starting with a
// letter.
func checkCrateName(name string) error {
	if name == "" || len(name) > 64 {
		return fmt.Errorf("%q is not a crate name", name)
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		letter := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
		if i == 0 && !letter || !letter && !(c >= '0' && c <= '9') && c != '-' && c != '_' {
			return fmt.Errorf("%q is not a crate name: names use letters, digits, - and _, and start with a letter", name)
		}
	}
	return nil
}

// inherits reports whether cargo add would write name.workspace = true in
// project: its workspace declares name in [workspace.dependencies], at a
// requirement v satisfies (or at none, for a path or git dependency).
func (a *Adapter) inherits(pending []edit.Change, project ecosystem.Project, m *manifest, name string, v version) bool {
	root := m
	if project.WorkspaceRoot != "" && project.WorkspaceRoot != project.Manifest {
		data, err := edit.ReadAfter(pending, project.WorkspaceRoot)
		if err != nil {
			return false
		}
		if root, err = parseManifest(project.WorkspaceRoot, data); err != nil {
			return false
		}
	} else if !m.hasWorkspace {
		return false
	}
	for _, wd := range root.wsDeps {
		if wd.key != name {
			continue
		}
		if !wd.hasVersion {
			return true
		}
		r, err := parseReq(wd.version)
		return err == nil && r.matches(v)
	}
	return false
}

// defaultRegistry is the registry Cargo's registry.default names, or ""
// for crates.io.
func (a *Adapter) defaultRegistry(dir string) string {
	name := a.env("CARGO_REGISTRY_DEFAULT")
	if name == "" {
		name = a.cargoConfig(dir).Registry.Default
	}
	if name == "crates-io" {
		return ""
	}
	return name
}

// declares reports whether the document has a table or dotted key at key.
func (l *layout) declares(key ...string) bool {
	for _, b := range l.blocks {
		if b.header != nil && toml.HasPrefix(b.key, key...) {
			return true
		}
		for _, it := range b.items {
			if toml.HasPrefix(fullKey(b, it), key...) {
				return true
			}
		}
	}
	return false
}

// insertKey returns the document with line, which declares key, added to
// table the way toml_edit adds it for cargo add: in key order when the
// table's keys are sorted (sorting the table, which also orders dotted
// keys), after its last key when not, and in a new table when the document
// has no [table] header.
func (l *layout) insertKey(table []string, key, line string) ([]byte, error) {
	nl := l.newline()
	data := l.data
	for _, b := range l.blocks {
		if len(b.key) >= len(table) || !toml.HasPrefix(table, b.key...) {
			continue
		}
		for _, it := range b.items {
			if fk := fullKey(b, it); toml.HasPrefix(fk, table...) || toml.HasPrefix(table, fk...) {
				return nil, fmt.Errorf("[%s] is written as an inline table or dotted keys; guget adds only to a [%s] table", joinKey(table), joinKey(table))
			}
		}
	}

	if b := l.table(table...); b != nil {
		if len(b.items) == 0 {
			at := b.header.end
			return insertAt(data, at, lineBreakBefore(data, at, nl)+line+nl), nil
		}
		body := make([]bodyItem, 0, len(b.items)+1)
		for _, it := range b.items {
			text := string(data[it.start:it.end])
			if !strings.HasSuffix(text, "\n") {
				text += nl
			}
			body = append(body, bodyItem{key: it.key, text: text})
		}
		body = append(body, bodyItem{key: []string{key}, text: line + nl})
		if tableSorted(b.items) {
			sort.SliceStable(body, func(i, j int) bool { return compareKeys(body[i].key, body[j].key) < 0 })
		}
		var out strings.Builder
		for _, it := range body {
			out.WriteString(it.text)
		}
		start, end := b.items[0].start, b.items[len(b.items)-1].end
		return append(append(append([]byte(nil), data[:start]...), out.String()...), data[end:]...), nil
	}

	text := nl + "[" + joinKey(table) + "]" + nl + line + nl
	// Subtables such as [dependencies.serde] define the table implicitly;
	// toml_edit writes its header just before the first of them.
	for _, b := range l.blocks {
		if b.header != nil && len(b.key) > len(table) && toml.HasPrefix(b.key, table...) {
			return insertAt(data, b.start, text), nil
		}
	}
	at := l.trailing
	return insertAt(data, at, lineBreakBefore(data, at, nl)+text), nil
}

// lineBreakBefore is the newline to write before inserting at offset at, when
// at ends a last line that has none.
func lineBreakBefore(data []byte, at int, nl string) string {
	if at > 0 && at == len(data) && data[at-1] != '\n' {
		return nl
	}
	return ""
}

type bodyItem struct {
	key  []string
	text string
}

// tableSorted reports whether a table's keys are in order, as cargo add
// checks before deciding to keep them sorted. Dotted keys count once, by
// their first segment, where they first appear.
func tableSorted(items []item) bool {
	seen := map[string]bool{}
	last := ""
	for _, it := range items {
		k := it.key[0]
		if seen[k] {
			continue
		}
		seen[k] = true
		if k < last {
			return false
		}
		last = k
	}
	return true
}

// compareKeys orders key paths segment by segment, as toml_edit sorts a
// table and each dotted table inside it.
func compareKeys(a, b []string) int {
	for i := 0; i < len(a) && i < len(b); i++ {
		if c := strings.Compare(a[i], b[i]); c != 0 {
			return c
		}
	}
	return len(a) - len(b)
}
