package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/edit"
	ui "github.com/nulifyer/guget/internal/ui"
)

// ecoRefusal explains why a NuGet-only package action does not apply to an
// ecosystem row, or "" for a NuGet row.
func (m *App) ecoRefusal(row packageRow, action string) string {
	if row.eco == nil {
		return ""
	}
	if row.eco.readOnly() {
		// The selected row needs no name; a narrow status line keeps the
		// word and the start of the cause.
		return "read-only, " + strings.TrimSuffix(row.eco.dep.Edit.Reason, ".")
	}
	eco := m.ecosystemName(row.eco.project().project.Ecosystem)
	switch action {
	case "Choosing a version":
		return "the version list is NuGet's; for " + eco + " packages, u updates in range and a to the latest stable version"
	case "Release notes":
		return "release notes come from NuGet and GitHub releases of NuGet packages, not " + eco
	case "The dependency tree":
		return "the dependency tree reads NuGet's restore output, which " + eco + " projects do not have"
	case "Removing":
		return "Guget removes NuGet references only; remove " + row.ref.Name + " in its manifest"
	}
	return action + " works on NuGet packages only, not " + eco
}

// nugetProjectRefusal explains why a project-wide NuGet action (restore,
// search, transitive tree) does not apply to the selection, or "".
func (m *App) nugetProjectRefusal(action string) string {
	if eco := m.selectedEco(); eco != nil {
		name := m.ecosystemName(eco.project.Ecosystem)
		article := "a "
		if name == "npm" {
			article = "an " // "an en-pee-em project"
		}
		return ecoProjectName(eco) + " is " + article + name + " project; " + strings.ToLower(action[:1]) + action[1:] + " works on .NET projects"
	}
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
		return m.setStatus("Not updated: wait for the lockfile update to finish", true)
	}
	if !m.canMutate() {
		return nil
	}
	refs := e.refs
	if scope == scopeAll {
		refs = nil
		eco := e.project().project.Ecosystem
		for _, p := range m.eco.projects {
			if p.project.Ecosystem != eco {
				continue
			}
			for i, dep := range p.project.Dependencies {
				if dep.Name == e.dep.Name && dep.Kind == e.dep.Kind && dep.Edit.Supported {
					refs = append(refs, ecoRef{p, i})
				}
			}
		}
	}
	up, err := planEcoUpdate(refs, func(row packageRow) (string, bool) {
		if row.loading {
			return "", true
		}
		return ecoUpdateTarget(row.eco, useStable), false
	})
	if err != nil {
		return m.refusalStatus("Not updated", err.Error())
	}
	skipped, loading, again, targets := up.skipped, up.loading, up.again, up.targets
	if len(up.changes) == 0 {
		if loading > 0 && skipped == 0 {
			return m.setStatus(row.ref.Name+" is still loading", false)
		}
		if skipped > 0 {
			return m.setStatus(fmt.Sprintf("%s unchanged: every declaration is already at or past its target", row.ref.Name), false)
		}
		return m.setStatus(row.ref.Name+" unchanged", false)
	}
	plan, err := edit.NewPlan(up.changes...)
	if err != nil {
		return m.refusalStatus("Not updated", err.Error())
	}
	// Remember the edits for the next lockfile update. A write that fails
	// leaves an extra name here, which only widens that update.
	if m.eco.pending == nil {
		m.eco.pending = pendingChanges{}
	}
	touched := touchedByUpdate(up.edited, m.eco.projects, m.eco.pending.add)
	m.ctx.Saving = true
	m.savingSince = m.timeNow()
	ctx := m.lifecycle
	if ctx == nil {
		ctx = context.Background()
	}
	name, selection := row.ref.Name, m.rowReloadSelection()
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
	// guget changed the manifest only; say how to bring the lockfile along.
	hint := ""
	if steps := lockfileRefreshes(touched, nil); len(steps) == 1 {
		hint = "; r updates " + steps[0].lockfile
	} else if len(steps) > 1 {
		hint = "; R updates the lockfiles"
	}
	return func() ui.Event {
		result, err := plan.ApplyContextBuffered(ctx)
		if len(result.Unrecovered) > 0 {
			err = fmt.Errorf("%w; inspect unrecovered files before retrying: %s", err, strings.Join(result.Unrecovered, ", "))
		}
		summary := mutationSummary("update", name, written, len(result.Changed), 0)
		if err == nil && len(result.Changed) > 0 {
			if skipped > 0 {
				summary += fmt.Sprintf("; %d already newer", skipped)
			}
			if loading > 0 {
				summary += fmt.Sprintf("; %d still loading", loading)
			}
			if again > 0 {
				summary += fmt.Sprintf("; press %s again for %d more in the same file", key, again)
			}
			summary += hint
		}
		return writeResultMsg{
			err:       err,
			summary:   summary,
			written:   len(result.Changed),
			reload:    len(result.Changed) > 0,
			selection: selection,
		}
	}
}
