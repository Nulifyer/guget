package main

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/logging"
	"github.com/nulifyer/guget/internal/remediation"
	ui "github.com/nulifyer/guget/internal/ui"
	style "github.com/nulifyer/guget/internal/ui/style"
)

// u in T fixes the vulnerable transitive package under the cursor as
// update PACKAGE does (transitiveFix): with --file in one project's graph,
// and on All Projects with --ecosystem, the package's own. The plan asks
// registries, so it runs off the event loop; then one question lists what
// it writes.

// graphFixing is a fix being planned for the package at node; id is zero
// when none is.
type graphFixing struct {
	id, node int
	cancel   context.CancelFunc
}

// transitiveFixMsg carries a planned fix back to the graph it was asked in.
type transitiveFixMsg struct {
	requestID, id, generation int
	fix                       *transitiveFix
}

// graphProjects are the projects T draws: the one whose key is project, or
// for "" every project the Projects panel lists. A file other projects
// import (Directory.Packages.props) has no graph of its own.
func (m *App) graphProjects(project string) []*ecoProject {
	var out []*ecoProject
	for _, p := range m.eco.projects {
		if p.project.Imported || project != "" && ecoProjectKey(p) != project ||
			project == "" && m.eco.filter != "" && p.project.Ecosystem != m.eco.filter {
			continue
		}
		out = append(out, p)
	}
	return out
}

// graphDeclares reports whether update PACKAGE --ecosystem id moves a
// declaration of name rather than fix it, in the projects T draws for
// project: one of them declares it, or on All Projects a central version pins it for one that
// does not.
func (m *App) graphDeclares(project string) func(id ecosystem.ID, name string) bool {
	projects := m.graphProjects(project)
	if project == "" {
		for _, p := range m.eco.projects {
			if p.project.Imported && slices.ContainsFunc(p.project.Dependencies, func(d ecosystem.Dependency) bool { return len(d.PinsFor) > 0 }) {
				projects = append(projects, p)
			}
		}
	}
	return func(id ecosystem.ID, name string) bool {
		return slices.ContainsFunc(ecoDeclarations(projects, name), func(ref ecoRef) bool {
			return ref.project.project.Ecosystem == id && (!ref.project.project.Imported || len(ref.project.project.Dependencies[ref.index].PinsFor) > 0)
		})
	}
}

// fixSelected plans the fix of the package under the cursor (u), or says
// why there is none.
func (s *depTreeOverlay) fixSelected() ui.Effect {
	m, gv := s.app, s.gv
	refuse := func(reason string) ui.Effect {
		return m.refusalStatus("Not fixed", strings.TrimSuffix(logging.RedactCredentials(reason), "."))
	}
	switch {
	case s.err != nil:
		return refuse(s.err.Error())
	case gv == nil:
		return refuse("the graph is still loading")
	case gv.cursor < 0:
		return refuse("no package selected")
	}
	n := gv.nodes[gv.cursor]
	switch {
	case n.unread != "":
		return refuse(n.name + ": " + n.unread)
	case n.kind == graphKindProject || n.kind == graphKindLocal:
		return refuse(n.name + " is a project")
	case gv.declaresIt(gv.cursor):
		return refuse(n.name + " is declared: " + gv.declaredAdvice(gv.cursor))
	case s.pending:
		return refuse("still checking vulnerabilities")
	case s.fixing.id != 0 && s.fixing.node == gv.cursor:
		return nil
	case !m.canMutate():
		return m.noticeStatus("Wait for the save or workspace reload to finish")
	}
	s.stopFixing()
	m.ctx.StatusLine = ""
	ctx, cancel := context.WithCancel(s.ctx)
	s.fixing = graphFixing{id: m.nextRequestID(), node: gv.cursor, cancel: cancel}
	msg := transitiveFixMsg{requestID: s.requestID, id: s.fixing.id, generation: m.workspaceGeneration}
	// A package of the same name in another ecosystem is another package.
	projects := slices.DeleteFunc(m.graphProjects(s.project), func(p *ecoProject) bool { return p.project.Ecosystem != n.ecosystem })
	name, root := n.name, m.projectDir
	return func() ui.Event {
		msg.fix = readTransitiveFix(ctx, projects, name, root)
		if len(msg.fix.found) > 0 {
			msg.fix.plan(ctx, "")
		}
		return msg
	}
}

// stopFixing drops the fix being planned.
func (s *depTreeOverlay) stopFixing() {
	if s.fixing.cancel != nil {
		s.fixing.cancel()
	}
	s.fixing = graphFixing{}
}

// handleTransitiveFix asks before it writes a planned fix, or says why there
// is none. A fix of a graph since closed, or of a package the cursor has
// left, is dropped.
func (m *App) handleTransitiveFix(msg transitiveFixMsg) ui.Effect {
	s := &m.depTree
	if !s.active || msg.requestID != s.requestID || msg.id != s.fixing.id {
		return nil
	}
	node := s.fixing.node
	s.stopFixing()
	f := msg.fix
	switch {
	case s.gv.cursor != node || m.confirmUpdate.active:
		return nil
	case msg.generation != m.workspaceGeneration:
		return m.noticeStatus(f.name + ": the workspace reloaded; press u again")
	case len(f.writes()) == 0 && len(f.moves) == 0:
		return m.refusalStatus("Not fixed", f.whyNot(m.projectDir))
	}
	if reason := m.manifestConflict(f.manifests()); reason != "" {
		return m.errorStatus("Not fixed: " + reason + "; press u again when it ends")
	}
	m.confirmUpdate = newConfirmUpdate(m, f.name, "", nil, func() ui.Effect { return m.applyTransitiveFix(f) })
	m.confirmUpdate.baseWidth = 100
	m.confirmUpdate.title, m.confirmUpdate.button, m.confirmUpdate.key = "Fix "+f.name+"?", "Fix", "u"
	m.confirmUpdate.changes, m.confirmUpdate.exceptions = m.fixChanges(f), slices.Concat(f.refusals(m.projectDir), f.unread)
	m.ctx.StatusLine = ""
	return nil
}

// manifests are the projects the fix changes.
func (f *transitiveFix) manifests() []string {
	var out []string
	for _, p := range f.touched {
		out = append(out, p.project.Manifest)
	}
	for _, move := range f.moves {
		out = append(out, move.manifests...)
	}
	return out
}

// refusals are what the fix leaves vulnerable or could not check, and why.
func (f *transitiveFix) refusals(root string) []string {
	var out []string
	for _, r := range slices.Concat(f.refused, f.skipped) {
		if r.reason == noKnownVulnerability {
			continue
		}
		if r.shared != nil {
			r.reason = sharedFixText(root, r.shared)
		}
		out = append(out, r.String())
	}
	return out
}

// whyNot is why the fix writes nothing: the first reason, and how many more
// there are. The log gets them all.
func (f *transitiveFix) whyNot(root string) string {
	reasons := slices.Concat(f.refusals(root), f.unread, f.lockNotes)
	switch {
	case len(reasons) == 0 && len(f.found) == 0:
		return f.notFound()
	case len(reasons) == 0:
		return f.name + ": " + noKnownVulnerability
	case len(reasons) == 1:
		return logging.RedactCredentials(reasons[0])
	}
	for _, reason := range reasons[1:] {
		logging.Warn("Not fixed: %s", logging.RedactCredentials(reason))
	}
	return fmt.Sprintf("%s (+%d more)", logging.RedactCredentials(reasons[0]), len(reasons)-1)
}

// sharedFixText is the update to make in place of a fix whose version
// several projects share.
func sharedFixText(root string, shared *ecosystem.SharedVersionError) string {
	return "update " + shared.Package + " to " + shared.To + " in " + workspaceRelative(root, shared.File) + " (u or v on its row)"
}

// fixChange is a line of the fix question.
type fixChange struct{ operation, move, path string }

// fixChanges are what f changes: the rows update PACKAGE --dry-run lists,
// then the lockfiles it writes to follow them.
func (m *App) fixChanges(f *transitiveFix) []fixChange {
	var out []fixChange
	paths := map[string]bool{}
	for _, c := range f.changes {
		if !f.makes(c) {
			continue
		}
		line := fixChange{operation: strings.TrimPrefix(c.Operation, "fix: "), move: c.Package + " " + c.Version, path: m.relativePath(c.Path)}
		switch {
		case c.Operation == removeOperation:
			line.move = c.Package
		case c.from != "":
			line.move = c.Package + " " + c.from + " → " + c.Version
		}
		if c.major {
			line.move += " (major)"
		}
		if c.waits {
			line.move += " on r"
		}
		paths[c.Path] = true
		if !slices.Contains(out, line) {
			out = append(out, line)
		}
	}
	for _, lock := range f.locks {
		if !paths[lock.Path] {
			out = append(out, fixChange{operation: lockfileMoveOperation, path: m.relativePath(lock.Path)})
		}
	}
	return out
}

// applyTransitiveFix writes a fix the user confirmed, then has T read its
// graph again once the workspace has reloaded.
func (m *App) applyTransitiveFix(f *transitiveFix) ui.Effect {
	if reason := m.manifestConflict(f.manifests()); reason != "" {
		return m.errorStatus("Not fixed: " + reason + "; press u again when it ends")
	}
	m.depTree.refresh = graphPackageID{f.found[0].owner.project.Ecosystem, f.name}
	m.editKey, m.editTitle = "u", "fix "+f.name
	var fixes, names []string
	for _, fix := range f.chosen {
		if text := remediation.Describe(fix); !slices.Contains(fixes, text) {
			fixes, names = append(fixes, text), append(names, fix.Package)
		}
	}
	what := strings.Join(fixes, "; ")
	left := f.refusals(m.projectDir)
	w := ecoWrite{changes: f.writes(), moves: f.moves, touched: f.touched, locked: f.locked, restores: slices.ContainsFunc(f.touched, workspaceRestore)}
	w.eco = f.found[0].owner.project.Ecosystem
	w.replaces = movesReplaced{eco: w.eco, names: append(names, f.name), manifests: f.manifests()}
	if len(f.moves) > 0 {
		var versions []string
		for _, move := range f.moves {
			versions = append(versions, move.version)
		}
		w.movesDone = lockfileMoveSummary(f.moves[0].name, versions, f.moves)
	}
	w.summary = func(changed int) string {
		if changed == 0 {
			return f.name + " unchanged"
		}
		short := what
		if len(fixes) > 2 {
			short = fmt.Sprintf("%s (+%d more)", fixes[0], len(fixes)-1)
		}
		summary := fmt.Sprintf("✓ Fixed %s: %s (%s)", f.name, short, plural(changed, "file"))
		if len(left) > 0 {
			summary = fmt.Sprintf("▲ %s; %d not fixed: %s", strings.TrimPrefix(summary, "✓ "), len(left), logging.RedactCredentials(left[0]))
		}
		for _, note := range f.lockNotes {
			summary += "; " + note
		}
		return summary + ecoLockfileHint(f.touched, w.changes, f.locked...)
	}
	return m.writeEcoChanges("Not fixed", "Fixing "+f.name+": "+what, f.name, func(context.Context) ecoWrite { return w })
}

// refreshGraph reads T's graph again after a fix it wrote, with the cursor
// on the package fixed. The status row keeps the fix's result, and the
// history gets no entry for it.
func (m *App) refreshGraph() ui.Effect {
	s := &m.depTree
	if !s.active || s.refresh.name == "" {
		return nil
	}
	fixed, project := s.refresh, s.project
	projects := m.graphProjects(project)
	if len(projects) == 0 {
		s.closeOverlay()
		return nil
	}
	status, isErr := m.ctx.StatusLine, m.ctx.StatusIsErr
	defer func() { m.ctx.StatusLine, m.ctx.StatusIsErr = status, isErr }()
	if project == "" {
		return m.showWorkspaceGraph(projects, fixed)
	}
	return m.showEcoGraph(projects[0], fixed)
}

// graphFixCommand is the guget update that u in T stands for: with --file
// in one project's graph, and on All Projects with --ecosystem when a filter
// is on or another ecosystem of the graph's nodes has a package of the name.
func (m *App) graphFixCommand(p *ecoProject) func(nodes []graphModelNode, id ecosystem.ID, name string) string {
	if p != nil {
		file := filepath.ToSlash(m.relativePath(p.project.Manifest))
		return func(_ []graphModelNode, _ ecosystem.ID, name string) string { return fixCommand(name, file) }
	}
	filtered, declares := m.eco.filter != "", m.graphDeclares("")
	return func(nodes []graphModelNode, id ecosystem.ID, name string) string {
		command := fixCommand(name, "")
		if filtered || slices.ContainsFunc(nodes, func(n graphModelNode) bool {
			if n.ecosystem == id {
				return false
			}
			if n.kind == graphKindProject {
				// Its graph may be unread, or lack what it declares.
				return declares(n.ecosystem, name)
			}
			return n.kind != graphKindLocal && samePackage(n.ecosystem, n.name, name)
		}) {
			command += " --ecosystem " + string(id)
		}
		return command
	}
}

// renderChanges asks about a transitive fix: each change with its file, then
// what the fix leaves. ↑ and ↓ scroll a list longer than the screen.
func (s *confirmUpdate) renderChanges(w, innerW int) string {
	var list []string
	opW, moveW, wide := 0, 0, true
	for _, c := range s.changes {
		opW, moveW = max(opW, style.Width(c.operation)), max(moveW, style.Width(c.move))
	}
	for _, c := range s.changes {
		wide = wide && opW+moveW+4+style.Width(c.path) <= innerW
	}
	for _, c := range s.changes {
		if wide {
			list = append(list, styleSubtle.Render(padRight(c.operation, opW+2))+styleText.Render(padRight(c.move, moveW+2))+styleSubtle.Render(c.path))
			continue
		}
		// The file goes on lines of its own; nothing is cut.
		list = append(list, wrapHanging(styleText, 0, 2, strings.TrimSpace(c.operation+"  "+c.move), innerW)...)
		list = append(list, wrapHanging(styleSubtle, 2, 2, c.path, innerW)...)
	}
	for _, exception := range s.exceptions {
		list = append(list, wrapHanging(styleYellow, 0, 2, logging.RedactCredentials(exception), innerW)...)
	}
	lines := []string{overlayTitleLine(s.title, innerW), ""}
	room := max(1, s.app.overlayHeight()-10)
	s.hidden = max(0, len(list)-room)
	s.scroll = max(0, min(s.scroll, s.hidden))
	lines = append(lines, list[s.scroll:min(len(list), s.scroll+room)]...)
	if s.hidden > 0 {
		lines = append(lines, styleMuted.Render(fmt.Sprintf("%d–%d of %d", s.scroll+1, s.scroll+room, len(list))))
	}
	lines = append(lines, "")
	return s.withButtons(lines, s.button, w, innerW)
}
