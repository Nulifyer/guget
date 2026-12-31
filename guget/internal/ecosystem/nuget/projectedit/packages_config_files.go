package projectedit

import (
	"fmt"
	"net/url"
	pathpkg "path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	editplan "github.com/nulifyer/guget/internal/edit"
)

// Property is the value the project file in data gives the property name, and
// whether it is plain: written once, without a condition or a reference to
// another property.
func Property(data []byte, name string) (string, bool) {
	root, err := parseElements(data, "Project")
	if err != nil {
		return "", false
	}
	var found []*element
	for _, group := range root.children {
		if group.name != "PropertyGroup" {
			continue
		}
		for _, p := range group.children {
			if strings.EqualFold(p.name, name) {
				found = append(found, p)
			}
		}
	}
	if len(found) != 1 || found[0].conditional || found[0].tagEnd == found[0].end {
		return "", false
	}
	raw, plain := found[0].text(data)
	return unescape(raw), plain && !strings.ContainsAny(raw, "$%@")
}

func unescape(text string) string {
	return strings.NewReplacer("&lt;", "<", "&gt;", ">", "&quot;", `"`, "&apos;", "'", "&#39;", "'", "&#34;", `"`, "&amp;", "&").Replace(text)
}

// AddedFile is a file an edit adds to a project.
type AddedFile struct {
	Path string // from the project's folder, with slashes
	// Follows is the file whose item gives the new one its type, and its place
	// when that item goes. It is "" for none.
	Follows string
}

// ItemType is the item a file gets in a project.
type ItemType struct {
	Kind string
	// Placed is the type the item has when it is put in its place, before it
	// gets Kind. It is "" for Kind.
	Placed   string
	Metadata [][2]string
	// Under is a file whose item, if the project has one, this one names in
	// DependentUpon.
	Under string
}

// itemEscape writes a file's name in an item as Visual Studio does, so that
// MSBuild reads no property, list or pattern in it (EscapingUtilities.Escape).
var itemEscape = strings.NewReplacer("%", "%25", "*", "%2a", "?", "%3f", "@", "%40", "$", "%24", "(", "%28", ")", "%29", ";", "%3b", "'", "%27")

// SetFiles plans the items of the project file at path for the files an
// update removes from disk and adds, in the order they come. An added file
// that has an item keeps it. One with no item to follow gets the item typeOf
// gives it.
func SetFiles(pending []editplan.Change, path string, removed []string, added []AddedFile, typeOf func(path string) ItemType) (editplan.Change, error) {
	before, data, err := readBoth(pending, path)
	if err != nil {
		return editplan.Change{}, err
	}
	file := filepath.Base(path)
	fail := func(err error) (editplan.Change, error) {
		return editplan.Change{}, fmt.Errorf("%s: %w", file, err)
	}
	root, err := parseElements(data, "Project")
	if err != nil {
		return editplan.Change{}, fmt.Errorf("read %s: %w", file, err)
	}
	find := func(path string) (*element, error) {
		var found *element
		for _, item := range root.items() {
			include, _ := item.attr("Include")
			switch named, listed := names(include, path); {
			case !named:
			case item.conditional:
				return nil, fmt.Errorf("the item of %s in %s has a condition", path, file)
			case found == nil || !listed:
				found = item
			}
		}
		return found, nil
	}
	newline := newlineOf(data)
	var gone []*element
	for _, name := range removed {
		item, err := find(name)
		if err != nil {
			return editplan.Change{}, err
		}
		if item == nil {
			continue
		}
		include, _ := item.attr("Include")
		if strings.ContainsAny(include, "*?") {
			continue // the item takes what is there
		}
		if strings.Contains(include, ";") {
			return editplan.Change{}, fmt.Errorf("%s has the item of %s in a list", file, name)
		}
		if !slices.Contains(gone, item) {
			gone = append(gone, item)
		}
	}
	// under is the DependentUpon of an item of type t.
	under := func(t ItemType) [][2]string {
		isIt := func(add AddedFile) bool { return strings.EqualFold(add.Path, t.Under) }
		if item, err := find(t.Under); t.Under == "" || !slices.ContainsFunc(added, isIt) && (err != nil || item == nil || slices.Contains(gone, item)) {
			return nil
		}
		return [][2]string{{"DependentUpon", escape(pathpkg.Base(t.Under))}}
	}
	type addition struct {
		item newItem
		kind string
	}
	var additions []addition
	replaced := map[*element]newItem{}
	for _, add := range added {
		if item, err := find(add.Path); err != nil {
			return editplan.Change{}, err
		} else if item != nil && !slices.Contains(gone, item) {
			continue
		}
		include := itemEscape.Replace(strings.ReplaceAll(add.Path, "/", `\`))
		t := typeOf(add.Path)
		var follows *element
		if add.Follows != "" {
			if follows, err = find(add.Follows); err != nil {
				return editplan.Change{}, err
			}
		}
		if follows != nil && follows.name != t.Kind {
			t = ItemType{Kind: follows.name}
		}
		item := newItem{include: include, metadata: append(slices.Clone(t.Metadata), under(t)...)}
		if _, taken := replaced[follows]; follows != nil && slices.Contains(gone, follows) && !taken {
			replaced[follows] = item
			continue
		}
		kind := t.Kind
		if t.Placed != "" {
			kind, item.becomes = t.Placed, t.Kind
		}
		additions = append(additions, addition{item, kind})
	}
	var patches []patch
	for _, item := range gone {
		next, ok := replaced[item]
		if !ok {
			patches = append(patches, removal(data, item))
			continue
		}
		at := lineIndent(data, item.start)
		inner := at + "  "
		if strings.HasSuffix(at, "\t") {
			inner = at + "\t"
		}
		patches = append(patches, patch{item.start, item.end, next.text(tagPrefix(data[item.start:item.tagEnd]), item.name, at, inner, newline)})
	}
	if data, err = applyPatches(data, withoutEmptied(data, root, patches)); err != nil {
		return fail(err)
	}
	// Each item is put in the project as the one before leaves it.
	for _, add := range additions {
		if root, err = parseElements(data, "Project"); err != nil {
			return fail(err)
		}
		if patches, err = addItems(data, root, add.kind, []newItem{add.item}, nil, newline); err != nil {
			return fail(err)
		}
		if data, err = applyPatches(data, patches); err != nil {
			return fail(err)
		}
	}
	return newProjectChange(path, before, data)
}

// items are the items under e, outside targets.
func (e *element) items() []*element {
	var out []*element
	for _, c := range e.children {
		switch c.name {
		case "ItemGroup":
			out = append(out, c.children...)
		case "Choose", "When", "Otherwise":
			out = append(out, c.items()...)
		}
	}
	return out
}

// names reports whether include, of an item, takes in the file at path, and
// whether it does so by a list or a pattern.
func names(include, path string) (named, listed bool) {
	parts := strings.Split(include, ";")
	for _, part := range parts {
		part = strings.TrimPrefix(strings.ReplaceAll(strings.TrimSpace(part), `\`, "/"), "./")
		if unescaped, err := url.PathUnescape(part); err == nil {
			part = unescaped
		}
		if strings.EqualFold(part, path) {
			return true, len(parts) > 1
		}
		if strings.ContainsAny(part, "*?") && pattern(part).MatchString(path) {
			return true, true
		}
	}
	return false, false
}

// pattern is the regular expression of an item's wildcards.
func pattern(include string) *regexp.Regexp {
	text := regexp.QuoteMeta(include)
	text = strings.ReplaceAll(text, `\*\*/`, `(?:.*/)?`)
	text = strings.ReplaceAll(text, `\*\*`, `.*`)
	text = strings.ReplaceAll(text, `\*`, `[^/]*`)
	return regexp.MustCompile("(?i)^" + strings.ReplaceAll(text, `\?`, "[^/]") + "$")
}

const importTarget = "EnsureNuGetPackageBuildImports"

const importErrorText = "This project references NuGet package(s) that are missing on this computer. Use NuGet Package Restore to download them.  For more information, see http://go.microsoft.com/fwlink/?LinkID=322105. The missing file is {0}."

// SetImports plans the Import elements of the project file at path for a
// package: those of the files in was go and those in now are added, .props
// first in the project and .targets last, each with its line in the target
// that says a file is missing, and the property Visual Studio leaves
// (VsMSBuildProjectSystem.AddImport). was and now are under the packages
// folder, and folder is as for SetReferences.
func SetImports(pending []editplan.Change, path string, was, now []string, folder string) (editplan.Change, error) {
	before, data, err := readBoth(pending, path)
	if err != nil {
		return editplan.Change{}, err
	}
	fail := func(err error) (editplan.Change, error) {
		return editplan.Change{}, fmt.Errorf("%s: %w", filepath.Base(path), err)
	}
	// Each step reads the project as the one before leaves it.
	step := func(edit func(root *element) []patch) error {
		root, err := parseElements(data, "Project")
		if err != nil {
			return err
		}
		data, err = applyPatches(data, edit(root))
		return err
	}
	separator := `\`
	if strings.Contains(folder, "/") && !strings.Contains(folder, `\`) {
		separator = "/"
	}
	for _, file := range was {
		if err := step(func(root *element) []patch { return removeImport(data, root, file) }); err != nil {
			return fail(err)
		}
	}
	for _, file := range now {
		if strings.Contains(unescape(folder)+file, "'") {
			return fail(fmt.Errorf("the path %s has a quote", folder+file))
		}
		file = folder + strings.ReplaceAll(escape(file), "/", separator)
		if err := step(func(root *element) []patch { return addImport(data, root, file) }); err != nil {
			return fail(err)
		}
	}
	if err := step(func(root *element) []patch { return stampImports(data, root) }); err != nil {
		return fail(err)
	}
	return newProjectChange(path, before, data)
}

// stampImports leaves the property Visual Studio sets when an import changes
// as it does: there, and empty (UpdateImportStamp).
func stampImports(data []byte, root *element) []patch {
	const stamp = "NuGetPackageImportStamp"
	newline := newlineOf(data)
	var first *element
	for _, group := range root.children {
		if group.name != "PropertyGroup" {
			continue
		}
		if own := group.child(stamp); own != nil {
			if text, plain := own.text(data); own.conditional || !plain || text == "" {
				return nil
			}
			return []patch{{own.tagEnd, own.innerEnd, newline + lineIndent(data, own.start)}}
		}
		if first == nil && !group.conditional && len(group.children) > 0 {
			first = group
		}
	}
	if first == nil {
		return nil
	}
	prefix, at := tagPrefix(data[first.start:first.tagEnd]), first.children[len(first.children)-1]
	indent := lineIndent(data, at.start)
	return []patch{{at.end, at.end, fmt.Sprintf("%s%s<%s%s>%[1]s%[2]s</%[3]s%[4]s>", newline, indent, prefix, stamp)}}
}

// imports are the Import elements of a project's root.
func (e *element) imports() []*element {
	var out []*element
	for _, c := range e.children {
		switch c.name {
		case "Import":
			out = append(out, c)
		case "ImportGroup":
			out = append(out, c.imports()...)
		}
	}
	return out
}

// target is the target of root that says a file is missing.
func (e *element) target() *element {
	for _, c := range e.children {
		if name, _ := c.attr("Name"); c.name == "Target" && strings.EqualFold(name, importTarget) {
			return c
		}
	}
	return nil
}

func removeImport(data []byte, root *element, file string) []patch {
	ends := func(text string) bool {
		text = "/" + strings.ToLower(strings.ReplaceAll(text, `\`, "/"))
		return strings.HasSuffix(text, "/"+strings.ToLower(file))
	}
	var patches []patch
	for _, i := range root.imports() {
		if project, _ := i.attr("Project"); ends(project) {
			patches = append(patches, removal(data, i))
		}
	}
	target := root.target()
	if target == nil {
		return patches
	}
	left := 0
	var errors []patch
	for _, c := range target.children {
		condition, _ := c.attr("Condition")
		inner, isMissing := strings.CutPrefix(strings.ReplaceAll(condition, " ", ""), "!Exists('")
		if missing, ok := strings.CutSuffix(inner, "')"); c.name == "Error" && isMissing && ok && ends(missing) {
			errors = append(errors, removal(data, c))
		} else if c.name != "PropertyGroup" && c.name != "ItemGroup" {
			left++
		}
	}
	if left == 0 && len(errors) > 0 {
		return append(patches, removal(data, target))
	}
	return append(patches, errors...)
}

// addImport adds the Import of file, which is escaped.
func addImport(data []byte, root *element, file string) []patch {
	for _, i := range root.imports() {
		if project, _ := i.attr("Project"); strings.EqualFold(project, unescape(file)) {
			return nil
		}
	}
	newline, prefix := newlineOf(data), tagPrefix(data[root.start:root.tagEnd])
	indent := childIndent(data, root, "")
	unit := indent
	line := fmt.Sprintf(`<%sImport Project="%s" Condition="Exists('%[2]s')" />`, prefix, file)
	missing := fmt.Sprintf(`<%sError Condition="!Exists('%s')" Text="$([System.String]::Format('$(ErrorText)', '%[2]s'))" />`, prefix, file)
	var patches []patch
	last := ""
	if strings.EqualFold(filepath.Ext(file), ".props") && len(root.children) > 0 {
		at := root.children[0].start
		patches = append(patches, patch{at, at, line + newline + indent})
	} else {
		last = newline + indent + line
	}
	if target := root.target(); target == nil {
		in := indent + unit
		last += newline + indent + fmt.Sprintf(`<%sTarget Name="%s" BeforeTargets="PrepareForBuild">`, prefix, importTarget) +
			newline + in + "<" + prefix + "PropertyGroup>" +
			newline + in + unit + "<" + prefix + "ErrorText>" + importErrorText + "</" + prefix + "ErrorText>" +
			newline + in + "</" + prefix + "PropertyGroup>" +
			newline + in + missing +
			newline + indent + "</" + prefix + "Target>"
	} else if len(target.children) > 0 {
		at := target.children[len(target.children)-1]
		patches = append(patches, patch{at.end, at.end, newline + lineIndent(data, at.start) + missing})
	} else {
		patches = append(patches, patch{target.tagEnd, target.tagEnd, newline + indent + unit + missing + newline + indent})
	}
	if last != "" {
		at := root.tagEnd
		if n := len(root.children); n > 0 {
			at = root.children[n-1].end
		}
		patches = append(patches, patch{at, at, last})
	}
	return patches
}

// AnalyzersOf reports whether the project file in data has Analyzer items of
// the files in the package's folder, "Id.1.0.0".
func AnalyzersOf(data []byte, folder string) bool {
	root, err := parseElements(data, "Project")
	if err != nil {
		return false
	}
	return slices.ContainsFunc(root.items(), func(item *element) bool {
		include, _ := item.attr("Include")
		return item.name == "Analyzer" && strings.Contains("/"+strings.ToLower(strings.ReplaceAll(include, `\`, "/")), "/"+strings.ToLower(folder)+"/")
	})
}

// ReferencedFile is a Reference of a project to an assembly it copies beside
// its output.
type ReferencedFile struct {
	Assembly string // the name in its Include
	Path     string // its HintPath, with slashes, or "" for none
	// Unclear is set when guget cannot tell what is referenced, or whether.
	Unclear bool
}

// ReferencedFiles are the References of the project file in data but for
// those with Private False, in order.
func ReferencedFiles(data []byte) ([]ReferencedFile, error) {
	root, err := parseElements(data, "Project")
	if err != nil {
		return nil, err
	}
	var out []ReferencedFile
	for _, ref := range root.references() {
		include, _ := ref.attr("Include")
		value := func(name string) string {
			text, _ := ref.attr(name)
			if child := ref.child(name); child != nil {
				raw, plain := child.text(data)
				if text = unescape(raw); !plain || child.conditional {
					text = "$"
				}
			}
			return strings.TrimSpace(text)
		}
		private, hint := value("Private"), strings.ReplaceAll(value("HintPath"), `\`, "/")
		if strings.EqualFold(private, "false") {
			continue
		}
		r := ReferencedFile{Assembly: ref.assembly(), Path: hint}
		if ref.conditional || r.Assembly == "" || strings.ContainsAny(private+hint, "$%@;*?") {
			r = ReferencedFile{Assembly: include, Unclear: true}
		}
		out = append(out, r)
	}
	return out, nil
}

// LinkedItem is the path of an item of the project file in data that is a file
// called name in another folder, or "".
func LinkedItem(data []byte, name string) string {
	root, err := parseElements(data, "Project")
	if err != nil {
		return ""
	}
	for _, item := range root.items() {
		include, _ := item.attr("Include")
		if at := strings.LastIndexAny(include, `\/`); at >= 0 && strings.EqualFold(include[at+1:], name) {
			return include
		}
	}
	return ""
}
