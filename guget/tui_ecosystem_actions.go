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
			return m.setStatus(row.ref.Name+" is still loading", false)
		}
		return m.setStatus(row.ref.Name+" is up to date", false)
	}
	if !useStable && e.update == "" && scope != scopeAll {
		return m.setStatus(fmt.Sprintf("Nothing newer within %s; a updates %s to %s", e.dep.EffectiveSpec, row.ref.Name, version), false)
	}
	if m.eco.refreshing > 0 {
		// The package manager is reading the manifests guget would write.
		return m.setStatus("Not updated: wait for "+m.refreshWait()+" to finish", true)
	}
	if !m.canMutate() {
		return nil
	}
	refs := m.ecoScopeRefs(e, scope)
	up, err := planEcoUpdate(refs, func(row packageRow) (string, bool) {
		if row.loading {
			return "", true
		}
		return ecoUpdateTarget(row.eco, useStable), false
	})
	if err != nil {
		return m.refusalStatus("Not updated", err.Error())
	}
	skipped, loading, targets := up.skipped, up.loading, up.targets
	if len(up.changes) == 0 {
		if loading > 0 && skipped == 0 {
			return m.setStatus(row.ref.Name+" is still loading", false)
		}
		if skipped > 0 {
			return m.setStatus(fmt.Sprintf("%s unchanged: every declaration is already at or past its target", row.ref.Name), false)
		}
		return m.setStatus(row.ref.Name+" unchanged", false)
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
