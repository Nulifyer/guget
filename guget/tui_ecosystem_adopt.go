package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/logging"
	ui "github.com/nulifyer/guget/internal/ui"
)

// u on a row guget reads but cannot change, which the adapter can bring
// under the project's manifest (ecosystem.Adopter): a LibMan library copied
// into wwwroot/lib, or a libman.json entry with no version. u checks the
// files against the registries, which sends them the package's name, and
// then asks, Cancel focused, before it writes. It works one row at a time:
// U, Ctrl+U, and Ctrl+A never adopt. v adopts at the version it picks.

// adoptPlannedMsg carries a planned adoption, or why it was refused.
type adoptPlannedMsg struct {
	name     string
	ref      ecoRef
	adoption ecosystem.Adoption
	err      error
}

// adoptTarget is the declaration of row its adapter can adopt, with the
// adapter and its offer; n counts the row's declarations it can adopt.
func adoptTarget(row packageRow) (ref ecoRef, adopter ecosystem.Adopter, offer ecosystem.AdoptOffer, n int) {
	if row.eco == nil || !row.eco.readOnly() {
		return ecoRef{}, nil, ecosystem.AdoptOffer{}, 0
	}
	for _, r := range row.eco.refs {
		a, ok := r.project.adapter.(ecosystem.Adopter)
		if !ok {
			continue
		}
		if o, ok := a.AdoptOffer(r.project.project, r.index); ok {
			if n == 0 {
				ref, adopter, offer = r, a, o
			}
			n++
		}
	}
	return ref, adopter, offer, n
}

// adoptOffer is what u would do on row, for the detail panel: "" when it
// adopts nothing.
func adoptOffer(row packageRow) string {
	_, _, offer, n := adoptTarget(row)
	if n != 1 {
		return ""
	}
	return offer.Detail
}

// adoptEco starts adopting row at version, or at the version its files
// show: ok is false when the row has nothing to adopt, and u goes on to
// refuse it as read-only.
func (m *App) adoptEco(row packageRow, version string) (effect ui.Effect, ok bool) {
	ref, adopter, offer, n := adoptTarget(row)
	switch {
	case n == 0:
		return nil, false
	case n > 1:
		return m.refusalStatus("Not added", fmt.Sprintf("%s is a copy in %d projects; select one project to add it to its manifest", row.name, n)), true
	}
	if version == "" {
		version = offer.Version
	}
	switch {
	case version == "":
		return m.noticeStatus(row.name + ": no file shows its version; v chooses one"), true
	case m.adopting != "":
		return m.noticeStatus("Still checking " + m.adopting + "; one library at a time"), true
	}
	if reason := m.manifestConflict([]string{ref.project.project.Manifest}); reason != "" {
		return m.errorStatus("Not added: " + reason + "; press u again when it ends"), true
	}
	if !m.canMutate() {
		return m.noticeStatus("Wait for the save or workspace reload to finish"), true
	}
	m.adopting = row.name
	m.noticeStatus(fmt.Sprintf("Checking %s %s against its registries…", row.name, version))
	ctx := m.ecoContext()
	project, index, name := ref.project.project, ref.index, row.name
	return func() ui.Event {
		adoption, err := adopter.Adopt(ctx, project, index, version)
		return adoptPlannedMsg{name: name, ref: ref, adoption: adoption, err: err}
	}, true
}

// handleAdoptPlanned asks before writing a planned adoption, or says why
// it was refused.
func (m *App) handleAdoptPlanned(msg adoptPlannedMsg) ui.Effect {
	m.adopting = ""
	if msg.err != nil {
		if m.ecoContext().Err() != nil {
			return nil
		}
		return m.refusalStatus("Not added", strings.TrimSuffix(logging.RedactCredentials(msg.err.Error()), "."))
	}
	if m.anyOverlayActive() {
		return m.noticeStatus(msg.name + " checked; press u again to add it")
	}
	adoption, ref := msg.adoption, msg.ref
	m.confirmUpdate = newConfirmUpdate(m, msg.name, adoption.Version, nil, func() ui.Effect {
		return m.applyAdoption(adoption, ref)
	})
	m.confirmUpdate.title, m.confirmUpdate.question, m.confirmUpdate.button = "Add to manifest?", adoption.Question, "Add"
	m.confirmUpdate.key = "u"
	m.ctx.StatusLine = ""
	return nil
}

// applyAdoption writes an adoption the user confirmed.
func (m *App) applyAdoption(adoption ecosystem.Adoption, ref ecoRef) ui.Effect {
	if !m.canMutate() {
		return m.noticeStatus("Wait for the save or workspace reload to finish")
	}
	m.editKey, m.editTitle = "u", "add "+adoption.Name+" to the manifest"
	start := fmt.Sprintf("Adding %s %s to %s's manifest from %s", adoption.Name, adoption.Version, ecoProjectName(ref.project), adoption.Source)
	return m.writeEcoChanges("Not added", start, adoption.Name, func(context.Context) ecoWrite {
		return ecoWrite{changes: adoption.Changes, touched: []*ecoProject{ref.project}, eco: ref.project.project.Ecosystem, selects: adoption.Name,
			summary: func(changed int) string {
				if changed == 0 {
					return adoption.Name + " unchanged"
				}
				summary := "✓ " + adoption.Done
				for _, note := range adoption.Notes {
					summary += "; " + note
				}
				return summary
			}}
	})
}
