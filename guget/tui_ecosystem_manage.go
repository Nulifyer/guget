package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/nuget"
	"github.com/nulifyer/guget/internal/edit"
	"github.com/nulifyer/guget/internal/history"
	"github.com/nulifyer/guget/internal/logging"
	"github.com/nulifyer/guget/internal/model"
	"github.com/nulifyer/guget/internal/releasenotes"
	"github.com/nulifyer/guget/internal/remediation"
	ui "github.com/nulifyer/guget/internal/ui"
	text "github.com/nulifyer/guget/internal/ui/text"
)

// The keys that NuGet packages had alone (/ add, v, d, t, T, n) work on the
// projects of other ecosystems through each adapter's PackageManager. Their
// registry calls run off the event loop; the answers come back as messages.

// ecoPackageEntry is what the registries said about one package.
type ecoPackageEntry struct {
	info    *ecosystem.PackageInfo
	err     error
	loading bool
}

// ecoAwait is an action waiting for a package's registry data.
type ecoAwait struct {
	requestID int
	action    string // "versions" (v), "notes" (n), or "add" (/)
	row       packageRow
	project   *ecoProject
}

// ecoPackageMsg carries what Package returned. requestID continues the
// awaited action when it is still the latest; zero only fills the cache.
type ecoPackageMsg struct {
	key       string
	info      ecosystem.PackageInfo
	err       error
	requestID int
}

// ecoTreeReadyMsg carries an ecosystem's dependency list (t) or resolved
// graph (T), as the function that draws it at the overlay's width.
type ecoTreeReadyMsg struct {
	requestID int
	title     string
	render    func(width int) string
	err       error
	// next, when set, is more work for the same overlay: T assesses the
	// transitive packages after it shows the tree.
	next ui.Effect
	// summary ends T's history entry when its work is done: what the
	// assessment found.
	summary string
	// graph is T's drawn graph, ready to show; vulnerable are its nodes
	// the assessment found vulnerable.
	graph      *graphView
	vulnerable map[int]bool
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
// from is a source the project's manifest can name, or empty for the
// default. forAdd judges each version for a new declaration in p.
func fetchEcoPackageCmd(ctx context.Context, p *ecoProject, from, name, key string, requestID int, forAdd bool) ui.Effect {
	return func() ui.Event {
		var info ecosystem.PackageInfo
		var err error
		if forAdd {
			info, err = packageForAdd(ctx, p, from, name, "")
		} else {
			info, err = packageFrom(ctx, p, from, name)
		}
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
	fetch, send := fetchEcoPackageCmd(m.ecoContext(), p, "", dep.Name, key, 0, false), m.send
	go func() { send(fetch()) }()
}

// awaitEcoPackage runs action with the package's registry data: now when
// cached, or once it arrives.
func (m *App) awaitEcoPackage(action string, row packageRow, p *ecoProject, source, name string) ui.Effect {
	from := ""
	if action == "add" {
		from = m.eco.addFrom
	}
	key := ecoPackageKey(p, source, name)
	if from != "" {
		key = ecoPackageKey(p, strings.TrimSpace("from "+from+" "+source), name)
	}
	if _, judges := p.adapter.(ecosystem.AddAssessor); judges && action == "add" {
		// What this project can use, which the package's plain data lacks.
		key += " (add)"
	}
	if info := m.cachedEcoPackage(key); info != nil {
		return m.continueEcoAction(ecoAwait{action: action, row: row, project: p}, *info)
	}
	m.eco.awaiting = ecoAwait{requestID: m.nextRequestID(), action: action, row: row, project: p}
	if action != "add" {
		m.noticeStatus("Loading " + name + " from its registry...")
	}
	return fetchEcoPackageCmd(m.ecoContext(), p, from, name, key, m.eco.awaiting.requestID, action == "add")
}

func (m *App) handleEcoPackage(msg ecoPackageMsg) ui.Effect {
	if m.eco.packages == nil {
		m.eco.packages = map[string]*ecoPackageEntry{}
	}
	entry := &ecoPackageEntry{err: msg.err}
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
		if !m.search.active || !m.search.fetchingVersion {
			return nil
		}
		m.search.fetchingVersion = false
		if entry.err != nil {
			m.search.err = fmt.Errorf("%s", logging.RedactCredentials(entry.err.Error()))
			return nil
		}
		m.search.closeOverlay()
		m.search.input.Blur()
		return m.continueEcoAction(await, *entry.info)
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
		return m.openEcoVersionPicker(await.row, info)
	case "notes":
		return m.openEcoReleaseNotesWith(await.row, info)
	case "add":
		if m.search.active {
			m.search.fetchingVersion = false
			m.search.closeOverlay()
			m.search.input.Blur()
		}
		var targets []*ecoProject
		if selected := m.selectedEco(); selected != nil {
			targets = []*ecoProject{selected}
		}
		m.ecoPicker = newEcoVersionPicker(m, info, await.project)
		m.ecoPicker.addMode, m.ecoPicker.targets = true, targets
		return nil
	}
	return nil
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
	if len(info.Versions) == 0 {
		if hasUnlistedVersions(row.eco) {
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
// own, or with scopeAll every declaration of the package in its ecosystem,
// matched by name as All Projects merges rows. The plan counts and leaves
// out the read-only ones.
func (m *App) ecoScopeRefs(e *ecoRow, scope actionScope) []ecoRef {
	if scope != scopeAll {
		return e.refs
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
	v := e.versioning()
	skipPins := m.updateSkipsPins(scope)
	for _, ref := range refs {
		dep := ref.project.project.Dependencies[ref.index]
		if (dep.Pinned && skipPins) || !dep.Edit.Supported || dep.Held {
			continue // left where it is, or a hold: holdRefusal below
		}
		if _, ok := v.Rewrite(dep.EffectiveSpec, version); !ok {
			return m.refusalStatus("Not updated", fmt.Sprintf("%s names no version Guget can rewrite; edit %s in %s", dep.EffectiveSpec, dep.Name, filepath.Base(dep.VersionOwner)))
		}
	}
	up := chooseEcoUpdate(refs, model.UpdateOptions{SkipPins: skipPins, Downgrade: true}, func(r model.Row) (string, bool) {
		return versionUnlessAt(r, version), false
	})
	if len(up.edited) == 0 {
		return m.noticeStatus(up.nothingWritten(row.name, version))
	}
	if refusal := up.holdRefusal(m.relativePath); refusal != "" {
		return m.refusalStatus("Not updated", refusal)
	}
	key := "u"
	if scope == scopeAll {
		key = "U"
	} else {
		up.behind = behindNote(row.name, m.ecoScopeRefs(e, scopeAll), refs, up.edited, up.versions)
	}
	return m.confirmPins(row.name, version, "v", up, func() ui.Effect {
		// The history names the pick, not the key that applied it.
		m.editKey, m.editTitle = "v", row.name+" "+version
		return m.applyEcoUpdate(up, row.name, version, key, true)
	})
}

// applyEcoUpdate writes a chosen update of name, which wrote written, and
// reports it on the status line; key is the key that runs it again for a
// second entry in a file. follow keeps name selected after the reload, as
// the version picker does; otherwise the cursor keeps its row, as u does.
func (m *App) applyEcoUpdate(up ecoUpdate, name, written, key string, follow bool) ui.Effect {
	// Remember the edits for the next lockfile update. A write that fails
	// leaves an extra name here, which only widens that update.
	if m.eco.edited == nil {
		m.eco.edited = pendingChanges{}
	}
	touchedByUpdate(up.edited, m.eco.projects, m.eco.edited.add)
	if len(up.edited) > 0 {
		m.updating = &updatingPackage{name: name, ecosystem: up.edited[0].project.project.Ecosystem, manifests: refManifests(up.edited)}
	}
	projects := m.eco.projects
	skipped, loading, pinned, readOnly, capped := up.skipped, up.loading, up.pinned, up.readOnly, up.capped
	// What a (or v) wrote that a project's platforms cannot use: the
	// status says so, as the detail did before.
	unusable := up.unusableNote()
	for _, note := range []string{up.behind, up.unread} {
		if note != "" {
			unusable = strings.TrimPrefix(unusable+"; "+note, "; ")
		}
	}
	shared := up.sharedProperties(projects)
	var id ecosystem.ID
	if len(up.edited) > 0 {
		id = up.edited[0].project.project.Ecosystem
		// The update replaces a move of the package waiting for r: its
		// own move, or a manifest edit that goes past it.
		m.eco.moves = m.eco.moves.without(id, name, refManifests(up.edited))
	}
	start := fmt.Sprintf("Updating %s%s (%s)", name, toWritten(written), plural(len(up.edited), "declaration"))
	return m.writeEcoChanges("Not updated", start, name, func(ctx context.Context) ecoWrite {
		if err := up.makeChanges(ctx); err != nil {
			return ecoWrite{problem: err.Error()}
		}
		// The manifest edits leave their lockfiles behind, and a move
		// inside the declared spec waits for r: nothing runs a tool.
		touched := touchedByUpdate(up.changeRefs, projects, nil)
		hint := ecoLockfileHint(touched)
		again := up.again
		w := ecoWrite{changes: up.writes(), moves: up.moves, restores: slices.ContainsFunc(touched, workspaceRestore), touched: touched, eco: id}
		if follow {
			w.selects = name
		}
		if len(up.moves) > 0 {
			w.movesDone = lockfileMoveSummary(name, up.movedVersions, up.moves)
			if pinned > 0 {
				w.movesDone += "; " + pinsSkippedNote(pinned)
			}
		}
		w.summary = func(changed int) string {
			// Pins are counted as NuGet's update counts them, and the
			// status says what moves them.
			summary := mutationSummary("update", name, written, changed, pinned)
			if changed > 0 {
				if n := skipped - len(capped); n > 0 {
					summary += fmt.Sprintf("; %d already newer", n)
				}
				for _, note := range capped {
					summary += "; " + note
				}
				if loading > 0 {
					summary += fmt.Sprintf("; %d still loading", loading)
				}
				if shared != "" {
					summary += "; " + shared
				}
				if again > 0 {
					summary += fmt.Sprintf("; press %s again for %d more in the same file", key, again)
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
	// eco is the ecosystem of the package changed.
	eco ecosystem.ID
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
			return writeResultMsg{moves: w.moves, movesDone: w.movesDone, selection: selection, eco: w.eco}
		}
		if len(w.changes) == 0 {
			return writeResultMsg{notice: w.notice}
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
		}
	}
}

// ecoLockfileHint says how to make touched ready to build after an edit,
// after a status line: r restores (dotnet restore, npm install, uv sync),
// or R when more than one restore runs. An edit leaves a lockfile behind
// until then, and the hint says so: "; lockfile behind, r restores".
func ecoLockfileHint(touched []*ecoProject) string {
	if slices.ContainsFunc(touched, workspaceRestore) {
		// NuGet's projects need a restore to take an edit.
		return "; r restores"
	}
	behind := ""
	if slices.ContainsFunc(touched, func(p *ecoProject) bool { return p.project.Lockfile != "" }) {
		behind = " lockfile behind,"
	}
	switch steps := restoreRefreshes(touched, nil, nil); {
	case len(steps) == 1:
		return ";" + behind + " r restores"
	case len(steps) > 1:
		return ";" + behind + " R restores"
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
	return m.writeEcoChanges("Not removed", start, name, func(ctx context.Context) ecoWrite {
		plan, err := planEcoRemove(ctx, refs)
		if err != nil {
			return ecoWrite{problem: err.Error()}
		}
		if len(plan.changes) == 0 {
			if plan.refused > 0 {
				return ecoWrite{problem: strings.TrimSuffix(plan.refusal, ".")}
			}
			return ecoWrite{notice: name + " unchanged"}
		}
		hint := ecoLockfileHint(plan.touched)
		refused, refusal, again, touched := plan.refused, plan.refusal, plan.again, plan.touched
		return ecoWrite{changes: plan.changes, restores: slices.ContainsFunc(touched, workspaceRestore), eco: refs[0].project.project.Ecosystem, touched: touched, summary: func(changed int) string {
			summary := mutationSummary("remove", name, "", changed, 0)
			if changed > 0 {
				if refused > 0 {
					summary += fmt.Sprintf("; %d not removed: %s", refused, strings.TrimSuffix(refusal, "."))
				}
				if again > 0 {
					summary += fmt.Sprintf("; press d again for %d more in the same file", again)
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
	source, sourceName := m.eco.addSource, m.eco.addSourceName
	return m.writeEcoChanges("Not added", start, name, func(ctx context.Context) ecoWrite {
		if problem := ecoAddSourceProblem(targets, source, sourceName, name, version); problem != "" {
			return ecoWrite{problem: problem}
		}
		plan, err := planEcoAddFrom(ctx, targets, kinds, name, version, from)
		if err != nil {
			return ecoWrite{problem: err.Error()}
		}
		if len(plan.changes) == 0 {
			if plan.refused > 0 {
				return ecoWrite{problem: strings.TrimSuffix(plan.refusal, ".")}
			}
			return ecoWrite{notice: name + " unchanged"}
		}
		hint := ecoLockfileHint(plan.touched)
		refused, refusal, again, touched := plan.refused, plan.refusal, plan.again, plan.touched
		return ecoWrite{changes: plan.changes, selects: name, restores: slices.ContainsFunc(touched, workspaceRestore), eco: targets[0].project.Ecosystem, touched: touched, summary: func(changed int) string {
			summary := mutationSummary("add", name, written, changed, 0)
			if changed > 0 {
				if refused > 0 {
					summary += fmt.Sprintf("; %d not added: %s", refused, strings.TrimSuffix(refusal, "."))
				}
				if again > 0 {
					summary += fmt.Sprintf("; %d more share a file, add them again", again)
				}
				summary += hint
			}
			return summary
		}}
	})
}

// ecoAddSourceProblem refuses an add when a target's configuration may
// not take name from source, the registry the search found it on, which
// the configuration calls sourceName (ecosystem.SourceGate). Search from
// All Projects offers what any project may use, so each target is checked.
// It reads configuration only.
func ecoAddSourceProblem(targets []*ecoProject, source, sourceName, name, version string) string {
	if source == "" {
		return ""
	}
	if sourceName == "" {
		sourceName = logging.RedactURL(source)
	}
	for _, p := range targets {
		if gate, ok := p.adapter.(ecosystem.SourceGate); ok && !gate.MaySupply(p.project, source, name) {
			return fmt.Sprintf("%s may not use source %s for %s %s; see its %s configuration", ecoProjectName(p), sourceName, name, version, p.adapter.Info().DisplayName)
		}
	}
	return ""
}

// addName records a dependency guget declared in manifest, for the next
// lockfile update.
func (c pendingChanges) addName(manifest, name, kind string) {
	if c[manifest] == nil {
		c[manifest] = make(map[string]bool)
	}
	c[manifest][pendingKey(ecosystem.Dependency{Name: name, Kind: kind})] = true
}

// chooseEcoKind continues an add once its version is chosen: the place to
// add to, when the project offers more than one, then the projects. An
// adapter's AddPlaces may read the manifest (pyproject.toml groups, a
// Gradle script), so it runs in an effect while the status line says so.
func (m *App) chooseEcoKind(name, version string, source *ecoProject, targets []*ecoProject) ui.Effect {
	if len(targets) == 0 && m.selectedEco() == nil {
		// In All Projects the projects come first, so the kinds offered are
		// those of a project that gets the package.
		return m.chooseEcoTargets(name, version, nil, source, nil)
	}
	kindProject := source
	if len(targets) > 0 {
		kindProject = targets[0]
	}
	pm, err := packageManagerOf(kindProject.adapter)
	if err != nil {
		return m.refusalStatus("Not added", err.Error())
	}
	m.eco.placesRequest = m.nextRequestID()
	msg := ecoPlacesMsg{requestID: m.eco.placesRequest, name: name, version: version, source: source, targets: targets, kindProject: kindProject}
	project := kindProject.project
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
	source        *ecoProject
	targets       []*ecoProject
	kindProject   *ecoProject
	places        []ecosystem.AddPlace
	chosen        *addPlace
	targetPlaces  [][]ecosystem.AddPlace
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
// which the adapter refuses, saying why, for a target without it. So a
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
	m.ctx.StatusLine, m.ctx.StatusIsErr = "", false
	name, version, source, targets, places := msg.name, msg.version, msg.source, msg.targets, msg.places
	if msg.chosen != nil {
		return m.addEcoPackageKinds(name, version, addKinds(*msg.chosen, msg.targetPlaces), targets)
	}
	if len(places) == 0 {
		return m.refusalStatus("Not added", ecoProjectName(msg.kindProject)+" offers no section to add a package to")
	}
	if len(places) == 1 {
		return m.chooseEcoTargets(name, version, &addPlace{kind: places[0].Kind, isDefault: true}, source, targets)
	}
	items := make([]ecoChoiceItem, len(places))
	for i, place := range places {
		var notes []string
		if i == 0 {
			notes = append(notes, "default")
		}
		if place.File != "" && place.File != msg.kindProject.project.Manifest {
			notes = append(notes, m.relativePath(place.File))
		}
		if place.Description != "" {
			notes = append(notes, place.Description)
		}
		items[i] = ecoChoiceItem{label: place.Kind, note: strings.Join(notes, " · ")}
	}
	m.ecoChoice = newEcoChooser(m, "Add as", name+" "+version, items, false, func(chosen []int) ui.Effect {
		return m.chooseEcoTargets(name, version, &addPlace{kind: places[chosen[0]].Kind, isDefault: chosen[0] == 0}, source, targets)
	})
	return nil
}

// chooseEcoTargets asks which projects of the ecosystem get the package,
// unless the targets are known.
//
// A nil place is not chosen yet: the kind is asked for next, among the
// places the first chosen project offers.
func (m *App) chooseEcoTargets(name, version string, place *addPlace, source *ecoProject, targets []*ecoProject) ui.Effect {
	add := func(targets []*ecoProject) ui.Effect {
		if place == nil {
			return m.chooseEcoKind(name, version, source, targets)
		}
		return m.addInPlaces(name, version, *place, targets)
	}
	if len(targets) > 0 {
		return add(targets)
	}
	id := source.project.Ecosystem
	var candidates []*ecoProject
	var items []ecoChoiceItem
	for _, p := range m.eco.projects {
		// Imported files hold versions for projects, not references; a
		// LibMan library list can share its folder's .NET project file.
		if p.project.Ecosystem != id || p.project.Imported || (id != ecosystem.NuGet && isProjectFile(filepath.Base(p.project.Manifest))) {
			continue
		}
		item := ecoChoiceItem{label: ecoProjectName(p), note: m.relativePath(p.project.Manifest)}
		if declares(p, name) {
			item.disabled = true
			item.note = "declares " + name
		} else if _, err := chooseSource(p, m.eco.addFrom); err != nil {
			item.disabled = true
			item.note = "no " + m.eco.addFrom + " source"
		}
		candidates = append(candidates, p)
		items = append(items, item)
	}
	enabled := 0
	last := -1
	for i, item := range items {
		if !item.disabled {
			enabled++
			last = i
		}
	}
	switch {
	case enabled == 0:
		return m.errorStatus("▲ " + name + " is in every " + m.ecosystemName(id) + " project")
	case len(items) == 1:
		return add([]*ecoProject{candidates[last]})
	}
	subtitle := name + " " + version
	if place != nil {
		subtitle += " · " + place.kind
	}
	m.ecoChoice = newEcoChooser(m, "Add to projects", subtitle, items, true, func(chosen []int) ui.Effect {
		var picked []*ecoProject
		for _, i := range chosen {
			picked = append(picked, candidates[i])
		}
		return add(picked)
	})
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

// openEcoGraph shows the selected project's resolved graph (T). When the
// package under the cursor is one of the project's and something else in
// the graph requires it too, the paths to it come first. Once the tree is
// shown, the transitive packages are assessed in the background: the
// vulnerable ones are marked in the tree and listed above it with their
// fix plans.
//
// T is one entry of the history, "T  dependency tree App.csproj", with
// the steps of its work as its steps, and what it found as its note.
func (m *App) openEcoGraph(p *ecoProject) ui.Effect {
	m.ctx.StatusLine = ""
	m.depTree = newDepTreeOverlay(m, ecoProjectName(p)+" (resolved packages)", true)
	m.depTree.target = m.workspacePath(p.project.Manifest)
	action := m.actionFor("dependency tree " + ecoProjectName(p))
	action.Hold()
	m.depTree.action = action
	m.depTree.ctx = history.WithAction(m.depTree.ctx, action)
	requestID, ctx := m.depTree.requestID, m.depTree.ctx
	selected := ""
	if m.packages.cursor < len(m.packages.rows) {
		if row := m.packages.rows[m.packages.cursor]; row.eco != nil && row.eco.project() == p {
			selected = row.eco.Dep.Name
		}
	}
	file := filepath.ToSlash(m.relativePath(p.project.Manifest))
	root := m.projectDir
	// The drawing takes the screen's width, less the overlay's frame.
	graphWidth := max(20, m.ctx.Width-4-6)
	return func() ui.Event {
		pm, err := packageManagerOf(p.adapter)
		if err != nil {
			return ecoTreeReadyMsg{requestID: requestID, err: err}
		}
		g, err := pm.Graph(ctx, p.project)
		if err != nil {
			return ecoTreeReadyMsg{requestID: requestID, err: err}
		}
		title := ecoProjectName(p) + " (resolved packages"
		if g.From != "" {
			title += ", from " + g.From
		}
		if g.Approximate {
			title += ", approximate"
		}
		title += ")"
		why := ecoGraphWhy(g, p.project.Ecosystem, selected)
		body := func(width int, vulnerable map[int]bool) string {
			var sb strings.Builder
			if g.Approximate {
				for _, line := range text.Wrap(approximateTreeNote, max(1, width)) {
					sb.WriteString(styleMuted.Render(line) + "\n")
				}
				sb.WriteString("\n")
			}
			if why != nil {
				sb.WriteString(renderEcoWhy(selected, why, width) + "\n")
			}
			sb.WriteString(renderEcoGraphMarked(g, width, vulnerable))
			return sb.String()
		}
		// While the check runs, the tree is redrawn on every spinner
		// tick for the spinner's sake; the tree itself is drawn once per
		// width.
		pendingWidth, pendingBody := -1, ""
		draw := func(width int, report *ecoTransitiveReport) string {
			if report == nil {
				if width != pendingWidth {
					pendingWidth, pendingBody = width, body(width, nil)
				}
				return m.transitiveCheckingLine() + "\n\n" + pendingBody
			}
			return renderEcoTransitive(*report, file, width) + "\n" + body(width, report.vulnerable)
		}
		assess := func() ui.Event {
			report := assessEcoTransitive(ctx, p, g)
			if ctx.Err() != nil {
				return nil
			}
			report.root = root
			return ecoTreeReadyMsg{requestID: requestID, title: title, render: func(width int) string { return draw(width, &report) }, summary: transitiveSummary(report), vulnerable: report.vulnerable}
		}
		gv := newGraphView(g, p.project.Ecosystem, selected, graphWidth)
		gv.base = ecoProjectName(p)
		if g.Approximate {
			gv.base += " · approximate"
		}
		return ecoTreeReadyMsg{requestID: requestID, title: title, render: func(width int) string { return draw(width, nil) }, next: assess, graph: gv}
	}
}

// approximateTreeNote heads a tree guget estimated (Graph.Approximate).
const approximateTreeNote = "Approximate: guget estimated this tree from the build scripts and the published metadata. Gradle's plugins and build logic can add or change packages. With dependency locking, T shows the locked versions from gradle.lockfile."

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
		s.gv = msg.graph
		s.setTextMode(false)
	}
	if msg.vulnerable != nil && s.gv != nil {
		s.gv.setVulnerable(msg.vulnerable)
	}
	if msg.render != nil {
		render := msg.render
		s.ecoRender = func() string { return render(s.vp.Width()) }
		s.content = s.ecoRender()
	}
	s.vp.SetContent(s.buildContent())
	if msg.err != nil {
		return nil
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

// ecoGraphWhyLimit is how many paths to the selected package T shows above
// the tree.
const ecoGraphWhyLimit = 8

// ecoWhyPaths are the paths remediation.Why found to one package: one
// group for most graphs, or for a NuGet project with several target
// frameworks, one per set of frameworks with the same paths.
type ecoWhyPaths struct {
	groups []ecoWhyGroup
}

// ecoWhyGroup are the paths in graph, and whether the limit left some
// out; frameworks names the target frameworks they are in when the
// frameworks' paths differ.
type ecoWhyGroup struct {
	graph      ecosystem.Graph
	frameworks []string
	paths      []remediation.Path
	more       bool
}

// ecoGraphWhy is the paths in g from the packages the project declares to
// name, or nil when they would add nothing to the tree: no package was
// selected, or the only path is the declaration itself.
func ecoGraphWhy(g ecosystem.Graph, id ecosystem.ID, name string) *ecoWhyPaths {
	if name == "" {
		return nil
	}
	match := func(node ecosystem.GraphNode) bool { return samePackage(id, node.Name, name) }
	views := []whyView{{graph: g}}
	if frameworks := g.Frameworks(); len(frameworks) > 0 {
		views = whyViews(g, frameworks, match)
	}
	why := &ecoWhyPaths{}
	useful := false
	for _, view := range views {
		paths, more := remediation.Why(view.graph, match, ecoGraphWhyLimit)
		if len(paths) == 0 {
			continue
		}
		useful = useful || len(paths) > 1 || len(paths[0]) > 1
		why.groups = append(why.groups, ecoWhyGroup{graph: view.graph, frameworks: view.frameworks, paths: paths, more: more})
	}
	if !useful {
		return nil
	}
	return why
}

// renderEcoWhy lists the paths to name, root first, one per line, under
// the target frameworks they are in when the frameworks' paths differ.
func renderEcoWhy(name string, why *ecoWhyPaths, width int) string {
	lines := []string{styleAccentBold.Render("Why " + name + " is installed")}
	for _, group := range why.groups {
		indent := "  "
		if len(group.frameworks) > 0 {
			lines = append(lines, clipStyled("  "+styleMuted.Render("["+strings.Join(group.frameworks, ", ")+"]"), max(1, width)))
			indent = "    "
		}
		for _, path := range group.paths {
			var parts []string
			for k, node := range path {
				n := group.graph.Nodes[node]
				version := ""
				if v := n.ShownVersion(); v != "" {
					version = " " + styleSubtle.Render(v)
				}
				part := styleText.Render(n.Name) + version
				if k == len(path)-1 {
					part = styleAccent.Render(n.Name) + version
				}
				parts = append(parts, part)
			}
			lines = append(lines, clipStyled(indent+strings.Join(parts, styleBorder.Render(" → ")), max(1, width)))
		}
		if group.more {
			lines = append(lines, styleMuted.Render(fmt.Sprintf("%s… more than %d paths; the shortest are shown", indent, ecoGraphWhyLimit)))
		}
	}
	return strings.Join(lines, "\n") + "\n"
}

// Limits that keep a large graph's tree readable and cheap to draw.
const (
	ecoGraphMaxDepth = 16
	ecoGraphMaxLines = 3000
)

// renderEcoGraph draws a resolved graph as a tree from the packages the
// project declares. A package already drawn is marked, not repeated, so
// cycles and shared subtrees stay finite.
func renderEcoGraph(g ecosystem.Graph, width int) string {
	return renderEcoGraphMarked(g, width, nil)
}

// renderEcoGraphMarked is renderEcoGraph with the nodes in vulnerable
// marked as vulnerable.
func renderEcoGraphMarked(g ecosystem.Graph, width int, vulnerable map[int]bool) string {
	if len(g.Nodes) == 0 {
		return styleMuted.Render("(no packages)")
	}
	required := make([]bool, len(g.Nodes))
	var roots []int
	direct := 0
	for i, node := range g.Nodes {
		if node.Direct {
			roots = append(roots, i)
			direct++
		}
		for _, r := range node.Requires {
			if r.Node >= 0 && r.Node < len(required) {
				required[r.Node] = true
			}
		}
	}
	if len(roots) == 0 {
		for i := range g.Nodes {
			if !required[i] {
				roots = append(roots, i)
			}
		}
	}
	byName := func(list []int) []int {
		out := append([]int(nil), list...)
		sort.SliceStable(out, func(a, b int) bool {
			return strings.ToLower(g.Nodes[out[a]].Name) < strings.ToLower(g.Nodes[out[b]].Name)
		})
		return out
	}
	edgeNodes := func(edges []ecosystem.Edge) []int {
		out := make([]int, len(edges))
		for k, e := range edges {
			out[k] = e.Node
		}
		return out
	}
	mark := func(i int) string {
		if vulnerable[i] {
			return styleRed.Render(statusGlyphs[model.StatusVulnerable].icon + " ")
		}
		return ""
	}
	// A node only some of a multi-targeting project's frameworks resolve
	// names them.
	frameworks := len(g.Frameworks())
	in := func(i int) string {
		if f := g.Nodes[i].Frameworks; len(f) > 0 && len(f) < frameworks {
			return " [" + strings.Join(f, ", ") + "]"
		}
		return ""
	}
	var lines []string
	lines = append(lines, styleMuted.Render(fmt.Sprintf("%s, %d direct", plural(len(g.Nodes), "package"), direct)), "")
	drawn := make([]bool, len(g.Nodes))
	truncated := false
	var walk func(i int, prefix string, last bool, depth int)
	walk = func(i int, prefix string, last bool, depth int) {
		if len(lines) >= ecoGraphMaxLines {
			truncated = true
			return
		}
		node := g.Nodes[i]
		branch, next := "├─ ", "│  "
		if last {
			branch, next = "└─ ", "   "
		}
		if depth == 0 {
			branch, next = "", ""
		}
		children := byName(edgeNodes(node.Requires))
		if drawn[i] && len(children) > 0 {
			lines = append(lines, ecoGraphLine(styleBorder.Render(prefix+branch)+mark(i), node, in(i)+" (above)", width))
			return
		}
		drawn[i] = true
		lines = append(lines, ecoGraphLine(styleBorder.Render(prefix+branch)+mark(i), node, in(i), width))
		if depth >= ecoGraphMaxDepth {
			return
		}
		for k, child := range children {
			if child >= 0 && child < len(g.Nodes) {
				walk(child, prefix+next, k == len(children)-1, depth+1)
			}
		}
	}
	for _, root := range byName(roots) {
		walk(root, "", true, 0)
	}
	// A graph without edges (one that names the transitive packages but not
	// who requires them) leaves them out of the tree.
	var rest []int
	for i := range g.Nodes {
		if !drawn[i] {
			rest = append(rest, i)
		}
	}
	if len(rest) > 0 && !truncated {
		lines = append(lines, "", styleMuted.Render("Transitive"))
		for _, i := range byName(rest) {
			if len(lines) >= ecoGraphMaxLines {
				truncated = true
				break
			}
			lines = append(lines, ecoGraphLine(mark(i), g.Nodes[i], in(i), width))
		}
	}
	if truncated {
		lines = append(lines, styleMuted.Render(fmt.Sprintf("… more than %d lines; the rest is left out", ecoGraphMaxLines)))
	}
	return strings.Join(lines, "\n")
}

// ecoGraphLine is one package of the tree after its styled branch prefix.
// A long name is cut before the version is, so a narrow overlay still
// shows which version was resolved.
func ecoGraphLine(prefix string, node ecosystem.GraphNode, suffix string, width int) string {
	name, version := node.Name, node.ShownVersion()
	gap := 0
	if version != "" {
		gap = 1
	}
	if room := width - text.StringWidth(prefix) - gap - text.StringWidth(version) - text.StringWidth(suffix); room < text.StringWidth(name) {
		name = truncate(name, max(1, room))
	}
	line := prefix + styleText.Render(name)
	if version != "" {
		line += " " + styleSubtle.Render(version)
	}
	if suffix != "" {
		line += styleMuted.Render(suffix)
	}
	return clipStyled(line, max(1, width))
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
	for _, v := range info.Versions {
		req.versions = append(req.versions, v.Version)
	}
	if len(req.versions) > 0 {
		req.latest = req.versions[0]
	}
	return m.showReleaseNotes(req)
}
