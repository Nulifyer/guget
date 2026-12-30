package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// raisedPick is what becomes of a version the user named in the projects whose
// tool refuses one below what the rest of the project needs
// (ecosystem.NeedRaiser). Its maps have no entry for other projects.
type raisedPick struct {
	// versions is the version each project gets.
	versions map[*ecoProject]string
	// refused is why a project gets nothing: it has the version it would get.
	// kept say so for each, with its file.
	refused map[*ecoProject]error
	kept    []string
	// warnings name each version written in place of the one named, one that a
	// workspace overrules, and what could not be read to tell.
	warnings []string
}

// raisePick reads what naming version for the package name comes to in targets.
func raisePick(ctx context.Context, name, version string, targets, projects []*ecoProject) raisedPick {
	pick := raisedPick{versions: map[*ecoProject]string{}, refused: map[*ecoProject]error{}}
	if len(targets) == 0 {
		return pick
	}
	raiser, ok := targets[0].adapter.(ecosystem.NeedRaiser)
	if !ok {
		return pick
	}
	asked := make([]ecosystem.Project, len(targets))
	for i, p := range targets {
		asked[i] = p.project
	}
	var notes, kept projectNotes
	manifests := ecoManifests(projects)
	for i, n := range raiser.RaiseToNeed(ctx, asked, name, version) {
		p := targets[i]
		if !n.Declares {
			continue
		}
		file := filepath.Base(p.project.Manifest)
		pick.versions[p] = n.Version
		if n.By != "" {
			has, needs := "", ": "+n.By+" needs "+n.Version
			switch n.Version {
			case n.Has:
				has = ", which " + file + " has already"
			case n.Selected:
				has = ", which the build uses already"
			default:
				notes.add(name+" "+version, needs+", so "+file+" gets "+n.Version, p.project.Manifest)
			}
			if has != "" {
				pick.refused[p] = errors.New(name + " " + version + needs + has)
				kept.add(name+" "+version, needs+has, p.project.Manifest)
			}
		}
		if n.Used != "" && pick.refused[p] == nil {
			notes.add(name+" "+n.Version, ": builds with "+filepath.Base(n.Workspace)+" use "+n.Used+", which "+n.UsedBy+" needs", p.project.Manifest)
		}
		for _, path := range slices.Sorted(maps.Keys(n.Unchecked)) {
			warning := fmt.Sprintf("could not check what else needs %s in %s: %v", name, relOrAbs(commonDir(append(slices.Clone(manifests), path)), path), n.Unchecked[path])
			if !slices.Contains(pick.warnings, warning) {
				pick.warnings = append(pick.warnings, warning)
			}
		}
	}
	pick.kept = slashed(kept.lines(manifests))
	pick.warnings = append(slashed(notes.lines(manifests)), pick.warnings...)
	return pick
}

// slashed are lines with the paths in them printed as on every system.
func slashed(lines []string) []string {
	for i := range lines {
		lines[i] = filepath.ToSlash(lines[i])
	}
	return lines
}

// raise replaces the version named with the one each target gets, and leaves
// out the targets that have it. A target that declares the package already is
// left to the edit, which refuses it.
func (a *addRequest) raise(ctx context.Context, version string, projects []*ecoProject) []string {
	fresh := slices.DeleteFunc(slices.Clone(a.targets), func(p *ecoProject) bool { return len(ecoDeclarations([]*ecoProject{p}, a.name)) > 0 })
	pick := raisePick(ctx, a.name, version, fresh, projects)
	a.raised = pick.versions
	a.leave(func(i int) error { return pick.refused[a.targets[i]] })
	return pick.warnings
}

// raise replaces the version picked with the one each declaration gets, and
// leaves out those at it. refusal is why nothing is left to write, or "".
func (up *ecoUpdate) raise(ctx context.Context, projects []*ecoProject) (warnings []string, refusal string) {
	if len(up.picked) == 0 || len(up.edited) == 0 {
		return nil, ""
	}
	name := up.edited[0].project.project.Dependencies[up.edited[0].index].Name
	pick := raisePick(ctx, name, up.versions[0], ecoProjectsIn(up.edited), projects)
	if len(pick.versions) == 0 {
		return nil, ""
	}
	raised, reasons := ecoUpdate{}, []string(nil)
	for i, ref := range up.edited {
		if why := pick.refused[ref.project]; why != nil {
			if !slices.Contains(reasons, why.Error()) {
				reasons = append(reasons, why.Error())
			}
			continue
		}
		version, ok := pick.versions[ref.project]
		if !ok {
			version = up.versions[i]
		}
		raised.edited, raised.versions = append(raised.edited, ref), append(raised.versions, version)
		if !slices.Contains(raised.targets, version) {
			raised.targets = append(raised.targets, version)
		}
	}
	if len(raised.edited) == 0 {
		return pick.warnings, strings.Join(reasons, "; ")
	}
	up.edited, up.versions, up.targets = raised.edited, raised.versions, raised.targets
	return append(pick.warnings, pick.kept...), ""
}
