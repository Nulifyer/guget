package main

import (
	"cmp"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
	nugetversion "github.com/nulifyer/guget/internal/ecosystem/nuget/version"
	"github.com/nulifyer/guget/internal/model"
)

// unmetWarnings say which of moves, all of them written, do not work with
// the versions the run leaves the other packages at (model.UnmetNeeds):
// "vitest 5.1.2 needs vite ^7.0.0, not 6.0.0 (package.json); restore may
// fail". The projects with the same need share one line. manifests are the
// workspace's.
func unmetWarnings(moves []model.BulkMove, manifests []string) []string {
	var notes projectNotes
	for i, needs := range model.UnmetNeeds(moves) {
		for _, need := range needs {
			notes.add(unmetText(moves[i].Package+" "+moves[i].To, need), "; restore may fail", need.Project)
		}
	}
	return notes.lines(manifests)
}

// projectNotes are warnings that each name the projects they are about.
type projectNotes []*projectNote

type projectNote struct {
	text, then string // then follows the projects
	projects   []string
}

func (notes *projectNotes) add(text, then, project string) {
	i := slices.IndexFunc(*notes, func(n *projectNote) bool { return n.text == text && n.then == then })
	if i < 0 {
		*notes, i = append(*notes, &projectNote{text: text, then: then}), len(*notes)
	}
	if n := (*notes)[i]; !slices.Contains(n.projects, project) {
		n.projects = append(n.projects, project)
	}
}

// lines are the notes as shown: "TEXT (App.csproj)THEN", or with the number
// of projects when there are more than 3. A file name that several of
// manifests have, such as package.json, gets its path in the workspace.
func (notes projectNotes) lines(manifests []string) []string {
	out := make([]string, len(notes))
	for i, n := range notes {
		where := fmt.Sprintf("%d projects", len(n.projects))
		if len(n.projects) <= 3 {
			names := make([]string, len(n.projects))
			for j, project := range n.projects {
				names[j] = filepath.Base(project)
				if len(n.projects) > 1 {
					names[j] = filepath.Join(filepath.Base(filepath.Dir(project)), names[j])
				} else if slices.ContainsFunc(manifests, func(m string) bool { return m != project && filepath.Base(m) == names[j] }) {
					names[j] = relOrAbs(commonDir(manifests), project)
				}
			}
			where = strings.Join(names, ", ")
		}
		out[i] = fmt.Sprintf("%s (%s)%s", n.text, where, n.then)
	}
	return out
}

// commonDir is the deepest directory that holds every one of paths.
func commonDir(paths []string) string {
	dir := filepath.Dir(paths[0])
	for _, path := range paths[1:] {
		for dir != filepath.Dir(dir) && !strings.HasPrefix(path, dir+string(filepath.Separator)) {
			dir = filepath.Dir(dir)
		}
	}
	return dir
}

func ecoManifests(projects []*ecoProject) []string {
	out := make([]string, len(projects))
	for i, p := range projects {
		out[i] = p.project.Manifest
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
	return unmetWarnings(moves, nil)
}

// unmetEcoWarnings are the unmetWarnings of an update --latest-stable
// without PACKAGE that makes every one of moves. listed are the rows of
// every project of the run, and projects the workspace's.
func unmetEcoWarnings(projects []*ecoProject, listed, moves []ecoListed, everyProject bool) []string {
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
		if version := cmp.Or(l.entry, l.model.UpdateTo(true)); version != "" {
			refs, to = append(refs, l.ref), append(to, version)
		}
	}
	return unmetWarnings(model.BulkMovesOf(ws, refs, to, everyProject), ecoManifests(projects))
}

// unusableWarnings say why the compatible update target passes over a
// version written that is not for a project's platform: a Python package
// for a newer Python, an npm one for a newer Node.js, or one that another
// member sharing its catalog entry does not work with. to are the versions
// written to refs, and manifests the workspace's.
func unusableWarnings(refs []model.Ref, to, manifests []string) []string {
	var notes projectNotes
	for i, ref := range refs {
		a := ref.Assessment()
		if a == nil {
			continue
		}
		notes.addUnusable(ref.Project.Adapter, ref.Project.Project, ref.Dependency().Name, to[i], a.Versions)
	}
	return notes.lines(manifests)
}

// addUnusable notes that version of name is not for project's platform, when
// versions, as judged for it, say so.
func (notes *projectNotes) addUnusable(adapter ecosystem.Adapter, project ecosystem.Project, name, version string, versions []ecosystem.PublishedVersion) {
	v := adapter.Versioning()
	i := slices.IndexFunc(versions, func(pv ecosystem.PublishedVersion) bool {
		c, ok := v.Compare(pv.Version, version)
		return ok && c == 0
	})
	if i < 0 || versions[i].Compat != ecosystem.Incompatible {
		return
	}
	text := strings.TrimSuffix(versions[i].Reason, ".")
	if text == "" {
		text = version + " does not support " + cmp.Or(model.PlatformLabel(project), "the project's platform")
	}
	notes.add(name+" "+text, "", project.Manifest)
}

// updateUnusableWarnings are the unusableWarnings of up, for every one of
// refs, the declarations updated, that takes a version up writes: up edits
// an entry they share once.
func updateUnusableWarnings(up ecoUpdate, refs []ecoRef, projects []*ecoProject) []string {
	models := map[*ecoProject]*model.Project{}
	refOf := func(ref ecoRef) model.Ref {
		if models[ref.project] == nil {
			models[ref.project] = ref.project.modelProject()
		}
		return model.Ref{Project: models[ref.project], Dep: ref.index}
	}
	var takes []model.Ref
	var to []string
	for i, edited := range up.edited {
		takes, to = append(takes, refOf(edited)), append(to, up.versions[i])
		for _, ref := range refs {
			if ref != edited && model.SharesEntry(refOf(edited), refOf(ref)) {
				takes, to = append(takes, refOf(ref)), append(to, up.versions[i])
			}
		}
	}
	return unusableWarnings(takes, to, ecoManifests(projects))
}

// nugetUnusableWarnings are the unusableWarnings of .NET projects: a
// version with no assets for a target framework, which fails restore
// (NU1202), or one that stopped building for it, so that restore falls back
// to its .NET Standard build. A project on such a version already is not
// told again.
func nugetUnusableWarnings(projects []*msbuild.ParsedProject, metadata cliMetadata, moves []nugetBulkMove) []string {
	var notes projectNotes
	for _, move := range moves {
		if move.held != nil {
			continue
		}
		for _, project := range move.consumers(projects) {
			info := metadata.forProject(move.name, project.FilePath).Info
			if info == nil {
				continue
			}
			at := info.IndexOf(nugetversion.ParseSemVer(move.to))
			if at < 0 {
				continue
			}
			named := move.name + " " + move.to
			if unusable := info.IncompatibleTargets(at, project.TargetFrameworks); len(unusable) > 0 {
				notes.add(named+" does not support "+joinAnd(unusable), "; restore may fail", project.FilePath)
				continue
			}
			dropped := info.DroppedTargets(at, project.TargetFrameworks)
			for ref := range project.Packages {
				if from := info.IndexOf(ref.Version); from >= 0 && strings.EqualFold(ref.Name, move.name) {
					gone := info.DroppedTargets(from, project.TargetFrameworks)
					dropped = slices.DeleteFunc(dropped, func(target string) bool { return slices.Contains(gone, target) })
				}
			}
			if len(dropped) > 0 {
				notes.add(named+" has no "+strings.Join(dropped, " or ")+" build", "", project.FilePath)
			}
		}
	}
	return notes.lines(nil)
}

// unmetUpdateWarnings are the unmetWarnings of up, which moves its package
// alone. read are those of projects whose other packages were read.
func unmetUpdateWarnings(up ecoUpdate, projects, read []*ecoProject, everyProject bool) []string {
	ws := &model.Workspace{}
	byProject := make(map[*ecoProject]*model.Project, len(read))
	for _, p := range read {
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
	return unmetWarnings(model.BulkMovesOf(ws, refs, to, everyProject), ecoManifests(projects))
}
