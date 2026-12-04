package main

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/model"
	text "github.com/nulifyer/guget/internal/ui/text"

	style "github.com/nulifyer/guget/internal/ui/style"
)

// The detail panel's sections that read model.Row, shared by every
// ecosystem. renderDetail (tui_section_detail.go) builds the row and lays
// out NuGet's panel; renderEcoDetail (tui_ecosystem_detail.go) lays out the
// other ecosystems'. The NuGet-only sections there (feed metadata, the
// version list, frameworks, update requirements) move here as the adapter
// supplies their data.

// detailText styles a section's body text. w > 0 wraps it to w first, as
// the other ecosystems' panel does; NuGet's panel passes 0 and leaves it to
// the panel's final wrap. Both break lines at the same words but write
// different escape sequences, so settling on one re-records golden frames.
func detailText(body string, w int) string {
	if w > 0 {
		body = wordWrap(body, w)
	}
	return styleSubtle.Render(body)
}

// detailRow is the row the detail panel describes, as the model has it.
func (m *App) detailRow(row packageRow) model.Row {
	if row.eco != nil {
		return row.eco.Row
	}
	return m.nugetDetailRow(row)
}

// renderDetailNotes is the adapter's notes on the row's declaration, such
// as a GlobalPackageReference or PrivateAssets. A merged row of several
// declarations shows none: they would describe only the first.
func renderDetailNotes(mr model.Row, w int) string {
	if len(mr.Refs) > 1 {
		return ""
	}
	var s strings.Builder
	for _, note := range mr.Dep.Notes {
		s.WriteString(styleMuted.Render(note.Label) + "\n")
		s.WriteString(detailText(note.Text, w) + "\n\n")
	}
	return s.String()
}

// renderDetailNotOffered explains a newer version that a writes but u and
// the status icon pass over: one outside the requested range, or one the
// project's platforms cannot use (Offer.Skipped). Empty when a has nothing
// newer than u, or the spec cannot be rewritten to it.
func renderDetailNotOffered(mr model.Row, w int) string {
	stable := mr.Stable
	if stable == "" {
		return ""
	}
	project := mr.Refs[0].Project
	action := "Press a to update to it anyway."
	if !project.Adapter.Info().UpdatePastSpec {
		rewritten, ok := mr.Versioning().Rewrite(mr.Dep.EffectiveSpec, stable)
		if !ok {
			return ""
		}
		action = fmt.Sprintf("Press a to rewrite it to %s.", rewritten)
	}
	why := fmt.Sprintf("%s is outside %s.", stable, mr.Dep.EffectiveSpec)
	if mr.Offer.Skipped == stable {
		why = notUsableReason(mr, stable)
	}
	return stylePurple.Render("Newer version not offered") + "\n" +
		detailText(why+" "+action, w) + "\n\n"
}

// notUsableReason says that the platforms the row's projects declare
// cannot use version.
func notUsableReason(mr model.Row, version string) string {
	if mr.Ecosystem == ecosystem.NuGet {
		// The row's projects' target frameworks decide it, for each
		// project the row covers.
		return version + " is not usable by every target framework of the affected projects."
	}
	// Platforms is a rust-version or requires-python; Go's go line is not
	// listed there.
	platforms := mr.Refs[0].Project.Platforms
	if len(platforms) > 0 {
		return fmt.Sprintf("%s does not run on what this project declares (%s).", version, strings.Join(platforms, ", "))
	}
	return fmt.Sprintf("%s does not run on what this project declares.", version)
}

// renderDetailAvailable lists the versions u and a would write, with how
// far each moves the row: " · minor".
func renderDetailAvailable(mr model.Row) string {
	o := mr.Offer
	if o.Candidate == "" && o.Latest == "" {
		return ""
	}
	project := mr.Refs[0].Project
	dep := mr.Dep
	var s strings.Builder
	s.WriteString(styleMuted.Render("Available") + "\n")
	// The policy's choice is "in range" only when the spec limits it.
	inRange := project.Policy != UpdateTargetStable && !project.Adapter.Info().UpdatePastSpec &&
		!dep.Pinned && dep.Role != ecosystem.RoleVendored
	showCandidate := o.Candidate != "" && (o.Candidate != o.Latest || inRange)
	if showCandidate {
		what := "newest in range"
		if !inRange {
			what = "newest usable"
		}
		s.WriteString(styleText.Render(o.Candidate) + styleSubtle.Render("  "+what+changeLabel(o.Update, o.UpdateChange)) + "\n")
	}
	if o.Latest != "" && (!showCandidate || o.Latest != o.Candidate) {
		s.WriteString(styleText.Render(o.Latest) + styleSubtle.Render("  latest stable"+changeLabel(o.LatestUpdate, o.LatestChange)) + "\n")
	}
	s.WriteString("\n")
	return s.String()
}

// changeLabel names how far an update moves the row, after the version it
// describes: " · minor". Empty when update is not an update or its size is
// unknown.
func changeLabel(update string, change ecosystem.Change) string {
	if update == "" || change == ecosystem.ChangeUnknown {
		return ""
	}
	return " · " + change.String()
}

// renderDeclarations lists each declaration a merged row stands
// for, one line per project: the name, what it requests, what its lockfile
// installs when that differs, tags, and in parentheses the file that
// defines the version when it is not the project's own. names[i] names
// mr.Refs[i]'s project; tags, when not nil, adds styled tags for a
// reference.
func (m *App) renderDeclarations(mr model.Row, names []string, tags func(model.Ref) string) string {
	var s strings.Builder
	s.WriteString(styleMuted.Render("Project versions") + "\n")
	for i, ref := range mr.Refs {
		dep := ref.Dependency()
		versions := styleText.Render(dep.Spec)
		if installed := declarationInstalled(ref.Project.Project, dep); installed != "" {
			versions += styleMuted.Render(" installed ") + styleText.Render(installed)
		}
		if dep.Pinned {
			versions += styleYellow.Render(" pinned")
		}
		if dep.Kind == "GlobalPackageReference" {
			versions += styleMuted.Render(" global")
		}
		if tags != nil {
			versions += tags(ref)
		}
		if owner := dep.VersionOwner; owner != "" && owner != ref.Project.Manifest {
			label := filepath.Base(owner)
			if label == filepath.Base(ref.Project.Manifest) {
				// A workspace root's manifest has the member's file name.
				label = m.relativePath(owner)
			}
			versions += " " + styleCyan.Render("("+label+")")
		}
		name := names[i]
		panelW := m.detail.vp.Width()
		nameWidth := min(20, panelW-style.Width(versions)-3)
		line := ""
		if nameWidth >= 8 {
			line = "  " + styleSubtle.Render(padRight(truncate(name, nameWidth), nameWidth)) + " " + versions
		} else {
			// Too narrow for one row: the project name on its own row and
			// the version under it, both kept inside the panel so the
			// final wrap cannot push a remainder to column 0.
			line = styleSubtle.Render(truncate(name, max(1, panelW)))
			for _, piece := range text.Wrap(versions, max(1, panelW-2)) {
				line += "\n  " + piece
			}
		}
		s.WriteString(line + "\n")
	}
	s.WriteString("\n")
	return s.String()
}

// declarationInstalled is the version project's lockfile installs for dep
// when it is known and differs from the request as written.
func declarationInstalled(project ecosystem.Project, dep ecosystem.Dependency) string {
	if project.Lockfile == "" || dep.Resolved == "" || dep.Resolved == dep.Spec {
		return ""
	}
	return dep.Resolved
}
