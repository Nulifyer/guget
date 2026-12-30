package main

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/history"
	"github.com/nulifyer/guget/internal/logging"
	"github.com/nulifyer/guget/internal/model"
	"github.com/nulifyer/guget/internal/toolrun"
	ui "github.com/nulifyer/guget/internal/ui"
)

// updatePackage handles u and U: it updates the selected row. Every
// press is handled alike, so a key the user keeps pressed updates one row per
// repeat. After an update the cursor keeps its list position; when the list
// re-sorts, the next package moves under it and the next repeat updates that.
func (m *App) updatePackage(scope actionScope) ui.Effect {
	return m.pressUpdate(scope, false)
}

// pressUpdate is updatePackage for a key press; repeat is set for the
// repeats of a key held down.
func (m *App) pressUpdate(scope actionScope, repeat bool) ui.Effect {
	switch {
	case m.workspaceStale:
		return m.errorStatus(staleStatus)
	case m.packages.cursor < 0 || m.packages.cursor >= len(m.packages.rows) || m.packages.rows[m.packages.cursor].eco == nil:
		if m.actionBusy() {
			return nil
		}
		return m.noticeStatus("Select a package to update")
	case m.actionBusy() && repeat:
		// A held key updates the row under the cursor once the change
		// before it settles; its repeats meanwhile would only queue the
		// row being updated again. They mark the key as held, so the
		// cursor walks on once a lockfile command ends.
		m.heldUpdate = true
		return nil
	case m.actionBusy(), len(m.actionQueue) > 0, m.manifestConflict(m.rowManifests(m.packages.rows[m.packages.cursor], scope)) != "":
		// One package change is saved at a time, and a project a restore
		// works on keeps its changes until it ends; this one waits its
		// turn, behind any that wait for their package to load.
		return m.queueUpdate(m.packages.rows[m.packages.cursor], scope)
	case m.isUpdating(m.packages.rows[m.packages.cursor]):
		// Its update has ended but its data is still loading: updating it
		// again would only say so over the update's result.
		return nil
	}
	return m.updateEcoPackage(m.packages.rows[m.packages.cursor], scope)
}

// blockerConflict is u's refusal of an update that must wait for b's
// package: "Update B first: 1.0.0 -> >=2.0.0 (App.csproj)". For a
// project that references the one moving and stays (Blocker.Stays), it is
// "S6.csproj references it and stays at Db 1.0.0". For a package u itself
// keeps back (Blocker.Ceiling), it is "it needs B >=2.0.0, kept at 1.0.0
// (App.csproj)": updating B first with u would not help. For a package
// taking its version from the definition B uses (Blocker.Shares), it is "it
// shares its version with B, and no newer version fits both". For a package no
// source has (Blocker.Lack), it is "needs B >=2.0.0, which no source has
// (App.csproj)", or "newest is 1.0.0"; stopConflict names what needs it.
func blockerConflict(b model.Blocker) string {
	if b.Shares {
		return "it shares its version with " + b.Name + ", and no newer version fits both"
	}
	if b.Lack != "" {
		return fmt.Sprintf("needs %s %s, %s (%s)", b.Name, b.Minimum, b.Lack, filepath.Base(b.Project))
	}
	if b.Stays {
		return fmt.Sprintf("%s references it and stays at %s %s", filepath.Base(b.Project), b.Name, b.Requested)
	}
	if b.OwnPin() {
		// The package's own declaration, in this project or another that
		// resolves with it.
		return fmt.Sprintf("%s pins %s to %s", shortPath(b.Project), b.Name, b.Requested)
	}
	if b.Ceiling != "" {
		return fmt.Sprintf("it needs %s %s, kept at %s (%s)", b.Name, b.Minimum, b.Ceiling, filepath.Base(b.Project))
	}
	if b.Asks != "" {
		return fmt.Sprintf("%s allows %s only, installed %s (%s)", b.Asks, b.Limit, b.Requested, filepath.Base(b.Project))
	}
	if b.Minimum == "" && b.Limit != "" {
		return fmt.Sprintf("%s %s allows %s only (%s)", b.Name, b.Requested, b.Limit, filepath.Base(b.Project))
	}
	return fmt.Sprintf("Update %s first: %s -> %s (%s)", b.Name, b.Requested, b.Minimum, filepath.Base(b.Project))
}

// conflictIn is blockerConflict for the workspace of projects: where several
// of them have a manifest of the name it ends in, such as package.json, it
// names the project instead, "plugin ^1.0.0 allows host ^1.0.0 only in b", or
// the manifest's path in the workspace when they share that name as well.
func conflictIn(projects []*ecoProject, b model.Blocker) string {
	text := blockerConflict(b)
	file := filepath.Base(b.Project)
	if !b.Shares && b.Lack == "" {
		short := shortPath(b.Project)
		switch {
		case b.Stays:
			return projectAmong(projects, b.Project) + strings.TrimPrefix(text, file)
		case b.OwnPin() && slices.ContainsFunc(projects, func(p *ecoProject) bool {
			m := p.project.Manifest
			return m != b.Project && strings.HasSuffix(filepath.ToSlash(m), "/"+short)
		}):
			return pathAmong(projects, b.Project) + strings.TrimPrefix(text, short)
		}
	}
	head, ok := strings.CutSuffix(text, " ("+file+")")
	if !ok {
		return text
	}
	if in := projectAmong(projects, b.Project); in != file {
		return head + " in " + in
	}
	return text
}

// stopConflict is conflictIn for a line that does not name the package that
// would move, name, elsewhere.
func stopConflict(projects []*ecoProject, name string, b model.Blocker) string {
	if b.Lack != "" || b.Asks != "" {
		return name + " " + conflictIn(projects, b)
	}
	return conflictIn(projects, b)
}

// projectAmong is how a reason names the project of manifest: by the file
// alone when no other project of projects has one of that name.
func projectAmong(projects []*ecoProject, manifest string) string {
	file, name := filepath.Base(manifest), ""
	names := map[string]int{}
	files := map[string]bool{}
	for _, p := range projects {
		if filepath.Base(p.project.Manifest) != file || files[p.project.Manifest] {
			continue
		}
		files[p.project.Manifest] = true
		names[ecoProjectName(p)]++
		if p.project.Manifest == manifest {
			name = ecoProjectName(p)
		}
	}
	switch {
	case len(files) < 2 || name == "":
		return file
	case names[name] > 1:
		return pathAmong(projects, manifest)
	}
	return name
}

// pathAmong is manifest's path in the workspace of projects.
func pathAmong(projects []*ecoProject, manifest string) string {
	return relOrAbs(commonDir(append(ecoManifests(projects), manifest)), manifest)
}

// shortPath is a manifest's folder and file name, with forward slashes on every
// system, as the other paths guget prints.
func shortPath(manifest string) string {
	return filepath.ToSlash(filepath.Join(filepath.Base(filepath.Dir(manifest)), filepath.Base(manifest)))
}

// projectNameAmong is ecoProjectName, or p's path in the workspace of projects
// where another of them has that name.
func projectNameAmong(projects []*ecoProject, p *ecoProject) string {
	return nameAmong(projects, ecoProjectName(p), p.project.Manifest)
}

func nameAmong(projects []*ecoProject, name, manifest string) string {
	if slices.ContainsFunc(projects, func(p *ecoProject) bool { return p.project.Manifest != manifest && ecoProjectName(p) == name }) {
		return pathAmong(projects, manifest)
	}
	return name
}

// nugetProjects are the workspace's NuGet projects that restore, without the imported
// files that only hold versions for them.
func (m *App) nugetProjects() []*ecoProject {
	var out []*ecoProject
	for _, p := range m.eco.projects {
		if workspaceRestore(p) && canRestore(p) && !p.project.Imported {
			out = append(out, p)
		}
	}
	return out
}

// restore is r on a NuGet project (scopeSelected) and the NuGet part of R
// (scopeAll). An imported file is not restored itself; r on one restores
// every project, as R does.
func (m *App) restore(scope actionScope) ui.Effect {
	projects := m.nugetProjects()
	if scope == scopeSelected {
		if selected := m.selectedEco(); selected != nil && workspaceRestore(selected) && !selected.project.Imported {
			projects = []*ecoProject{selected}
		}
	}
	if m.ctx.Saving {
		// Keep the requested scope while the user continues navigating. Start SDK
		// restore only after the write and its local reconciliation have completed.
		m.queuedRestore = append([]*ecoProject(nil), projects...)
		m.queuedRestoreKey = m.actionKey
		return m.noticeStatus("Restore queued after saving package changes")
	}
	return m.startRestore(projects)
}

// startRestore restores projects through the adapter's restore plan, which
// adds the projects that read a file a package edit changed since the last
// restore, in the order they reference each other.
func (m *App) startRestore(projects []*ecoProject) ui.Effect {
	if len(projects) == 0 {
		return nil
	}
	restorer, ok := projects[0].adapter.(ecosystem.Restorer)
	if !ok {
		return nil
	}
	var all []ecosystem.Project
	var requested []int
	for _, p := range m.eco.projects {
		if p.adapter != projects[0].adapter {
			continue
		}
		if slices.Contains(projects, p) {
			requested = append(requested, len(all))
		}
		all = append(all, p.project)
	}
	covered := append([]string(nil), m.pendingRestoreChanges...)
	steps := restorer.Restore(ecosystem.RestoreRequest{Projects: all, Requested: requested, Changed: covered})
	m.ctx.Restoring = true
	m.restoringProjects = len(steps)
	ctx := m.lifecycle
	report := func(int, string, string) {}
	if len(steps) > 0 {
		names := make([]string, len(steps))
		for i, step := range steps {
			names[i] = step.Label
		}
		m.beginJobBatch()
		m.restoreJob, ctx, report = m.startToolJob(actionTitleFor("restore", names, "projects"), len(steps), restoreCommandText(steps[0]), steps[0].Label)
		m.restoreJob.manifests = map[string][]string{}
		for _, step := range steps {
			m.restoreJob.manifests[step.Label] = append(m.restoreJob.manifests[step.Label], step.Manifests...)
		}
		logging.Debug("Restore started: %s", strings.Join(names, ", "))
	}
	return runRestoreSteps(ctx, steps, covered, m.toolTimeout, report)
}

// restoreCommandText is a restore step's command line without the project
// path, which the footer shows as the target.
func restoreCommandText(step ecosystem.RestoreStep) string {
	if len(step.Commands) == 0 {
		return ""
	}
	var parts []string
	for _, arg := range step.Commands[0].Argv {
		if !slices.Contains(step.Manifests, arg) {
			parts = append(parts, arg)
		}
	}
	return strings.Join(parts, " ")
}

// restoreSummary is the status line for a finished restore. The planner can
// restore more projects than the user selected, so the line says how many ran
// and why, and names the project when there was only one.
func restoreSummary(msg restoreResultMsg) (string, bool) {
	if msg.stopped {
		text := "■ " + stoppedText(msg.stoppedCommand, msg.stoppedTarget, msg.stoppedAfter)
		if msg.planned > 1 {
			text += fmt.Sprintf("; %d of %d projects restored", msg.done, msg.planned)
		}
		return text, false
	}
	if msg.timedOut != "" {
		limit := toolrun.FormatDuration(msg.timeout)
		if msg.projects <= 1 {
			return "✗ Restore of " + msg.timedOut + " " + timedOutText(msg.timeout) + "; l for logs", true
		}
		return fmt.Sprintf("✗ Restore failed for %d of %d projects%s (%s timed out after %s, the tool-timeout setting); l for logs", msg.failed, msg.projects, restoreFailedNames(msg), msg.timedOut, limit), true
	}
	if msg.err != nil {
		if msg.projects <= 1 {
			return "✗ Restore failed" + restoreProjectSuffix(msg.only) + "; l for logs", true
		}
		return fmt.Sprintf("✗ Restore failed for %d of %d projects%s; l for logs", msg.failed, msg.projects, restoreFailedNames(msg)), true
	}
	if msg.projects == 0 {
		return "✓ Restore complete", false
	}
	summary := fmt.Sprintf("✓ Restored %d projects", msg.projects)
	if msg.projects == 1 {
		summary = "✓ Restored " + msg.only
	}
	var notes []string
	if msg.affected > 0 {
		notes = append(notes, fmt.Sprintf("%d affected by package edits", msg.affected))
	}
	if msg.regenerated == 1 {
		notes = append(notes, "1 lock file regenerated")
	} else if msg.regenerated > 1 {
		notes = append(notes, fmt.Sprintf("%d lock files regenerated", msg.regenerated))
	}
	if len(notes) > 0 {
		summary += " (" + strings.Join(notes, ", ") + ")"
	}
	return summary, false
}

// restoreFailedNames names up to three projects whose restore failed:
// ": Api.Tests.csproj, Worker.csproj"; more are only counted.
func restoreFailedNames(msg restoreResultMsg) string {
	var names []string
	for _, name := range msg.failedNames {
		name, _, _ = strings.Cut(name, " (timed out")
		names = append(names, name)
	}
	if len(names) == 0 || len(names) > 3 {
		return ""
	}
	return ": " + strings.Join(names, ", ")
}

// restoringStatus is the footer text while a restore of count projects runs.
func restoringStatus(count int) string {
	if count > 1 {
		return fmt.Sprintf(" restoring %d projects...", count)
	}
	return " restoring..."
}

func restoreProjectSuffix(name string) string {
	if name == "" {
		return ""
	}
	return " for " + name
}

// runRestoreSteps runs every step off the event loop and continues past
// failures, reporting the last one, each command limited to timeout (0 is
// the default limit) and report told as each restore starts. Each step is
// planned again just before it runs (RestoreStep.Recheck). Ending ctx stops
// the running restore and skips the rest.
func runRestoreSteps(ctx context.Context, steps []ecosystem.RestoreStep, covered []string, timeout time.Duration, report func(step int, command, target string)) ui.Effect {
	if ctx == nil {
		ctx = context.Background()
	}
	return func() ui.Event {
		var lastErr error
		result := restoreResultMsg{action: history.FromContext(ctx), covered: covered, planned: len(steps)}
		for _, step := range steps {
			if ctx.Err() != nil {
				result.stopped = true
				result.stoppedCommand, result.stoppedTarget = restoreCommandText(step), step.Label
				break
			}
			if step.Recheck != nil {
				step = step.Recheck()
			}
			if len(step.Commands) == 0 {
				continue
			}
			result.projects++
			result.only = step.Label
			if step.Reason != "" {
				result.affected++
				history.Infof(ctx, "restoring %s: %s", step.Label, step.Reason)
			}
			if step.Regenerates {
				result.regenerated++
				history.Infof(ctx, "restoring %s with --force-evaluate: its locked-mode lock file no longer matches the edited packages", step.Label)
			}
			command := restoreCommandText(step)
			report(result.projects, command, step.Label)
			run := toolrun.Run(ctx, toolrun.Command{Argv: step.Commands[0].Argv, Dir: step.Commands[0].Dir, Env: step.Commands[0].Env, ShownEnv: step.Commands[0].ShownEnv, Or: step.Commands[0].Or}, toolrun.Options{Label: "Restoring " + step.Label, Timeout: timeout})
			switch {
			case run.Stopped():
				result.stopped = true
				result.stoppedCommand, result.stoppedTarget, result.stoppedAfter = command, step.Label, run.Duration
			case run.Err != nil:
				lastErr = fmt.Errorf("%w\n%s", run.Err, strings.Join(run.Tail, "\n"))
				result.failed++
				result.failedManifests = append(result.failedManifests, step.Manifests...)
				var timeout *toolrun.TimeoutError
				if errors.As(run.Err, &timeout) {
					result.timedOut, result.timeout = step.Label, timeout.Limit
					result.failedNames = append(result.failedNames, step.Label+" (timed out after "+toolrun.FormatDuration(timeout.Limit)+", tool-timeout setting)")
				} else {
					result.failedNames = append(result.failedNames, step.Label)
				}
			default:
				result.done++
				result.doneManifests = append(result.doneManifests, step.Manifests...)
			}
			if result.stopped {
				break
			}
		}
		result.err = lastErr
		return result
	}
}
