package pypi

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/edit"
	"github.com/nulifyer/guget/internal/toml"
)

// optionalPrefix marks an addKinds entry that adds to an extra:
// "optional:socks" is [project.optional-dependencies] socks.
const optionalPrefix = "optional:"

// validName is PEP 508's project name.
var validName = regexp.MustCompile(`^(?i)[a-z0-9]([a-z0-9._-]*[a-z0-9])?$`)

// layout is what a pyproject.toml offers for adding dependencies.
type layout struct {
	doc *tomlDoc
	// groups are the [dependency-groups] keys; poetryGroups the
	// [tool.poetry.group.<name>] names; pdmGroups the
	// [tool.pdm.dev-dependencies] keys; extras the
	// [project.optional-dependencies] keys. All in file order.
	groups, poetryGroups, pdmGroups, extras []string
}

func readLayout(data []byte) (*layout, error) {
	doc, err := scanTOML(data)
	if err != nil {
		return nil, err
	}
	parsed, err := toml.Parse(data)
	if err != nil {
		return nil, err
	}
	l := &layout{doc: doc}
	add := func(list *[]string, name string) {
		for _, have := range *list {
			if have == name {
				return
			}
		}
		*list = append(*list, name)
	}
	for _, v := range parsed.Values {
		p := v.Path
		switch {
		case len(p) >= 2 && p[0] == "dependency-groups":
			add(&l.groups, p[1])
		case len(p) >= 3 && toml.HasPrefix(p, "project", "optional-dependencies"):
			add(&l.extras, p[2])
		case len(p) >= 4 && toml.HasPrefix(p, "tool", "pdm", "dev-dependencies"):
			add(&l.pdmGroups, p[3])
		case len(p) >= 4 && toml.HasPrefix(p, "tool", "poetry", "group"):
			add(&l.poetryGroups, p[3])
		}
	}
	for _, t := range parsed.Tables {
		switch {
		case len(t) >= 4 && toml.HasPrefix(t, "tool", "poetry", "group"):
			add(&l.poetryGroups, t[3])
		case len(t) >= 2 && t[0] == "dependency-groups":
			add(&l.groups, t[1])
		}
	}
	return l, nil
}

// poetryPEP621 reports whether Poetry adds main dependencies to [project]
// rather than [tool.poetry.dependencies]: it does once [project] declares
// dependencies or optional-dependencies.
func (l *layout) poetryPEP621() bool {
	return l.doc.has("project", "dependencies") || l.doc.has("project", "optional-dependencies")
}

// has reports whether the document defines path, as a key or a table.
func (d *tomlDoc) has(path ...string) bool {
	if _, ok := d.header(path...); ok {
		return true
	}
	for _, st := range d.stmts {
		if st.kind == stmtKV && toml.HasPrefix(st.path, path...) {
			return true
		}
		if st.kind != stmtKV && toml.HasPrefix(st.path, path...) {
			return true
		}
	}
	return false
}

// addKinds lists where a dependency can go: the project's dependencies,
// then the dev group, the other dependency groups, and the extras (as
// "optional:<extra>") the manifest already has. A requirements file has
// one list.
// AddPlaces are addKinds in project's manifest; an extra's place says
// which extra it is.
func (a *Adapter) AddPlaces(project ecosystem.Project) []ecosystem.AddPlace {
	places := ecosystem.PlacesIn(project.Manifest, a.addKinds(project)...)
	for i, p := range places {
		if extra, ok := strings.CutPrefix(p.Kind, optionalPrefix); ok {
			places[i].Description = "the " + extra + " extra"
		}
	}
	return places
}

func (a *Adapter) addKinds(project ecosystem.Project) []string {
	kinds := []string{"dependencies"}
	if filepath.Base(project.Manifest) != "pyproject.toml" {
		return kinds
	}
	data, err := os.ReadFile(project.Manifest)
	if err != nil {
		return kinds
	}
	l, err := readLayout(data)
	if err != nil {
		return kinds
	}
	kinds = append(kinds, "dev")
	seen := map[string]bool{"dev": true}
	groups := l.groups
	switch project.Tool {
	case "poetry":
		groups = append(append([]string(nil), l.groups...), l.poetryGroups...)
	case "pdm":
		groups = append(append([]string(nil), l.groups...), l.pdmGroups...)
	}
	for _, g := range groups {
		if !seen[normalize(g)] {
			seen[normalize(g)] = true
			kinds = append(kinds, g)
		}
	}
	if project.Tool != "poetry" || l.poetryPEP621() {
		for _, e := range l.extras {
			kinds = append(kinds, optionalPrefix+e)
		}
	}
	return kinds
}

// NewSection accepts the name of a dependency group or "optional:<extra>"
// that project does not have yet, as uv add --group and --optional, and
// Poetry's and PDM's, create one.
func (a *Adapter) NewSection(project ecosystem.Project, kind string) (string, error) {
	if filepath.Base(project.Manifest) != "pyproject.toml" {
		return "", errors.New("a requirements file lists dependencies only")
	}
	if prefix, extra, ok := strings.Cut(kind, ":"); ok && strings.EqualFold(prefix+":", optionalPrefix) {
		kind = optionalPrefix + extra
	} else if fixed := fixedSection(project.Tool, kind); fixed != "" {
		return "", fmt.Errorf("for a new section, write a group's name or optional:<extra>; %q reads as %s", kind, fixed)
	}
	data, err := os.ReadFile(project.Manifest)
	if err != nil {
		return "", err
	}
	l, err := readLayout(data)
	if err != nil {
		return "", err
	}
	_, err = addTarget(l, project.Tool, kind)
	return kind, err
}

// fixedSection is the section with a fixed name that kind reads as, though
// it would make a valid group name: a misspelling of "dependencies",
// another tool's word for a section ("devDependencies", "dev-dependencies"),
// "optional" without its extra, or the name tool reserves for the project's
// own dependencies. It is "" for any other name.
func fixedSection(tool, kind string) string {
	word := strings.NewReplacer("-", "", "_", "", ".", "").Replace(strings.ToLower(kind))
	switch {
	case word == "optional" || strings.HasPrefix(word, "optionaldep"):
		return "optional:<extra>"
	case strings.HasPrefix(word, "dev") && nearDependencies(word[len("dev"):]):
		return "dev"
	case nearDependencies(word), strings.Contains(word, "dependenc"),
		tool == "poetry" && word == "main", tool == "pdm" && word == "default":
		return "dependencies"
	}
	return ""
}

// nearDependencies reports whether word is "dependencies" but for at most
// three letters added, left out, or changed, as "dependancy" is.
func nearDependencies(word string) bool {
	const want = "dependencies"
	row := make([]int, len(want)+1)
	for j := range row {
		row[j] = j
	}
	for i := range len(word) {
		diagonal := row[0]
		row[0] = i + 1
		for j := range len(want) {
			change := diagonal
			if word[i] != want[j] {
				change++
			}
			diagonal = row[j+1]
			row[j+1] = min(change, row[j]+1, row[j+1]+1)
		}
	}
	return row[len(want)] <= 3
}

// AddDependency declares name at version the way the project's tool would:
// uv add, poetry add, or pdm add for a pyproject.toml, and a name==version
// line for a requirements file. kind is one of addKinds, a new dependency
// group's name, or "optional:<extra>" for a new extra.
func (a *Adapter) AddDependency(_ context.Context, pending []edit.Change, project ecosystem.Project, name, version, kind string) ([]edit.Change, error) {
	name = strings.TrimSpace(name)
	if !validName.MatchString(name) {
		return nil, fmt.Errorf("%q is not a Python package name", name)
	}
	v, err := ParseVersion(version)
	if err != nil {
		return nil, fmt.Errorf("%q is not a version: %w", version, err)
	}
	if kind == "" {
		kind = "dependencies"
	}
	before, err := edit.ReadBefore(pending, project.Manifest)
	if err != nil {
		return nil, err
	}
	data, err := edit.ReadAfter(pending, project.Manifest)
	if err != nil {
		return nil, err
	}
	add := func(data []byte) ([]byte, error) { return a.addToPyproject(project, data, name, v, kind) }
	if filepath.Base(project.Manifest) != "pyproject.toml" {
		if kind != "dependencies" {
			return nil, fmt.Errorf("a requirements file has no %q section; it lists dependencies only", kind)
		}
		// A requirement already in a file this one includes stays there, so
		// its version has one place to change.
		for _, dep := range project.Dependencies {
			if normalize(dep.Name) == normalize(name) && dep.VersionOwner != project.Manifest {
				return nil, fmt.Errorf("%s is already listed in %s, which %s includes; change its version there", dep.Name, dep.VersionOwner, filepath.Base(project.Manifest))
			}
		}
		add = func(data []byte) ([]byte, error) { return addRequirement(data, name, v) }
	}
	after, err := add(data)
	if err != nil && len(pending) > 0 {
		if alone, aloneErr := add(before); aloneErr == nil {
			// Refused for what pending adds.
			if now, wanted := addedDecls(project.Manifest, before, data, alone, name); now != nil {
				if err := ecosystem.PendingAdded(project.Manifest, name, now.spec, wanted.spec); err != nil {
					return nil, err
				}
				after, err = data, nil
			}
		}
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", project.Manifest, err)
	}
	c, err := edit.NewChange(project.Manifest, before, after)
	if err != nil {
		return nil, err
	}
	return []edit.Change{c}, nil
}

// addedDecls finds the declaration of name that alone, the file on disk
// with one add, has and before, the file on disk, lacks, and the one
// pending declares in the same section. Both are nil when it declares none
// there.
func addedDecls(path string, before, pending, alone []byte, name string) (now, wanted *decl) {
	named := func(data []byte) []*decl {
		decls, _ := ownerDecls(path, data)
		var out []*decl
		for i := range decls {
			if normalize(decls[i].name) == normalize(name) {
				out = append(out, &decls[i])
			}
		}
		return out
	}
	in := func(decls []*decl, section []string) *decl {
		for _, d := range decls {
			if slices.Equal(d.section(), section) {
				return d
			}
		}
		return nil
	}
	disk, is := named(before), named(pending)
	for _, d := range named(alone) {
		if in(disk, d.section()) == nil {
			if now := in(is, d.section()); now != nil {
				return now, d
			}
		}
	}
	return nil, nil
}

// withoutLocal is v's normalized text without a local label, which uv and
// Poetry drop before writing a bound.
func withoutLocal(v Version) string {
	v.local = nil
	return v.String()
}

// uvBound is uv's AddBoundsKind.specifiers for a resolved version.
func uvBound(kind string, v Version) string {
	text := withoutLocal(v)
	release := v.release
	zeros := 0
	for zeros < len(release) && release[zeros] == 0 {
		zeros++
	}
	join := func(parts ...[]int) string {
		var all []string
		for _, p := range parts {
			for _, n := range p {
				all = append(all, strconv.Itoa(n))
			}
		}
		s := strings.Join(all, ".")
		if v.epoch != 0 {
			s = strconv.Itoa(v.epoch) + "!" + s
		}
		return s
	}
	rep := func(n int) []int { return make([]int, max(n, 0)) }
	switch kind {
	case "major":
		if zeros == len(release) {
			return ">=" + text + ",<" + join([]int{0, 1}, rep(len(release)-2))
		}
		return ">=" + text + ",<" + join(rep(zeros), []int{release[zeros] + 1}, rep(len(release)-zeros-1))
	case "minor":
		if zeros == len(release) {
			return ">=" + text + ",<" + join([]int{0, 0, 1}, rep(len(release)-3))
		}
		if zeros >= 2 {
			return ">=" + text + ",<" + join(rep(zeros), []int{release[zeros] + 1}, rep(len(release)-zeros-1))
		}
		major, minor := 0, 0
		if zeros < len(release) {
			major = release[zeros]
		}
		if zeros+1 < len(release) {
			minor = release[zeros+1]
		}
		return ">=" + text + ",<" + join(rep(zeros), []int{major, minor + 1}, rep(len(release)-zeros-2))
	case "exact":
		return "==" + text
	}
	return ">=" + text
}

// poetryCaret is the PEP 508 form Poetry writes for ^version:
// ">=1.2.3,<2.0.0".
func poetryCaret(v Version) string {
	r := v.release
	next := append([]int(nil), r...)
	switch {
	case r[0] > 0 || len(r) == 1:
		next[0]++
		for i := 1; i < len(next); i++ {
			next[i] = 0
		}
	case r[1] > 0 || len(r) == 2:
		next[1]++
		for i := 2; i < len(next); i++ {
			next[i] = 0
		}
	default:
		next[2]++
		for i := 3; i < len(next); i++ {
			next[i] = 0
		}
	}
	parts := make([]string, len(next))
	for i, n := range next {
		parts[i] = strconv.Itoa(n)
	}
	upper := strings.Join(parts, ".")
	if v.epoch != 0 {
		upper = strconv.Itoa(v.epoch) + "!" + upper
	}
	return ">=" + withoutLocal(v) + ",<" + upper
}

// addBound is the specifier an add of v to project, whose manifest is data,
// writes.
func (a *Adapter) addBound(project ecosystem.Project, data []byte, v Version) string {
	switch project.Tool {
	case "poetry":
		return poetryCaret(v)
	case "uv":
		return uvBound(a.addBounds(project, data), v)
	}
	// pdm add writes name>=version, its default "minimum" strategy; pip has
	// no add command, and the same form is the common one.
	return ">=" + withoutLocal(v)
}

// addBounds is the add-bounds setting uv applies to project: its own
// [tool.uv] or uv.toml, the workspace root's, then the user's and the
// system's uv.toml.
func (a *Adapter) addBounds(project ecosystem.Project, data []byte) string {
	p, err := parsePyproject(project.Manifest, data)
	if err != nil {
		return ""
	}
	p.dir = filepath.Dir(project.Manifest)
	var root *pyproject
	if project.WorkspaceRoot != "" && project.WorkspaceRoot != project.Manifest {
		if rd, err := os.ReadFile(project.WorkspaceRoot); err == nil {
			if r, err := parsePyproject(project.WorkspaceRoot, rd); err == nil {
				r.dir = filepath.Dir(project.WorkspaceRoot)
				root = r
			}
		}
	}
	if b := a.env("UV_ADD_BOUNDS"); b != "" {
		return b
	}
	cfgs := projectUVConfigs(func(string, ...any) {}, p, root)
	cfgs = append(cfgs, a.readSettings(func(string, ...any) {}).uv...)
	for _, c := range cfgs {
		if c.addBounds != "" {
			return c.addBounds
		}
	}
	return ""
}

// target is where a new dependency goes in a pyproject.toml.
type target struct {
	// array is the path of the array of PEP 508 strings, or table the
	// path of a Poetry table of name = constraint keys.
	array, table []string
	// also are other places the name must not already be declared.
	also [][]string
}

func (a *Adapter) addToPyproject(project ecosystem.Project, data []byte, name string, v Version, kind string) ([]byte, error) {
	l, err := readLayout(data)
	if err != nil {
		return nil, err
	}
	p, err := parsePyproject(project.Manifest, data)
	if err != nil {
		return nil, err
	}
	poetry := project.Tool == "poetry"
	t, err := addTarget(l, project.Tool, kind)
	if err != nil {
		return nil, err
	}
	// Refuse a name already declared there.
	in := func(d decl, path []string) bool {
		return len(path) > 0 && len(d.loc) == len(path)+1 && toml.HasPrefix(d.loc, path...)
	}
	for _, d := range p.decls {
		if normalize(d.name) != normalize(name) {
			continue
		}
		locs := append([][]string{t.array, t.table}, t.also...)
		for _, loc := range locs {
			hit := in(d, loc)
			for _, r := range d.refines {
				hit = hit || len(loc) > 0 && len(r) == len(loc)+1 && toml.HasPrefix(r, loc...)
			}
			if hit {
				return nil, fmt.Errorf("%s is already declared in %s", name, strings.Join(loc, "."))
			}
		}
	}
	if t.table != nil {
		// Poetry's own table: name = "^1.2.3".
		line := keyTOML(normalize(name)) + " = " + quoteTOML("^"+withoutLocal(v))
		return insertKV(l.doc, t.table, line, styleTomlkit, t.table[len(t.table)-1] == "dependencies" && len(t.table) == 5)
	}
	bare, bound, style := name, a.addBound(project, data, v), styleTomlEdit
	req := bare + bound
	switch {
	case poetry:
		bare = normalize(name)
		req = bare + " (" + bound + ")"
		style = styleTomlkit
	case project.Tool == "uv":
		bare = normalize(name)
		req = bare + bound
	}
	return addToArray(l.doc, t.array, bare, req, style)
}

// addTarget decides where kind goes in a project managed by tool.
func addTarget(l *layout, tool, kind string) (target, error) {
	doc := l.doc
	findKey := func(list []string, want string) (string, bool) {
		for _, k := range list {
			if normalize(k) == normalize(want) {
				return k, true
			}
		}
		return "", false
	}
	checkName := func(what, n string) error {
		if !validName.MatchString(n) {
			return fmt.Errorf("%q is not a valid %s name", n, what)
		}
		return nil
	}
	if tool == "poetry" {
		switch {
		case kind == "dependencies":
			if l.poetryPEP621() {
				return target{array: []string{"project", "dependencies"}, also: [][]string{{"tool", "poetry", "dependencies"}}}, nil
			}
			return target{table: []string{"tool", "poetry", "dependencies"}}, nil
		case strings.HasPrefix(kind, optionalPrefix):
			extra := strings.TrimPrefix(kind, optionalPrefix)
			if err := checkName("extra", extra); err != nil {
				return target{}, err
			}
			if !l.poetryPEP621() {
				return target{}, errors.New("Poetry adds extras only to [project.optional-dependencies], and this project declares its dependencies in [tool.poetry]")
			}
			return target{array: []string{"project", "optional-dependencies", extra}}, nil
		}
		group := kind
		if err := checkName("group", group); err != nil {
			return target{}, err
		}
		poetryTable := []string{"tool", "poetry", "group", group, "dependencies"}
		// poetry add --group uses [dependency-groups] when the file has
		// one, or has no Poetry groups yet.
		if len(l.groups) > 0 || len(l.poetryGroups) == 0 {
			return target{array: []string{"dependency-groups", group}, also: [][]string{poetryTable}}, nil
		}
		return target{table: poetryTable, also: [][]string{{"dependency-groups", group}}}, nil
	}
	switch {
	case kind == "dependencies":
		if _, ok := doc.header("project"); !ok && !doc.has("project") {
			return target{}, errors.New("there is no [project] table to add dependencies to")
		}
		return target{array: []string{"project", "dependencies"}}, nil
	case strings.HasPrefix(kind, optionalPrefix):
		extra := strings.TrimPrefix(kind, optionalPrefix)
		if err := checkName("extra", extra); err != nil {
			return target{}, err
		}
		key, ok := findKey(l.extras, extra)
		if !ok {
			key = normalize(extra)
		}
		return target{array: []string{"project", "optional-dependencies", key}}, nil
	case kind == "dev" && tool == "uv":
		groupDev := []string{"dependency-groups", "dev"}
		legacy := []string{"tool", "uv", "dev-dependencies"}
		_, hasGroup := doc.kv(groupDev...)
		if _, ok := doc.kv(legacy...); ok && !hasGroup {
			return target{array: legacy, also: [][]string{groupDev}}, nil
		}
		return target{array: groupDev, also: [][]string{legacy}}, nil
	case tool == "pdm":
		if err := checkName("group", kind); err != nil {
			return target{}, err
		}
		if key, ok := findKey(l.pdmGroups, kind); ok {
			if _, inGroups := findKey(l.groups, kind); !inGroups {
				return target{array: []string{"tool", "pdm", "dev-dependencies", key}}, nil
			}
		}
		if _, ok := findKey(l.groups, kind); !ok && kind == "dev" && len(l.pdmGroups) > 0 && len(l.groups) == 0 {
			return target{array: []string{"tool", "pdm", "dev-dependencies", "dev"}}, nil
		}
	}
	if err := checkName("group", kind); err != nil {
		return target{}, err
	}
	key, ok := findKey(l.groups, kind)
	if !ok {
		key = normalize(kind)
	}
	return target{array: []string{"dependency-groups", key}}, nil
}

// editStyle is which library's formatting an edit follows.
type editStyle int

const (
	styleTomlEdit editStyle = iota // uv, and PDM and pip pyproject files
	styleTomlkit                   // Poetry
)

// addToArray adds req to the array at path, creating the array (and its
// table) when missing. bare is the requirement without a version, which
// uv sorts by.
func addToArray(doc *tomlDoc, path []string, bare, req string, style editStyle) ([]byte, error) {
	data := doc.data
	if st, ok := doc.kv(path...); ok {
		raw := string(data[st.valStart:st.valEnd])
		if !strings.HasPrefix(raw, "[") {
			return nil, fmt.Errorf("%s is not an array", strings.Join(path, "."))
		}
		var out string
		if style == styleTomlkit {
			arr, err := parseTKArray(raw)
			if err != nil {
				return nil, err
			}
			arr.tkAppend(quoteTOML(req))
			out = arr.render()
		} else {
			arr, err := parseTEArray(raw)
			if err != nil {
				return nil, err
			}
			i := arr.uvAdd(bare)
			arr.items[i].raw = quoteTOML(req)
			out = arr.render()
		}
		return checked(splice(data, st.valStart, st.valEnd, fixNL(out, doc.nl)))
	}
	if doc.definesInline(path...) {
		return nil, fmt.Errorf("%s is not written as an array guget can add to", strings.Join(path, "."))
	}
	var value string
	switch {
	case style == styleTomlEdit:
		arr := &teArray{}
		i := arr.uvAdd(bare)
		arr.items[i].raw = quoteTOML(req)
		value = arr.render()
	case path[0] == "dependency-groups":
		// poetry add --group starts a group as array("[\n]").
		value = "[\n    " + quoteTOML(req) + "\n]"
	default:
		value = "[" + quoteTOML(req) + "]"
	}
	line := keyTOML(path[len(path)-1]) + " = " + value
	return insertKV(doc, path[:len(path)-1], line, style, false)
}

// insertKV adds a key-value line to the table at path, creating the table
// when the document has none. blankAfter adds the blank line tomlkit puts
// after a new Poetry group table.
func insertKV(doc *tomlDoc, table []string, line string, style editStyle, blankAfter bool) ([]byte, error) {
	data := doc.data
	nl := doc.nl
	line = fixNL(line, nl)
	if h, ok := doc.header(table...); ok {
		at := doc.bodyEnd(h)
		if style == styleTomlkit {
			at = doc.bodyEndTK(h)
		} else if samePath(table, []string{"dependency-groups"}) {
			// uv sorts the groups when they were sorted.
			keys := doc.tableKeys(table...)
			sorted := sort.SliceIsSorted(keys, func(i, j int) bool { return keys[i].path[1] < keys[j].path[1] })
			newKey := keyOf(line)
			if sorted {
				for _, k := range keys {
					if k.path[1] > newKey {
						at = k.prev
						break
					}
				}
			}
		}
		text := line + nl
		if at == len(data) && !doc.endsWithNL() {
			text = nl + text
		}
		return checked(splice(data, at, at, text))
	}
	if doc.definesInline(table...) {
		return nil, fmt.Errorf("[%s] is not written as a table guget can add to", strings.Join(table, "."))
	}
	header := "[" + dotted(table) + "]"
	parent := table[:len(table)-1]
	if style == styleTomlkit {
		text := header + nl + line + nl
		if blankAfter {
			text += nl
		}
		if last := lastUnderNearest(doc, parent); last >= 0 {
			if next := doc.nextHeader(last); next >= 0 {
				at := doc.stmts[next].lineStart
				return checked(splice(data, at, at, text))
			}
		}
		return checked(appendText(doc, nl+text))
	}
	text := nl + header + nl + line + nl
	{
		if last := lastUnderNearest(doc, parent); last >= 0 {
			at := doc.bodyEnd(last)
			if at == len(data) && !doc.endsWithNL() {
				text = nl + text
			}
			return checked(splice(data, at, at, text))
		}
	}
	return checked(appendText(doc, text))
}

// lastUnderNearest is the last statement under the nearest table above a
// new one that the document has: a new [tool.poetry.group.lint.dependencies]
// goes after the other groups, as both tools nest it. It is -1 when no
// ancestor has statements.
func lastUnderNearest(doc *tomlDoc, parent []string) int {
	for n := len(parent); n > 0; n-- {
		if last := doc.lastUnder(parent[:n]...); last >= 0 {
			return last
		}
	}
	return -1
}

// keyOf is the key of a line "key = value" that keyTOML wrote.
func keyOf(line string) string {
	k, _, _ := strings.Cut(line, " = ")
	if v, ok := decodeTOMLString(k); ok {
		return v
	}
	return k
}

// appendText adds text at the end of the document, after a line ending.
func appendText(doc *tomlDoc, text string) []byte {
	if !doc.endsWithNL() {
		text = doc.nl + text
	}
	return splice(doc.data, len(doc.data), len(doc.data), text)
}

func dotted(path []string) string {
	parts := make([]string, len(path))
	for i, p := range path {
		parts[i] = keyTOML(p)
	}
	return strings.Join(parts, ".")
}

// bodyEndTK is where tomlkit appends a key to a table: after the last line
// of its body that is not blank, comments included.
func (d *tomlDoc) bodyEndTK(h int) int {
	end := len(d.data)
	if next := d.nextHeader(h); next >= 0 {
		end = d.stmts[next].lineStart
	}
	at := d.stmts[h].end
	for i := d.stmts[h].end; i < end; {
		j := i
		for j < end && d.data[j] != '\n' {
			j++
		}
		lineEnd := min(j+1, end)
		if strings.TrimSpace(string(d.data[i:j])) != "" {
			at = lineEnd
		}
		i = lineEnd
	}
	return at
}

// fixNL turns lone \n line endings into nl.
func fixNL(s, nl string) string {
	if nl == "\n" || !strings.Contains(s, "\n") {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' && (i == 0 || s[i-1] != '\r') {
			b.WriteString(nl)
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// checked refuses an edit that leaves the document unreadable.
func checked(data []byte) ([]byte, error) {
	if _, err := toml.Parse(data); err != nil {
		return nil, fmt.Errorf("the edit would leave the file unreadable: %w", err)
	}
	return data, nil
}

// RemoveDependency deletes the declaration project.Dependencies[dep] the
// way uv remove or poetry remove does, and for a requirements file deletes
// its line.
func (a *Adapter) RemoveDependency(_ context.Context, pending []edit.Change, project ecosystem.Project, index int) ([]edit.Change, error) {
	if index < 0 || index >= len(project.Dependencies) {
		return nil, fmt.Errorf("%s has no dependency %d", project.Manifest, index)
	}
	dep := project.Dependencies[index]
	before, d, err := locateDeclIn(project, index, func(path string) ([]byte, error) { return edit.ReadBefore(pending, path) })
	if err != nil {
		return nil, err
	}
	data := before
	if len(pending) > 0 {
		if data, d, err = pendingDecl(pending, project, index, before, d); err != nil {
			return nil, err
		}
	}
	var after []byte
	if d == nil {
		after = data // pending already removed it
	} else if filepath.Base(dep.VersionOwner) != "pyproject.toml" {
		after = splice(data, d.lineStart, d.lineEnd, "")
	} else {
		style := styleTomlEdit
		if project.Tool == "poetry" {
			style = styleTomlkit
		}
		after, err = removeFromPyproject(data, d, style, project.Tool == "uv")
		if err != nil {
			return nil, fmt.Errorf("%s: %w", dep.VersionOwner, err)
		}
	}
	c, err := edit.NewChange(dep.VersionOwner, before, after)
	if err != nil {
		return nil, err
	}
	return []edit.Change{c}, nil
}

func removeFromPyproject(data []byte, d *decl, style editStyle, uvSources bool) ([]byte, error) {
	if len(d.loc) == 0 {
		return nil, errors.New("guget cannot find this declaration in the file")
	}
	doc, err := scanTOML(data)
	if err != nil {
		return nil, err
	}
	loc := d.loc
	if last := loc[len(loc)-1]; toml.IsIndex(last) {
		n, _ := strconv.Atoi(last[1 : len(last)-1])
		data, err = removeArrayItem(doc, loc[:len(loc)-1], n, style)
	} else {
		data, err = removeKey(doc, loc, style)
	}
	if err != nil {
		return nil, err
	}
	// Poetry keys that refined the declaration go with it.
	for _, r := range d.refines {
		if doc, err = scanTOML(data); err != nil {
			return nil, err
		}
		if data, err = removeKey(doc, r, styleTomlkit); err != nil {
			return nil, err
		}
	}
	if style == styleTomlkit {
		return poetryCleanup(data, loc)
	}
	if uvSources {
		return removeUVSource(data, d.name)
	}
	return checked(data)
}

// removeArrayItem deletes element n of the array at path.
func removeArrayItem(doc *tomlDoc, path []string, n int, style editStyle) ([]byte, error) {
	st, ok := doc.kv(path...)
	if !ok {
		return nil, fmt.Errorf("guget can only remove from %s when it is written as key = [...]", strings.Join(path, "."))
	}
	raw := string(doc.data[st.valStart:st.valEnd])
	var out string
	if style == styleTomlkit {
		arr, err := parseTKArray(raw)
		if err != nil {
			return nil, err
		}
		if n >= len(arr.values()) {
			return nil, errors.New("the declaration moved since it was read")
		}
		arr.tkDelete(n)
		out = arr.render()
	} else {
		arr, err := parseTEArray(raw)
		if err != nil {
			return nil, err
		}
		if n >= len(arr.items) {
			return nil, errors.New("the declaration moved since it was read")
		}
		arr.uvRemove(n)
		out = arr.render()
	}
	return splice(doc.data, st.valStart, st.valEnd, fixNL(out, doc.nl)), nil
}

// removeKey deletes every key-value line at or under path: tomlkit drops
// the lines alone, toml_edit also the comments and blank lines before them.
func removeKey(doc *tomlDoc, path []string, style editStyle) ([]byte, error) {
	data := doc.data
	found := false
	for i := len(doc.stmts) - 1; i >= 0; i-- {
		st := doc.stmts[i]
		if st.kind != stmtKV || !toml.HasPrefix(st.path, path...) {
			continue
		}
		if len(st.table) >= len(path) {
			// A [table] of its own, such as [tool.poetry.dependencies.x].
			return nil, fmt.Errorf("guget cannot remove %s, which is written as a table", strings.Join(path, "."))
		}
		found = true
		start := st.lineStart
		if style == styleTomlEdit {
			start = st.prev
		}
		data = splice(data, start, st.end, "")
	}
	if !found {
		return nil, fmt.Errorf("guget cannot find %s in the file", strings.Join(path, "."))
	}
	return data, nil
}

// removeTable deletes the [path] table, its keys, and (for tomlkit) the
// comments and blank lines up to the next header.
func removeTable(doc *tomlDoc, path []string, style editStyle) []byte {
	h, ok := doc.header(path...)
	if !ok {
		return doc.data
	}
	if style == styleTomlEdit {
		return splice(doc.data, doc.stmts[h].prev, doc.bodyEnd(h), "")
	}
	end := len(doc.data)
	if next := doc.nextHeader(h); next >= 0 {
		end = doc.stmts[next].lineStart
	}
	return splice(doc.data, doc.stmts[h].lineStart, end, "")
}

// removeUVSource drops name's [tool.uv.sources] entry when nothing in the
// file declares name any more, and the table when it empties, as uv remove
// does.
func removeUVSource(data []byte, name string) ([]byte, error) {
	p, err := parsePyproject("pyproject.toml", data)
	if err != nil {
		return nil, err
	}
	for _, d := range p.decls {
		if normalize(d.name) == normalize(name) && d.kind != "build-system" {
			return checked(data)
		}
	}
	doc, err := scanTOML(data)
	if err != nil {
		return nil, err
	}
	sources := []string{"tool", "uv", "sources"}
	if _, ok := doc.header(sources...); !ok {
		return checked(data)
	}
	var key []string
	for _, st := range doc.tableKeys(sources...) {
		if normalize(st.path[3]) == normalize(name) {
			key = st.path[:4]
			break
		}
	}
	if key == nil {
		return checked(data)
	}
	if data, err = removeKey(doc, key, styleTomlEdit); err != nil {
		return nil, err
	}
	if doc, err = scanTOML(data); err != nil {
		return nil, err
	}
	if h, ok := doc.header(sources...); ok && len(doc.tableKeys(sources...)) == 0 && doc.lastUnder(sources...) == h {
		data = removeTable(doc, sources, styleTomlEdit)
	}
	return checked(data)
}

// poetryCleanup does what poetry remove does after deleting a dependency
// from loc: it drops a dependency group, and references to it, once the
// group is empty, and an empty [dependency-groups] table.
func poetryCleanup(data []byte, loc []string) ([]byte, error) {
	doc, err := scanTOML(data)
	if err != nil {
		return nil, err
	}
	switch {
	case len(loc) == 3 && loc[0] == "dependency-groups":
		group := loc[1]
		st, ok := doc.kv("dependency-groups", group)
		if !ok {
			break
		}
		arr, err := parseTKArray(string(data[st.valStart:st.valEnd]))
		if err != nil || len(arr.values()) > 0 {
			break
		}
		if data, err = removeKey(doc, []string{"dependency-groups", group}, styleTomlkit); err != nil {
			return nil, err
		}
		if !poetryHasGroup(data, group) {
			if data, err = removeIncludeGroup(data, group); err != nil {
				return nil, err
			}
		}
	case len(loc) == 6 && toml.HasPrefix(loc, "tool", "poetry", "group") && loc[4] == "dependencies":
		group := loc[3]
		table := loc[:5]
		if len(doc.tableKeys(table...)) > 0 {
			break
		}
		data = removeTable(doc, table, styleTomlkit)
		if doc, err = scanTOML(data); err != nil {
			return nil, err
		}
		groupTable := loc[:4]
		if _, ok := doc.header(groupTable...); ok && len(doc.tableKeys(groupTable...)) == 0 && doc.lastUnder(groupTable...) == mustHeader(doc, groupTable) {
			data = removeTable(doc, groupTable, styleTomlkit)
		}
		if !poetryHasGroup(data, group) {
			if data, err = removeIncludeGroup(data, group); err != nil {
				return nil, err
			}
		}
	case len(loc) == 4 && toml.HasPrefix(loc, "tool", "poetry", "dev-dependencies"):
		if len(doc.tableKeys(loc[:3]...)) == 0 {
			data = removeTable(doc, loc[:3], styleTomlkit)
		}
	}
	if doc, err = scanTOML(data); err != nil {
		return nil, err
	}
	if _, ok := doc.header("dependency-groups"); ok && len(doc.tableKeys("dependency-groups")) == 0 {
		data = removeTable(doc, []string{"dependency-groups"}, styleTomlkit)
	}
	return checked(data)
}

func mustHeader(doc *tomlDoc, path []string) int {
	h, _ := doc.header(path...)
	return h
}

// poetryHasGroup reports whether the file still declares group, in
// [dependency-groups] or [tool.poetry.group].
func poetryHasGroup(data []byte, group string) bool {
	l, err := readLayout(data)
	if err != nil {
		return true
	}
	for _, g := range append(l.groups, l.poetryGroups...) {
		if g == group {
			return true
		}
	}
	return false
}

// removeIncludeGroup drops { include-group = "group" } from every
// dependency group, and a group that it leaves empty.
func removeIncludeGroup(data []byte, group string) ([]byte, error) {
	for {
		doc, err := scanTOML(data)
		if err != nil {
			return nil, err
		}
		changed := false
		for _, st := range doc.tableKeys("dependency-groups") {
			if len(st.path) != 2 {
				continue
			}
			raw := string(data[st.valStart:st.valEnd])
			arr, err := parseTKArray(raw)
			if err != nil {
				continue
			}
			for n, gi := range arr.values() {
				if includeGroupOf(*arr.groups[gi].value) != group {
					continue
				}
				arr.tkDelete(n)
				if len(arr.values()) == 0 && st.path[1] != group {
					data = splice(data, st.lineStart, st.end, "")
				} else {
					data = splice(data, st.valStart, st.valEnd, fixNL(arr.render(), doc.nl))
				}
				changed = true
				break
			}
			if changed {
				break
			}
		}
		if !changed {
			return data, nil
		}
	}
}

// includeGroupOf is the group an inline table { include-group = "x" }
// names, or "".
func includeGroupOf(raw string) string {
	if !strings.HasPrefix(raw, "{") {
		return ""
	}
	var doc struct {
		V map[string]any `toml:"v"`
	}
	if err := toml.Decode([]byte("v = "+raw), &doc); err != nil {
		return ""
	}
	g, _ := doc.V["include-group"].(string)
	return g
}
