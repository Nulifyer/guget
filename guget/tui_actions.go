package main

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nulifyer/guget/internal/logging"
	"github.com/nulifyer/guget/internal/set"
	"github.com/nulifyer/guget/internal/toolrun"
	ui "github.com/nulifyer/guget/internal/ui"
)

// updatePackage handles u, U, a, and A: it updates the selected row. Every
// press is handled alike, so a key the user keeps pressed updates one row per
// repeat. After an update the cursor keeps its list position; when the list
// re-sorts, the next package moves under it and the next repeat updates that.
func (m *App) updatePackage(useStable bool, scope actionScope) ui.Effect {
	switch {
	case m.ctx.Saving || m.ctx.Reloading:
		// One package change runs at a time. The press does nothing and the
		// status row keeps its text: the footer shows "saving..." or
		// "reloading..." in its place, and a message set here would replace
		// the result of the update before, on every key repeat.
		return nil
	case m.workspaceStale:
		return m.errorStatus("Workspace is out of date; fix files and Ctrl+R before updating")
	case m.packages.cursor < 0 || m.packages.cursor >= len(m.packages.rows):
		return m.noticeStatus("Select a package to update")
	}
	if row := m.packages.rows[m.packages.cursor]; row.eco != nil {
		return m.updateEcoPackage(row, useStable, scope)
	}
	plan := m.planQuickUpdate(m.packages.rows[m.packages.cursor], useStable, scope)
	if plan.version == "" {
		return m.setStatus(plan.refusal, plan.isErr)
	}
	return m.applyOrConfirmUpdateWithSelection(plan.name, plan.version, plan.project, m.rowReloadSelection())
}

// quickUpdatePlan is what u, U, a, or A would do to one row. It is decided
// from loaded state alone; the write still runs every mutation check.
type quickUpdatePlan struct {
	name    string
	version string // the version to write; empty when the row is refused
	project *ParsedProject
	refusal string // status text for a refused row
	isErr   bool
}

// planQuickUpdate decides the quick update for row without changing any
// state.
func (m *App) planQuickUpdate(row packageRow, useStable bool, scope actionScope) quickUpdatePlan {
	plan := quickUpdatePlan{name: row.ref.Name}
	refuse := func(text string, isErr bool) quickUpdatePlan {
		plan.refusal, plan.isErr = text, isErr
		return plan
	}
	if row.loading {
		return refuse("Loading metadata for "+row.ref.Name+"; press u again when ready", false)
	}
	if errors.Is(row.err, errNoCommonVersion) {
		// A retry cannot help: the projects' configurations disagree.
		return refuse("Cannot update "+row.ref.Name+": its projects' NuGet sources share no version", true)
	}
	if row.err != nil {
		return refuse("Cannot update "+row.ref.Name+": "+row.err.Error()+"; Ctrl+R to retry", true)
	}
	var project *ParsedProject
	if scope == scopeSelected {
		project = m.selectedProject()
	}
	// u and U aim for the update-target policy; a and A for the stable
	// policy, which is what dotnet package update chooses. Bulk updates skip
	// pins, so a pin does not hold the other references back.
	policy := m.updateTarget
	if useStable {
		policy = UpdateTargetStable
	}
	var refs, pins []PackageReference
	for _, ref := range m.scopeReferences(row.ref.Name, scope) {
		if project == nil && ref.Locked {
			pins = append(pins, ref)
			continue
		}
		refs = append(refs, ref)
	}
	assessment := assessPackage(row.info, refs, m.packageTargets(row.ref.Name, scope), policy)
	target := assessment.Candidate
	if target == nil {
		// Name what the policy in effect looked for, not the default's.
		kind := "compatible stable"
		switch policy {
		case UpdateTargetStable:
			kind = "stable"
		case UpdateTargetCompatible:
			kind = "compatible"
		}
		return refuse("No "+kind+" version for "+row.ref.Name+"; v to choose a version", true)
	}
	// From All Projects no update key changes a pin. A row that only pins
	// keep behind the target says what does change a pin.
	pinsBehind := 0
	for _, pin := range pins {
		if target.SemVer.IsNewerThan(pin.Version) {
			pinsBehind++
		}
	}
	onlyPinsBehind := fmt.Sprintf("%s: %d pinned skipped; select a project to update a pin", row.ref.Name, pinsBehind)
	if assessment.Target == nil {
		for _, installed := range assessment.Installed {
			if installed.IsNewerThan(target.SemVer) {
				return refuse(row.ref.Name+" "+installed.String()+" is newer than "+target.SemVer.String()+"; v to choose a version", false)
			}
		}
		if pinsBehind > 0 {
			return refuse(onlyPinsBehind, false)
		}
		return refuse(row.ref.Name+" is already at "+target.SemVer.String(), false)
	}
	version := target.SemVer.String()
	projects := m.ctx.ParsedProjects
	if project != nil {
		projects = []*ParsedProject{project}
	}
	needsUpdate := false
	for _, p := range projects {
		for ref := range p.Packages {
			requested := ref.Requested
			if requested == "" {
				requested = ref.Version.String()
			}
			if !strings.EqualFold(ref.Name, row.ref.Name) {
				continue
			}
			if project == nil && ref.Locked {
				continue
			}
			if !requestNamesVersion(requested, target.SemVer) {
				needsUpdate = true
			}
		}
	}
	if !needsUpdate {
		if pinsBehind > 0 {
			return refuse(onlyPinsBehind, false)
		}
		return refuse(row.ref.Name+" is already at "+version, false)
	}
	if !useStable {
		if requirements := m.quickUpdateDependencyRequirements(row.ref.Name, target, scope); len(requirements) > 0 {
			return refuse(updateDependencyConflict(requirements[0]), true)
		}
	}
	plan.version, plan.project = version, project
	return plan
}

// scopeReferences returns the references to packageID that an action in
// scope changes: the selected project's, or every project's.
func (m *App) scopeReferences(packageID string, scope actionScope) []PackageReference {
	projects := m.ctx.ParsedProjects
	if scope == scopeSelected && m.selectedProject() != nil {
		projects = []*ParsedProject{m.selectedProject()}
	}
	var refs []PackageReference
	for _, project := range projects {
		for ref := range project.Packages {
			if strings.EqualFold(ref.Name, packageID) {
				refs = append(refs, ref)
			}
		}
	}
	return refs
}

// packageTargets includes all consumers of each version owner the action can change.
// A central version selected in one project may also affect other target frameworks.
func (m *App) packageTargets(packageID string, scope actionScope) set.Set[TargetFramework] {
	selected := m.ctx.ParsedProjects
	if scope == scopeSelected && m.selectedProject() != nil {
		selected = []*ParsedProject{m.selectedProject()}
	}
	var references []*ParsedProject
	for _, project := range selected {
		for ref := range project.Packages {
			if strings.EqualFold(ref.Name, packageID) {
				references = append(references, project)
				break
			}
		}
	}
	targets := set.New[TargetFramework]()
	consumers := append(references, snapshotAffectedProjects(m.ctx.ParsedProjects, references, packageID)...)
	for _, project := range consumers {
		for target := range project.TargetFrameworks {
			targets.Add(target)
		}
	}
	return targets
}

func (m *App) isPropsProject(p *ParsedProject) bool {
	for _, pp := range m.ctx.PropsProjects {
		if pp == p {
			return true
		}
	}
	return false
}

func (m *App) applyVersion(pkgName, version string, targetProject *ParsedProject) ui.Effect {
	return m.applyVersionWithSelection(pkgName, version, targetProject, nil)
}

func (m *App) applyVersionWithSelection(pkgName, version string, targetProject *ParsedProject, selection *reloadSelection) ui.Effect {
	projects := m.ctx.ParsedProjects
	if targetProject != nil {
		projects = []*ParsedProject{targetProject}
	}
	targets := declaredPackageTargets(projects, pkgName)
	return m.startMutation("update", pkgName, version, targets, mutationOptions{skipLocked: targetProject == nil, staticOwnership: true}, selection)
}

// TUI actions operate on the package references shown in the loaded view.
// Unrelated projects must not trigger MSBuild evaluation or prevent an edit.
// Actual consumers still receive the normal ownership and revision checks.
func declaredPackageTargets(projects []*ParsedProject, packageID string) []mutationTarget {
	targets := make([]mutationTarget, 0, len(projects))
	for _, project := range projects {
		for ref := range project.Packages {
			if strings.EqualFold(ref.Name, packageID) {
				targets = append(targets, mutationTarget{project: project})
				break
			}
		}
	}
	return targets
}

func (m *App) restore(scope actionScope) ui.Effect {
	projects := m.ctx.ParsedProjects
	if scope == scopeSelected {
		if selected := m.selectedProject(); selected != nil && !m.isPropsProject(selected) {
			projects = []*ParsedProject{selected}
		}
	}
	if m.ctx.Saving {
		// Keep the requested scope while the user continues navigating. Start SDK
		// restore only after the write and its local reconciliation have completed.
		m.queuedRestore = append([]*ParsedProject(nil), projects...)
		return m.noticeStatus("Restore queued after saving package changes")
	}
	return m.startRestore(projects)
}

// startRestore restores the requested projects through the shared restore
// planner, which adds projects affected by unrestored package edits.
func (m *App) startRestore(projects []*ParsedProject) ui.Effect {
	covered := append([]string(nil), m.pendingRestoreChanges...)
	steps := planRestore(m.ctx.ParsedProjects, projects, covered)
	m.ctx.Restoring = true
	m.restoringProjects = len(steps)
	ctx := m.lifecycle
	report := func(int, string, string) {}
	var names []string
	for _, step := range steps {
		if step.Project.FilePath != "" {
			names = append(names, step.Project.FileName)
		}
	}
	if len(names) > 0 {
		first := steps[slices.IndexFunc(steps, func(s restoreStep) bool { return s.Project.FilePath != "" })]
		m.restoreJob, ctx, report = m.startToolJob(len(names), restoreCommandText(first), first.Project.FileName)
		logging.Info("Restore started: %s", strings.Join(names, ", "))
	}
	return runDotnetRestoreWith(ctx, steps, covered, m.toolTimeout, report)
}

// restoreCommandText is a restore step's command line without the project
// path, which the footer shows as the target.
func restoreCommandText(step restoreStep) string {
	parts := []string{"dotnet"}
	for _, arg := range step.Args {
		if arg != step.Project.FilePath {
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
			return "✗ Restore of " + msg.timedOut + " timed out after " + limit + "; l for logs", true
		}
		return fmt.Sprintf("✗ Restore failed for %d of %d projects (%s timed out after %s); l for logs", msg.failed, msg.projects, msg.timedOut, limit), true
	}
	if msg.err != nil {
		if msg.projects <= 1 {
			return "✗ Restore failed" + restoreProjectSuffix(msg.only) + "; l for logs", true
		}
		return fmt.Sprintf("✗ Restore failed for %d of %d projects; l for logs", msg.failed, msg.projects), true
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

// runDotnetRestore runs every step off the event loop and continues past
// failures, reporting the last one.
func runDotnetRestore(ctx context.Context, steps []restoreStep, covered []string) ui.Effect {
	return runDotnetRestoreWith(ctx, steps, covered, 0, func(int, string, string) {})
}

// runDotnetRestoreWith is runDotnetRestore with each command limited to
// timeout (0 is the default limit) and report told as each restore starts.
// Ending ctx stops the running restore and skips the rest.
func runDotnetRestoreWith(ctx context.Context, steps []restoreStep, covered []string, timeout time.Duration, report func(step int, command, target string)) ui.Effect {
	if ctx == nil {
		ctx = context.Background()
	}
	return func() ui.Event {
		var lastErr error
		result := restoreResultMsg{covered: covered}
		for _, step := range steps {
			if step.Project.FilePath != "" {
				result.planned++
			}
		}
		for _, step := range steps {
			p := step.Project
			if p.FilePath == "" {
				continue
			}
			if ctx.Err() != nil {
				result.stopped = true
				result.stoppedCommand, result.stoppedTarget = restoreCommandText(step), p.FileName
				break
			}
			step = step.WithCurrentLockFile()
			result.projects++
			result.only = p.FileName
			if !step.Requested {
				result.affected++
			}
			if step.ForceEvaluate {
				result.regenerated++
			}
			if !step.Requested && step.Reason != "" {
				logging.Info("restoring %s: %s", p.FileName, step.Reason)
			}
			if step.ForceEvaluate {
				logging.Info("restoring %s with --force-evaluate: its locked-mode lock file no longer matches the edited packages", p.FileName)
			}
			command := restoreCommandText(step)
			report(result.projects, command, p.FileName)
			run := toolrun.Run(ctx, toolrun.Command{Argv: append([]string{"dotnet"}, step.Args...)}, toolrun.Options{Label: "Restoring " + p.FileName, Timeout: timeout})
			switch {
			case run.Stopped():
				result.stopped = true
				result.stoppedCommand, result.stoppedTarget, result.stoppedAfter = command, p.FileName, run.Duration
			case run.Err != nil:
				lastErr = fmt.Errorf("%w\n%s", run.Err, strings.Join(run.Tail, "\n"))
				result.failed++
				var timeout *toolrun.TimeoutError
				if errors.As(run.Err, &timeout) {
					result.timedOut, result.timeout = p.FileName, timeout.Limit
				}
			default:
				result.done++
			}
			if result.stopped {
				break
			}
		}
		result.err = lastErr
		return result
	}
}

// removeProblem explains, before the confirmation opens, why d cannot remove
// the row of a selected shared props file: the file holds the package as a
// global reference, which is removed from All Projects, or only as a version
// that no project takes its reference from. Without it the removal would
// find nothing to write and answer only "unchanged". It reads discovery
// state alone and returns "" when the removal may proceed.
func (m *App) removeProblem(row packageRow) string {
	selected := m.selectedProject()
	if selected == nil || !m.isPropsProject(selected) {
		return ""
	}
	if row.ref.Global {
		return row.ref.Name + " is a global reference; remove it from All Projects"
	}
	identity := func(project *ParsedProject, path string) string {
		if resolved := project.PackageOwnerIdentities[path]; resolved != "" {
			return snapshotOwnerKey(resolved)
		}
		return snapshotOwnerKey(filepath.Clean(path))
	}
	file := identity(selected, selected.FilePath)
	for _, project := range m.ctx.ParsedProjects {
		for ref := range project.Packages {
			if strings.EqualFold(ref.Name, row.ref.Name) && identity(project, project.ReferenceFileForPackage(ref.Name)) == file {
				return ""
			}
		}
	}
	return selected.FileName + " only sets " + row.ref.Name + "'s version; remove its reference from a project"
}

func (m *App) removePackage(pkgName string) ui.Effect {
	selected := m.selectedProject()
	projects := m.ctx.ParsedProjects
	if selected != nil {
		projects = []*ParsedProject{selected}
	}
	targets := declaredPackageTargets(projects, pkgName)
	return m.startMutation("remove", pkgName, "", targets, mutationOptions{removeInherited: selected == nil, staticOwnership: true}, m.rowReloadSelection())
}
