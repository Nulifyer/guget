package main

import (
	"context"
	"fmt"
	"slices"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/logging"
	"github.com/nulifyer/guget/internal/model"
)

// ecoSettled is what update without PACKAGE does.
type ecoSettled struct {
	// packages are those it moves, each with its settled update.
	packages []*outdatedPackage
	warnings []string
	// notes are the linkedNotes of the packages.
	notes []string
	// pinned and held count the outdated declarations left alone for that, and
	// unanswered are the packages a source failed for.
	pinned, held int
	unanswered   []string
	// bound counts the declarations --include-pinned leaves inside their
	// range (model.SettledMove.Bound), those of boundIn.
	bound   int
	boundIn []string
	// skipped counts the declarations left alone: the outdated ones, and those
	// of the packages it moves that have nothing newer.
	skipped int
	// partial is set when a source failed for a package beside a shared
	// entry (model.SettledMove.Unread).
	partial bool
}

// settleOutdated settles update without PACKAGE for targets, some of the
// workspace's projects. It covers the rows the TUI's package list has
// (packageListRows): of All Projects, of the one target as if it were selected,
// or of several as All Projects has them. model.Settle settles them, as it does
// for Ctrl+U. What the versions need in turn, through packages nothing
// declares, is read on the way (readNeeded): unread are those no source
// supplied.
func settleOutdated(ctx context.Context, projects, targets []*ecoProject, all, includePinned bool, policy UpdateTarget) (s bulkSettlement, unread []ecosystem.ReadFailure) {
	var rows []packageRow
	rowsBy := packageListRows(projects, targets, all || len(targets) > 1, "")
	for _, id := range ecosystemOrder {
		rows = append(rows, rowsBy[id]...)
	}
	_, packages := updatePackages(rows)
	unread = readNeeded(ctx, policy.AlwaysPrerelease(), func() ecoUpdate {
		s = settleEcoPackages(projects, packages, includePinned, all)
		return s.toRead()
	})
	return s, unread
}

// settleEcoUpdate is what s, the settlement of targets (settleOutdated), moves
// and says. listed are the CLI's rows of targets. stable is set for a policy
// that takes versions a project cannot use, which are then warned of.
func settleEcoUpdate(s bulkSettlement, projects, targets []*ecoProject, listed []ecoListed, all, stable bool) ecoSettled {
	var out ecoSettled
	// A selected project has a row for each declaration; a package is written
	// and reported once.
	at := map[string]int{}
	var settled [][]model.SettledMove
	for _, moves := range s.packages {
		for _, move := range moves {
			key := model.PackageKey(move.Ref.Project.Ecosystem, move.Ref.Dependency().Name)
			i, seen := at[key]
			if !seen {
				i = len(settled)
				at[key], settled = i, append(settled, nil)
			}
			settled[i] = append(settled[i], move)
		}
	}

	out.pinned, out.held, _ = s.heldBack()
	out.skipped = s.outdatedLeft()
	var movedRefs []model.Ref
	var movedTo []string
	byRef := map[ecoRef]model.SettledMove{}
	for _, moves := range settled {
		first := moves[0].Ref
		name, id := first.Dependency().Name, string(first.Project.Ecosystem)
		what := fmt.Sprintf("%s (%s)", name, id)
		files := map[string]bool{}
		unread := ""
		var stops []model.SettledMove
		for _, move := range moves {
			byRef[s.ref(move)] = move
			if move.To != "" {
				files[move.Ref.Project.Manifest] = true
				movedRefs, movedTo = append(movedRefs, move.Ref), append(movedTo, move.To)
			}
			if move.Own == "" {
				continue
			}
			if move.Bound {
				if out.bound++; !slices.Contains(out.boundIn, name) {
					out.boundIn = append(out.boundIn, name)
				}
			}
			if move.Why == model.WhyUnanswered {
				if !slices.Contains(out.unanswered, name) {
					out.unanswered = append(out.unanswered, name)
				}
				unread = move.Unread
			}
			if move.Unread == "" {
				stops = append(stops, move)
			}
		}
		for _, stop := range s.stopReasons(stops, "left unchanged") {
			out.warnings = append(out.warnings, what+" "+stop.text)
		}
		if unread != "" {
			out.warnings = append(out.warnings, fmt.Sprintf("%s: metadata may be incomplete: %s (%s)", id, logging.RedactCredentials(unread), name))
			out.partial = true
		}
		if len(files) == 0 {
			out.notes = append(out.notes, linkedNotes(name, nil, s.update(moves).capped)...)
			continue
		}
		if !all || slices.ContainsFunc(moves, func(m model.SettledMove) bool { return m.By != nil && m.To == "" }) {
			// Nothing is said of the files the update does not write.
			moves = slices.DeleteFunc(slices.Clone(moves), func(m model.SettledMove) bool { return !files[m.Ref.Project.Manifest] })
		}
		up := s.update(moves)
		out.notes = append(out.notes, linkedNotes(name, s.shared(moves), up.capped)...)
		out.packages = append(out.packages, &outdatedPackage{ecosystem: id, name: name, up: up})
		out.skipped += nothingNewer(moves)
	}
	for _, moves := range s.outside() {
		for _, stop := range s.stopReasons(moves, "left unchanged") {
			out.warnings = append(out.warnings, fmt.Sprintf("%s (%s) %s", stop.move.Ref.Dependency().Name, stop.move.Ref.Project.Ecosystem, stop.text))
		}
	}

	out.warnings = append(out.warnings, s.passedNotes()...)
	if !all {
		out.warnings = append(out.warnings, behindBulkWarnings(projects, out.packages)...)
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
		move, ok := byRef[ecoRef{owners[l.row.Ecosystem+"\x00"+l.row.ProjectPath], l.ref.Dep}]
		if !ok {
			continue
		}
		row := *l.model
		row.Limits, row.Offer.Capped = move.Limits, move.Over
		limited[i].model = &row
		if move.To == "" && move.By == nil {
			continue
		}
		row.Update = move.To
		moving, held = append(moving, limited[i]), append(held, move.By)
	}
	out.warnings = append(out.warnings, ecoLimitNotes(projects, limited, moving, held)...)
	if stable {
		out.warnings = append(out.warnings, unusableWarnings(movedRefs, movedTo, ecoManifests(projects))...)
	}
	return out
}

// shared are the versions of moves, those of one package, that projects linked
// by project references share where their own would differ.
func (s bulkSettlement) shared(moves []model.SettledMove) []string {
	var versions []string
	for _, move := range moves {
		if move.Why == model.WhyNothing && move.To != "" && move.To != move.Own && slices.Contains(s.Linked, move.To) && !slices.Contains(versions, move.To) {
			versions = append(versions, move.To)
		}
	}
	return versions
}

// behindBulkWarnings warn of the projects an update of some projects leaves
// lower than one they are linked to (behindNote): a warning for the package, or
// one for all of packages when several do: "S6.csproj is linked and stays lower
// for Db and Log; update --all updates it too".
func behindBulkWarnings(projects []*ecoProject, packages []*outdatedPackage) []string {
	var names, left, warnings []string
	for _, p := range packages {
		same := func(id ecosystem.ID, dep ecosystem.Dependency) bool {
			return string(id) == p.ecosystem && samePackage(id, dep.Name, p.name)
		}
		who, ats := leftBehind(projects, p.name, declarationsOf(projects, same), p.up.edited, p.up.edited, p.up.versions, false)
		if len(who) == 0 {
			continue
		}
		left = append(left, p.name)
		warnings = append(warnings, p.name+": "+behindText(who, ats, "lower", "update "+p.name+" --all updates"))
		for _, name := range who {
			if !slices.Contains(names, name) {
				names = append(names, name)
			}
		}
	}
	if len(left) < 2 {
		return warnings
	}
	what := left[0] + " and " + left[1]
	if len(left) > 2 {
		what = plural(len(left), "package")
	}
	who, them := linkedStay(names)
	return []string{who + " lower for " + what + "; update --all updates " + them + " too"}
}

// stopsAt is "stops at 1.1.0 in pom.xml, not 1.3.0: it shares its version with
// a".
func stopsAt(to, project, own, with string) string {
	return fmt.Sprintf("stops at %s in %s, not %s: it shares its version with %s", to, project, own, with)
}
