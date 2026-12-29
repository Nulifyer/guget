package nuget

import (
	"bytes"
	"cmp"
	"maps"
	"os"
	"slices"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/projectedit"
	"github.com/nulifyer/guget/internal/edit"
)

// reading is a project as the steps of one plan last read it: from the files
// on disk, or with the edits not written yet. A bulk update plans many moves
// of a project, each on top of those before it, and evaluating the project
// again for each took most of the planning.
type reading struct {
	project *msbuild.ParsedProject
	// files are the contents of every file the evaluation read, by path.
	files map[string][]byte
}

// readingKey tells a project's two readings apart.
type readingKey struct {
	manifest string
	pending  bool
}

// planReading reads project for a step planned on top of pending: from disk,
// or with onPending as pending leaves the files. It evaluates the project
// again only when a file the last reading used holds other bytes, or one it
// found missing exists. With onPending, when all that changed is version
// texts, the last reading's places are moved instead (reading.moved), and only
// the project's name and Versions are sure to be of the files as they are
// now. A plan begins without pending, which forgets the readings of the plan
// before.
func (a *Adapter) planReading(project ecosystem.Project, pending []edit.Change, onPending bool) (*msbuild.ParsedProject, error) {
	read := os.ReadFile
	if onPending {
		read = func(path string) ([]byte, error) { return edit.ReadAfter(pending, path) }
	}
	if project.Imported {
		// Its reading does not say which files it found missing.
		return parseReading(project, read)
	}
	key := readingKey{project.Manifest, onPending}
	a.mu.Lock()
	if len(pending) == 0 {
		a.readings = nil
	}
	last := a.readings[key]
	if last == nil && onPending {
		last = a.readings[readingKey{manifest: project.Manifest}]
	}
	a.mu.Unlock()
	now := last.now(read, onPending)
	evaluated := now == nil
	if evaluated {
		now = &reading{files: map[string][]byte{}}
		var err error
		if now.project, err = parseReading(project, func(path string) ([]byte, error) {
			data, err := read(path)
			if err == nil {
				now.files[path] = data
			}
			return data, err
		}); err != nil {
			return nil, err
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.readings == nil {
		a.readings = map[readingKey]*reading{}
	}
	a.readings[key] = now
	if evaluated {
		a.evaluated++
	}
	return now.project, nil
}

// now is r with the files as read gives them now, or nil when only
// evaluating the project again can tell. Without move, any change needs that.
func (r *reading) now(read func(string) ([]byte, error), move bool) *reading {
	if r == nil {
		return nil
	}
	for _, path := range r.project.AbsentInputs {
		if _, err := os.Stat(path); err == nil {
			return nil
		}
	}
	out := r
	for path, was := range r.files {
		data, err := read(path)
		if err != nil {
			return nil
		}
		if bytes.Equal(was, data) {
			continue
		}
		if !move {
			return nil
		}
		if out = out.moved(path, data); out == nil {
			return nil
		}
	}
	return out
}

// moved is r with the file at path holding data, when data differs from what
// r read only in the text of versions written on a package's own element, or
// nil. No condition, import or property can read such a text, so the
// evaluation finds the same places, further on or back by what the texts
// before them grew or shrank.
func (r *reading) moved(path string, data []byte) *reading {
	was := r.files[path]
	first := 0
	for first < min(len(was), len(data)) && was[first] == data[first] {
		first++
	}
	last := len(was)
	for last > first && len(data)-(len(was)-last) > first && was[last-1] == data[len(data)-(len(was)-last)-1] {
		last--
	}
	// The texts written where the files differ, in file order.
	type text struct {
		start, end int
		key, now   string
		property   bool
	}
	var texts []text
	for _, versions := range r.project.Versions {
		for _, site := range versions.Sites {
			if site.File != path || site.InnerEnd < first || site.Start > last || slices.ContainsFunc(texts, func(t text) bool { return t.key == site.Key() }) {
				continue
			}
			start, end, err := projectedit.ValueSpan(was, projectedit.ValueEdit{Start: site.Start, TagEnd: site.TagEnd, InnerEnd: site.InnerEnd, Attribute: site.Attribute, Old: site.Text})
			if err != nil {
				return nil
			}
			texts = append(texts, text{start: start, end: end, key: site.Key(), property: site.Property != ""})
		}
	}
	slices.SortFunc(texts, func(a, b text) int { return cmp.Compare(a.start, b.start) })
	from, by := 0, 0 // was up to from is compared, and data is by longer there
	same := func(to int) bool {
		return to >= from && to+by <= len(data) && bytes.Equal(was[from:to], data[from+by:to+by])
	}
	for i := range texts {
		t := &texts[i]
		// The quote or tag that ends the text, past any space.
		rest := bytes.TrimSpace(was[t.end:])
		if len(rest) == 0 || !same(t.start) {
			return nil
		}
		value, _, ended := bytes.Cut(data[t.start+by:], rest[:1])
		t.now = string(bytes.TrimSpace(value))
		if !ended || projectedit.ValidateVersion(t.now) != nil || t.property && t.now != string(was[t.start:t.end]) {
			return nil
		}
		from, by = t.end, by+len(t.now)-(t.end-t.start)
	}
	if len(was)+by != len(data) || !same(len(was)) {
		return nil
	}
	at := func(offset int) int {
		moved := offset
		for _, t := range texts {
			if t.end <= offset {
				moved += len(t.now) - (t.end - t.start)
			}
		}
		return moved
	}
	project := *r.project
	project.Versions = maps.Clone(project.Versions)
	for name, versions := range project.Versions {
		versions.Sites = slices.Clone(versions.Sites)
		for i := range versions.Sites {
			site := &versions.Sites[i]
			if site.File != path {
				continue
			}
			if t := slices.IndexFunc(texts, func(t text) bool { return t.key == site.Key() }); t >= 0 {
				site.Text = texts[t].now
			}
			site.Start, site.TagEnd, site.InnerEnd = at(site.Start), at(site.TagEnd), at(site.InnerEnd)
		}
		project.Versions[name] = versions
	}
	files := maps.Clone(r.files)
	files[path] = data
	return &reading{project: &project, files: files}
}

// checkedFiles is a.checked, nil before the first Load.
func (a *Adapter) checkedFiles() *projectedit.Checked {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.checked
}
