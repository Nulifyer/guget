package projectedit

import (
	"bytes"
	"cmp"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	editplan "github.com/nulifyer/guget/internal/edit"
)

// AssemblyReference is a Reference item of a package's assembly.
type AssemblyReference struct {
	// Assembly is the simple name: the file's, without its extension.
	Assembly string
	// Include is the assembly's identity, and AnyCPU whether it runs on every
	// processor, which Visual Studio writes with it.
	Include string
	AnyCPU  bool
	// Path is the file under the packages folder: "Id.1.0.0/lib/net45/A.dll".
	// It is "" for one of the framework's, which is added when the project has
	// none once those of the old version are gone, and otherwise left.
	Path string
}

// element is an XML element by its byte offsets.
type element struct {
	name                   string
	attrs                  []xml.Attr
	start, tagEnd          int
	innerEnd, end          int
	children               []*element
	conditional, commented bool
}

func (e *element) attr(name string) (string, bool) {
	for _, a := range e.attrs {
		if strings.EqualFold(a.Name.Local, name) {
			return a.Value, true
		}
	}
	return "", false
}

func (e *element) child(name string) *element {
	for _, c := range e.children {
		if strings.EqualFold(c.name, name) {
			return c
		}
	}
	return nil
}

// parseElements reads data, whose root element must be root.
func parseElements(data []byte, root string) (*element, error) {
	decoder := xml.NewDecoder(bytes.NewReader(data))
	var stack []*element
	var top *element
	for {
		before := int(decoder.InputOffset())
		token, err := decoder.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		after := int(decoder.InputOffset())
		switch token := token.(type) {
		case xml.StartElement:
			e := &element{name: token.Name.Local, attrs: slices.Clone(token.Attr), start: before, tagEnd: after}
			condition, _ := e.attr("Condition")
			e.conditional = strings.TrimSpace(condition) != "" || e.name == "When" || e.name == "Otherwise"
			if len(stack) == 0 {
				if top != nil {
					return nil, errors.New("more than one root element")
				}
				top = e
			} else {
				parent := stack[len(stack)-1]
				e.conditional = e.conditional || parent.conditional
				parent.children = append(parent.children, e)
			}
			stack = append(stack, e)
		case xml.EndElement:
			e := stack[len(stack)-1]
			e.innerEnd, e.end = before, after
			stack = stack[:len(stack)-1]
		case xml.Comment:
			if len(stack) > 0 {
				stack[len(stack)-1].commented = true
			}
		}
	}
	if top == nil || top.name != root {
		return nil, fmt.Errorf("expected a %s root element", root)
	}
	return top, nil
}

// references are the Reference items under e, outside targets.
func (e *element) references() []*element {
	var out []*element
	for _, c := range e.children {
		switch c.name {
		case "Reference":
			if e.name == "ItemGroup" {
				out = append(out, c)
			}
		case "ItemGroup", "Choose", "When", "Otherwise":
			out = append(out, c.references()...)
		}
	}
	return out
}

// assembly is the simple name an Include names, or "" when it is not one name
// written out.
func (e *element) assembly() string {
	include, _ := e.attr("Include")
	if strings.ContainsAny(include, ";*?$@%") {
		return ""
	}
	name, _, _ := strings.Cut(include, ",")
	return strings.TrimSpace(name)
}

// lists reports whether e's Include is a list with assembly in it.
func (e *element) lists(assembly string) bool {
	include, _ := e.attr("Include")
	parts := strings.Split(include, ";")
	return len(parts) > 1 && slices.ContainsFunc(parts, func(part string) bool {
		name, _, _ := strings.Cut(part, ",")
		return strings.EqualFold(strings.TrimSpace(name), assembly)
	})
}

// patch is new text for data[start:end].
type patch struct {
	start, end int
	text       string
}

func applyPatches(data []byte, patches []patch) ([]byte, error) {
	slices.SortStableFunc(patches, func(a, b patch) int { return cmp.Or(a.start-b.start, a.end-b.end) })
	var out []byte
	at := 0
	for _, p := range patches {
		if p.start < at || p.end < p.start || p.end > len(data) {
			return nil, errors.New("edits overlap")
		}
		out = append(append(out, data[at:p.start]...), p.text...)
		at = p.end
	}
	return append(out, data[at:]...), nil
}

// removal removes e, with its line when it has it alone.
func removal(data []byte, e *element) patch {
	from := bytes.LastIndexByte(data[:e.start], '\n') + 1
	to := len(data)
	if n := bytes.IndexByte(data[e.end:], '\n'); n >= 0 {
		to = e.end + n + 1
	}
	if len(bytes.TrimSpace(data[from:e.start])) == 0 && len(bytes.TrimSpace(data[e.end:to])) == 0 {
		return patch{from, to, ""}
	}
	return patch{e.start, e.end, ""}
}

func newlineOf(data []byte) string {
	if bytes.Contains(data, []byte("\r\n")) {
		return "\r\n"
	}
	return "\n"
}

// setAttribute replaces the value of e's attribute name.
func setAttribute(data []byte, e *element, name, value string) (patch, error) {
	match := attributeValue(name).FindSubmatchIndex(data[e.start:e.tagEnd])
	if match == nil {
		return patch{}, fmt.Errorf("a %s has no %s", e.name, name)
	}
	at := match[4:6]
	if at[0] < 0 {
		at = match[6:8]
	}
	return patch{e.start + at[0], e.start + at[1], escape(value)}, nil
}

// text is the raw text of e, which has nothing else in it.
func (e *element) text(data []byte) (string, bool) {
	return strings.TrimSpace(string(data[e.tagEnd:e.innerEnd])), len(e.children) == 0 && !e.commented
}

// Newline is what ends the lines of data.
func Newline(data []byte) string { return newlineOf(data) }

// PackagesFolder is the packages folder the HintPaths and the Imports of the
// project file in data name, as they write it with its last separator:
// "..\packages\". Those of packageID come first, then those of others. It is "" when none
// names one.
func PackagesFolder(data []byte, packageID string, others []string) (string, error) {
	root, err := parseElements(data, "Project")
	if err != nil {
		return "", err
	}
	for _, id := range append([]string{packageID}, others...) {
		pattern := regexp.MustCompile(`(?i)^(.*[\\/]|)` + regexp.QuoteMeta(id) + `\.\d[^\\/]*[\\/]`)
		var paths []string
		for _, ref := range root.references() {
			if hint := ref.child("HintPath"); hint != nil {
				if text, plain := hint.text(data); plain {
					paths = append(paths, text)
				}
			}
		}
		for _, i := range root.imports() {
			project, _ := i.attr("Project")
			paths = append(paths, escape(project))
		}
		for _, path := range paths {
			if match := pattern.FindStringSubmatch(path); match != nil {
				return match[1], nil
			}
		}
	}
	return "", nil
}

// SetReferences plans the Reference items of the project file at path for one
// package: those of the assemblies in was that are not in now go, and each of
// now is updated in place or added, with its HintPath under folder, the text
// PackagesFolder gives. It keeps what else a Reference has. It refuses a
// Reference with a condition, or written more than once.
func SetReferences(pending []editplan.Change, path string, was []string, now []AssemblyReference, folder string) (editplan.Change, error) {
	before, data, err := readBoth(pending, path)
	if err != nil {
		return editplan.Change{}, err
	}
	file := filepath.Base(path)
	root, err := parseElements(data, "Project")
	if err != nil {
		return editplan.Change{}, fmt.Errorf("read %s: %w", file, err)
	}
	all := root.references()
	find := func(assembly string) (*element, error) {
		var found *element
		for _, ref := range all {
			switch {
			case ref.lists(assembly):
				return nil, fmt.Errorf("%s has the Reference of %s in a list", file, assembly)
			case !strings.EqualFold(ref.assembly(), assembly):
			case ref.conditional:
				return nil, fmt.Errorf("the Reference of %s in %s has a condition", assembly, file)
			case found != nil:
				return nil, fmt.Errorf("%s has more than one Reference of %s", file, assembly)
			default:
				found = ref
			}
		}
		return found, nil
	}
	newline, separator := newlineOf(data), `\`
	if strings.Contains(folder, "/") && !strings.Contains(folder, `\`) {
		separator = "/"
	}
	var patches []patch
	includes := map[*element]string{} // as edited, "" for one removed
	for _, assembly := range was {
		ref, err := find(assembly)
		if err != nil {
			return editplan.Change{}, err
		}
		if ref == nil || slices.ContainsFunc(now, func(n AssemblyReference) bool { return n.Path != "" && strings.EqualFold(n.Assembly, assembly) }) {
			continue
		}
		patches = append(patches, removal(data, ref))
		includes[ref] = ""
	}
	var added []AssemblyReference
	for _, n := range now {
		ref, err := find(n.Assembly)
		if include, edited := includes[ref]; n.Path == "" && ref != nil && edited && include == "" {
			ref = nil // the old version's file, just removed
		}
		if n.Path == "" && (err != nil || ref != nil) {
			continue
		}
		if err != nil {
			return editplan.Change{}, err
		}
		if ref == nil {
			added = append(added, n)
			continue
		}
		includes[ref] = n.identity()
		p, err := updateReference(data, ref, n, folder+strings.ReplaceAll(escape(n.Path), "/", separator), newline)
		if err != nil {
			return editplan.Change{}, fmt.Errorf("%s: %w", file, err)
		}
		patches = append(patches, p...)
	}
	if len(added) > 0 {
		var items []newItem
		for _, n := range added {
			if n.Path == "" {
				items = append(items, newItem{include: n.Include})
				continue
			}
			items = append(items, newItem{include: n.identity(), metadata: [][2]string{{"HintPath", folder + strings.ReplaceAll(escape(n.Path), "/", separator)}}})
		}
		p, err := addItems(data, root, "Reference", items, includes, newline)
		if err != nil {
			return editplan.Change{}, fmt.Errorf("%s: %w", file, err)
		}
		patches = append(patches, p...)
	}
	after, err := applyPatches(data, withoutEmptied(data, root, patches))
	if err != nil {
		return editplan.Change{}, fmt.Errorf("%s: %w", file, err)
	}
	return newProjectChange(path, before, after)
}

// identity is the Include of n, with its processor.
func (n AssemblyReference) identity() string {
	if n.AnyCPU && strings.Contains(n.Include, ",") {
		return n.Include + ", processorArchitecture=MSIL"
	}
	return n.Include
}

// withoutEmptied is patches with each group under root that loses its last
// item gone whole, as MSBuild leaves it (Project.RemoveItem).
func withoutEmptied(data []byte, root *element, patches []patch) []patch {
	for _, group := range root.children {
		if group.name != "ItemGroup" || group.commented || len(group.children) == 0 {
			continue
		}
		within := func(p patch) bool { return p.start >= group.tagEnd && p.end <= group.innerEnd }
		if slices.ContainsFunc(patches, func(p patch) bool { return within(p) && p.text != "" }) {
			continue
		}
		if slices.ContainsFunc(group.children, func(c *element) bool {
			return !slices.ContainsFunc(patches, func(p patch) bool { return p.start <= c.start && p.end >= c.end })
		}) {
			continue
		}
		patches = append(slices.DeleteFunc(patches, within), removal(data, group))
	}
	return patches
}

func updateReference(data []byte, ref *element, n AssemblyReference, hint, newline string) ([]patch, error) {
	if _, ok := ref.attr("HintPath"); ok {
		return nil, fmt.Errorf("the Reference of %s has its HintPath in an attribute", n.Assembly)
	}
	p, err := setAttribute(data, ref, "Include", n.identity())
	if err != nil {
		return nil, err
	}
	patches := []patch{p}
	if old := ref.child("HintPath"); old != nil {
		if _, plain := old.text(data); !plain || old.conditional {
			return nil, fmt.Errorf("the HintPath of %s is not plain text", n.Assembly)
		}
		if old.tagEnd == old.end {
			return nil, fmt.Errorf("the HintPath of %s is empty", n.Assembly)
		}
		return append(patches, patch{old.tagEnd, old.innerEnd, hint}), nil
	}
	prefix, indent := tagPrefix(data[ref.start:ref.tagEnd]), lineIndent(data, ref.start)
	inner := childIndent(data, ref, indent)
	text := fmt.Sprintf("<%sHintPath>%s</%[1]sHintPath>", prefix, hint)
	if ref.tagEnd == ref.end { // <Reference Include="A" />
		slash := ref.start + bytes.LastIndexByte(data[ref.start:ref.tagEnd], '/')
		for slash > ref.start && (data[slash-1] == ' ' || data[slash-1] == '\t') {
			slash--
		}
		return append(patches, patch{slash, ref.end, ">" + newline + inner + text + newline + indent + "</" + prefix + "Reference>"}), nil
	}
	if len(ref.children) > 0 {
		at := ref.children[len(ref.children)-1].end
		if bytes.IndexByte(data[ref.start:ref.end], '\n') >= 0 {
			text = newline + inner + text
		}
		return append(patches, patch{at, at, text}), nil
	}
	if ref.commented {
		return nil, fmt.Errorf("the Reference of %s has only a comment in it", n.Assembly)
	}
	return append(patches, patch{ref.tagEnd, ref.innerEnd, newline + inner + text + newline + indent}), nil
}

// childIndent is the indent of what is in ref, whose own is indent.
func childIndent(data []byte, ref *element, indent string) string {
	if len(ref.children) > 0 {
		if inner := lineIndent(data, ref.children[0].start); inner != "" {
			return inner
		}
	}
	if strings.HasSuffix(indent, "\t") {
		return indent + "\t"
	}
	return indent + "  "
}

// newItem is an item to add, with its metadata as escaped text.
type newItem struct {
	include  string
	metadata [][2]string
	// becomes is the type the item gets once it has the place of its first
	// one, or "" when it keeps that.
	becomes string
}

// text is the element of n at the indentation at, with its metadata at inner.
func (n newItem) text(prefix, kind, at, inner, newline string) string {
	var text strings.Builder
	fmt.Fprintf(&text, `<%s%s Include="%s"`, prefix, kind, escape(n.include))
	if len(n.metadata) == 0 {
		return text.String() + " />"
	}
	text.WriteString(">" + newline)
	for _, m := range n.metadata {
		fmt.Fprintf(&text, "%s<%[2]s%[3]s>%[4]s</%[2]s%[3]s>%[5]s", inner, prefix, m[0], m[1], newline)
	}
	fmt.Fprintf(&text, "%s</%s%s>", at, prefix, kind)
	return text.String()
}

// groups are the ItemGroups under e, outside targets, that have no condition.
func (e *element) groups() []*element {
	var out []*element
	for _, c := range e.children {
		switch {
		case c.conditional:
		case c.name == "ItemGroup":
			out = append(out, c)
		case c.name == "Choose":
			out = append(out, c.groups()...)
		}
	}
	return out
}

// addItems adds items of a type where MSBuild puts them (Project.AddItem): in
// the first group that has one, before the first whose Include sorts after it.
// includes are the Includes of items the edit changes, "" for one it removes.
func addItems(data []byte, root *element, kind string, items []newItem, includes map[*element]string, newline string) ([]patch, error) {
	var group *element
	has := func(g *element) bool {
		return slices.ContainsFunc(g.children, func(c *element) bool { return c.name == kind })
	}
	if n := len(items); n > 0 && items[n-1].becomes != "" && !slices.ContainsFunc(root.groups(), has) {
		kind = items[n-1].becomes // no place to take
	}
	for _, g := range root.groups() {
		if has(g) {
			group = g
			break
		}
		if group == nil && len(g.children) == 0 && g.tagEnd < g.end && !g.commented {
			group = g
		}
	}
	type slot struct { // an item there, or a new one
		old           *element
		kind, include string
		text          string
		gone          bool // the edit removes it
	}
	var slots []slot
	indent, inner, prefix := "", "", tagPrefix(data[root.start:root.tagEnd])
	if group == nil {
		indent = childIndent(data, root, lineIndent(data, root.start))
	} else {
		indent, prefix = lineIndent(data, group.start), tagPrefix(data[group.start:group.tagEnd])
		for _, c := range group.children {
			include, changed := includes[c]
			if !changed {
				include, _ = c.attr("Include")
			}
			slots = append(slots, slot{old: c, kind: c.name, include: include, gone: changed && include == ""})
		}
	}
	at := indent + "  "
	if strings.HasSuffix(indent, "\t") {
		at = indent + "\t"
	}
	if group != nil && len(group.children) > 0 {
		at = childIndent(data, group, indent)
	}
	inner = at + strings.TrimPrefix(at, indent)
	for _, item := range items {
		next := slices.IndexFunc(slots, func(s slot) bool {
			if s.gone {
				return false
			}
			if s.kind == kind {
				return compareFold(item.include, s.include) < 0
			}
			return kind < s.kind
		})
		if next < 0 {
			next = len(slots)
		}
		becomes := cmp.Or(item.becomes, kind)
		slots = slices.Insert(slots, next, slot{kind: becomes, include: item.include, text: item.text(prefix, becomes, at, inner, newline)})
	}
	if group == nil {
		// MSBuild adds a group after the last one, else after the properties.
		var after *element
		for _, c := range root.children {
			if c.name == "ItemGroup" || c.name == "PropertyGroup" && (after == nil || after.name != "ItemGroup") {
				after = c
			}
		}
		if after == nil {
			return nil, errors.New("it has no group to add an item beside")
		}
		text := newline + indent + "<" + prefix + "ItemGroup>" + newline
		for _, s := range slots {
			text += at + s.text + newline
		}
		return []patch{{after.end, after.end, text + indent + "</" + prefix + "ItemGroup>"}}, nil
	}
	// Each run of new items goes right after the item before it, or right
	// before the one after it when it is first.
	var patches []patch
	var previous *element
	for i := 0; i < len(slots); i++ {
		if slots[i].old != nil {
			if !slots[i].gone {
				previous = slots[i].old
			}
			continue
		}
		run := []string{slots[i].text}
		var next *element
		for i++; i < len(slots) && next == nil; i++ {
			if slots[i].old == nil {
				run = append(run, slots[i].text)
			} else if !slots[i].gone {
				next = slots[i].old
			}
		}
		if next != nil {
			i-- // for previous
		}
		i--
		text := strings.Join(run, newline+at)
		switch {
		case previous != nil:
			if n := bytes.IndexByte(data[previous.end:], '\n'); n >= 0 && len(bytes.TrimSpace(data[previous.end:previous.end+n])) == 0 {
				patches = append(patches, patch{previous.end + n + 1, previous.end + n + 1, at + text + newline})
			} else {
				patches = append(patches, patch{previous.end, previous.end, newline + at + text})
			}
		case next != nil:
			patches = append(patches, patch{next.start, next.start, text + newline + at})
		case len(group.children) > 0: // all of them go
			start := removal(data, group.children[0]).start
			patches = append(patches, patch{start, start, at + text + newline})
		default:
			patches = append(patches, patch{group.tagEnd, group.innerEnd, newline + at + text + newline + indent})
		}
	}
	return patches, nil
}

// compareFold is String.Compare with StringComparison.OrdinalIgnoreCase.
func compareFold(a, b string) int { return strings.Compare(strings.ToUpper(a), strings.ToUpper(b)) }

// ConfigEntry is a package element of a packages.config as an update leaves it.
type ConfigEntry struct {
	ID, Version, TargetFramework string
	Development                  bool // written for an entry the update adds
}

// SetConfigPackages plans the packages.config at path with the entry of
// moved.ID at moved, and an entry for each of added, in the place its ID sorts
// to. An entry keeps its other attributes, but for requireReinstallation.
func SetConfigPackages(pending []editplan.Change, path string, moved ConfigEntry, added []ConfigEntry) (editplan.Change, error) {
	return editConfig(pending, path, func(data []byte, root *element, entries []*element) ([]patch, error) {
		own := entryOf(entries, moved.ID)
		if own == nil {
			return nil, fmt.Errorf("it no longer lists %s", moved.ID)
		}
		var patches []patch
		for _, a := range []struct{ name, value string }{{"id", moved.ID}, {"version", moved.Version}, {"targetFramework", moved.TargetFramework}} {
			if _, ok := own.attr(a.name); !ok {
				version := attributeValue("version").FindIndex(data[own.start:own.tagEnd])
				if version == nil {
					return nil, fmt.Errorf("%s has no version", moved.ID)
				}
				at := own.start + version[1]
				patches = append(patches, patch{at, at, fmt.Sprintf(` %s="%s"`, a.name, escape(a.value))})
				continue
			}
			p, err := setAttribute(data, own, a.name, a.value)
			if err != nil {
				return nil, err
			}
			patches = append(patches, p)
		}
		if span := attributeValue("requireReinstallation").FindIndex(data[own.start:own.tagEnd]); span != nil {
			patches = append(patches, patch{own.start + span[0], own.start + span[1], ""})
		}
		return append(patches, newEntries(data, root, entries, added)...), nil
	})
}

// AddConfigPackages plans the packages.config at path with an entry for each
// of added, in the place its ID sorts to. A file that is not there is created,
// with newline between its lines.
func AddConfigPackages(pending []editplan.Change, path string, added []ConfigEntry, newline string) (editplan.Change, error) {
	if _, err := editplan.ReadAfter(pending, path); errors.Is(err, fs.ErrNotExist) {
		text := "\ufeff" + `<?xml version="1.0" encoding="utf-8"?>` + newline + "<packages>" + newline
		for _, a := range sortedEntries(added) {
			text += "  " + entryText(a, "") + newline
		}
		return editplan.NewCreation(path, []byte(text+"</packages>"))
	}
	return editConfig(pending, path, func(data []byte, root *element, entries []*element) ([]patch, error) {
		return newEntries(data, root, entries, added), nil
	})
}

// RemoveConfigPackage plans the packages.config at path without the entry of
// id. When it is the only one, NuGet deletes the file.
func RemoveConfigPackage(pending []editplan.Change, path, id string) (editplan.Change, error) {
	last := false
	change, err := editConfig(pending, path, func(data []byte, _ *element, entries []*element) ([]patch, error) {
		own := entryOf(entries, id)
		if own == nil {
			return nil, fmt.Errorf("it no longer lists %s", id)
		}
		last = len(entries) == 1
		return []patch{removal(data, own)}, nil
	})
	if err != nil || !last {
		return change, err
	}
	return editplan.NewDeletion(path, filepath.Dir(path))
}

// editConfig plans the edits patches gives for the packages.config at path and
// its package elements.
func editConfig(pending []editplan.Change, path string, patches func(data []byte, root *element, entries []*element) ([]patch, error)) (editplan.Change, error) {
	before, data, err := readBoth(pending, path)
	if err != nil {
		return editplan.Change{}, err
	}
	after, err := func() ([]byte, error) {
		root, err := parseElements(data, "packages")
		if err != nil {
			return nil, err
		}
		var entries []*element
		for _, e := range root.children {
			if id, _ := e.attr("id"); e.name == "package" && id != "" {
				entries = append(entries, e)
			}
		}
		edits, err := patches(data, root, entries)
		if err != nil {
			return nil, err
		}
		after, err := applyPatches(data, edits)
		if err == nil {
			_, err = parseElements(after, "packages")
		}
		return after, err
	}()
	if err != nil {
		return editplan.Change{}, fmt.Errorf("%s: %w", filepath.Base(path), err)
	}
	return editplan.NewChange(path, before, after)
}

func entryOf(entries []*element, id string) *element {
	at := slices.IndexFunc(entries, func(e *element) bool {
		has, _ := e.attr("id")
		return strings.EqualFold(strings.TrimSpace(has), id)
	})
	if at < 0 {
		return nil
	}
	return entries[at]
}

func sortedEntries(entries []ConfigEntry) []ConfigEntry {
	entries = slices.Clone(entries)
	slices.SortFunc(entries, func(a, b ConfigEntry) int { return strings.Compare(strings.ToLower(a.ID), strings.ToLower(b.ID)) })
	return entries
}

func entryText(a ConfigEntry, prefix string) string {
	text := fmt.Sprintf(`<%spackage id="%s" version="%s" targetFramework="%s"`, prefix, escape(a.ID), escape(a.Version), escape(a.TargetFramework))
	if a.Development {
		text += ` developmentDependency="true"`
	}
	return text + " />"
}

// newEntries adds added to root, which has entries.
func newEntries(data []byte, root *element, entries []*element, added []ConfigEntry) []patch {
	newline := newlineOf(data)
	if len(entries) == 0 {
		if len(added) == 0 {
			return nil
		}
		prefix, indent := tagPrefix(data[root.start:root.tagEnd]), lineIndent(data, root.start)
		text := ""
		for _, a := range sortedEntries(added) {
			text += newline + indent + "  " + entryText(a, prefix)
		}
		if root.tagEnd == root.end { // <packages />
			slash := root.start + bytes.LastIndexByte(data[root.start:root.tagEnd], '/')
			start := root.start + len(bytes.TrimRight(data[root.start:slash], " \t\r\n"))
			return []patch{{start, root.end, ">" + text + newline + indent + "</" + prefix + "packages>"}}
		}
		// After a comment, or in place of the space there is.
		start := root.tagEnd + len(bytes.TrimRight(data[root.tagEnd:root.innerEnd], " \t\r\n"))
		return []patch{{start, root.innerEnd, text + newline + indent}}
	}
	prefix, indent := tagPrefix(data[entries[0].start:entries[0].tagEnd]), lineIndent(data, entries[0].start)
	var patches []patch
	for _, a := range sortedEntries(added) {
		text := entryText(a, prefix)
		next := slices.IndexFunc(entries, func(e *element) bool {
			id, _ := e.attr("id")
			return strings.ToLower(id) > strings.ToLower(a.ID)
		})
		if next >= 0 {
			at := entries[next].start
			patches = append(patches, patch{at, at, text + newline + indent})
			continue
		}
		at := entries[len(entries)-1].end
		patches = append(patches, patch{at, at, newline + indent + text})
	}
	return patches
}
