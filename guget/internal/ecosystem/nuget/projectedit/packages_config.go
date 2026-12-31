package projectedit

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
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
	// processor.
	Include string
	AnyCPU  bool
	// Path is the file under the packages folder: "Id.1.0.0/lib/net45/A.dll".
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

// patch is new text for data[start:end].
type patch struct {
	start, end int
	text       string
}

func applyPatches(data []byte, patches []patch) ([]byte, error) {
	slices.SortStableFunc(patches, func(a, b patch) int { return a.start - b.start })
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

// PackagesFolder is the packages folder the HintPaths of the project file in
// data name, as they write it with its last separator: "..\packages\". The
// HintPath of packageID comes first, then those of others. It is "" when none
// names one.
func PackagesFolder(data []byte, packageID string, others []string) (string, error) {
	root, err := parseElements(data, "Project")
	if err != nil {
		return "", err
	}
	for _, id := range append([]string{packageID}, others...) {
		pattern := regexp.MustCompile(`(?i)^(.*[\\/]|)` + regexp.QuoteMeta(id) + `\.\d[^\\/]*[\\/]`)
		for _, ref := range root.references() {
			hint := ref.child("HintPath")
			if hint == nil {
				continue
			}
			if text, plain := hint.text(data); plain {
				if match := pattern.FindStringSubmatch(text); match != nil {
					return match[1], nil
				}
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
	var edited []*element
	referenced := len(was) == 0
	for _, assembly := range was {
		ref, err := find(assembly)
		if err != nil {
			return editplan.Change{}, err
		}
		referenced = referenced || ref != nil
		if ref == nil || slices.ContainsFunc(now, func(n AssemblyReference) bool { return strings.EqualFold(n.Assembly, assembly) }) {
			continue
		}
		patches = append(patches, removal(data, ref))
		edited = append(edited, ref)
	}
	if !referenced {
		return editplan.Change{}, fmt.Errorf("%s has no Reference of %s", file, was[0])
	}
	var added []AssemblyReference
	for _, n := range now {
		ref, err := find(n.Assembly)
		if err != nil {
			return editplan.Change{}, err
		}
		if ref == nil {
			added = append(added, n)
			continue
		}
		edited = append(edited, ref)
		p, err := updateReference(data, ref, n, folder+strings.ReplaceAll(escape(n.Path), "/", separator), newline)
		if err != nil {
			return editplan.Change{}, fmt.Errorf("%s: %w", file, err)
		}
		patches = append(patches, p...)
	}
	if len(added) > 0 {
		p, err := addReferences(data, root, all, edited, added, folder, separator, newline)
		if err != nil {
			return editplan.Change{}, fmt.Errorf("%s: %w", file, err)
		}
		patches = append(patches, p)
	}
	after, err := applyPatches(data, patches)
	if err != nil {
		return editplan.Change{}, fmt.Errorf("%s: %w", file, err)
	}
	return newProjectChange(path, before, after)
}

const processorMSIL = ", processorArchitecture=MSIL"

func updateReference(data []byte, ref *element, n AssemblyReference, hint, newline string) ([]patch, error) {
	if _, ok := ref.attr("HintPath"); ok {
		return nil, fmt.Errorf("the Reference of %s has its HintPath in an attribute", n.Assembly)
	}
	include := n.Include
	// Visual Studio writes the processor, nuget.exe does not.
	if old, _ := ref.attr("Include"); n.AnyCPU && strings.Contains(include, ",") && strings.Contains(strings.ToLower(strings.ReplaceAll(old, " ", "")), "processorarchitecture=msil") {
		include += processorMSIL
	}
	p, err := setAttribute(data, ref, "Include", include)
	if err != nil {
		return nil, err
	}
	patches := []patch{p}
	var missing []string
	if old := ref.child("HintPath"); old == nil {
		missing = append(missing, "<%sHintPath>"+strings.ReplaceAll(hint, "%", "%%")+"</%[1]sHintPath>")
	} else if _, plain := old.text(data); !plain || old.conditional {
		return nil, fmt.Errorf("the HintPath of %s is not plain text", n.Assembly)
	} else if old.tagEnd == old.end {
		return nil, fmt.Errorf("the HintPath of %s is empty", n.Assembly)
	} else {
		patches = append(patches, patch{old.tagEnd, old.innerEnd, hint})
	}
	if _, ok := ref.attr("Private"); !ok && ref.child("Private") == nil {
		missing = append(missing, "<%sPrivate>True</%[1]sPrivate>")
	}
	if len(missing) == 0 {
		return patches, nil
	}
	prefix, indent := tagPrefix(data[ref.start:ref.tagEnd]), lineIndent(data, ref.start)
	inner := childIndent(data, ref, indent)
	var text strings.Builder
	for i, m := range missing {
		if i > 0 {
			text.WriteString(newline + inner)
		}
		fmt.Fprintf(&text, m, prefix)
	}
	if ref.tagEnd == ref.end { // <Reference Include="A" />
		slash := ref.start + bytes.LastIndexByte(data[ref.start:ref.tagEnd], '/')
		for slash > ref.start && (data[slash-1] == ' ' || data[slash-1] == '\t') {
			slash--
		}
		return append(patches, patch{slash, ref.end, ">" + newline + inner + text.String() + newline + indent + "</" + prefix + "Reference>"}), nil
	}
	at := ref.innerEnd
	if len(ref.children) > 0 {
		at = ref.children[len(ref.children)-1].end
		if bytes.IndexByte(data[ref.start:ref.end], '\n') < 0 {
			return append(patches, patch{at, at, strings.ReplaceAll(text.String(), newline+inner, "")}), nil
		}
		return append(patches, patch{at, at, newline + inner + text.String()}), nil
	}
	if ref.commented {
		return nil, fmt.Errorf("the Reference of %s has only a comment in it", n.Assembly)
	}
	return append(patches, patch{ref.tagEnd, at, newline + inner + text.String() + newline + indent}), nil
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

// addReferences adds items after the last one edited, else after the last
// Reference with a HintPath, else after the last one.
func addReferences(data []byte, root *element, all, edited []*element, added []AssemblyReference, folder, separator, newline string) (patch, error) {
	var after *element
	last := func(refs []*element, keep func(*element) bool) {
		for _, ref := range refs {
			if after == nil && !ref.conditional && keep(ref) {
				after = ref
			} else if after != nil && !ref.conditional && keep(ref) && ref.start > after.start {
				after = ref
			}
		}
	}
	any := func(*element) bool { return true }
	last(edited, any)
	if after == nil {
		last(all, func(e *element) bool { return e.child("HintPath") != nil })
	}
	if after == nil {
		last(all, any)
	}
	if after == nil {
		return patch{}, errors.New("it has no Reference to add another one beside")
	}
	prefix, indent := tagPrefix(data[after.start:after.tagEnd]), lineIndent(data, after.start)
	inner := childIndent(data, after, indent)
	var text strings.Builder
	for _, n := range added {
		fmt.Fprintf(&text, `%[1]s<%[2]sReference Include="%[4]s">%[6]s%[3]s<%[2]sHintPath>%[5]s</%[2]sHintPath>%[6]s%[3]s<%[2]sPrivate>True</%[2]sPrivate>%[6]s%[1]s</%[2]sReference>%[6]s`,
			indent, prefix, inner, escape(n.Include), folder+strings.ReplaceAll(escape(n.Path), "/", separator), newline)
	}
	if n := bytes.IndexByte(data[after.end:], '\n'); n >= 0 && len(bytes.TrimSpace(data[after.end:after.end+n])) == 0 {
		at := after.end + n + 1
		return patch{at, at, text.String()}, nil
	}
	return patch{after.end, after.end, newline + strings.TrimSuffix(text.String(), newline)}, nil
}

// ConfigEntry is a package element of a packages.config as an update leaves it.
type ConfigEntry struct {
	ID, Version, TargetFramework string
	Development                  bool // written for an entry the update adds
}

// SetConfigPackages plans the packages.config at path with the entry of
// moved.ID at moved, and an entry for each of added, in the place its ID sorts
// to. An entry keeps its other attributes, but for requireReinstallation.
func SetConfigPackages(pending []editplan.Change, path string, moved ConfigEntry, added []ConfigEntry) (editplan.Change, error) {
	before, data, err := readBoth(pending, path)
	if err != nil {
		return editplan.Change{}, err
	}
	fail := func(err error) (editplan.Change, error) {
		return editplan.Change{}, fmt.Errorf("%s: %w", filepath.Base(path), err)
	}
	root, err := parseElements(data, "packages")
	if err != nil {
		return fail(err)
	}
	var entries []*element
	var own *element
	for _, e := range root.children {
		id, _ := e.attr("id")
		if e.name != "package" || id == "" {
			continue
		}
		entries = append(entries, e)
		if strings.EqualFold(strings.TrimSpace(id), moved.ID) {
			own = e
		}
	}
	if own == nil {
		return fail(fmt.Errorf("it no longer lists %s", moved.ID))
	}
	var patches []patch
	for _, a := range []struct{ name, value string }{{"id", moved.ID}, {"version", moved.Version}, {"targetFramework", moved.TargetFramework}} {
		if _, ok := own.attr(a.name); !ok {
			version := attributeValue("version").FindIndex(data[own.start:own.tagEnd])
			if version == nil {
				return fail(fmt.Errorf("%s has no version", moved.ID))
			}
			at := own.start + version[1]
			patches = append(patches, patch{at, at, fmt.Sprintf(` %s="%s"`, a.name, escape(a.value))})
			continue
		}
		p, err := setAttribute(data, own, a.name, a.value)
		if err != nil {
			return fail(err)
		}
		patches = append(patches, p)
	}
	if span := attributeValue("requireReinstallation").FindIndex(data[own.start:own.tagEnd]); span != nil {
		patches = append(patches, patch{own.start + span[0], own.start + span[1], ""})
	}
	newline, prefix, indent := newlineOf(data), tagPrefix(data[own.start:own.tagEnd]), lineIndent(data, own.start)
	added = slices.Clone(added)
	slices.SortFunc(added, func(a, b ConfigEntry) int { return strings.Compare(strings.ToLower(a.ID), strings.ToLower(b.ID)) })
	for _, a := range added {
		text := fmt.Sprintf(`<%spackage id="%s" version="%s" targetFramework="%s"`, prefix, escape(a.ID), escape(a.Version), escape(a.TargetFramework))
		if a.Development {
			text += ` developmentDependency="true"`
		}
		text += " />"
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
	after, err := applyPatches(data, patches)
	if err != nil {
		return fail(err)
	}
	if _, err := parseElements(after, "packages"); err != nil {
		return fail(err)
	}
	return editplan.NewChange(path, before, after)
}
