package main

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/nuget"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/projectedit"
	"github.com/nulifyer/guget/internal/logging"
	"github.com/nulifyer/guget/internal/toolrun"
)

// The CLI's restore, and --restore after add, update, and remove, plan
// through each adapter's Restorer with every loaded project of that
// adapter in the request, asking for the install that makes each project
// ready to build (ecosystem.RestoreRequest.Install): npm install, uv sync.
// It brings each lockfile up to date, and makes the moves inside declared
// specs that update asked for (ecosystem.WithMoves). NuGet then restores
// the projects an edit affects through ProjectReference and adds
// --force-evaluate for their locked-mode lock files. runRestorePlan runs
// the steps, each through internal/toolrun. Nothing else in the CLI runs a
// package manager.

// cliRestoreStep is a planned restore step as the CLI runs and reports it.
type cliRestoreStep struct {
	ecosystem.RestoreStep
	// project is the step's first project, which names its row.
	project ecosystem.Project
	// requested is set when the caller asked for the step's first project,
	// so its Reason need not be explained.
	requested bool
}

// refresh is s in the form cliRuntime.refresh takes.
func (s cliRestoreStep) refresh() lockfileRefresh {
	return refreshOf(&ecoProject{project: s.project}, s.RestoreStep)
}

// planAdapterRestore asks adapter's Restorer for the steps that restore
// projects[requested], and whatever changed affects among projects (every
// project the adapter loaded). Each step is named by its first project.
func planAdapterRestore(adapter ecosystem.Adapter, projects []ecosystem.Project, requested []int, changed []string) []cliRestoreStep {
	return planAdapterRestoreEdited(adapter, projects, requested, changed, nil, nil)
}

// planAdapterRestoreEdited is planAdapterRestore with the dependencies
// guget edited in each project (ecosystem.RestoreRequest.Edited), and the
// moves each step makes as part of it (ecosystem.WithMoves). A requested
// project with moves but no step of its own gets a step of the moves.
func planAdapterRestoreEdited(adapter ecosystem.Adapter, projects []ecosystem.Project, requested []int, changed []string, edited map[int][]int, moves pendingMoves) []cliRestoreStep {
	restorer, ok := adapter.(ecosystem.Restorer)
	if !ok || len(requested) == 0 {
		return nil
	}
	asked := make(map[string]bool, len(requested))
	for _, i := range requested {
		asked[projects[i].Manifest] = true
	}
	steps := restorer.Restore(ecosystem.RestoreRequest{Projects: projects, Requested: requested, Changed: changed, Edited: edited, Install: true})
	for _, i := range requested {
		manifest := projects[i].Manifest
		covered := slices.ContainsFunc(steps, func(step ecosystem.RestoreStep) bool { return slices.Contains(step.Manifests, manifest) })
		if !covered && len(moves.covering([]string{manifest})) > 0 {
			steps = append(steps, ecosystem.LockfileStep(projects[i], nil))
		}
	}
	var out []cliRestoreStep
	for _, step := range steps {
		var commands [][]ecosystem.Command
		seen := map[string]bool{}
		for _, move := range moves.covering(step.Manifests) {
			if key := ecosystem.CommandsKey(move.commands); !seen[key] {
				seen[key] = true
				commands = append(commands, move.commands)
			}
		}
		step = ecosystem.WithMoves(adapter, step, commands)
		if len(step.Commands) == 0 || len(step.Manifests) == 0 {
			continue
		}
		manifest := step.Manifests[0]
		project := ecosystem.Project{Ecosystem: adapter.ID(), Manifest: manifest}
		for _, p := range projects {
			if p.Manifest == manifest {
				project = p
				break
			}
		}
		out = append(out, cliRestoreStep{RestoreStep: step, project: project, requested: asked[manifest]})
	}
	return out
}

// planNuGetRestore plans the restore of targets, and of every workspace
// project that the files in changed affect, through the NuGet adapter's
// Restorer. The adapter loads the projects as the workspace scan read them
// (evaluated by MSBuild where the scan did), so the plan sees what the
// command saw; Load's warnings repeat what the scan reported and are
// dropped.
func planNuGetRestore(snapshot *workspaceSnapshot, targets []*msbuild.ParsedProject, changed []string) []cliRestoreStep {
	if len(targets) == 0 {
		return nil
	}
	adapter := nuget.New(nuget.Options{})
	adapter.UseParsed(snapshot.nugetSources(), snapshot.ParsedProjects...)
	files := make([]string, len(snapshot.ParsedProjects))
	for i, project := range snapshot.ParsedProjects {
		files[i] = project.FilePath
	}
	projects, _ := loadAdapter(adapter, snapshot.ProjectDir, files)
	index := make(map[string]int, len(projects))
	for i, project := range projects {
		if !project.Imported {
			index[projectedit.InputKey(project.Manifest)] = i
		}
	}
	var requested []int
	for _, target := range targets {
		if i, ok := index[projectedit.InputKey(target.FilePath)]; ok {
			requested = append(requested, i)
		}
	}
	return planAdapterRestore(adapter, projects, requested, changed)
}

// planEcoRestoreEdited plans the restore of targets, projects of the other
// ecosystems, through each adapter's Restorer with every one of projects
// that adapter loaded in the request, telling it which dependencies of
// each project pending says guget edited. Projects sharing a lockfile
// share a step, and the steps keep the order of targets: each comes where
// its first project does. Each step makes the moves inside declared specs
// that wait for its projects.
func planEcoRestoreEdited(projects, targets []*ecoProject, changed []string, pending pendingChanges, moves pendingMoves) []cliRestoreStep {
	type group struct {
		adapter   ecosystem.Adapter
		projects  []ecosystem.Project
		index     map[*ecoProject]int
		requested []int
		edited    map[int][]int
	}
	var groups []*group
	byAdapter := map[ecosystem.Adapter]*group{}
	groupOf := func(p *ecoProject) *group {
		g := byAdapter[p.adapter]
		if g == nil {
			g = &group{adapter: p.adapter, index: map[*ecoProject]int{}}
			byAdapter[p.adapter] = g
			groups = append(groups, g)
		}
		if _, known := g.index[p]; !known {
			g.index[p] = len(g.projects)
			if indexes := pending.indexes(p); len(indexes) > 0 {
				if g.edited == nil {
					g.edited = map[int][]int{}
				}
				g.edited[len(g.projects)] = indexes
			}
			g.projects = append(g.projects, p.project)
		}
		return g
	}
	for _, p := range projects {
		groupOf(p)
	}
	position := map[string]int{}
	for i, p := range targets {
		g := groupOf(p)
		g.requested = append(g.requested, g.index[p])
		if _, seen := position[p.project.Manifest]; !seen {
			position[p.project.Manifest] = i
		}
	}
	var steps []cliRestoreStep
	for _, g := range groups {
		steps = append(steps, planAdapterRestoreEdited(g.adapter, g.projects, g.requested, changed, g.edited, moves)...)
	}
	slices.SortStableFunc(steps, func(a, b cliRestoreStep) int {
		return cmp.Compare(position[a.Manifests[0]], position[b.Manifests[0]])
	})
	return steps
}

// explainRestorePlan explains the projects restored beyond the request
// and the lock files regenerated, so a wider restore is not a surprise.
func explainRestorePlan(w io.Writer, steps []cliRestoreStep) {
	for _, s := range steps {
		var notes []string
		if s.Reason != "" && !s.requested {
			notes = append(notes, s.Reason)
		}
		if s.Regenerates {
			notes = append(notes, "locked-mode lock file is regenerated with --force-evaluate")
		}
		if len(notes) > 0 {
			fmt.Fprintf(w, "guget: restore %s: %s\n", s.Manifests[0], strings.Join(notes, "; "))
		}
	}
}

// runRestorePlan explains steps (explainRestorePlan), then runs them in
// order, each command through internal/toolrun with the tool-timeout
// limit and the tools' output on stderr. A failed step does not stop the
// rest; the result is ExitRestore when any failed. An interrupt or
// timeout stops at the current step with ExitInterrupted.
//
// A step with Recheck is planned again just before it runs, so a
// locked-mode lock file an earlier step created is regenerated with
// --force-evaluate too. Only an Interactive step (NuGet's dotnet restore)
// takes --interactive, and only with interactive set does it read stdin,
// so that a sign-in can prompt; every other tool reads no input.
func (r *cliRuntime) runRestorePlan(ctx context.Context, steps []cliRestoreStep, interactive bool) ([]restoreRow, ExitCode) {
	explainRestorePlan(r.stderr, steps)
	rows := make([]restoreRow, 0, len(steps))
	code := ExitSuccess
	for _, s := range steps {
		if ctx.Err() != nil {
			return rows, ExitInterrupted
		}
		if s.Recheck != nil {
			current := s.Recheck()
			if current.Regenerates && !s.Regenerates {
				fmt.Fprintf(r.stderr, "guget: restore %s: locked-mode lock file is regenerated with --force-evaluate\n", s.Manifests[0])
			}
			s.RestoreStep = current
			if len(s.Commands) == 0 || len(s.Manifests) == 0 {
				continue
			}
		}
		manifest := s.Manifests[0]
		row := restoreRow{Ecosystem: string(s.project.Ecosystem), Project: s.project.Name, ProjectPath: manifest, Status: "succeeded"}
		if row.Project == "" {
			row.Project = filepath.Base(filepath.Dir(manifest))
		}
		// A Files step (libman restore, dotnet restore) updates no
		// lockfile; an install updates the project's, or creates it.
		switch {
		case s.Files:
		case s.project.Lockfile != "":
			row.Lockfile = stringPtr(s.project.Lockfile)
		case !s.Installs:
			row.Lockfile = stringPtr(s.Label)
		}
		step := s.refresh()
		var notice string
		var err error
		if s.Interactive {
			row.Command, err = r.runInteractiveRestore(ctx, s.Commands, interactive)
		} else {
			row.Command = step.String()
			fmt.Fprintf(r.stderr, "guget: %s %s: %s\n", step.gerund(), step.lockfile, row.Command)
			notice, err = r.runRefresh(ctx, step)
		}
		if err != nil {
			row.Status = "failed"
			row.Error = stringPtr(logging.RedactCredentials(err.Error()))
			rows = append(rows, row)
			if ctx.Err() != nil {
				return rows, ExitInterrupted
			}
			if s.Interactive {
				fmt.Fprintf(r.stderr, "guget: restore %s: %v\n", manifest, logging.RedactCredentials(err.Error()))
			} else {
				fmt.Fprintf(r.stderr, "guget: %s %s failed: %v\n", step.gerund(), step.lockfile, logging.RedactCredentials(err.Error()))
			}
			code = ExitRestore
			continue
		}
		rows = append(rows, row)
		if notice != "" {
			r.emitWarnings([]string{notice})
			if r.restoreNotices != nil {
				*r.restoreNotices = append(*r.restoreNotices, notice)
			}
		}
		if r.restored != nil {
			*r.restored = append(*r.restored, s.Manifests...)
		}
	}
	return rows, code
}

// missedMove is a lockfile move a restore did not make: the package
// manager keeps the package at at, below the move's version, because
// another requirement of the project rules that version out.
type missedMove struct {
	pendingMove
	at string
}

// String says what stayed and why, for a warning.
func (m missedMove) String() string {
	return fmt.Sprintf("%s stays at %s in %s: the project's other requirements rule out %s", m.name, m.at, filepath.Base(m.lockfile), m.version)
}

// missedMoves are the moves that the lockfiles, as a successful restore
// wrote them, do not hold: uv and Cargo refuse a version another
// requirement rules out (ecosystem.MoveRefuser), and Poetry, PDM, and npm
// leave the package where it is and succeed. A move whose package the
// lockfile does not tell is taken as made.
func missedMoves(ctx context.Context, root string, projects []*ecoProject, moves pendingMoves) []missedMove {
	var covered []*ecoProject
	for _, p := range projects {
		if len(moves.covering([]string{p.project.Manifest})) > 0 {
			covered = append(covered, p)
		}
	}
	var missed []missedMove
	loaded := asWritten(root, projects, covered)
	for _, move := range moves {
		at, made := "", false
		for _, p := range loaded {
			if !slices.Contains(move.manifests, p.project.Manifest) {
				continue
			}
			for _, version := range lockedVersions(ctx, p, move.name) {
				// The tool may know a version newer than the move's, but
				// a picked one is locked as named.
				c, ok := p.adapter.Versioning().Compare(version, move.version)
				made = made || version == move.version || ok && (c == 0 || c > 0 && !move.edited && !movesDown(projects, move))
				at = cmp.Or(at, version)
			}
		}
		if !made && at != "" {
			missed = append(missed, missedMove{pendingMove: move, at: at})
		}
	}
	return missed
}

// movesDown reports whether move takes a declaration below the version its
// lockfile held when projects were read.
func movesDown(projects []*ecoProject, move pendingMove) bool {
	for _, p := range projects {
		if !slices.Contains(move.manifests, p.project.Manifest) {
			continue
		}
		for _, dep := range p.project.Dependencies {
			if samePackage(move.eco, dep.Name, move.name) && ecosystem.Newer(p.adapter.Versioning(), dep.Resolved, move.version) {
				return true
			}
		}
	}
	return false
}

// lockedVersions are the versions p's lockfile holds of package name:
// those its declarations resolve to, or for a package it does not declare,
// those in its graph.
func lockedVersions(ctx context.Context, p *ecoProject, name string) []string {
	var versions []string
	for _, dep := range p.project.Dependencies {
		if dep.Resolved != "" && samePackage(p.project.Ecosystem, dep.Name, name) {
			versions = append(versions, dep.Resolved)
		}
	}
	if grapher, ok := p.adapter.(ecosystem.PackageManager); ok && len(versions) == 0 {
		if graph, err := grapher.Graph(ctx, p.project); err == nil {
			for _, node := range graph.Nodes {
				if !node.Local && samePackage(p.project.Ecosystem, node.Name, name) {
					versions = append(versions, node.Version)
				}
			}
		}
	}
	return versions
}

// noteMissed corrects doc after a restore that missed some moves: each
// one's row gives the version the lockfile holds, as unchanged unless the
// package came part of the way. It returns the warnings to print.
func noteMissed(doc *planDocument, missed []missedMove, projects []*ecoProject) []string {
	var warnings []string
	for _, m := range missed {
		if warning := m.String(); !slices.Contains(warnings, warning) {
			warnings = append(warnings, warning)
		}
		moved := slices.ContainsFunc(projects, func(p *ecoProject) bool {
			return slices.Contains(m.manifests, p.project.Manifest) && slices.ContainsFunc(p.project.Dependencies, func(dep ecosystem.Dependency) bool {
				return dep.Resolved != "" && dep.Resolved != m.at && samePackage(m.eco, dep.Name, m.name)
			})
		})
		for i, row := range doc.Changes {
			if row.Operation == lockfileMoveOperation && row.Path == m.lockfile && row.Version == m.version && samePackage(m.eco, row.Package, m.name) {
				doc.Changes[i].Version = m.at
				if !moved {
					doc.Changes[i].Operation = nuget.UnchangedOperation
				}
			}
		}
	}
	doc.Warnings = append(doc.Warnings, redactAll(warnings)...)
	return warnings
}

// runInteractiveRestore runs an Interactive step's commands (NuGet's
// dotnet restore) in order through runCommand (runTool unless a test
// replaces it), with --interactive and the terminal as input when
// interactive is set, and returns the command line it ran. dotnet restore
// is given the project's path, so it runs in guget's own directory.
func (r *cliRuntime) runInteractiveRestore(ctx context.Context, commands []ecosystem.Command, interactive bool) (string, error) {
	runCommand := r.runCommand
	if runCommand == nil {
		runCommand = r.runTool
	}
	// Only an interactive sign-in reads the terminal; otherwise a prompt
	// fails at once instead of waiting.
	var stdin io.Reader
	if interactive {
		stdin = r.stdin
	}
	lines := make([]string, 0, len(commands))
	for _, c := range commands {
		argv := append([]string(nil), c.Argv...)
		if interactive {
			argv = append(argv, "--interactive")
		}
		lines = append(lines, strings.Join(argv, " "))
		tail := &outputTail{to: r.stderr}
		if err := runCommand(ctx, argv[0], argv[1:], stdin, tail, tail); err != nil {
			return strings.Join(lines, " && "), toolLineError(tail.lines(), err)
		}
	}
	return strings.Join(lines, " && "), nil
}

// runRefresh runs one lockfile update or library restore through refresh
// (runRefreshWith unless a test replaces it), with the tools' output on
// stderr. Its time limit is the tool-timeout setting ctx carries
// (toolrun.WithLimit, set by dispatch). notice is what the TUI's log says
// of the same run (lockfileRefresh.noticeOf), or empty.
func (r *cliRuntime) runRefresh(ctx context.Context, step lockfileRefresh) (notice string, err error) {
	if r.refresh != nil {
		return "", r.refresh(ctx, step, r.stderr)
	}
	result := runRefreshWith(ctx, step, refreshRun{output: r.stderr})
	if _, full := step.noticeOf(result); full != "" {
		notice = step.lockfile + ": " + full
	}
	return notice, toolLineError(result.Tail, result.Err)
}

// toolFailure is a tool that exited with an error, told by the line of its
// output that says why, as the TUI's status row tells it (toolErrorLine).
type toolFailure struct {
	line string
	err  error
}

func (e *toolFailure) Error() string { return e.line }
func (e *toolFailure) Unwrap() error { return e.err }

// toolLineError is err, or for a tool that exited with an error the line of
// tail that says why. A missing tool, a timeout, or a stop keep their own
// message.
func toolLineError(tail []string, err error) error {
	var exit *exec.ExitError
	if err == nil || !errors.As(err, &exit) {
		return err
	}
	if line := toolErrorLine(tail, err); line != "" && line != err.Error() {
		return &toolFailure{line: line, err: err}
	}
	return err
}

// outputTail passes a tool's output on to to and keeps its last lines.
type outputTail struct {
	to      io.Writer
	partial []byte
	kept    []string
}

func (t *outputTail) Write(p []byte) (int, error) {
	t.partial = append(t.partial, p...)
	for {
		i := bytes.IndexByte(t.partial, '\n')
		if i < 0 {
			break
		}
		t.keep(string(t.partial[:i]))
		t.partial = t.partial[i+1:]
	}
	return t.to.Write(p)
}

func (t *outputTail) keep(line string) {
	t.kept = append(t.kept, strings.TrimRight(line, "\r"))
	if len(t.kept) > toolrun.TailLines {
		t.kept = t.kept[len(t.kept)-toolrun.TailLines:]
	}
}

// lines are the last lines written, an unfinished last one included.
func (t *outputTail) lines() []string {
	if len(t.partial) > 0 {
		return append(slices.Clone(t.kept), strings.TrimRight(string(t.partial), "\r"))
	}
	return t.kept
}
