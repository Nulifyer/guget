package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/logging"
	ui "github.com/nulifyer/guget/internal/ui"
)

// guget edits manifests itself but cannot resolve a lockfile without the
// package manager's resolver, so r runs the tool for the selected project
// (and R for every project). Workspace members share their root's lockfile,
// so each command runs once however many projects need it.

type lockfilesRefreshedMsg struct {
	runs, failed int
	// restores counts the runs that restore LibMan libraries rather than
	// update a lockfile.
	restores int
	only     string // the lockfile of a single run
	err      error
	// updated are the manifests whose lockfile is now up to date.
	updated []string
}

// refreshLockfiles runs the refresh commands of projects off the event loop,
// one after another, continuing past failures.
func (m *App) refreshLockfiles(projects []*ecoProject) ui.Effect {
	steps := lockfileRefreshes(projects, m.eco.pending)
	if len(steps) == 0 {
		return nil
	}
	if m.ctx.Saving {
		// The tool would read manifests guget is still writing.
		return m.setStatus("Lockfiles not updated: wait for the save to finish, then press r again", true)
	}
	m.eco.refreshing = len(steps)
	m.eco.restoring = allRestore(steps)
	ctx := m.lifecycle
	if ctx == nil {
		ctx = context.Background()
	}
	return func() ui.Event {
		result := lockfilesRefreshedMsg{}
		for _, step := range steps {
			result.runs++
			result.only = step.lockfile
			if step.restores {
				result.restores++
			}
			if err := runRefresh(ctx, step); err != nil {
				result.failed++
				result.err = err
				continue
			}
			logging.Info("%sd %s", step.verb(), step.lockfile)
			result.updated = append(result.updated, step.manifests...)
		}
		return result
	}
}

func (m *App) handleLockfilesRefreshed(msg lockfilesRefreshedMsg) ui.Effect {
	m.eco.refreshing = 0
	for _, manifest := range msg.updated {
		delete(m.eco.pending, manifest)
	}
	var effects []ui.Effect
	if msg.failed < msg.runs {
		m.requestReload(reloadRequestedMsg{reason: "lockfiles updated", selection: m.rowReloadSelection()})
	}
	effects = append(effects, m.setStatus(lockfileRefreshSummary(msg)))
	return ui.Batch(effects...)
}

func lockfileRefreshSummary(msg lockfilesRefreshedMsg) (string, bool) {
	verb, gerund := "update", "Updating"
	if msg.restores == msg.runs {
		verb, gerund = "restore", "Restoring"
	}
	switch {
	case msg.err != nil && msg.runs == 1:
		if strings.Contains(msg.err.Error(), "not installed") {
			return "✗ Could not " + verb + " " + msg.only + ": " + msg.err.Error(), true
		}
		return "✗ " + gerund + " " + msg.only + " failed; l for logs", true
	case msg.err != nil && msg.restores == 0:
		return fmt.Sprintf("✗ %d of %d lockfiles failed to update; l for logs", msg.failed, msg.runs), true
	case msg.err != nil:
		return fmt.Sprintf("✗ %d of %d lockfile updates and LibMan restores failed; l for logs", msg.failed, msg.runs), true
	case msg.runs == 1:
		return "✓ " + strings.ToUpper(verb[:1]) + verb[1:] + "d " + msg.only, false
	case msg.restores == 0:
		return fmt.Sprintf("✓ Updated %d lockfiles", msg.runs), false
	case msg.restores == msg.runs:
		return fmt.Sprintf("✓ Restored the LibMan libraries of %d projects", msg.runs), false
	}
	return fmt.Sprintf("✓ Updated %s and restored the LibMan libraries of %s", plural(msg.runs-msg.restores, "lockfile"), plural(msg.restores, "project")), false
}

// allRestore reports whether every step restores LibMan libraries rather
// than updating a lockfile.
func allRestore(steps []lockfileRefresh) bool {
	for _, step := range steps {
		if !step.restores {
			return false
		}
	}
	return len(steps) > 0
}

// refreshWait names what an edit waits for while lockfile commands run.
func (m *App) refreshWait() string {
	if m.eco.restoring {
		return "the LibMan restore"
	}
	return "the lockfile update"
}

// ecoRefreshKeys is the footer label of r/R for the selected project:
// LibMan restores library files; the others update lockfiles.
func (m *App) ecoRefreshKeys() kv {
	if eco := m.selectedEco(); eco != nil && eco.project.Ecosystem == ecosystem.LibMan {
		return kv{"r/R", "restore/all"}
	}
	return kv{"r/R", "lockfile/all"}
}

// restoreEverything is R: restore every .NET project and update every other
// ecosystem's lockfiles, each when there is something to do and it is not
// already running.
func (m *App) restoreEverything() ui.Effect {
	hasDotnet := len(m.ctx.ParsedProjects) > 0
	hasLockfiles := len(lockfileRefreshes(m.eco.projects, nil)) > 0
	if !hasDotnet && !hasLockfiles {
		return m.refusalStatus("Not restored", "this workspace has no .NET projects and no lockfiles Guget can update")
	}
	var effects []ui.Effect
	if hasDotnet && !m.ctx.Restoring {
		effects = append(effects, m.restore(scopeAll))
	}
	if hasLockfiles && m.eco.refreshing == 0 {
		effects = append(effects, m.refreshLockfiles(m.eco.projects))
	}
	return ui.Batch(effects...)
}

// refreshingStatus is the footer text while lockfile commands run; restoring
// is set when they all restore LibMan libraries.
func refreshingStatus(count int, restoring bool) string {
	switch {
	case restoring && count > 1:
		return fmt.Sprintf(" restoring %d LibMan projects...", count)
	case restoring:
		return " restoring LibMan libraries..."
	case count > 1:
		return fmt.Sprintf(" updating %d lockfiles...", count)
	}
	return " updating lockfile..."
}
