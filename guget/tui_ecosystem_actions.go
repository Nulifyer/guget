package main

import (
	"fmt"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	ui "github.com/nulifyer/guget/internal/ui"
)

// ecoRefusal explains why a package action does not apply to an ecosystem
// row, or "" when it does and for a NuGet row. Only changes are refused for
// a read-only row; reading versions, notes, and dependencies is not.
func (m *App) ecoRefusal(row packageRow, action string) string {
	if row.eco == nil {
		return ""
	}
	switch action {
	case "Choosing a version", "Removing", "update":
		if row.eco.readOnly() {
			// The selected row needs no name; a narrow status line keeps the
			// word and the start of the cause.
			return "read-only, " + strings.TrimSuffix(row.eco.dep.Edit.Reason, ".")
		}
	}
	return ""
}

// nugetProjectRefusal explains why a project-wide NuGet action (restore,
// search, transitive tree) does not apply to a workspace without .NET
// projects, or "". The keys handle a selected project of another ecosystem
// before asking.
func (m *App) nugetProjectRefusal(action string) string {
	if len(m.ctx.ParsedProjects) == 0 && len(m.ctx.PropsProjects) == 0 {
		if !ecosystemEnabled(ecosystem.NuGet) {
			return action + " needs NuGet, which the ecosystems setting turns off"
		}
		return action + " needs a .NET project; this workspace has none"
	}
	return ""
}

// updateEcoPackage writes the row's update (u) or latest (a) version into
// the declaring manifests: the selected project's, or with scopeAll or in
// All Projects every project declaring the package in that ecosystem.
func (m *App) updateEcoPackage(row packageRow, useStable bool, scope actionScope) ui.Effect {
	e := row.eco
	if e.readOnly() {
		return m.refusalStatus("Not updated", m.ecoRefusal(row, "update"))
	}
	version := e.update
	if useStable || version == "" {
		if e.stable != "" {
			version = e.stable
		}
	}
	if version == "" && scope != scopeAll {
		if row.loading {
			return m.noticeStatus(row.ref.Name + " is still loading")
		}
		return m.noticeStatus(row.ref.Name + " is up to date")
	}
	if !useStable && e.update == "" && scope != scopeAll {
		return m.noticeStatus(fmt.Sprintf("Nothing newer %s; a updates %s to %s", e.notOfferedWhy(), row.ref.Name, version))
	}
	if m.eco.refreshing > 0 {
		// The package manager is reading the manifests guget would write.
		return m.errorStatus("Not updated: wait for " + m.refreshWait() + " to finish")
	}
	if !m.canMutate() {
		return nil
	}
	refs, pinned := m.withoutPins(m.ecoScopeRefs(e, scope), scope)
	if len(refs) == 0 && pinned > 0 {
		return m.noticeStatus(fmt.Sprintf("%s unchanged: pinned to an exact version; select its project to update it there", row.ref.Name))
	}
	up := chooseEcoUpdate(refs, func(row packageRow) (string, bool) {
		if row.loading {
			return "", true
		}
		return ecoUpdateTarget(row.eco, useStable), false
	})
	up.pinned = pinned
	skipped, loading, targets := up.skipped, up.loading, up.targets
	if len(up.edited) == 0 {
		if loading > 0 && skipped == 0 {
			return m.noticeStatus(row.ref.Name + " is still loading")
		}
		if skipped > 0 {
			return m.noticeStatus(fmt.Sprintf("%s unchanged: every declaration is already at or past its target", row.ref.Name))
		}
		return m.noticeStatus(row.ref.Name + " unchanged")
	}
	key := map[bool]string{false: "u", true: "a"}[useStable]
	if scope == scopeAll {
		key = strings.ToUpper(key)
	}
	// Each declaration got its own target; name it only when they agree.
	written := version
	if len(targets) == 1 {
		for target := range targets {
			written = target
		}
	} else if useStable {
		written = "the latest stable version"
	} else {
		written = "the newest in range"
	}
	return m.applyEcoUpdate(up, row.ref.Name, written, key)
}

// withoutPins leaves exact pins out of a bulk update, as NuGet's update
// does: from All Projects, or with U or A, a pinned declaration stays where
// it is, and the count of those left out is returned. Inside one project
// u and a move a pin, and the edit keeps it a pin.
func (m *App) withoutPins(refs []ecoRef, scope actionScope) ([]ecoRef, int) {
	if scope != scopeAll && m.selectedEco() != nil {
		return refs, 0
	}
	kept := make([]ecoRef, 0, len(refs))
	for _, ref := range refs {
		if !ref.project.project.Dependencies[ref.index].Pinned {
			kept = append(kept, ref)
		}
	}
	return kept, len(refs) - len(kept)
}
