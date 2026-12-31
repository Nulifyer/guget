package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/nuget"
	"github.com/nulifyer/guget/internal/edit"
	"github.com/nulifyer/guget/internal/history"
	"github.com/nulifyer/guget/internal/logging"
	"github.com/nulifyer/guget/internal/model"
	"github.com/nulifyer/guget/internal/releasenotes"
	ui "github.com/nulifyer/guget/internal/ui"
	text "github.com/nulifyer/guget/internal/ui/text"
)

// The keys that NuGet packages had alone (/ add, v, d, t, T, n) work on the
// projects of other ecosystems through each adapter's PackageManager. Their
// registry calls run off the event loop; the answers come back as messages.

// ecoPackageEntry is what the registries said about one package.
type ecoPackageEntry struct {
	info *ecosystem.PackageInfo
	// add is what each target's registries answered, for an add.
	add     addRequest
	err     error
	loading bool
}

// ecoAwait is an action waiting for a package's registry data.
type ecoAwait struct {
	requestID int
	action    string // "versions" (v), "notes" (n), or "add" (/)
	row       packageRow
	project   *ecoProject
	targets   []*ecoProject // an add's projects
	// key is the package's in the cache.
	key string
}

// ecoMarksMsg carries what MarkVersions found for the version picker
// requestID opened.
type ecoMarksMsg struct {
	key       string
	info      ecosystem.PackageInfo
	requestID int
}

// ecoPackageMsg carries what Package returned. requestID continues the
// awaited action when it is still the latest; zero only fills the cache.
type ecoPackageMsg struct {
	key       string
	info      ecosystem.PackageInfo
	add       addRequest // ecoPackageEntry.add
	err       error
	requestID int
}

// ecoTreeReadyMsg carries an ecosystem's dependency list (t), as the
// function that draws it at the overlay's width, or T's graph.
type ecoTreeReadyMsg struct {
	requestID int
	title     string
	render    func(width int) string
	err       error
	// next, when set, is more work for the same overlay: T assesses the
	// transitive packages after it shows the graph.
	next ui.Effect
	// summary ends T's history entry when its work is done: what the
	// assessment found.
	summary string
	// graph is T's drawn graph, ready to show; vulnerable are its nodes
	// the assessment found vulnerable, and fixes their fix plans.
	graph      *graphView
	vulnerable map[int]bool
	fixes      map[int][]graphFix
}

// ecoPackageKey names one package of one registry in the cache, as one
// project sees it: the project's sources decide the versions when source is
// empty, and its platforms decide which of them it can use.
func ecoPackageKey(p *ecoProject, source, name string) string {
	return string(p.project.Ecosystem) + "\x00" + source + "\x00" + strings.ToLower(name) + "\x00" + p.project.Manifest
}

// ecoPackageWarning is the log line for a failed lookup of key's package:
// "package data for vite (npm, http://registry/): no response for 20s".
// The registry's error often starts with the package's name, which the
// line already says.
func ecoPackageWarning(key, problem string) string {
	parts := strings.Split(key, "\x00")
	if len(parts) != 4 {
		return "package data for " + strings.ReplaceAll(key, "\x00", " ") + ": " + problem
	}
	eco, source, name := parts[0], parts[1], parts[2]
	where := eco
	if source != "" {
		where += ", " + source
	}
	if head, rest, ok := strings.Cut(problem, ": "); ok && strings.EqualFold(head, name) {
		name, problem = head, rest // the key keeps the name in lower case
	}
	return "package data for " + name + " (" + where + "): " + problem
}

func (m *App) ecoContext() context.Context {
	if m.lifecycle != nil {
		return m.lifecycle
	}
	return context.Background()
}

// cachedEcoPackage is the cached registry data of key, or nil.
func (m *App) cachedEcoPackage(key string) *ecosystem.PackageInfo {
	if entry := m.eco.packages[key]; entry != nil {
		return entry.info
	}
	return nil
}

// fetchEcoPackageCmd asks p's registries about name.
func fetchEcoPackageCmd(ctx context.Context, p *ecoProject, name, key string, requestID int) ui.Effect {
	return func() ui.Event {
		info, err := packageFrom(ctx, p, "", name)
		return ecoPackageMsg{key: key, info: info, err: err, requestID: requestID}
	}
}

// ensureEcoPackage fetches a package's registry data for the detail panel
// once, in the background.
func (m *App) ensureEcoPackage(p *ecoProject, dep ecosystem.Dependency) {
	if m.send == nil || !model.FromRegistry(dep) {
		return
	}
	key := ecoPackageKey(p, dep.Source, dep.Name)
	if m.eco.packages[key] != nil {
		return
	}
	if m.eco.packages == nil {
		m.eco.packages = map[string]*ecoPackageEntry{}
	}
	m.eco.packages[key] = &ecoPackageEntry{loading: true}
	fetch, send := fetchEcoPackageCmd(m.ecoContext(), p, dep.Name, key, 0), m.send
	go func() { send(fetch()) }()
}

// awaitEcoPackage runs action with the package's registry data: now when
// cached, or once it arrives.
func (m *App) awaitEcoPackage(action string, row packageRow, p *ecoProject, source, name string) ui.Effect {
	key := ecoPackageKey(p, source, name)
	if info := m.cachedEcoPackage(key); info != nil {
		return m.continueEcoAction(ecoAwait{action: action, row: row, project: p, key: key}, *info)
	}
	m.eco.awaiting = ecoAwait{requestID: m.nextRequestID(), action: action, row: row, project: p, key: key}
	m.noticeStatus("Loading " + name + " from its registry...")
	return fetchEcoPackageCmd(m.ecoContext(), p, name, key, m.eco.awaiting.requestID)
}

// awaitAdd opens the version picker for an add of name, found on source, to
// targets: now when its versions were judged for them before, or once they are
// (packageForAdd). The search or the project list stays open until then.
func (m *App) awaitAdd(name, source string, targets []*ecoProject) ui.Effect {
	from, sourceName := m.eco.addFrom, m.eco.addSourceName
	if from != "" {
		source = strings.TrimSpace("from " + from + " " + source)
	}
	// What these projects can use and add writes, which the package's plain
	// data lacks.
	key := ecoPackageKey(targets[0], source, name) + " (add)"
	for _, p := range targets[1:] {
		key += " " + p.project.Manifest
	}
	await := ecoAwait{action: "add", targets: targets, key: key}
	if entry := m.eco.packages[key]; entry != nil && entry.info != nil {
		return m.finishAddAwait(await, entry)
	}
	await.requestID = m.nextRequestID()
	m.eco.awaiting = await
	ctx, source, projects := m.ecoContext(), m.eco.addSource, m.eco.projects
	return func() ui.Event {
		msg := ecoPackageMsg{key: key, requestID: await.requestID}
		req := newAddRequest(name, from, targets)
		req.leave(func(i int) error { return ecoAddSourceProblem(targets[i], source, sourceName, name, "") })
		if len(req.targets) == 0 {
			msg.err = req.left[0].err
			return msg
		}
		msg.info, msg.add, msg.err = packageForAdd(ctx, req, projects)
		return msg
	}
}

func (m *App) handleEcoPackage(msg ecoPackageMsg) ui.Effect {
	if m.eco.packages == nil {
		m.eco.packages = map[string]*ecoPackageEntry{}
	}
	entry := &ecoPackageEntry{err: msg.err, add: msg.add}
	if msg.err == nil {
		info := msg.info
		entry.info = &info
	} else {
		logging.Warn("%s", ecoPackageWarning(msg.key, logging.RedactCredentials(msg.err.Error())))
	}
	m.eco.packages[msg.key] = entry
	var effect ui.Effect
	if msg.requestID != 0 && msg.requestID == m.eco.awaiting.requestID {
		await := m.eco.awaiting
		m.eco.awaiting = ecoAwait{}
		effect = m.finishEcoAwait(await, entry)
	}
	// The answer may be for any package; the detail keeps its scroll.
	offset := m.detail.vp.YOffset()
	m.refreshDetail()
	m.detail.vp.SetYOffset(offset)
	return effect
}

func (m *App) finishEcoAwait(await ecoAwait, entry *ecoPackageEntry) ui.Effect {
	if await.action == "add" {
		return m.finishAddAwait(await, entry)
	}
	// The row may be gone after a reload; then the answer only fills the
	// cache.
	if await.project == nil || !m.hasEcoProject(await.project) {
		return nil
	}
	m.ctx.StatusLine = ""
	if entry.err != nil {
		title := map[string]string{"versions": "No version picker", "notes": "No release notes"}[await.action]
		return m.refusalStatus(title, logging.RedactCredentials(entry.err.Error()))
	}
	return m.continueEcoAction(await, *entry.info)
}

func (m *App) continueEcoAction(await ecoAwait, info ecosystem.PackageInfo) ui.Effect {
	switch await.action {
	case "versions":
		if refused := m.openEcoVersionPicker(await.row, info); !m.ecoPicker.active {
			return refused
		}
		one := addRequest{targets: []*ecoProject{await.project}, infos: []ecosystem.PackageInfo{info}}
		return m.markEcoPicker(await.key, one, await.row.eco.Dep)
	case "notes":
		return m.openEcoReleaseNotesWith(await.row, info)
	}
	return nil
}

// finishAddAwait opens the version picker of an add over the overlay that
// waited for its versions, the search or the project list, unless that was
// closed. esc goes back to it.
func (m *App) finishAddAwait(await ecoAwait, entry *ecoPackageEntry) ui.Effect {
	problem := ""
	if entry.err != nil {
		problem = logging.RedactCredentials(entry.err.Error())
	}
	var back func() ui.Effect
	switch {
	case m.search.active && m.search.fetchingVersion:
		m.search.fetchingVersion = false
		if problem != "" {
			m.search.err = errors.New(problem)
			return nil
		}
		m.search.closeOverlay()
		back = m.reopenSearch
	case m.ecoChoice.active && m.ecoChoice.fetching:
		m.ecoChoice.fetching = false
		if m.ecoChoice.problem = problem; problem != "" {
			return nil
		}
		projects := m.ecoChoice
		m.ecoChoice.closeOverlay()
		back = func() ui.Effect {
			m.ecoChoice = projects
			return nil
		}
	default:
		return nil
	}
	info := *entry.info
	m.ecoPicker = newEcoVersionPicker(m, info, await.targets[0])
	m.ecoPicker.addMode, m.ecoPicker.targets, m.ecoPicker.back = true, await.targets, back
	m.ecoPicker.askMarks = func() ui.Effect {
		return m.markEcoPicker(await.key, entry.add, ecosystem.Dependency{Name: info.Name})
	}
	return m.ecoPicker.askMarks()
}

// markEcoPicker fills the open version picker with what is known against
// each version (ecosystem.VersionMarker): now when it was looked up before,
// or in the background while the picker is in use. req has the projects the
// picker is for and what their registries answered, key names that answer, and
// dep is what the picker changes or adds.
func (m *App) markEcoPicker(key string, req addRequest, dep ecosystem.Dependency) ui.Effect {
	s := &m.ecoPicker
	marker, ok := req.targets[0].adapter.(ecosystem.VersionMarker)
	if !ok {
		return nil
	}
	// The projects' platforms are part of the answer.
	platforms := make([]string, len(req.targets))
	for i, p := range req.targets {
		platforms[i] = strings.Join(p.project.Platforms, ",")
	}
	key += " (marks " + strings.Join(platforms, ";") + ")"
	if info := m.cachedEcoPackage(key); info != nil {
		s.mark(*info)
		return nil
	}
	s.marking = true
	ctx, id := m.ecoContext(), s.requestID
	return func() ui.Event {
		return ecoMarksMsg{key: key, info: req.marked(ctx, marker, dep), requestID: id}
	}
}

// handleEcoMarks keeps what MarkVersions found and shows it when the picker
// that asked is still open. After a failure the next picker asks again.
func (m *App) handleEcoMarks(msg ecoMarksMsg) {
	if failed := msg.info.AdvisoryErr; failed != "" && !ecosystem.Deliberate(failed) {
		logging.Warn("vulnerabilities of %s not checked: %s", msg.info.Name, logging.RedactCredentials(failed))
	} else {
		if m.eco.packages == nil {
			m.eco.packages = map[string]*ecoPackageEntry{}
		}
		info := msg.info
		m.eco.packages[msg.key] = &ecoPackageEntry{info: &info}
	}
	if m.ecoPicker.active && m.ecoPicker.requestID == msg.requestID {
		m.ecoPicker.mark(msg.info)
	}
}

func (m *App) hasEcoProject(p *ecoProject) bool {
	for _, q := range m.eco.projects {
		if q == p {
			return true
		}
	}
	return false
}

// ecoPackageInfo is the cached registry data of the row's package, or nil.
func (m *App) ecoPackageInfo(row packageRow) *ecosystem.PackageInfo {
	return m.cachedEcoPackage(ecoPackageKey(row.eco.project(), row.eco.Dep.Source, row.eco.Dep.Name))
}

// ecoLookupRefusal explains why v, t, or n cannot ask a registry about the
// row's package, or "".
func ecoLookupRefusal(row packageRow) string {
	if !model.FromRegistry(row.eco.Dep) {
		return row.name + " comes from no registry Guget can ask (a workspace package, a path, or a repository)"
	}
	return ""
}

// --- v: choose a version ---

func (m *App) openEcoVersions(row packageRow) ui.Effect {
	if problem := ecoLookupRefusal(row); problem != "" {
		return m.refusalStatus("No version picker", problem)
	}
	return m.awaitEcoPackage("versions", row, row.eco.project(), row.eco.Dep.Source, row.eco.Dep.Name)
}

func (m *App) openEcoVersionPicker(row packageRow, info ecosystem.PackageInfo) ui.Effect {
	if len(listedVersions(info)) == 0 {
		if len(info.Versions) > 0 || hasUnlistedVersions(row.eco) {
			return m.refusalStatus("No version picker", row.name+": only unlisted versions")
		}
		return m.refusalStatus("No version picker", row.name+": the "+registryWord(row.eco.project().project.Ecosystem)+" lists no versions")
	}
	m.ctx.StatusLine = ""
	m.ecoPicker = newEcoVersionPicker(m, info, row.eco.project())
	m.ecoPicker.row = row
	m.ecoPicker.cursor = m.ecoPicker.defaultCursor()
	return nil
}

// hasUnlistedVersions reports whether the row's assessments name a version
// that its package manager would not install: unlisted or yanked.
func hasUnlistedVersions(e *ecoRow) bool {
	for _, ref := range e.refs {
		if ref.index < len(ref.project.assessments) && slices.ContainsFunc(ref.project.assessments[ref.index].Versions, func(v ecosystem.PublishedVersion) bool { return v.Unlisted }) {
			return true
		}
	}
	return false
}

// registryWord is the ecosystem's own word for where packages come from.
func registryWord(id ecosystem.ID) string {
	switch id {
	case ecosystem.NuGet:
		return "source"
	case ecosystem.PyPI:
		return "index"
	case ecosystem.Maven:
		return "repository"
	}
	return "registry"
}

// ecoScopeRefs are the declarations an update of row changes: the row's
// own and those of the project's other sections, so that the project keeps one
// version, or with scopeAll every declaration of the package in its ecosystem,
// matched by name as All Projects merges rows. The plan counts and leaves
// out the read-only ones.
func (m *App) ecoScopeRefs(e *ecoRow, scope actionScope) []ecoRef {
	if scope != scopeAll {
		if m.actingEco() == nil || allReadOnly(e.refs) {
			return e.refs
		}
		refs := slices.Clone(e.refs)
		for _, ref := range ecoDeclarations([]*ecoProject{e.project()}, e.Dep.Name) {
			// A declaration for another framework or platform has its own row in
			// the same section, and its own target.
			if ref.project.project.Dependencies[ref.index].Kind != e.Dep.Kind && !allReadOnly([]ecoRef{ref}) {
				refs = append(refs, ref)
			}
		}
		return refs
	}
	var refs []ecoRef
	id := e.project().project.Ecosystem
	for _, p := range m.eco.projects {
		if p.project.Ecosystem != id {
			continue
		}
		for i, dep := range p.project.Dependencies {
			if model.SamePackage(id, dep.Name, e.Dep.Name) {
				refs = append(refs, ecoRef{p, i})
			}
		}
	}
	return refs
}

// applyEcoVersion writes version into the row's declarations (u, enter) or
// every declaration of the package (U), each in its spec's own style.
func (m *App) applyEcoVersion(row packageRow, version string, scope actionScope) ui.Effect {
	return m.applyEcoVersionSettled(row, version, scope, nil)
}

// applyEcoVersionSettled is applyEcoVersion with what it writes, or nil, which
// settles that first.
func (m *App) applyEcoVersionSettled(row packageRow, version string, scope actionScope, one *singleUpdate) ui.Effect {
	e := row.eco
	refs := m.ecoScopeRefs(e, scope)
	if allReadOnly(refs) {
		if scope != scopeAll {
			if effect, ok := m.adoptEco(row, version); ok {
				return effect
			}
		}
		return m.refusalStatus("Not updated", m.ecoRefusal(row, "update"))
	}
	if reason := m.manifestConflict(refManifests(refs)); reason != "" {
		return m.errorStatus("Not updated: " + reason + "; pick the version again when it ends")
	}
	if !m.canMutate() {
		return m.noticeStatus("Wait for the save or workspace reload to finish")
	}
	if one == nil {
		again := m.pickAction(row, version, scope)
		if m.settles.waiting {
			return m.queueAction(again)
		}
		return m.settleFirst(again, m.settleOne(m.pickRequest(e, refs, scope, version)), func(m *App, a keyAnswer) ui.Effect {
			return m.applyEcoVersionSettled(row, version, scope, a.one)
		})
	}
	up := one.ecoUpdate
	if one.refusal != "" {
		return m.refusalStatus("Not updated", one.refusal)
	}
	if len(up.edited) == 0 {
		return m.noticeStatus(up.nothingWritten(row.name, version))
	}
	if scope != scopeAll {
		up.behind = behindNote(m.eco.projects, row.name, "U in the version picker updates", m.ecoScopeRefs(e, scopeAll), refs, up.edited, up.versions, true)
	}
	return m.confirmPins(row.name, version, "v", up, func() ui.Effect {
		// The history names the pick, not the key that applied it.
		m.editKey, m.editTitle = "v", row.name+" "+version
		return m.applyEcoUpdate(up, row.name, version, true)
	})
}

// applyEcoUpdate writes a chosen update of name, which wrote written, and
// reports it on the status line. follow keeps name selected after the reload, as
// the version picker does; otherwise the cursor keeps its row, as u does.
func (m *App) applyEcoUpdate(up ecoUpdate, name, written string, follow bool) ui.Effect {
	// Remember the edits for the next lockfile update. A write that fails
	// leaves an extra name here, which only widens that update.
	if m.eco.edited == nil {
		m.eco.edited = pendingChanges{}
	}
	touchedByUpdate(up.edited, m.eco.projects, m.eco.edited.add)
	if len(up.edited) > 0 {
		m.updating = &updatingPackage{name: name, ecosystem: up.edited[0].project.project.Ecosystem, manifests: refManifests(slices.Concat(up.edited, up.along)), with: up.withNames()}
	}
	projects := m.eco.projects
	skipped, kept, loading, pinned, readOnly, capped := up.skipped, up.kept, up.loading, up.pinned, up.readOnly, up.capped
	// What v wrote that a project's platforms cannot use: the
	// status says so, as the detail did before.
	unusable := up.unusableNote()
	for _, note := range slices.Concat(up.lacks, up.stays, up.passed, []string{up.behind, up.unread}) {
		if note != "" {
			unusable = strings.TrimPrefix(unusable+"; "+note, "; ")
		}
	}
	shared := up.sharedDefinitions()
	limited := up.limited
	if len(limited) > 1 {
		limited = []string{fmt.Sprintf("%s (+%d more)", limited[0], len(limited)-1)}
	}
	var id ecosystem.ID
	if len(up.edited) > 0 {
		id = up.edited[0].project.project.Ecosystem
	}
	// Once written, the update replaces the moves of its packages waiting
	// for r: its own move, or a manifest edit that goes past them.
	replaces := movesReplaced{eco: id, names: append([]string{name}, up.withNames()...), manifests: refManifests(slices.Concat(up.edited, up.along))}
	with := up.withNote()
	start := fmt.Sprintf("Updating %s%s (%s)", name, toWritten(written), plural(len(up.edited), "declaration"))
	up.sharers = projects
	dir := m.projectDir
	return m.writeEcoChanges("Not updated", start, name, func(ctx context.Context) ecoWrite {
		unmet := ""
		if len(up.picked) > 0 {
			// Read here, off the event loop: u reads what it needs before it asks.
			needsCtx, cancel := context.WithTimeout(ctx, updateReadLimit)
			raised, refusal := up.raise(needsCtx, projects)
			unmet = strings.Join(redactAll(append(raised, up.unmet(needsCtx, projects)...)), "; ")
			cancel()
			if refusal != "" {
				return ecoWrite{problem: refusal}
			}
			if len(raised) > 0 {
				written = strings.Join(up.targets, ", ")
			}
			unusable = strings.TrimPrefix(strings.TrimSuffix(unusable+"; "+unmet, "; "), "; ")
		}
		if err := up.makeChanges(ctx, &filePlan{}); err != nil {
			return ecoWrite{problem: err.Error()}
		}
		for _, note := range up.leftNotes() {
			unusable = strings.TrimPrefix(unusable+"; "+note, "; ")
		}
		// The manifest edits leave their lockfiles behind, unless guget
		// wrote them too, and a move inside the declared spec that guget
		// cannot write waits for r: nothing runs a tool.
		touched := up.touched(projects, nil)
		hint := ecoLockfileHint(touched, up.writes(), up.locked...)
		lockNotes := append(slices.Clone(up.held), lockNotesAt(dir, up.lockLeft, up.lockLeftFiles)...)
		raises := ""
		if len(up.changeRefs) > 0 {
			raises = raisesNote(up.changeRefs[0].project.adapter, up.changes, name)
		}
		w := ecoWrite{changes: up.writes(), moves: up.moves, restores: slices.ContainsFunc(touched, workspaceRestore), touched: touched, locked: up.locked, eco: id, replaces: replaces}
		if follow {
			w.selects = name
		}
		if len(up.moves) > 0 {
			w.movesDone = lockfileMoveSummary(name, up.movedVersions, up.moves)
			if pinned > 0 {
				w.movesDone += "; " + pinsSkippedNote(pinned)
			}
			if unmet != "" {
				w.movesDone += "; " + unmet
			}
		}
		w.summary = func(changed int) string {
			// Pins are counted as NuGet's update counts them, and the
			// status says what moves them.
			summary := mutationSummary("update", name, written, changed, pinned)
			if changed > 0 {
				if with != "" {
					summary += "; " + with
				}
				if raises != "" {
					summary += "; " + raises
				}
				if n := skipped - kept; n > 0 {
					summary += fmt.Sprintf("; %d already newer", n)
				}
				for _, note := range slices.Concat(capped, limited) {
					summary += "; " + note
				}
				for _, note := range lockNotes {
					summary += "; " + note
				}
				if loading > 0 {
					summary += fmt.Sprintf("; %d still loading", loading)
				}
				if shared != "" {
					summary += "; " + shared
				}
				if readOnly > 0 {
					summary += fmt.Sprintf("; %d read-only skipped", readOnly)
				}
			}
			if pinned > 0 {
				summary += "; select a project to update a pin"
			}
			if changed > 0 && unusable != "" {
				summary = "▲ " + strings.TrimPrefix(summary, "✓ ") + "; " + unusable
			}
			if changed > 0 {
				summary += hint
			}
			return summary
		}
		return w
	})
}

// lockfileMoveSummary is the status of an update of name whose moves
// inside the declared spec wait for r: "serde 1.0.200 waits for r:
// Cargo.lock moves, Cargo.toml stays; nothing ran yet".
func lockfileMoveSummary(name string, versions []string, moves []pendingMove) string {
	written := "each project's newest version"
	if len(slices.Compact(slices.Sorted(slices.Values(versions)))) == 1 {
		written = versions[0]
	}
	where := filepath.Base(moves[0].lockfile) + " moves"
	if n := pendingMoves(moves).lockfiles(); n > 1 {
		where = plural(n, "lockfile") + " move"
	}
	return fmt.Sprintf("%s %s waits for r: only %s, the manifest stays; nothing ran yet", name, written, where)
}

// ecoWrite is a change to other ecosystems' manifests, planned off the
// event loop by writeEcoChanges.
type ecoWrite struct {
	changes []edit.Change
	// moves are an update's moves inside the declared spec, which wait
	// for the project's restore; movesDone is the status that says so.
	moves     []pendingMove
	movesDone string
	// problem refuses the change; nothing is written.
	problem string
	// notice is the status when there is nothing to write.
	notice string
	// summary words the result from the number of files changed.
	summary func(changed int) string
	// restores is set when the edited projects need a restore to take the
	// edit, as NuGet's do: the files it changes wait for r.
	restores bool
	// selects is the package to select after the reload, as an add
	// selects what it added; empty keeps the cursor's row.
	selects string
	// touched are the projects whose manifests the change edits.
	touched []*ecoProject
	// locked are the lockfiles guget writes with them, which are not behind.
	locked []string
	// eco is the ecosystem of the package changed.
	eco ecosystem.ID
	// replaces are the waiting moves the change takes the place of.
	replaces movesReplaced
}

// writeEcoChanges plans a change with plan and writes it, both off the
// event loop: the adapters read the manifests to plan, LibMan's can ask its
// provider for a version's file list, and a slow disk or network must not
// freeze the TUI. The workspace counts as saving until the result arrives,
// so other changes wait. refused is the status of a refusal, such as "Not
// updated"; start is logged as the action begins; name is the package the
// change is for.
func (m *App) writeEcoChanges(refused, start, name string, plan func(context.Context) ecoWrite) ui.Effect {
	m.ctx.Saving = true
	m.savingSince = m.timeNow()
	m.saveKey, m.saveTitle = cmp.Or(m.editKey, m.actionKey), m.editTitle
	m.editKey, m.editTitle = "", ""
	ctx := m.ecoContext()
	selection := m.changeReloadSelection(name)
	if !m.shownLog(logging.LevelInfo, start) {
		logging.Info("%s", start)
	}
	return func() ui.Event {
		w := plan(ctx)
		if w.problem != "" {
			return writeResultMsg{refused: refused, problem: w.problem}
		}
		if len(w.changes) == 0 && len(w.moves) > 0 {
			return writeResultMsg{moves: w.moves, movesDone: w.movesDone, selection: selection, eco: w.eco, replaces: w.replaces}
		}
		if len(w.changes) == 0 {
			return writeResultMsg{notice: w.notice, replaces: w.replaces}
		}
		transaction, err := edit.NewPlan(w.changes...)
		if err != nil {
			return writeResultMsg{refused: refused, problem: err.Error()}
		}
		result, err := transaction.ApplyContextBuffered(ctx)
		if len(result.Unrecovered) > 0 {
			err = fmt.Errorf("%w; inspect unrecovered files before retrying: %s", err, strings.Join(result.Unrecovered, ", "))
		}
		if w.selects != "" && err == nil {
			selection = &reloadSelection{origin: selection.origin, name: w.selects}
		}
		var changed []string
		if w.restores && err == nil {
			changed = result.Changed
		}
		summary := w.summary(len(result.Changed))
		if len(w.moves) > 0 && err == nil {
			// Some declarations moved in their manifests, the others wait
			// for r inside their specs.
			verb := " waits"
			if len(w.moves) > 1 {
				verb = " wait"
			}
			summary += "; " + plural(len(w.moves), "lockfile move") + verb + " for r"
		}
		return writeResultMsg{
			err:       err,
			changed:   changed,
			summary:   summary,
			written:   len(result.Changed),
			reload:    len(result.Changed) > 0,
			selection: selection,
			moves:     w.moves,
			movesDone: w.movesDone,
			eco:       w.eco,
			files:     result.Changed,
			touched:   w.touched,
			locked:    w.locked,
			replaces:  w.replaces,
		}
	}
}

// ecoLockfileHint says how to make touched ready to build after an edit,
// after a status line: r restores (dotnet restore, npm install, uv sync),
// or R when more than one restore runs. An edit leaves a lockfile behind
// until then, and the hint says so: "; lockfile behind, r restores". The
// lockfiles guget wrote itself, locked, are not behind. For packages.config
// projects alone that miss packages once changes are written it is
// packagesConfigHint, which the status row shows only
// when their reminder has no room (renderFooter).
func ecoLockfileHint(touched []*ecoProject, changes []edit.Change, locked ...string) string {
	if slices.ContainsFunc(touched, restoresWithDotnet) {
		// NuGet's projects need a restore to take an edit.
		return "; r restores"
	}
	behind := ""
	if slices.ContainsFunc(touched, func(p *ecoProject) bool { return p.project.Lockfile != "" && !lockedIn(p, locked) }) {
		behind = " lockfile behind,"
	}
	switch steps := restoreRefreshes(touched, nil, nil); {
	case len(steps) == 1:
		return ";" + behind + " r restores"
	case len(steps) > 1:
		return ";" + behind + " R restores"
	}
	if packagesConfigWarning(touched, changes) != "" {
		return packagesConfigHint
	}
	return ""
}

// --- d: remove ---

// ecoRemoveRefs are the declarations d removes: the row's in the selected
// project, or from All Projects every declaration of the package in its
// ecosystem.
func (m *App) ecoRemoveRefs(e *ecoRow) []ecoRef {
	if m.selectedEco() != nil {
		return e.refs
	}
	var refs []ecoRef
	id := e.project().project.Ecosystem
	for _, p := range m.eco.projects {
		if p.project.Ecosystem != id {
			continue
		}
		for i, dep := range p.project.Dependencies {
			if samePackage(id, dep.Name, e.Dep.Name) {
				refs = append(refs, ecoRef{p, i})
			}
		}
	}
	return refs
}

func (m *App) confirmEcoRemove(row packageRow) ui.Effect {
	if problem := ecoRemoveRefusal(m.ecoRemoveRefs(row.eco)); problem != "" {
		return m.refusalStatus("Not removed", problem)
	}
	if (m.actionBusy() || m.manifestConflict(refManifests(m.ecoRemoveRefs(row.eco))) != "") && !m.workspaceStale {
		return m.queueRemoveConfirm(row)
	}
	if !m.canMutate() {
		return nil
	}
	m.confirmRemove = newConfirmRemove(m, row.name)
	m.confirmRemove.ecoRefs = m.ecoRemoveRefs(row.eco)
	m.ctx.StatusLine = ""
	return nil
}

// ecoRemoveRefusal is why d removes nothing of refs, known before asking
// (ecosystem.RemoveRefusals): every declaration the removal would remove
// itself is refused. The first one's reason is given.
func ecoRemoveRefusal(refs []ecoRef) string {
	first := ""
	for i, ref := range refs {
		if removedWith(refs, i) {
			continue
		}
		refusals, ok := ref.project.adapter.(ecosystem.RemoveRefusals)
		if !ok {
			return ""
		}
		reason := refusals.RemoveRefusal(ref.project.project, ref.index)
		if reason == "" {
			return ""
		}
		if first == "" {
			first = reason
		}
	}
	return first
}

func (m *App) removeEcoPackage(name string, refs []ecoRef) ui.Effect {
	if (m.actionBusy() || m.manifestConflict(refManifests(refs)) != "") && !m.workspaceStale {
		return m.queueRemove(name, refs)
	}
	if !m.canMutate() {
		return nil
	}
	start := fmt.Sprintf("Removing %s (%s)", name, plural(len(refs), "declaration"))
	m.editKey, m.editTitle = "d", "remove "+name
	projects, dir := m.eco.projects, m.projectDir
	return m.writeEcoChanges("Not removed", start, name, func(ctx context.Context) ecoWrite {
		plan, err := planEcoRemove(ctx, refs, projects)
		if err != nil {
			return ecoWrite{problem: err.Error()}
		}
		changes := plan.changes()
		if len(changes) == 0 {
			if plan.refused > 0 {
				return ecoWrite{problem: strings.TrimSuffix(plan.refusal, ".")}
			}
			return ecoWrite{notice: name + " unchanged"}
		}
		hint := ecoLockfileHint(plan.touched, changes, plan.locked...)
		refused, refusal, touched, lockLeft := plan.refused, plan.refusal, plan.touched, append(slices.Clip(plan.warnings), lockNotesAt(dir, plan.lockLeft, plan.lockLeftFiles)...)
		stays, removed := plan.stayNotes(), len(touched)-len(plan.stays)
		return ecoWrite{changes: changes, restores: slices.ContainsFunc(touched, workspaceRestore), eco: refs[0].project.project.Ecosystem, touched: touched, locked: plan.locked, summary: func(changed int) string {
			summary := mutationSummary("remove", name, "", changed, 0)
			if changed > 0 {
				if len(stays) > 0 && removed == 0 {
					summary = fmt.Sprintf("✓ %s (%s)", stays[0], plural(changed, "file"))
				} else if len(stays) > 0 {
					summary += "; " + stays[0]
				}
				if refused > 0 {
					summary += fmt.Sprintf("; %d not removed: %s", refused, strings.TrimSuffix(refusal, "."))
				}
				for _, note := range lockLeft {
					summary += "; " + note
				}
				summary += hint
			}
			return summary
		}}
	})
}

// --- / add ---

// addEcoPackage declares name at version in kind in each target.
func (m *App) addEcoPackage(name, version, kind string, targets []*ecoProject) ui.Effect {
	kinds := make([]string, len(targets))
	for i := range kinds {
		kinds[i] = kind
	}
	return m.addEcoPackageKinds(name, version, kinds, targets)
}

// addEcoPackageKinds is addEcoPackage with each target's own kind.
func (m *App) addEcoPackageKinds(name, version string, kinds []string, targets []*ecoProject) ui.Effect {
	var manifests []string
	for _, p := range targets {
		manifests = append(manifests, p.project.Manifest)
	}
	if (m.actionBusy() || m.manifestConflict(manifests) != "") && !m.workspaceStale {
		return m.queueAdd(name, version, kinds, targets)
	}
	if !m.canMutate() {
		return m.noticeStatus("Wait for the save or workspace reload to finish")
	}
	from := m.eco.addFrom
	written := version
	if from != "" {
		written += " from " + from
	}
	// Remember the edit for the next lockfile update before planning it. A
	// target the adapter refuses keeps an extra name here, which matches no
	// declaration of that project and so changes nothing.
	if m.eco.edited == nil {
		m.eco.edited = pendingChanges{}
	}
	for i, p := range targets {
		m.eco.edited.addName(p.project.Manifest, name, kinds[i])
	}
	start := fmt.Sprintf("Adding %s %s (%s)", name, written, plural(len(targets), "project"))
	m.editKey, m.editTitle = "/", "add "+name
	source, sourceName, projects, dir := m.eco.addSource, m.eco.addSourceName, m.eco.projects, m.projectDir
	return m.writeEcoChanges("Not added", start, name, func(ctx context.Context) ecoWrite {
		req := addRequest{name: name, source: from, targets: targets, kinds: kinds}
		req.leave(func(i int) error { return ecoAddSourceProblem(targets[i], source, sourceName, name, version) })
		newSections := req.place()
		if len(req.targets) == 0 {
			return ecoWrite{problem: req.left[0].err.Error()}
		}
		if _, err := req.read(ctx, version); err != nil {
			return ecoWrite{problem: err.Error()}
		}
		unasked, err := req.check(ctx, version)
		if err != nil {
			return ecoWrite{problem: err.Error()}
		}
		unasked = append(unasked, req.raise(ctx, version, projects)...)
		written := strings.Replace(written, version, req.versionsIn(version), 1)
		unasked = append(unasked, req.unmet(ctx, version, projects)...)
		plan, err := req.plan(ctx, version, projects)
		if err != nil {
			return ecoWrite{problem: err.Error()}
		}
		changes := plan.changes()
		if len(changes) == 0 {
			if plan.refused > 0 {
				return ecoWrite{problem: strings.TrimSuffix(plan.refusal, ".")}
			}
			return ecoWrite{notice: name + " unchanged"}
		}
		hint := ecoLockfileHint(plan.touched, changes, plan.locked...)
		refused, refusal, touched, lockLeft := plan.refused, plan.refusal, plan.touched, append(slices.Clip(plan.warnings), lockNotesAt(dir, plan.lockLeft, plan.lockLeftFiles)...)
		for _, p := range req.targets {
			if note := newSections[p]; note != "" {
				unasked = append(unasked, note)
			}
		}
		lockLeft = append(unasked, lockLeft...)
		raises := raisesNote(targets[0].adapter, changes, name)
		verb, written := "add", written
		if section := movedTo(req.targets, req.kinds, changes, name); section != "" {
			verb, written = "move", section
		}
		return ecoWrite{changes: changes, selects: name, restores: slices.ContainsFunc(touched, workspaceRestore), eco: targets[0].project.Ecosystem, touched: touched, locked: plan.locked, summary: func(changed int) string {
			summary := mutationSummary(verb, name, written, changed, 0)
			if changed > 0 {
				if raises != "" {
					summary += "; " + raises
				}
				if refused > 0 {
					summary += fmt.Sprintf("; %d not added: %s", refused, strings.TrimSuffix(refusal, "."))
				}
				for _, note := range lockLeft {
					summary += "; " + note
				}
				summary += hint
			}
			return summary
		}}
	})
}

// movedTo is the section changes moved name to, when they moved it from
// another one in every manifest of targets they write (ecosystem.SectionMover).
func movedTo(targets []*ecoProject, kinds []string, changes []edit.Change, name string) string {
	section := ""
	for i, p := range targets {
		at := slices.IndexFunc(changes, func(c edit.Change) bool { return samePath(c.Path, p.project.Manifest) })
		if at < 0 {
			continue
		}
		mover, ok := p.adapter.(ecosystem.SectionMover)
		if !ok || !mover.Moved(changes[at], name) || section != "" && section != kinds[i] {
			return ""
		}
		section = kinds[i]
	}
	return section
}

// ecoAddSourceProblem refuses an add when a target's configuration may
// not take name from source, the registry the search found it on, which
// the configuration calls sourceName (ecosystem.SourceGate). Search from
// All Projects offers what any project may use, so each target is checked.
// It reads configuration only. version is empty before one is chosen.
func ecoAddSourceProblem(p *ecoProject, source, sourceName, name, version string) error {
	gate, ok := p.adapter.(ecosystem.SourceGate)
	if source == "" || !ok || gate.MaySupply(p.project, source, name) {
		return nil
	}
	return fmt.Errorf("%s may not use source %s for %s; see its %s configuration", ecoProjectName(p), cmp.Or(sourceName, logging.RedactURL(source)), strings.TrimSpace(name+" "+version), p.adapter.Info().DisplayName)
}

// addName records a dependency guget declared in manifest, for the next
// lockfile update.
func (c pendingChanges) addName(manifest, name, kind string) {
	if c[manifest] == nil {
		c[manifest] = make(map[string]bool)
	}
	c[manifest][pendingKey(ecosystem.Dependency{Name: name, Kind: kind})] = true
}

// chooseEcoKind continues an add once its projects and version are chosen: the
// place to add to, when the first project offers more than one, then the write.
// An adapter's AddPlaces may read the manifest (pyproject.toml groups, a
// Gradle script), so it runs in an effect while the status line says so. back
// is where esc goes from the places.
func (m *App) chooseEcoKind(name, version string, targets []*ecoProject, back func() ui.Effect) ui.Effect {
	pm, err := packageManagerOf(targets[0].adapter)
	if err != nil {
		return m.refusalStatus("Not added", err.Error())
	}
	m.eco.placesRequest = m.nextRequestID()
	msg := ecoPlacesMsg{requestID: m.eco.placesRequest, name: name, version: version, targets: targets, back: back}
	project := targets[0].project
	m.setStatus("Finding where "+name+" can be added...", false)
	return func() ui.Event {
		msg.places = pm.AddPlaces(project)
		return msg
	}
}

// ecoPlacesMsg carries the places an add can write to, and the add they
// continue. With chosen set, the place is chosen and targetPlaces are each
// target's places, to find each one's own place (addKinds).
type ecoPlacesMsg struct {
	requestID     int
	name, version string
	targets       []*ecoProject
	places        []ecosystem.AddPlace // the first target's
	back          func() ui.Effect
	chosen        *addPlace
	targetPlaces  [][]ecosystem.AddPlace
	// declared is the search result chosen when the selected project already
	// has the package: places say whether it has another section to go to.
	declared *ecoSearchResult
}

// addPlace is the place chosen for an add, among the places the first
// target offers: kind, which is that project's default place when
// isDefault.
type addPlace struct {
	kind      string
	isDefault bool
}

// addKinds are the kinds each target takes the add in, from the places it
// offers: its own default when the chosen place was the default one, as
// the CLI's add takes each project's default; otherwise the chosen kind,
// and the add leaves a target without it (addRequest.place). So a
// project under central package management gets its version in its own
// Directory.Packages.props, and one without it a PackageReference.
func addKinds(chosen addPlace, targetPlaces [][]ecosystem.AddPlace) []string {
	kinds := make([]string, len(targetPlaces))
	for i, places := range targetPlaces {
		kinds[i] = chosen.kind
		if chosen.isDefault && len(places) > 0 {
			kinds[i] = places[0].Kind
			continue
		}
		for _, place := range places {
			if strings.EqualFold(place.Kind, chosen.kind) {
				kinds[i] = place.Kind
				break
			}
		}
	}
	return kinds
}

// addInPlaces continues an add whose place is chosen: each target's places
// are read in an effect, as chooseEcoKind reads the first one's, and each
// target gets its own place for the choice (addKinds).
func (m *App) addInPlaces(name, version string, chosen addPlace, targets []*ecoProject) ui.Effect {
	managers := make([]ecosystem.PackageManager, len(targets))
	projects := make([]ecosystem.Project, len(targets))
	for i, p := range targets {
		pm, err := packageManagerOf(p.adapter)
		if err != nil {
			return m.refusalStatus("Not added", err.Error())
		}
		managers[i], projects[i] = pm, p.project
	}
	m.eco.placesRequest = m.nextRequestID()
	msg := ecoPlacesMsg{requestID: m.eco.placesRequest, name: name, version: version, targets: targets, chosen: &chosen}
	if len(targets) > 1 {
		m.setStatus("Finding where "+name+" can be added...", false)
	}
	return func() ui.Event {
		msg.targetPlaces = make([][]ecosystem.AddPlace, len(targets))
		for i, pm := range managers {
			msg.targetPlaces[i] = pm.AddPlaces(projects[i])
		}
		return msg
	}
}

// handleEcoPlaces asks for the place to add to, when there is a choice,
// and continues the add. A place in another file than the manifest names
// that file.
func (m *App) handleEcoPlaces(msg ecoPlacesMsg) ui.Effect {
	if msg.requestID != m.eco.placesRequest {
		return nil
	}
	m.eco.placesRequest = 0
	if msg.declared != nil {
		switch {
		case !m.search.active || !m.search.fetchingVersion:
			return nil
		case len(msg.places) < 2:
			return m.search.alreadyInProject(msg.declared.Name)
		}
		return m.search.versionsOf(*msg.declared)
	}
	m.ctx.StatusLine, m.ctx.StatusIsErr = "", false
	name, version, targets, places := msg.name, msg.version, msg.targets, msg.places
	if msg.chosen != nil {
		return m.addEcoPackageKinds(name, version, addKinds(*msg.chosen, msg.targetPlaces), targets)
	}
	if len(places) == 0 {
		return m.refusalStatus("Not added", ecoProjectName(targets[0])+" offers no section to add a package to")
	}
	if len(places) == 1 {
		return m.addInPlaces(name, version, addPlace{kind: places[0].Kind, isDefault: true}, targets)
	}
	items := make([]ecoChoiceItem, len(places))
	for i, place := range places {
		var notes []string
		if i == 0 {
			notes = append(notes, "default")
		}
		if declaresIn(targets[0], name, place.Kind) {
			notes = append(notes, "declares "+name)
		}
		if place.File != "" && place.File != targets[0].project.Manifest {
			notes = append(notes, m.relativePath(place.File))
		}
		if place.Description != "" {
			notes = append(notes, place.Description)
		}
		items[i] = ecoChoiceItem{label: place.Kind, note: strings.Join(notes, " · ")}
	}
	m.ecoChoice = newEcoChooser(m, "Add as", name+" "+version, items, false, func(chosen []int) ui.Effect {
		return m.addInPlaces(name, version, addPlace{kind: places[chosen[0]].Kind, isDefault: chosen[0] == 0}, targets)
	})
	m.ecoChoice.back = msg.back
	return nil
}

// chooseAddTargets continues an add of the search result name, of ecosystem
// id: which projects get it, when several can take it, then its versions for
// them (awaitAdd). The search stays open when nothing is asked.
func (m *App) chooseAddTargets(name, source string, id ecosystem.ID) ui.Effect {
	if selected := m.selectedEco(); selected != nil {
		if err := addRefusal(selected); err != nil {
			m.search.fetchingVersion = false
			m.search.closeOverlay()
			return m.refusalStatus("Not added", err.Error())
		}
		return m.awaitAdd(name, source, []*ecoProject{selected})
	}
	var candidates, open []*ecoProject
	var items []ecoChoiceItem
	var refused error
	for _, p := range m.eco.projects {
		// Imported files hold versions for projects, not references; a
		// LibMan library list can share its folder's .NET project file.
		if p.project.Ecosystem != id || p.project.Imported || (id != ecosystem.NuGet && isProjectFile(filepath.Base(p.project.Manifest))) {
			continue
		}
		item := ecoChoiceItem{label: ecoProjectName(p), note: m.relativePath(p.project.Manifest)}
		if _, err := chooseSource(p, m.eco.addFrom); err != nil {
			item.disabled = true
			item.note = "no " + m.eco.addFrom + " source"
		} else if err := addRefusal(p); err != nil {
			refused, item.disabled = err, true
			item.note = "packages.config"
		} else {
			open = append(open, p)
			if declares(p, name) {
				// It may take the package in another section, as add --kind does.
				item.note = "declares " + name
			}
		}
		candidates = append(candidates, p)
		items = append(items, item)
	}
	switch len(open) {
	case 0:
		m.search.fetchingVersion = false
		m.search.closeOverlay()
		if refused != nil {
			return m.refusalStatus("Not added", refused.Error())
		}
		return m.errorStatus("▲ no " + m.ecosystemName(id) + " project has a " + m.eco.addFrom + " source")
	case 1:
		return m.awaitAdd(name, source, open)
	}
	m.search.fetchingVersion = false
	m.search.closeOverlay()
	m.ecoChoice = newEcoChooser(m, "Add to projects", name, items, true, func(chosen []int) ui.Effect {
		var picked []*ecoProject
		for _, i := range chosen {
			picked = append(picked, candidates[i])
		}
		return m.awaitAdd(name, source, picked)
	})
	m.ecoChoice.waits, m.ecoChoice.back = true, m.reopenSearch
	return nil
}

// --- t and T: dependencies ---

// openEcoDeps lists what the row's version declares (t).
func (m *App) openEcoDeps(row packageRow) ui.Effect {
	if problem := ecoLookupRefusal(row); problem != "" {
		return m.refusalStatus("No tree", problem)
	}
	e := row.eco
	version := e.Current
	if version == "" {
		version = e.Dep.Resolved
	}
	if version == "" {
		version = e.versioning().Floor(e.Dep.EffectiveSpec)
	}
	if version == "" {
		return m.refusalStatus("No tree", row.name+" has no single version to read dependencies of")
	}
	m.ctx.StatusLine = ""
	m.depTree = newDepTreeOverlay(m, row.name+" "+version, true)
	p, name, requestID, ctx := e.project(), e.Dep.Name, m.depTree.requestID, m.depTree.ctx
	return func() ui.Event {
		pm, err := packageManagerOf(p.adapter)
		if err != nil {
			return ecoTreeReadyMsg{requestID: requestID, err: err}
		}
		deps, err := pm.Dependencies(ctx, p.project, name, version)
		if err != nil {
			return ecoTreeReadyMsg{requestID: requestID, err: err}
		}
		return ecoTreeReadyMsg{requestID: requestID, render: func(width int) string { return m.renderEcoDeps(deps, width) }}
	}
}

// graphPackage is the package T opens on: the package list's, unless the
// keys are in the Projects panel, where its cursor is only where it was
// left.
func (m *App) graphPackage() (packageRow, bool) {
	if m.focus == focusProjects {
		return packageRow{}, false
	}
	return m.selectedPackageRow()
}

// openEcoGraph shows the selected project's resolved graph (T), with the
// cursor on graphPackage when the graph has it, else on nothing.
// Once the graph is shown, its transitive packages are assessed in the
// background: the vulnerable ones are marked, and the cursor's fix plan
// shows under the drawing.
//
// T is one entry of the history, "T  dependency graph App.csproj", with
// the steps of its work as its steps, and what it found as its note.
func (m *App) openEcoGraph(p *ecoProject) ui.Effect {
	if p.project.Imported {
		return m.refusalStatus("No graph", ecoProjectName(p)+" is imported by projects; select one of them")
	}
	return m.showEcoGraph(p, graphPackageID{})
}

// showEcoGraph opens p's graph with the cursor on the package fixed, or for
// "", when T is pressed, on graphPackage and with a history entry.
func (m *App) showEcoGraph(p *ecoProject, fixed graphPackageID) ui.Effect {
	m.ctx.StatusLine = ""
	m.depTree = newDepTreeOverlay(m, ecoProjectName(p), true)
	m.depTree.target = m.workspacePath(p.project.Manifest)
	m.depTree.draws, m.depTree.project = true, ecoProjectKey(p)
	requestID, ctx, selected := m.depTree.requestID, m.depTree.ctx, fixed.name
	if fixed.name == "" {
		ctx = m.startGraphAction("dependency graph " + ecoProjectName(p))
		if row, ok := m.graphPackage(); ok && row.eco.project() == p {
			selected = row.eco.Dep.Name
		}
	}
	command, declares := m.graphFixCommand(p), m.graphDeclares(ecoProjectKey(p))
	root, declared, moves := m.projectDir, declaredVulnerable(p), m.declaredMoves(p)
	return func() ui.Event {
		pm, err := packageManagerOf(p.adapter)
		if err != nil {
			return ecoTreeReadyMsg{requestID: requestID, err: err}
		}
		g, err := pm.Graph(ctx, p.project)
		if err != nil {
			return ecoTreeReadyMsg{requestID: requestID, err: err}
		}
		if len(g.Nodes) == 0 {
			return noPackagesMsg(requestID)
		}
		src := projectGraphModel(g, p.project.Ecosystem)
		src.markVulnerable(g, p.project.Ecosystem, nil, declared)
		start := -1
		if selected != "" {
			start = src.find(graphPackageID{p.project.Ecosystem, selected})
		}
		gv := newGraphView(src, start)
		gv.base, gv.root, gv.problem, gv.moves = ecoProjectName(p)+graphQuality(g), root, graphProblem(g), moves
		gv.declares = declares
		assess := func() ui.Event {
			report := assessEcoTransitive(ctx, p, g)
			if ctx.Err() != nil {
				return nil
			}
			fixes := map[int][]graphFix{}
			for _, f := range report.findings {
				fixes[f.node] = append(fixes[f.node], graphFix{command: command(src.nodes, p.project.Ecosystem, f.name), finding: f})
			}
			return ecoTreeReadyMsg{requestID: requestID, summary: transitiveSummary(report), vulnerable: report.vulnerable, fixes: fixes}
		}
		return ecoTreeReadyMsg{requestID: requestID, next: assess, graph: gv}
	}
}

// openWorkspaceGraph shows the graph of every project in the Projects
// panel (T on All Projects): the projects are its roots, each requiring
// the packages it declares, and a package at one version is one node, so
// a package several projects share shows which. The cursor starts on
// graphPackage, or on nothing. The projects' transitive packages are
// then assessed, one project after another.
func (m *App) openWorkspaceGraph() ui.Effect {
	projects := m.graphProjects("")
	if len(projects) == 0 {
		return m.refusalStatus("No graph", "this workspace has no projects")
	}
	return m.showWorkspaceGraph(projects, graphPackageID{})
}

// showWorkspaceGraph is showEcoGraph for the graph of all of projects.
func (m *App) showWorkspaceGraph(projects []*ecoProject, fixed graphPackageID) ui.Effect {
	m.ctx.StatusLine = ""
	m.depTree = newDepTreeOverlay(m, "All Projects", true)
	m.depTree.draws = true
	requestID, ctx := m.depTree.requestID, m.depTree.ctx
	selProject, selected := -1, ""
	if fixed.name == "" {
		ctx = m.startGraphAction("dependency graph All Projects")
		if row, ok := m.graphPackage(); ok {
			selProject, selected = slices.Index(projects, row.eco.project()), row.eco.Dep.Name
		}
	}
	command, declares := m.graphFixCommand(nil), m.graphDeclares("")
	declared := make([][]string, len(projects))
	for i, p := range projects {
		declared[i] = declaredVulnerable(p)
	}
	root, moves := m.projectDir, m.declaredMoves(projects...)
	return func() ui.Event {
		gps := make([]graphProject, len(projects))
		graphs, errs := readGraphs(ctx, projects)
		for i, p := range projects {
			gps[i] = graphProject{name: ecoProjectName(p), id: p.project.Ecosystem, ecosystemName: p.adapter.Info().DisplayName, manifest: p.project.Manifest, graph: graphs[i]}
			if errs[i] != nil {
				gps[i].unread, gps[i].why = true, logging.RedactCredentials(noGraphWhy(errs[i]))
			}
		}
		if ctx.Err() != nil {
			return nil
		}
		src, at := workspaceGraphModel(gps)
		for i, gp := range gps {
			if !gp.unread {
				src.markVulnerable(gp.graph, gp.id, at[i], declared[i])
			}
		}
		start := -1
		if fixed.name != "" {
			start = src.find(fixed)
		}
		if selProject >= 0 && at[selProject] != nil {
			for i, n := range gps[selProject].graph.Nodes {
				if samePackage(gps[selProject].id, n.Name, selected) {
					start = at[selProject][i]
					break
				}
			}
		}
		gv := newGraphView(src, start)
		gv.base, gv.root, gv.moves = "All Projects", root, moves
		gv.declares = declares
		for _, gp := range gps {
			if gp.unread {
				gv.unread = append(gv.unread, gp.name)
			} else if graphProblem(gp.graph) != "" {
				gv.partial++
			}
		}
		assess := func() ui.Event {
			var total ecoTransitiveReport
			vulnerable, fixes := map[int]bool{}, map[int][]graphFix{}
			for i, p := range projects {
				if gps[i].unread {
					continue
				}
				report := assessEcoTransitive(ctx, p, gps[i].graph)
				if ctx.Err() != nil {
					return nil
				}
				total.assessed += report.assessed
				total.failed += report.failed
				total.unplanned += report.unplanned
				total.findings = append(total.findings, report.findings...)
				for node := range report.vulnerable {
					vulnerable[at[i][node]] = true
				}
				for _, f := range report.findings {
					node := at[i][f.node]
					fixes[node] = append(fixes[node], graphFix{project: gps[i].name, command: command(src.nodes, p.project.Ecosystem, f.name), finding: f})
				}
			}
			return ecoTreeReadyMsg{requestID: requestID, summary: transitiveSummary(total), vulnerable: vulnerable, fixes: fixes}
		}
		return ecoTreeReadyMsg{requestID: requestID, next: assess, graph: gv}
	}
}

// declaredVulnerable names the packages p declares whose version in use has
// a vulnerability, as its rows show.
func declaredVulnerable(p *ecoProject) []string {
	var out []string
	for i, dep := range p.project.Dependencies {
		var advisories []ecosystem.Advisory
		if i < len(p.assessments) {
			advisories = p.assessments[i].Advisories
		}
		if i < len(p.installedAdvisories) && len(p.installedAdvisories[i]) > 0 {
			advisories = p.installedAdvisories[i]
		}
		if slices.ContainsFunc(advisories, ecosystem.Advisory.Vulnerability) {
			out = append(out, dep.Name)
		}
	}
	return out
}

// declaredMove is what the package list can do for a package a project
// declares.
type declaredMove struct {
	ecosystem ecosystem.ID
	name      string
	by        moveBy
}

// moveBy orders the ways to move a package, the easiest last.
type moveBy int

const (
	moveNone     moveBy = iota // nothing newer
	moveReadOnly               // guget cannot edit the declaration
	moveUnknown                // its versions are not known
	moveByHand                 // past a range guget cannot rewrite
	movePick                   // only v, with a version the user picks
	moveAsk                    // u, which asks to move a pin or go past a hold
	moveUpdate                 // u
)

// declaredMoves are the ways to move each vulnerable package projects
// declare, from its row in the package list, or its own when a filter hides
// that.
func (m *App) declaredMoves(projects ...*ecoProject) []declaredMove {
	shown := map[ecoRef]*model.Row{}
	for i := range m.packages.rows {
		if e := m.packages.rows[i].eco; e != nil {
			for _, ref := range e.refs {
				shown[ref] = &e.Row
			}
		}
	}
	var out []declaredMove
	for _, p := range projects {
		vulnerable := declaredVulnerable(p)
		for i, dep := range p.project.Dependencies {
			if !slices.Contains(vulnerable, dep.Name) {
				continue
			}
			ref := ecoRef{project: p, index: i}
			row := shown[ref]
			if row == nil {
				own := rowOf([]ecoRef{ref})
				row = &own
			}
			out = append(out, declaredMove{ecosystem: p.project.Ecosystem, name: dep.Name, by: moveOf(row)})
		}
	}
	return out
}

// moveOf is how row's package can move to a newer version.
func moveOf(row *model.Row) moveBy {
	newer := func(v ecosystem.PublishedVersion) bool {
		return ecosystem.Newer(row.Versioning(), v.Version, row.Current)
	}
	switch {
	case !slices.ContainsFunc(row.Refs, func(ref model.Ref) bool { return ref.Dependency().Edit.Supported }):
		return moveReadOnly
	case row.UpdateTo() == "" && row.PastHold != "" && row.BoundHold():
		return moveByHand
	case row.UpdateTo() == "" && row.PastHold != "",
		row.UpdateTo() != "" && slices.ContainsFunc(row.Refs, func(ref model.Ref) bool { return ref.Dependency().Pinned }):
		return moveAsk
	case row.UpdateTo() != "":
		return moveUpdate
	case row.Stable != "" || row.HeldBack:
		return movePick
	case row.State != model.Assessed || row.Assessment == nil || len(row.Assessment.Versions) == 0 || row.Current == "":
		return moveUnknown
	case slices.ContainsFunc(row.Assessment.Versions, newer):
		return movePick
	}
	return moveNone
}

// noGraphWhy is why a project has no graph, short enough for the caption:
// for one that is not restored, why guget has no estimate.
func noGraphWhy(err error) string {
	var notRestored *nuget.NotRestoredError
	if errors.As(err, &notRestored) && notRestored.Estimate != "" {
		return notRestored.Estimate
	}
	return err.Error()
}

// startGraphAction starts T's history entry, held while its work runs,
// and returns the context its work runs under.
func (m *App) startGraphAction(name string) context.Context {
	action := m.actionFor(name)
	action.Hold()
	m.depTree.action = action
	m.depTree.ctx = history.WithAction(m.depTree.ctx, action)
	return m.depTree.ctx
}

// selectedPackageRow is the package under the list's cursor, if any.
func (m *App) selectedPackageRow() (packageRow, bool) {
	if m.packages.cursor < len(m.packages.rows) {
		if row := m.packages.rows[m.packages.cursor]; row.eco != nil {
			return row, true
		}
	}
	return packageRow{}, false
}

// noPackagesMsg is T's answer for a graph without packages.
func noPackagesMsg(requestID int) ecoTreeReadyMsg {
	return ecoTreeReadyMsg{requestID: requestID, summary: "no packages", render: func(int) string { return styleMuted.Render("(no packages)") }}
}

func (m *App) handleEcoTreeReady(msg ecoTreeReadyMsg) ui.Effect {
	s := &m.depTree
	if !s.active || msg.requestID != s.requestID {
		return nil
	}
	s.loading = false
	// More work for the overlay keeps its spinner turning (spinnerTick).
	s.pending = msg.err == nil && msg.next != nil
	s.err, s.notice = msg.err, false
	if msg.err != nil {
		problem := logging.RedactCredentials(msg.err.Error())
		var notRestored *nuget.NotRestoredError
		if errors.As(msg.err, &notRestored) {
			// Guget's own words name the project and the cause; its key
			// for restore is r.
			problem += ". Press r to restore it, then T again."
			// An expected state with a way forward, not an error.
			s.notice = true
		}
		s.err = fmt.Errorf("%s", problem)
		if s.notice {
			// The history keeps guget's sentence, not the output of
			// the command that found the project unrestored.
			m.endTreeAction(s, history.Succeeded, problem)
		} else {
			m.endTreeAction(s, history.Failed, problem)
		}
	} else if msg.next == nil {
		m.endTreeAction(s, history.Running, msg.summary)
	}
	if msg.title != "" {
		s.title = msg.title
	}
	if msg.graph != nil && s.gv == nil {
		// The drawing takes the screen's width.
		s.gv = msg.graph
		s.basePct = 100
		s.app.relayout()
	}
	if msg.vulnerable != nil && s.gv != nil {
		s.gv.setVulnerable(msg.vulnerable, msg.fixes)
	}
	if msg.render != nil {
		render := msg.render
		s.ecoRender = func() string { return render(s.vp.Width()) }
		s.content = s.ecoRender()
	}
	s.refreshContent()
	if msg.err != nil {
		return nil
	}
	if msg.vulnerable != nil {
		// The marks widen their names: the view is laid out again.
		return ui.Batch(msg.next, s.startLayout())
	}
	return msg.next
}

// endTreeAction ends T's history entry, once, with text as its last note:
// as its steps add up (Running), as an expected state that text explains
// (Succeeded, which drops a failed command's output: history.Settle),
// failed, or stopped.
func (m *App) endTreeAction(s *depTreeOverlay, outcome history.Outcome, text string) {
	action := s.action
	if action == nil {
		return
	}
	s.action = nil
	switch outcome {
	case history.Succeeded:
		action.Settle()
	case history.Stopped:
		action.Finish(history.Stopped)
	}
	m.logActionEnd(action, text, outcome == history.Failed)
}

// transitiveCheckingLine heads T's tree while its transitive packages are
// checked for vulnerabilities.
func (m *App) transitiveCheckingLine() string {
	return m.ctx.Spinner.View() + " " + styleMuted.Render("Checking transitive packages for vulnerabilities...")
}

// renderEcoDeps lists declared dependencies by section, as t shows a NuGet
// package's dependency groups.
func (m *App) renderEcoDeps(deps []ecosystem.DeclaredDependency, width int) string {
	if len(deps) == 0 {
		return styleMuted.Render("(no dependencies)")
	}
	var kinds []string
	byKind := map[string][]ecosystem.DeclaredDependency{}
	for _, dep := range deps {
		kind := dep.Kind
		if kind == "" {
			kind = "dependencies"
		}
		if _, seen := byKind[kind]; !seen {
			kinds = append(kinds, kind)
		}
		byKind[kind] = append(byKind[kind], dep)
	}
	// The name column gets what the widest requirement leaves, so a long
	// name is cut before its requirement is.
	nameW, specW := 20, len("any")
	for _, dep := range deps {
		nameW = max(nameW, text.StringWidth(dep.Name))
		specW = max(specW, text.StringWidth(dep.Spec))
	}
	nameW = min(nameW+2, max(10, width-4-specW))
	var sb strings.Builder
	for _, kind := range kinds {
		sb.WriteString(styleAccentBold.Render("["+kind+"]") + "\n")
		for _, dep := range byKind[kind] {
			icon, iconStyle := " ", styleMuted
			if row := m.rowByName(dep.Name); row != nil {
				icon, iconStyle = row.statusIcon(), row.statusStyle()
			}
			spec := dep.Spec
			if spec == "" {
				spec = "any"
			}
			line := "  " + iconStyle.Render(icon) + " " + styleText.Render(padRight(truncate(dep.Name, max(1, nameW-1)), nameW)) + styleSubtle.Render(spec)
			if dep.Condition != "" {
				line += styleMuted.Render("  " + dep.Condition)
			}
			sb.WriteString(clipStyled(line, max(1, width)) + "\n")
		}
		sb.WriteString("\n")
	}
	return sb.String()
}

// --- n: release notes ---

func (m *App) openEcoReleaseNotes(row packageRow) ui.Effect {
	if problem := ecoLookupRefusal(row); problem != "" {
		return m.refusalStatus("No release notes", problem)
	}
	return m.awaitEcoPackage("notes", row, row.eco.project(), row.eco.Dep.Source, row.eco.Dep.Name)
}

// openEcoReleaseNotesWith shows the GitHub releases of the package's
// repository, and the registry's own notes when the adapter is a
// NotesSource, or says where its notes may be when it has neither.
func (m *App) openEcoReleaseNotesWith(row packageRow, info ecosystem.PackageInfo) ui.Effect {
	p := row.eco.project()
	notes, _ := p.adapter.(ecosystem.NotesSource)
	owner, repo := releasenotes.ParseGitHubRepo(info.Repository)
	if owner == "" {
		owner, repo = releasenotes.ParseGitHubRepo(info.Homepage)
	}
	if (owner == "" || repo == "") && notes == nil {
		name := row.name
		switch page := p.adapter.PackageURL(row.eco.Dep); {
		case info.Repository != "":
			return m.refusalStatus("No release notes", fmt.Sprintf("Guget reads release notes from GitHub releases; %s's repository is %s", name, logging.RedactURL(info.Repository)))
		case page != "":
			return m.refusalStatus("No release notes", fmt.Sprintf("%s names no GitHub repository; see %s", name, page))
		default:
			return m.refusalStatus("No release notes", name+" names no GitHub repository, where Guget reads release notes")
		}
	}
	name := info.Name
	if name == "" {
		name = row.name
	}
	req := releaseNotesRequest{
		name:         name,
		repositories: []string{info.Repository, info.Homepage},
		notes:        notes,
		project:      p.project,
	}
	for _, v := range listedVersions(info) {
		req.versions = append(req.versions, v.Version)
	}
	if len(req.versions) > 0 {
		req.latest = req.versions[0]
	}
	return m.showReleaseNotes(req)
}
