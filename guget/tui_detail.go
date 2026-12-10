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
// ecosystem; renderEcoDetail (tui_ecosystem_detail.go) lays them out.

// detailText styles a section's body text, wrapped to w.
func detailText(body string, w int) string {
	return styleSubtle.Render(wordWrap(body, w))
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
// the status icon pass over: one the project's platforms cannot use
// (Offer.Skipped), or, for Go, whose updates stay on the module's major,
// one outside the requested version's major. It also explains a newer
// version that neither u nor a writes because the adapter withholds it
// with a reason (Row.Withheld), such as another build flavour. Empty when
// there is neither, or a's version cannot be written into the spec.
func renderDetailNotOffered(mr model.Row, w int) string {
	var paragraphs []string
	title := "Newer version not offered"
	if held := heldParagraph(mr); held != "" {
		// The newer version is offered, after a question.
		title = "Pinned range"
		paragraphs = append(paragraphs, held)
	} else if stable := mr.Stable; stable != "" {
		project := mr.Refs[0].Project
		action := "Press a to update to it anyway."
		rewritable := true
		if !project.Adapter.Info().UpdatePastSpec {
			rewritten, ok := mr.Versioning().Rewrite(mr.Dep.EffectiveSpec, stable)
			rewritable = ok
			action = fmt.Sprintf("Press a to rewrite it to %s.", rewritten)
		}
		why := fmt.Sprintf("%s is outside %s.", stable, mr.Dep.EffectiveSpec)
		if len(mr.Limits) > 0 {
			// The Update limit section above says why.
			why = fmt.Sprintf("%s is past the update limit above.", stable)
		}
		if mr.Offer.Skipped == stable {
			why = notUsableReason(mr, stable)
			if mr.StableReason != "" {
				why = mr.StableReason
			}
		}
		if mr.StableUnusable() {
			// a would write it all the same; point to what works.
			users := "this project"
			if len(mr.Refs) > 1 {
				users = "these projects"
			}
			action = "v shows the versions " + users + " can use."
		}
		if rewritable {
			paragraphs = append(paragraphs, why+" "+action)
		}
	}
	if mr.Withheld != "" {
		paragraphs = append(paragraphs, mr.WithheldReason+" Press v to pick it anyway.")
	}
	if len(paragraphs) == 0 {
		return ""
	}
	return stylePurple.Render(title) + "\n" +
		detailText(strings.Join(paragraphs, " "), w) + "\n\n"
}

// heldParagraph explains a newer version past the row's hold
// (Dependency.Held), which u stays inside: what goes past it, and that the
// key asks first; or, for a range with no form to keep, that only an edit
// by hand widens it. Empty when the row has no hold or nothing past it.
func heldParagraph(mr model.Row) string {
	dep := mr.Dep
	if !dep.Held || dep.Pinned || len(mr.Refs) != 1 {
		return ""
	}
	past := mr.PastHold
	if past == "" {
		past = mr.Stable
	}
	crosses, spec := model.HoldCrossing(dep, mr.Versioning(), past)
	if !crosses {
		return ""
	}
	pinned := fmt.Sprintf("%s is pinned at %s", mr.Name, dep.EffectiveSpec)
	if spec == "" {
		return fmt.Sprintf("%s; %s is past it. Edit %s by hand to go past it.", pinned, past, filepath.Base(dep.VersionOwner))
	}
	keys := "a"
	switch {
	case mr.PastHold != "" && mr.PastHold == mr.Stable:
		keys = "u or a"
	case mr.PastHold != "":
		keys = "u"
	}
	text := fmt.Sprintf("%s, and u stays inside it. %s is past it: press %s to update to it; Guget asks first.", pinned, past, keys)
	if mr.Update == "" {
		text = fmt.Sprintf("%s, and nothing newer is inside it. %s is past it: press %s to update to it; Guget asks first.", pinned, past, keys)
	}
	if mr.PastHold != "" && mr.Stable != "" && mr.Stable != mr.PastHold {
		text += fmt.Sprintf(" a writes %s.", mr.Stable)
	}
	return text
}

// notUsableReason says that the platforms the row's projects declare
// cannot use version.
func notUsableReason(mr model.Row, version string) string {
	if mr.Ecosystem == ecosystem.NuGet {
		// The row's projects' target frameworks decide it, for each
		// project the row covers.
		return version + " is not usable by every target framework of the affected projects."
	}
	// The platform the JSON's platform field names: engines.node,
	// requires-python, rust-version, or the go line.
	if platform := model.PlatformLabel(mr.Refs[0].Project.Project); platform != "" {
		return fmt.Sprintf("%s does not run on what this project declares (%s).", version, platform)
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
	// The policy's choice is limited by the spec only for Go, whose
	// updates stay on the module's major.
	inRange := project.Policy != UpdateTargetStable && !project.Adapter.Info().UpdatePastSpec &&
		!dep.Pinned && dep.Role != ecosystem.RoleVendored
	candidate, update, change := o.Candidate, o.Update, o.UpdateChange
	what := "newest in major"
	if dep.Held && !dep.Pinned && project.Policy != UpdateTargetStable {
		// u stays inside a pinned range.
		what, inRange = "newest inside "+dep.EffectiveSpec, true
	} else if !inRange {
		what = "newest usable"
	}
	if mr.RefUpdates != nil {
		// Each project gets its own target; Project versions lists them.
		candidate, update, change = mr.Update, mr.Update, mr.UpdateChange
		what, inRange = "newest usable, per project", true
	}
	showCandidate := candidate != "" && (candidate != o.Latest || inRange)
	if showCandidate {
		s.WriteString(styleText.Render(candidate) + styleSubtle.Render("  "+what+changeLabel(update, change)) + "\n")
	}
	if o.Latest != "" && (!showCandidate || o.Latest != candidate) {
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
		if mr.RefUpdates != nil && mr.RefUpdates[i] != "" {
			// u gives each project its own newest usable version.
			versions += styleMuted.Render(" → ") + styleYellow.Render(mr.RefUpdates[i])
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
