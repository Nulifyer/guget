package main

import (
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/model"
)

// unsureNote is one reason nothing says whether declarations of a row are
// current (model.Unsure), for u, the detail panel, and update PACKAGE.
type unsureNote struct {
	unlisted     string // their version, which no source lists
	onlyUnlisted bool
	// projects are those it is true of, or nil for every one of the row.
	projects []string
}

// unsureNotes are the reasons of row, each once.
func unsureNotes(row *model.Row) []unsureNote {
	var notes []unsureNote
	for _, u := range row.Unsure {
		at := slices.IndexFunc(notes, func(n unsureNote) bool { return n.unlisted == u.Unlisted && n.onlyUnlisted == u.OnlyUnlisted })
		if at < 0 {
			at, notes = len(notes), append(notes, unsureNote{unlisted: u.Unlisted, onlyUnlisted: u.OnlyUnlisted})
		}
		if name := ecoProjectName(&ecoProject{project: u.Ref.Project.Project}); !slices.Contains(notes[at].projects, name) {
			notes[at].projects = append(notes[at].projects, name)
		}
	}
	for i := range notes {
		if n := &notes[i]; !slices.ContainsFunc(row.Refs, func(ref model.Ref) bool { return n.wrongFor(row, ref) }) {
			n.projects = nil
		}
	}
	return notes
}

// wrongFor reports whether the sources of ref, a declaration of row, have the
// version the note says none lists, or any version where it says there is none.
func (n unsureNote) wrongFor(row *model.Row, ref model.Ref) bool {
	a := ref.Assessment()
	return a != nil && slices.ContainsFunc(a.Versions, func(pv ecosystem.PublishedVersion) bool {
		if n.unlisted == "" {
			return !pv.Unlisted
		}
		c, ok := row.Versioning().Compare(pv.Version, n.unlisted)
		return ok && c == 0
	})
}

// where is "one, two: ", the projects the note is for, or "" for all.
func (n unsureNote) where() string {
	if len(n.projects) == 0 {
		return ""
	}
	return strings.Join(n.projects, ", ") + ": "
}

// text is the note on the package name.
func (n unsureNote) text(name string) string {
	switch {
	case n.unlisted != "":
		return n.where() + name + " " + n.unlisted + " is not listed by any source"
	case n.onlyUnlisted:
		return n.where() + name + " has only unlisted versions"
	}
	return n.where() + "no source lists a version of " + name
}

// unsureText is every note on row, as u and U say it, or "".
func unsureText(name string, row *model.Row) string {
	var texts []string
	pick := ""
	for _, n := range unsureNotes(row) {
		texts = append(texts, n.text(name))
		if n.unlisted != "" {
			pick = "; v picks a version"
		}
	}
	return strings.Join(texts, "; ") + pick
}

// notWritten is the first of refs with a newer version that u does not write
// without being told to, as its own row: one its project can use, if any has
// one.
func notWritten(refs []ecoRef) *ecoRow {
	var found *ecoRow
	for _, ref := range refs {
		row := newEcoPackageRow(ref.project, ref.index).eco
		if row.Update != "" || row.Stable == "" || found != nil && row.StableUnusable() {
			continue
		}
		if found = row; !row.StableUnusable() {
			break
		}
	}
	return found
}
