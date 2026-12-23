package main

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/model"
)

// unmetWarnings say which of moves, all of them written, do not work with
// the versions the run leaves the other packages at (model.UnmetNeeds):
// "vitest 5.1.2 needs vite ^7.0.0, not 6.0.0 (package.json); restore may
// fail". The projects with the same need share one line.
func unmetWarnings(moves []model.BulkMove) []string {
	type note struct {
		text     string
		projects []string
	}
	var notes []*note
	for i, needs := range model.UnmetNeeds(moves) {
		for _, need := range needs {
			text := unmetText(moves[i].Package+" "+moves[i].To, need)
			n := slices.IndexFunc(notes, func(n *note) bool { return n.text == text })
			if n < 0 {
				notes, n = append(notes, &note{text: text}), len(notes)
			}
			if !slices.Contains(notes[n].projects, need.Project) {
				notes[n].projects = append(notes[n].projects, need.Project)
			}
		}
	}
	out := make([]string, len(notes))
	for i, n := range notes {
		where := fmt.Sprintf("%d projects", len(n.projects))
		if len(n.projects) <= 3 {
			names := make([]string, len(n.projects))
			for j, project := range n.projects {
				names[j] = filepath.Base(project)
				if len(n.projects) > 1 {
					names[j] = filepath.Join(filepath.Base(filepath.Dir(project)), names[j])
				}
			}
			where = strings.Join(names, ", ")
		}
		out[i] = fmt.Sprintf("%s (%s); restore may fail", n.text, where)
	}
	return out
}

func unmetText(moved string, need model.Blocker) string {
	switch {
	case need.OwnPin():
		return fmt.Sprintf("%s: %s is pinned to %s", moved, need.Name, need.Requested)
	case need.Minimum == "" && need.Limit != "":
		return fmt.Sprintf("%s: %s %s allows %s only", moved, need.Name, need.Requested, need.Limit)
	}
	return fmt.Sprintf("%s needs %s %s, not %s", moved, need.Name, need.Minimum, need.Requested)
}

// limitWarnings are the unmetWarnings of the packages that cap a move.
func limitWarnings(moves []model.BulkMove) []string {
	for i := range moves {
		moves[i].Needs = slices.DeleteFunc(moves[i].Needs, func(need model.Blocker) bool { return need.Limit == "" })
	}
	return unmetWarnings(moves)
}

// unmetEcoWarnings are the unmetWarnings of an update --latest-stable
// without PACKAGE that makes every one of moves. listed are the rows of
// every project of the run.
func unmetEcoWarnings(listed, moves []ecoListed, everyProject bool) []string {
	ws := &model.Workspace{}
	for _, l := range listed {
		if l.ref.Project != nil && !slices.Contains(ws.Projects, l.ref.Project) {
			ws.Projects = append(ws.Projects, l.ref.Project)
		}
	}
	var refs []model.Ref
	var to []string
	for _, l := range moves {
		if l.model == nil || l.ref.Project == nil {
			continue
		}
		if version := l.model.UpdateTo(true); version != "" {
			refs, to = append(refs, l.ref), append(to, version)
		}
	}
	return append(unmetWarnings(model.BulkMovesOf(ws, refs, to, everyProject)), refusedWarnings(refs, to)...)
}

// refusedWarnings say why the update target passes over a version written
// that the package manager installs all the same: an npm package for a
// newer Node.js, or one that another member sharing its catalog entry
// does not work with.
func refusedWarnings(refs []model.Ref, to []string) []string {
	var out []string
	for i, ref := range refs {
		a := ref.Assessment()
		if a == nil {
			continue
		}
		for _, v := range a.Versions {
			if v.Version != to[i] || !v.WarnOnly || v.Reason == "" {
				continue
			}
			if text := ref.Project.Dependencies[ref.Dep].Name + " " + strings.TrimSuffix(v.Reason, "."); !slices.Contains(out, text) {
				out = append(out, text)
			}
		}
	}
	return out
}

// unmetUpdateWarnings are the unmetWarnings of up, which moves its package
// alone. projects are those whose other packages were read.
func unmetUpdateWarnings(up ecoUpdate, projects []*ecoProject, everyProject bool) []string {
	ws := &model.Workspace{}
	byProject := make(map[*ecoProject]*model.Project, len(projects))
	for _, p := range projects {
		byProject[p] = p.modelProject()
		ws.Projects = append(ws.Projects, byProject[p])
	}
	var refs []model.Ref
	var to []string
	for i, ref := range up.edited {
		if mp := byProject[ref.project]; mp != nil {
			refs, to = append(refs, model.Ref{Project: mp, Dep: ref.index}), append(to, up.versions[i])
		}
	}
	return append(unmetWarnings(model.BulkMovesOf(ws, refs, to, everyProject)), refusedWarnings(refs, to)...)
}
