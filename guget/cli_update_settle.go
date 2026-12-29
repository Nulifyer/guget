package main

import (
	"fmt"
	"slices"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/logging"
	"github.com/nulifyer/guget/internal/model"
)

// ecoSettled is what update without PACKAGE does outside NuGet.
type ecoSettled struct {
	// packages are those it moves, each with its settled update.
	packages []*outdatedPackage
	warnings []string
	// pinned, held, and readOnly count the outdated declarations left alone
	// for that, and unanswered are the packages a source failed for.
	pinned, held, readOnly int
	unanswered             []string
	// partial is set when a source failed for a package beside a shared
	// entry (model.SettledMove.Unread).
	partial bool
}

// alsoMoving are the indirect declarations of targets whose package has an
// update for a direct one: a Go module moves in every go.mod.
func alsoMoving(targets []*ecoProject, includePinned bool) []ecoRef {
	moving := map[string]bool{}
	for _, l := range ecoListRows(targets, "", true) {
		if l.row.Direct && l.row.EditSupported && l.model != nil && (l.model.UpdateTo() != "" || l.model.PastHold != "") && (includePinned || !l.stays()) {
			moving[model.PackageKey(l.ref.Project.Ecosystem, l.row.Package)] = true
		}
	}
	var refs []ecoRef
	for _, p := range targets {
		for i, dep := range p.project.Dependencies {
			if dep.Role == ecosystem.RoleIndirect && moving[model.PackageKey(p.project.Ecosystem, dep.Name)] {
				refs = append(refs, ecoRef{p, i})
			}
		}
	}
	return refs
}

// settleEcoUpdate settles update without PACKAGE for targets, projects of the
// workspace's projects, with the function Ctrl+U uses (model.Settle). listed
// are the rows of targets. stable is set for a policy that takes versions a
// project cannot use, which are then warned of.
func settleEcoUpdate(projects, targets []*ecoProject, listed []ecoListed, all, includePinned, stable bool) ecoSettled {
	var out ecoSettled
	at := map[string]int{}
	var packages [][]ecoRef
	add := func(ref ecoRef) {
		key := model.PackageKey(ref.project.project.Ecosystem, ref.project.project.Dependencies[ref.index].Name)
		i, seen := at[key]
		if !seen {
			i = len(packages)
			at[key], packages = i, append(packages, nil)
		}
		packages[i] = append(packages[i], ref)
	}
	var also []ecoRef
	if all {
		also = alsoMoving(targets, includePinned)
	}
	for _, p := range targets {
		for i, dep := range p.project.Dependencies {
			if ref := (ecoRef{p, i}); dep.Role != ecosystem.RoleIndirect || slices.Contains(also, ref) {
				add(ref)
			}
		}
	}
	s := settleEcoPackages(projects, packages, includePinned, all)

	var movedRefs []model.Ref
	var movedTo []string
	byRef := map[ecoRef]model.SettledMove{}
	for _, moves := range s.packages {
		if len(moves) == 0 {
			continue
		}
		first := moves[0].Ref
		name, id := first.Dependency().Name, string(first.Project.Ecosystem)
		what := fmt.Sprintf("%s (%s)", name, id)
		files := map[string]bool{}
		unread := ""
		for _, move := range moves {
			byRef[s.ref(move)] = move
			if move.To != "" {
				files[move.Ref.Project.Manifest] = true
				movedRefs, movedTo = append(movedRefs, move.Ref), append(movedTo, move.To)
			}
			if move.Own == "" {
				continue
			}
			switch move.Why {
			case model.WhyReadOnly:
				out.readOnly++
			case model.WhyPinned:
				out.pinned++
			case model.WhyHeld:
				out.held++
			case model.WhyUnanswered:
				if !slices.Contains(out.unanswered, name) {
					out.unanswered = append(out.unanswered, name)
				}
				unread = move.Unread
			}
			if text := s.stopText(move, "left unchanged"); text != "" && !slices.Contains(out.warnings, what+" "+text) {
				out.warnings = append(out.warnings, what+" "+text)
			}
		}
		if unread != "" {
			out.warnings = append(out.warnings, fmt.Sprintf("%s: metadata may be incomplete: %s (%s)", id, logging.RedactCredentials(unread), name))
			out.partial = true
		}
		if len(files) == 0 {
			for _, note := range s.update(moves).capped {
				out.warnings = append(out.warnings, what+": "+note)
			}
			continue
		}
		if !all || slices.ContainsFunc(moves, func(m model.SettledMove) bool { return m.By != nil && m.To == "" }) {
			// Nothing is said of the files the update does not write.
			moves = slices.DeleteFunc(slices.Clone(moves), func(m model.SettledMove) bool { return !files[m.Ref.Project.Manifest] })
		}
		up := s.update(moves)
		for _, note := range up.capped {
			out.warnings = append(out.warnings, what+": "+note)
		}
		out.packages = append(out.packages, &outdatedPackage{ecosystem: id, name: name, up: up})
	}
	for _, move := range s.Outside {
		out.warnings = append(out.warnings, fmt.Sprintf("%s (%s) %s", move.Ref.Dependency().Name, move.Ref.Project.Ecosystem, s.stopText(move, "left unchanged")))
	}

	// A move that stops below a limit says what it passed over.
	var moving []ecoListed
	var held []*model.Blocker
	owners := map[string]*ecoProject{}
	for _, p := range targets {
		owners[string(p.project.Ecosystem)+"\x00"+p.project.Manifest] = p
	}
	limited := slices.Clone(listed)
	for i, l := range limited {
		if l.model == nil {
			continue
		}
		move := byRef[ecoRef{owners[l.row.Ecosystem+"\x00"+l.row.ProjectPath], l.ref.Dep}]
		if move.To == "" && move.By == nil {
			continue
		}
		row := *l.model
		row.Update = move.To
		limited[i].model = &row
		moving, held = append(moving, limited[i]), append(held, move.By)
	}
	out.warnings = append(out.warnings, ecoLimitNotes(limited, moving, held)...)
	if stable {
		out.warnings = append(out.warnings, unusableWarnings(movedRefs, movedTo, ecoManifests(projects))...)
	}
	return out
}
