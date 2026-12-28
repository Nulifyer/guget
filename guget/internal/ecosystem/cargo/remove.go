package cargo

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/edit"
	"github.com/nulifyer/guget/internal/toml"
)

// RemoveDependency plans what cargo remove does for the declaration
// project.Dependencies[dep]:
//
//   - the declaration goes, with the comment lines above it, and so does
//     its table when nothing else is left in it;
//   - [features] stop naming it: when no declaration of the key is left,
//     "key", "dep:key", and "key/feature" entries are dropped; when a
//     required declaration is left in another table, "dep:key" is dropped
//     and "key?/feature" becomes "key/feature";
//   - in a workspace, [workspace.dependencies] entries that no member
//     inherits any longer are dropped, whichever they are, as cargo
//     remove's workspace cleanup does.
//
// A [workspace.dependencies] entry is removed directly only when no member
// inherits it. Cargo.lock is not changed; Restore updates it.
func (a *Adapter) RemoveDependency(_ context.Context, pending []edit.Change, project ecosystem.Project, dep int) ([]edit.Change, error) {
	if dep < 0 || dep >= len(project.Dependencies) {
		return nil, fmt.Errorf("%s has no dependency %d", project.Manifest, dep)
	}
	d := project.Dependencies[dep]
	data, err := edit.ReadBefore(pending, project.Manifest)
	if err != nil {
		return nil, err
	}
	entry, err := declaration(project.Manifest, data, dep, d)
	if err != nil {
		return nil, err
	}
	if len(pending) > 0 {
		before := data
		if entry, data, err = pendingEntry(pending, project.Manifest, entry); errors.Is(err, errPendingGone) {
			return oneChange(project.Manifest, before, data)
		} else if err != nil {
			return nil, err
		}
	}

	var table []string
	switch {
	case entry.kind == "workspace":
		table = []string{"workspace", "dependencies"}
	case entry.target != "":
		table = []string{"target", entry.target, entry.kind}
	default:
		table = []string{entry.kind}
	}
	l := newLayout(data)
	if under := strings.ReplaceAll(entry.kind, "-", "_"); under != entry.kind {
		alt := slices.Clone(table)
		alt[len(alt)-1] = under
		if l.declares(append(alt, entry.key)...) {
			return nil, fmt.Errorf("%s declares %s under the [%s] spelling, which cargo remove no longer supports; rename it to [%s] first", project.Manifest, entry.key, joinKey(alt), joinKey(table))
		}
	}

	ws, err := a.workspaceOf(project, func(path string) ([]byte, error) { return edit.ReadAfter(pending, path) })
	if err != nil {
		return nil, err
	}
	if entry.kind == "workspace" && ws != nil {
		users, err := ws.inheritors(entry.key, nil)
		if err != nil {
			return nil, err
		}
		if len(users) > 0 {
			return nil, fmt.Errorf("workspace members still inherit %s: %s; remove it from them first", entry.key, strings.Join(users, ", "))
		}
	}

	after, err := l.removeKey(table, entry.key)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", project.Manifest, err)
	}
	if entry.kind != "workspace" {
		if after, err = fixFeatures(after, entry.key); err != nil {
			return nil, fmt.Errorf("%s: %w", project.Manifest, err)
		}
	}

	edited := map[string][]byte{project.Manifest: after}
	if ws != nil && entry.kind != "workspace" {
		if err := ws.collect(edited); err != nil {
			return nil, err
		}
	}
	var changes []edit.Change
	for _, path := range slices.Sorted(maps.Keys(edited)) {
		before, err := edit.ReadBefore(pending, path)
		if err != nil {
			return nil, err
		}
		change, err := edit.NewChange(path, before, edited[path])
		if err != nil {
			return nil, err
		}
		changes = append(changes, change)
	}
	return changes, nil
}

// removeKey returns the document without key's declaration in table, in
// any of its forms: a key/value, dotted keys, or a [table.key] subtable.
// The table goes too when nothing is left in it.
func (l *layout) removeKey(table []string, key string) ([]byte, error) {
	target := append(slices.Clone(table), key)
	var spans []span
	removed := func(start, end int) bool {
		return slices.ContainsFunc(spans, func(s span) bool { return s.start <= start && end <= s.end })
	}
	for _, b := range l.blocks {
		if b.header != nil && toml.HasPrefix(b.key, target...) {
			spans = append(spans, span{b.start, b.end})
			continue
		}
		for _, it := range b.items {
			fk := fullKey(b, it)
			switch {
			case toml.HasPrefix(fk, target...):
				spans = append(spans, span{it.start, it.end})
			case len(fk) < len(target) && toml.HasPrefix(target, fk...):
				return nil, fmt.Errorf("%s is declared inside an inline table; guget removes only whole lines", joinKey(target))
			}
		}
	}
	if len(spans) == 0 {
		return nil, fmt.Errorf("no declaration of %s found in [%s]", key, joinKey(table))
	}
	// Drop the emptied table, as cargo remove does.
	own := l.table(table...)
	empty := true
	for _, b := range l.blocks {
		if b.header != nil && b != own && toml.HasPrefix(b.key, table...) && !removed(b.start, b.end) {
			empty = false
		}
		for _, it := range b.items {
			if toml.HasPrefix(fullKey(b, it), table...) && !removed(it.start, it.end) {
				empty = false
			}
		}
	}
	if empty && own != nil {
		spans = append(spans, span{own.start, own.end})
	}
	return deleteSpans(l.data, spans), nil
}

// depStatus is what is left of a dependency key after a removal, which
// decides how cargo remove fixes [features].
type depStatus int

const (
	depNone depStatus = iota
	depOptional
	depRequired
)

// fixFeatures drops or rewrites the [features] entries that name key, as
// cargo remove does after taking key out of one table.
func fixFeatures(data []byte, key string) ([]byte, error) {
	m, err := parseManifest("", data)
	if err != nil {
		return nil, err
	}
	status := depNone
	for _, e := range m.deps {
		if e.key != key {
			continue
		}
		if e.optional {
			status = depOptional
			break
		}
		status = depRequired
	}
	if status == depOptional {
		return data, nil
	}
	explicit := false
	for _, arr := range featureArrays(data) {
		for _, el := range arr.elems {
			if el.value == "dep:"+key {
				explicit = true
			}
		}
	}
	drop := func(value string) bool {
		name, _, isDepFeature := strings.Cut(value, "/")
		switch {
		case isDepFeature:
			return status == depNone && strings.TrimSuffix(name, "?") == key
		case strings.HasPrefix(value, "dep:"):
			return value == "dep:"+key
		}
		return value == key && !explicit
	}
	// Remove one element at a time, the last first, re-reading the layout
	// after each, as toml_edit's indexes shift.
	for {
		changed := false
		for _, arr := range featureArrays(data) {
			for i := len(arr.elems) - 1; i >= 0; i-- {
				if arr.elems[i].isString && drop(arr.elems[i].value) {
					data = arr.remove(data, i)
					changed = true
					break
				}
			}
			if changed {
				break
			}
		}
		if !changed {
			break
		}
	}
	if status == depRequired {
		// A weak "key?/feature" needs an optional dependency; with a
		// required one left, cargo makes it a plain "key/feature".
		for {
			changed := false
			for _, arr := range featureArrays(data) {
				for _, el := range arr.elems {
					if name, feature, ok := strings.Cut(el.value, "/"); el.isString && ok && name == key+"?" {
						data = rewriteString(data, el, key+"/"+feature)
						changed = true
						break
					}
				}
				if changed {
					break
				}
			}
			if !changed {
				break
			}
		}
	}
	return data, nil
}

// arrayLayout is where an array's elements and separators sit.
type arrayLayout struct {
	open, close   int // offsets of [ and ]
	elems         []arrayElem
	trailingComma bool
}

type arrayElem struct {
	// prefStart is just after the [ or the comma before the element;
	// start and end bound its literal; sep is the comma or ] after it.
	prefStart, start, end, sep int
	value                      string
	isString                   bool
}

// featureArrays lists the arrays of the document's [features] table.
func featureArrays(data []byte) []arrayLayout {
	var out []arrayLayout
	l := newLayout(data)
	for _, b := range l.blocks {
		for _, it := range b.items {
			fk := fullKey(b, it)
			if len(fk) != 2 || fk[0] != "features" {
				continue
			}
			if arr, ok := scanArray(data, it.stmt.valueAt); ok {
				out = append(out, arr)
			}
		}
	}
	return out
}

// scanArray reads the array whose [ is at open.
func scanArray(data []byte, open int) (arrayLayout, bool) {
	if open >= len(data) || data[open] != '[' {
		return arrayLayout{}, false
	}
	arr := arrayLayout{open: open}
	i := open + 1
	for {
		pref := i
		j := skipTrivia(data, i)
		if j >= len(data) {
			return arrayLayout{}, false
		}
		if data[j] == ']' {
			arr.close = j
			arr.trailingComma = len(arr.elems) > 0
			return arr, true
		}
		el := arrayElem{prefStart: pref, start: j}
		switch data[j] {
		case '"', '\'':
			el.end = stringEnd(data, j)
			if value, n, err := toml.ReadString(string(data[j:el.end])); err == nil && n == el.end-j {
				el.value, el.isString = value, true
			}
		case '[', '{':
			el.end = closeOf(data, j)
		default:
			k := j
			for k < len(data) && !strings.ContainsRune(",] \t\r\n#", rune(data[k])) {
				k++
			}
			el.end = k
		}
		k := skipTrivia(data, el.end)
		if k >= len(data) {
			return arrayLayout{}, false
		}
		el.sep = k
		arr.elems = append(arr.elems, el)
		switch data[k] {
		case ',':
			i = k + 1
		case ']':
			arr.close = k
			return arr, true
		default:
			return arrayLayout{}, false
		}
	}
}

// skipTrivia skips whitespace, newlines, and comments inside an array.
func skipTrivia(data []byte, i int) int {
	for i < len(data) {
		switch data[i] {
		case ' ', '\t', '\r', '\n':
			i++
		case '#':
			i = lineEnd(data, i)
		default:
			return i
		}
	}
	return i
}

// closeOf is the offset just after the bracket that closes the one at i.
func closeOf(data []byte, i int) int {
	depth := 0
	for i < len(data) {
		switch data[i] {
		case '"', '\'':
			i = stringEnd(data, i)
			continue
		case '#':
			i = lineEnd(data, i)
			continue
		case '[', '{':
			depth++
		case ']', '}':
			depth--
			if depth == 0 {
				return i + 1
			}
		}
		i++
	}
	return len(data)
}

// remove returns data without element i, keeping the comment lines around
// it the way toml_edit's array removal in cargo remove does: lines before
// the element and after its comma move to the next element, or to the end
// of the array.
func (arr arrayLayout) remove(data []byte, i int) []byte {
	e := arr.elems[i]
	prefix, suffix := string(data[e.prefStart:e.start]), string(data[e.end:e.sep])
	merged := ""
	if k := strings.LastIndexByte(prefix, '\n'); k >= 0 {
		merged += prefix[:k] + "\n"
	}
	if k := strings.IndexByte(suffix, '\n'); k >= 0 {
		merged += suffix[k+1:] + "\n"
	}
	var from, to int
	var text string
	if i+1 < len(arr.elems) {
		next := arr.elems[i+1]
		from, to = e.prefStart, next.start
		text = merged + string(data[next.prefStart:next.start])
	} else {
		trailing, comma := "", ""
		if arr.trailingComma {
			trailing = string(data[e.sep+1 : arr.close])
			if i > 0 {
				comma = ","
			}
		}
		from, to = e.prefStart, arr.close
		if i > 0 {
			from = arr.elems[i-1].sep
		}
		text = comma + merged + trailing
	}
	out := append([]byte(nil), data[:from]...)
	out = append(out, text...)
	return append(out, data[to:]...)
}

// rewriteString replaces a string element's value, keeping its quotes when
// the new value needs no escaping.
func rewriteString(data []byte, el arrayElem, value string) []byte {
	raw := string(data[el.start:el.end])
	q := raw[:1]
	text := toml.Quote(value)
	if raw == q+el.value+q && !strings.ContainsAny(value, q+"\\\n") {
		text = q + value + q
	}
	out := append([]byte(nil), data[:el.start]...)
	out = append(out, text...)
	return append(out, data[el.end:]...)
}

// cargoWorkspace is a workspace's root manifest and members, read for
// edits that look across them.
type cargoWorkspace struct {
	root    string
	members []string // member manifests, the root first when it is a package
	read    func(string) ([]byte, error)
}

// workspaceOf finds the workspace project belongs to, or nil, reading
// manifests through read.
func (a *Adapter) workspaceOf(project ecosystem.Project, read func(string) ([]byte, error)) (*cargoWorkspace, error) {
	readManifest := func(path string) (*manifest, error) {
		data, err := read(path)
		if err != nil {
			return nil, err
		}
		return parseManifest(path, data)
	}
	root := project.WorkspaceRoot
	if root == "" {
		root = project.Manifest
	}
	m, err := readManifest(root)
	if err != nil {
		if root != project.Manifest && errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("%s: %w", root, err)
	}
	if !m.hasWorkspace {
		return nil, nil
	}
	load := func(path string) *manifest {
		mm, err := readManifest(path)
		if err != nil {
			return nil
		}
		return mm
	}
	ws := &cargoWorkspace{root: root, read: read}
	if m.hasPackage {
		ws.members = append(ws.members, root)
	}
	ws.members = append(ws.members, workspaceMembers(root, m, load)...)
	return ws, nil
}

// inheritors are the members that declare key.workspace = true, reading
// edited contents in place of the files where given.
func (ws *cargoWorkspace) inheritors(key string, edited map[string][]byte) ([]string, error) {
	var out []string
	for _, path := range ws.members {
		data, ok := edited[path]
		if !ok {
			var err error
			if data, err = ws.read(path); err != nil {
				return nil, err
			}
		}
		m, err := parseManifest(path, data)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		for _, e := range m.deps {
			if e.workspace && e.key == key {
				name := m.name
				if name == "" {
					name = filepath.Base(filepath.Dir(path))
				}
				out = append(out, name)
				break
			}
		}
	}
	return out, nil
}

// collect adds to edited the root manifest without the
// [workspace.dependencies] entries no member inherits any longer. A member
// guget cannot read leaves the root as it is: the entry may be in use.
func (ws *cargoWorkspace) collect(edited map[string][]byte) error {
	data, ok := edited[ws.root]
	if !ok {
		var err error
		if data, err = ws.read(ws.root); err != nil {
			return err
		}
	}
	root, err := parseManifest(ws.root, data)
	if err != nil {
		return fmt.Errorf("%s: %w", ws.root, err)
	}
	changed := false
	for _, wd := range root.wsDeps {
		users, err := ws.inheritors(wd.key, edited)
		if err != nil || len(users) > 0 {
			continue
		}
		after, err := newLayout(data).removeKey([]string{"workspace", "dependencies"}, wd.key)
		if err != nil {
			continue
		}
		data, changed = after, true
	}
	if changed {
		edited[ws.root] = data
	}
	return nil
}
