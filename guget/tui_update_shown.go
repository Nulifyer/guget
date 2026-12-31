package main

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/edit"
	"github.com/nulifyer/guget/internal/history"
	"github.com/nulifyer/guget/internal/logging"
	"github.com/nulifyer/guget/internal/model"
	"github.com/nulifyer/guget/internal/toolrun"
	ui "github.com/nulifyer/guget/internal/ui"
	style "github.com/nulifyer/guget/internal/ui/style"
)

// Ctrl+U updates every outdated package the list shows to its update
// target, as u does. It follows what the list shows, so the e filter and
// the selected project choose the packages. One question comes first,
// Cancel focused, with the count per ecosystem and what is skipped. Then
// the run is one batch: each package is planned as u plans it, the
// manifest edits of each project are written in one transaction, and the
// workspace reloads once at the end. It runs no tool: the lockfiles stay
// behind, and the moves inside declared specs wait for r or R, as u's do.
// The run is one entry of the history, and the status row gets one
// summary, which counts the lockfiles left behind. Exact pins and
// read-only rows are skipped: a pin moves only when its own key asks
// first.

// shownUpdateKey is the key of the run, in its history entry and in what
// the status row and the log say of it.
const shownUpdateKey = "ctrl+u"

// shownUpdatePlan is what Ctrl+U would update.
type shownUpdatePlan struct {
	// rows are the packages to update, in list order.
	rows []packageRow
	// counts are the packages per ecosystem, in ecosystemOrder.
	counts []ecoCount
	skippedCounts
	// unread says what was not read to check what the updates need
	// (readFailureNote), or is empty.
	unread string
	// majors counts the rows whose move crosses a major version, and
	// unusable those whose target a project's platforms cannot use, as
	// their assessments already say; platforms are those projects'
	// platforms ("net8.0").
	majors, unusable int
	platforms        []string
	// platformsOf is the ecosystem the platforms belong to, and mixed is
	// set when they belong to several: a Go version and a Python range
	// side by side say nothing.
	platformsOf ecosystem.ID
	mixed       bool
	// settled is what the run writes, rows[i] being its package of[i].
	settled bulkSettlement
	of      []int
}

type ecoCount struct {
	id ecosystem.ID
	n  int
}

// planShown is the plan for the rows shown, as settled.
func planShown(shown []packageRow, settled bulkSettlement) shownUpdatePlan {
	plan := shownUpdatePlan{settled: settled}
	byEco := map[ecosystem.ID]int{}
	pinned, held, bound := plan.settled.heldBack()
	plan.pinned = pinned + held + bound
	for _, move := range plan.settled.withoutFollowers().Moves {
		if move.Why == model.WhyReadOnly && move.Own != "" {
			plan.readOnly++
		}
	}
	for i, row := range shown {
		moves := plan.settled.packages[i]
		if !writes(moves) {
			plan.skip(moves)
			continue
		}
		plan.rows, plan.of = append(plan.rows, row), append(plan.of, i)
		eco := row.eco.project().project.Ecosystem
		byEco[eco]++
		moved := func(is func(model.SettledMove) bool) bool {
			return slices.ContainsFunc(moves, func(move model.SettledMove) bool { return move.To != "" && is(move) })
		}
		if moved(func(move model.SettledMove) bool { return move.Change() == ecosystem.ChangeMajor }) {
			plan.majors++
		}
		if moved(func(move model.SettledMove) bool { return move.Compat() == ecosystem.Incompatible }) {
			plan.unusable++
			plan.mixed = plan.mixed || plan.platformsOf != "" && plan.platformsOf != eco
			plan.platformsOf = eco
			for _, ref := range row.eco.refs {
				for _, platform := range ref.project.project.Platforms {
					if !slices.Contains(plan.platforms, platform) {
						plan.platforms = append(plan.platforms, platform)
					}
				}
			}
		}
	}
	for _, id := range ecosystemOrder {
		if byEco[id] > 0 {
			plan.counts = append(plan.counts, ecoCount{id, byEco[id]})
		}
	}
	return plan
}

// skip counts a package none of whose moves goes ahead by why it stays; one
// already at its target is not counted, nor one that only pins, holds and
// read-only declarations keep, which are counted one by one.
func (p *shownUpdatePlan) skip(moves []model.SettledMove) {
	var waits, lacks, limited, shared bool
	outdated := false
	for _, move := range moves {
		outdated = outdated || move.Own != ""
		switch need := move.By; {
		case need == nil:
		case need.Minimum == "" && need.Limit != "":
			limited = true
		case need.Lack != "":
			lacks = true
		case need.Shares:
			shared = true
		default:
			waits = true
		}
	}
	switch {
	case slices.ContainsFunc(moves, func(m model.SettledMove) bool { return m.Why == model.WhyLoading }):
		p.loading++
	case anyStays(moves, model.WhyUnanswered):
		p.unanswered++
	case waits:
		p.waiting++
	case lacks:
		p.lacking++
	case limited:
		p.limited++
	case shared, anyStays(moves, model.WhyEntry):
		p.shared++
	case !outdated && len(p.settled.limitNotes(moves)) > 0:
		p.limited++ // at the newest version the limit allows
	}
}

// riskText is "12 of 25 are major updates · 2 do not support net8.0", or
// "" when no move is known to cross a major version or miss a platform.
// The major count comes first, so a narrow question keeps it: u crosses
// majors, and the user should see how many before confirming.
func (p shownUpdatePlan) riskText() string {
	var parts []string
	if p.majors > 0 {
		what := "are major updates"
		if p.majors == 1 {
			what = "is a major update"
		}
		parts = append(parts, fmt.Sprintf("%d of %d %s", p.majors, len(p.rows), what))
	}
	if p.unusable > 0 {
		verb := "do not support"
		if p.unusable == 1 {
			verb = "does not support"
		}
		what := "what their projects declare"
		if !p.mixed && len(p.platforms) > 0 && len(p.platforms) <= 2 {
			what = strings.Join(p.platforms, ", ")
		}
		parts = append(parts, fmt.Sprintf("%d %s %s", p.unusable, verb, what))
	}
	return strings.Join(parts, " · ")
}

// wrapParts lays out "a · b" in width: one line when it fits, otherwise
// each part on lines of its own, wrapped at words. Empty gives nothing.
func wrapParts(s string, width int) []string {
	if s == "" {
		return nil
	}
	if style.Width(s) <= width {
		return []string{s}
	}
	var lines []string
	for _, part := range strings.Split(s, " · ") {
		lines = append(lines, strings.Split(wordWrap(part, width), "\n")...)
	}
	return lines
}

// countsText is "NuGet 6 · npm 11 · Go 4".
func (m *App) countsText(counts []ecoCount) string {
	parts := make([]string, len(counts))
	for i, c := range counts {
		parts[i] = fmt.Sprintf("%s %d", m.ecosystemName(c.id), c.n)
	}
	return strings.Join(parts, " · ")
}

// pressUpdateShown is Ctrl+U: it asks first.
func (m *App) pressUpdateShown() ui.Effect {
	switch {
	case m.workspaceStale:
		return m.errorStatus(staleStatus)
	case m.shown != nil:
		return m.noticeStatus(shownUpdateKey + " is already running; esc stops it")
	case m.settles.waiting && m.actionQueue[0].key == shownUpdateKey:
		return nil // it is on its way
	case m.actionBusy() || m.eco.loading || m.refreshJob != nil:
		return m.noticeStatus(shownUpdateKey + ": wait for the running change to finish, then press it again")
	}
	return m.updateShown(slices.Clone(m.packages.rows), nil)
}

// updateShown asks before Ctrl+U updates rows, those the list showed, as
// planned, or nil, which settles the plan first.
func (m *App) updateShown(rows []packageRow, planned *shownUpdatePlan) ui.Effect {
	item, filter := m.selectedItemKey(), m.eco.filter
	// The question says what the list shows: another list needs another press.
	sameList := func(goOn func(*App) ui.Effect) func(*App) ui.Effect {
		return func(m *App) ui.Effect {
			if m.selectedItemKey() != item || m.eco.filter != filter {
				return m.noticeStatus(shownUpdateKey + " dropped: the list changed")
			}
			return goOn(m)
		}
	}
	again := queuedAction{key: shownUpdateKey, name: shownUpdateKey, item: item, run: sameList((*App).pressUpdateShown)}
	if planned == nil {
		return m.settleFirst(again, m.settleShownPlan(rows), func(m *App, a keyAnswer) ui.Effect {
			return sameList(func(m *App) ui.Effect { return m.updateShown(rows, a.plan) })(m)
		})
	}
	plan := *planned
	reads := plan.settled.toRead()
	if effect, ok := m.readForUpdate([]ecoUpdate{reads}, again); ok {
		return effect
	}
	plan.unread = m.takeUnreadNote()
	if len(plan.rows) == 0 {
		for _, note := range plan.settled.withoutFollowers().stayNotes() {
			if note.level == logging.LevelWarn {
				logging.Warn("%s", note.text)
			} else {
				logging.Info("%s", note.text)
			}
		}
		text := "Nothing shown to update to the update target"
		if skipped := plan.skippedText(); skipped != "" {
			text += "; skipped: " + skipped
		}
		if plan.unanswered > 0 {
			// A source did not answer: the run left packages it could not
			// check, which is not "nothing to do".
			text = "▲ " + text
		}
		return m.noticeStatus(text)
	}
	m.confirmShown = newConfirmShown(m, plan)
	m.ctx.StatusLine = ""
	return nil
}

// shownUpdate is a running Ctrl+U.
type shownUpdate struct {
	action *history.Action
	since  time.Time
	total  int
	// items are the packages of the run, in list order.
	items []shownItem
	// writing is set while the manifest edits are planned and written.
	writing bool
	// wrote is set once the run changed a file, so that it ends with a
	// reload.
	wrote bool
	// updated are the packages the run updated, per ecosystem; waiting
	// counts those of them that only move inside their declared specs,
	// which wait for r; failed and refused name those that were not
	// updated, with why.
	updated         map[ecosystem.ID]int
	waiting         int
	failed, refused []shownProblem
	// heldBack name the packages updated in some projects only: the
	// others need another package first.
	heldBack []shownProblem
	// linked are the projects outside the run that stay lower than one it
	// moves and that they are linked to by project references: restore may
	// refuse them.
	linked []string
	// passed are what other linked projects need newer for the run's moves.
	passed []string
	// undone is what the edits leave to the ecosystem's tools
	// (ecosystem.Update.Warnings).
	undone []string
	// skipped is what the question said the run leaves alone.
	skipped skippedCounts
	unread  string
	// touched are the projects whose manifests the run edited, and moves
	// the moves it left waiting: the lockfiles behind, which r restores.
	touched []*ecoProject
	moves   []pendingMove
	// locked are the lockfiles guget wrote with the edits: not behind.
	locked []string
	// capturing is set while a part of the run reports: its status lines
	// are the run's, not the status row's.
	capturing bool
}

// shownItem is one package of the run.
type shownItem struct {
	name string
	eco  ecosystem.ID
	up   ecoUpdate
	// all and scope are the package's declarations in the workspace and in
	// the run's scope, for what the run leaves behind.
	all, scope []ecoRef
	// ended is set once the package is counted in the summary.
	ended bool
}

// shownProblem is packages that were not updated for one reason.
type shownProblem struct {
	names  []string
	reason string
}

func (p shownProblem) String() string {
	return strings.Join(p.names, ", ") + " (" + p.reason + ")"
}

// problemCount is how many packages problems name.
func problemCount(problems []shownProblem) int {
	n := 0
	for _, p := range problems {
		n += len(p.names)
	}
	return n
}

func problemsText(problems []shownProblem) string {
	parts := make([]string, len(problems))
	for i, p := range problems {
		parts[i] = p.String()
	}
	return strings.Join(parts, ", ")
}

// addProblem records that the packages items were not updated for reason,
// under the same reason as others when there is one.
func addProblem(problems []shownProblem, reason string, names ...string) []shownProblem {
	for i := range problems {
		if problems[i].reason == reason {
			problems[i].names = append(problems[i].names, names...)
			return problems
		}
	}
	return append(problems, shownProblem{names: names, reason: reason})
}

// startShownUpdate runs a confirmed plan as one batch: every package is
// planned at once, the manifest edits of each project are written in one
// transaction, then each lockfile's moves run, joined into one tool run
// where its tool takes several packages, and the workspace reloads once at
// the end.
func (m *App) startShownUpdate(plan shownUpdatePlan) ui.Effect {
	title := fmt.Sprintf("update %s to the update target (%s)", plural(len(plan.rows), "package"), m.countsText(plan.counts))
	action := history.New(shownUpdateKey, title, m.timeNow)
	action.Hold()
	m.liveActions = append(m.liveActions, action)
	m.appendLogEntry(logEntry{action: action})
	m.actionStarted(action)
	s := &shownUpdate{action: action, since: m.timeNow(), total: len(plan.rows),
		updated: map[ecosystem.ID]int{}, skipped: plan.skippedCounts, unread: plan.unread}
	m.shown = s
	if skipped := plan.skippedText(); skipped != "" {
		action.Note(logging.LevelInfo, "skipped: "+skipped)
	}
	for _, note := range plan.settled.withoutFollowers().stayNotes() {
		action.Note(note.level, note.text)
	}
	for i, row := range plan.rows {
		moves := plan.settled.packages[plan.of[i]]
		up := plan.settled.update(moves)
		for _, note := range up.capped {
			action.Note(logging.LevelWarn, row.name+": "+note)
		}
		for _, note := range limitStops(m.eco.projects, row.name, up) {
			action.Note(logging.LevelInfo, note)
		}
		for _, note := range plan.settled.stopNotes(moves) {
			action.Note(note.level, note.text)
		}
		if at := slices.IndexFunc(moves, func(m model.SettledMove) bool { return m.By != nil && m.To == "" }); at >= 0 {
			// Held back in some projects only.
			s.heldBack = addProblem(s.heldBack, waitReason(*moves[at].By), row.name)
		}
		s.items = append(s.items, shownItem{name: row.name, eco: row.eco.project().project.Ecosystem, up: up, all: m.ecoScopeRefs(row.eco, scopeAll), scope: row.eco.refs})
	}
	for _, it := range s.items {
		names, _ := leftBehind(m.eco.projects, it.name, it.all, it.scope, it.up.edited, it.up.versions, false)
		for _, name := range names {
			if !slices.Contains(s.linked, name) {
				s.linked = append(s.linked, name)
			}
		}
	}
	if len(s.linked) > 0 {
		action.Note(logging.LevelWarn, "linked projects stay lower: "+namesText(s.linked))
	}
	s.passed = plan.settled.passedNotes()
	for _, note := range s.passed {
		action.Note(logging.LevelWarn, note)
	}
	if len(s.items) == 0 {
		return nil // settleShown ends the run
	}
	// Remember the edits for the next lockfile update. A write that fails
	// leaves extra names here, which only widen that update.
	if m.eco.edited == nil {
		m.eco.edited = pendingChanges{}
	}
	for _, it := range s.items {
		touchedByUpdate(it.up.edited, m.eco.projects, m.eco.edited.add)
	}
	s.writing = true
	m.ctx.Saving = true
	m.savingSince = m.timeNow()
	m.saveKey = shownUpdateKey
	action.Note(logging.LevelInfo, fmt.Sprintf("Writing the edits of %s", plural(len(s.items), "package")))
	items := slices.Clone(s.items)
	projects := m.eco.projects
	ctx := m.ecoContext()
	return func() ui.Event { return writeShownBatch(ctx, items, projects) }
}

// limitStops say where up stops below an update limit, as update --all
// does: "Sub stops at 1.5.0 in T.csproj, not 2.0.0: Auto 1.0.0 allows
// Sub < 2.0.0 only (T.csproj)", once for the projects one limit stops alike.
func limitStops(projects []*ecoProject, name string, up ecoUpdate) []string {
	var stops limitedStops
	for i, ref := range up.edited {
		row := newEcoPackageRow(ref.project, ref.index).eco
		passed, limits := up.settled[ref].Over, up.settled[ref].Limits
		if passed == "" || len(limits) == 0 || i >= len(up.versions) || !ecosystem.Newer(row.Versioning(), passed, up.versions[i]) {
			continue
		}
		stops.add(limitedStop{to: up.versions[i], own: passed, by: limits[0], project: projectNameAmong(projects, ref.project), manifest: ref.project.project.Manifest})
	}
	notes := make([]string, len(stops))
	for i, stop := range stops {
		notes[i] = fmt.Sprintf("%s stops at %s in %s, not %s: %s", name, stop.to, stop.project+andOthers(len(stop.others)), stop.own, conflictIn(projects, stop.by))
	}
	return notes
}

// limitedStop is a package that by keeps at to, or where it is, instead of
// own, in a project and others.
type limitedStop struct {
	name, to, own     string
	by                model.Blocker
	project, manifest string
	others            []string
}

type limitedStops []*limitedStop

// add adds stop to those with its reason (sameReason), or as one of its own.
func (stops *limitedStops) add(stop limitedStop) {
	at := slices.IndexFunc(*stops, func(s *limitedStop) bool {
		return s.name == stop.name && s.to == stop.to && s.own == stop.own && sameReason(&s.by, s.manifest, &stop.by, stop.manifest)
	})
	if at < 0 {
		*stops = append(*stops, &stop)
	} else if s := (*stops)[at]; s.manifest != stop.manifest && !slices.Contains(s.others, stop.manifest) {
		s.others = append(s.others, stop.manifest)
	}
}

// waitReason is why a move of a bulk update waits, after the package's
// name: "needs AutoFixture.AutoNSubstitute first" for a package the run
// does not move far enough, or, for a limit no version lifts
// (Blocker.Limit), "AutoFixture.AutoNSubstitute allows NSubstitute <
// 6.0.0 only": no update of it helps yet. For a project referencing the
// one moving that stays (Blocker.Stays), "S6.csproj stays at 1.0.0". For
// one whose version B's definition sets too, "shares its version with B".
func waitReason(b model.Blocker) string {
	if b.Shares {
		return "shares its version with " + b.Name
	}
	if b.Stays {
		return filepath.Base(b.Project) + " stays at " + b.Requested
	}
	if b.Lack != "" {
		return "needs " + b.Name + " " + b.Minimum + ", " + b.Lack
	}
	if b.Asks != "" {
		return b.Asks + " allows " + b.Limit + " only"
	}
	if b.Minimum == "" && b.Limit != "" {
		return b.Name + " allows " + b.Limit + " only"
	}
	return "needs " + b.Name + " first"
}

// blockerMet reports whether version meets a Blocker's Minimum
// (model.MeetsMinimum).
func blockerMet(v ecosystem.Versioning, minimum, version string) bool {
	return model.MeetsMinimum(v, version, minimum)
}

// shownWrittenMsg is the end of the run's writing: what each package's
// edits came to, by index into the run's items, and the moves that wait
// for r.
type shownWrittenMsg struct{ updateBatch }

// writeShownBatch writes the edits of the run's packages (writeUpdateBatch),
// off the event loop. It runs no command: the moves inside declared specs
// come back to wait for r, and the lockfiles guget does not write stay
// behind.
func writeShownBatch(ctx context.Context, items []shownItem, projects []*ecoProject) shownWrittenMsg {
	ups := make([]ecoUpdate, len(items))
	for i, it := range items {
		ups[i] = it.up
	}
	return shownWrittenMsg{writeUpdateBatch(ctx, ups, projects, func(ctx context.Context, plan edit.Plan) (edit.Result, error) {
		return plan.ApplyContextBuffered(ctx)
	})}
}

// handleShownWritten takes the result of the run's writing: it counts the
// packages it settled, logs each transaction and the moves that wait for
// r, and reloads.
func (m *App) handleShownWritten(msg shownWrittenMsg) ui.Effect {
	s := m.shown
	m.ctx.Saving = false
	if s == nil {
		return nil
	}
	s.writing = false
	s.capturing = true
	defer func() { s.capturing = false }()
	for i := range s.items {
		it := &s.items[i]
		if reason, ok := msg.refused[i]; ok {
			it.ended = true
			s.refused = addProblem(s.refused, reason, it.up.nameAt(it.name))
			s.action.Note(logging.LevelWarn, it.up.staysNote(it.name, reason))
		} else if reason, ok := msg.failed[i]; ok {
			// One saved in some projects counts as updated too.
			it.ended = !msg.saved(i)
			s.failed = addProblem(s.failed, reason, it.name)
		}
		for _, left := range msg.kept[i].left {
			s.heldBack = addProblem(s.heldBack, left.reason, it.name)
		}
		for _, note := range msg.kept[i].leftNotes() {
			if slices.Contains(s.undone, note) {
				continue // another package said it of the project
			}
			if slices.Contains(msg.kept[i].undone, note) {
				s.undone = append(s.undone, note)
			}
			s.action.Note(logging.LevelWarn, note)
		}
	}
	for _, save := range msg.transactions {
		if save.err != nil || len(save.result.Changed) == 0 {
			continue
		}
		names := make([]string, len(save.items))
		for i, item := range save.items {
			names[i] = s.items[item].name
		}
		// The files changed in one line, and what came, went or is folded in
		// its own.
		var changed, rest []string
		for _, line := range writtenLines(save.changes, save.result.Changed, m.workspacePath, folderIn(m.projectDir)) {
			if file, ok := strings.CutPrefix(line, "changed "); ok {
				changed = append(changed, file)
			} else {
				rest = append(rest, line)
			}
		}
		if len(changed) > 0 {
			s.action.Note(logging.LevelInfo, "Saved "+strings.Join(changed, ", ")+": "+strings.Join(names, ", "))
		}
		for _, line := range rest {
			s.action.Note(logging.LevelInfo, line)
		}
	}
	for _, problem := range s.failed {
		s.action.Note(logging.LevelError, strings.Join(problem.names, ", ")+": "+problem.reason)
	}
	s.wrote = len(msg.changed) > 0
	s.touched = msg.touched
	s.locked = append(s.locked, msg.locked...)
	var noted []string
	for _, note := range msg.lockNotes {
		if !note.rebuilt && !slices.Contains(noted, note.text) {
			noted = append(noted, note.text)
			s.action.Note(logging.LevelInfo, note.text)
		}
	}
	m.notePendingRestore(msg.restoreChanged)
	m.noteEcoPendingRestore(msg.touched, msg.changed, msg.locked)
	// Each update replaces the moves of its package that wait for r, in the
	// projects it was saved in.
	for i, it := range s.items {
		m.eco.moves = m.eco.moves.without(it.eco, it.name, refManifests(msg.savedRefs(i)))
	}
	for _, move := range msg.moves {
		m.eco.moves = m.eco.moves.add(move)
		s.moves = append(s.moves, move)
	}
	if len(msg.moves) > 0 {
		parts := make([]string, len(msg.moves))
		for i, move := range msg.moves {
			parts[i] = move.name + " " + move.version + " (" + m.workspacePath(move.lockfile) + ")"
		}
		s.action.Note(logging.LevelInfo, "Nothing ran yet; inside their requested ranges, only the lockfiles move, with r: "+strings.Join(parts, ", "))
	}
	for i := range s.items {
		it := &s.items[i]
		if it.ended {
			continue
		}
		it.ended = true
		s.updated[it.eco]++
		if msg.moved[i] {
			s.waiting++
		}
	}
	if s.wrote {
		m.requestReload(reloadRequestedMsg{reason: "package files changed", selection: m.asyncReloadSelection()})
	} else {
		m.maybeStartQueuedReload()
		m.refreshDetail()
	}
	return nil
}

// captureShown takes a status line of the run's parts, which the run's
// summary replaces; it reports false when the line is the status row's.
func (m *App) captureShown(text string, isErr bool) bool {
	s := m.shown
	return s != nil && s.capturing
}

// shownLog routes a log line of the running update into the run's entry
// of the history; it reports false when the line is the log's.
func (m *App) shownLog(level logging.Level, text string) bool {
	s := m.shown
	if s == nil || !s.capturing {
		return false
	}
	s.action.Note(level, logStatusText(text))
	return true
}

// settleShown is called after each event: once the writing, the lockfile
// runs, and the reload after them have ended, the run ends.
func (m *App) settleShown() ui.Effect {
	s := m.shown
	if s == nil || s.writing || m.actionBusy() || len(m.toolJobs()) > 0 {
		return nil
	}
	return m.finishShown()
}

// finishShown ends the run with one summary on the status row and the
// one key that restores the lockfiles it left behind.
func (m *App) finishShown() ui.Effect {
	s := m.shown
	m.shown = nil
	m.lastShownUntil = m.timeNow().Add(shownReloadAfter)
	summary, full, isErr := m.shownSummary(s)
	level := logging.LevelInfo
	if isErr {
		level = logging.LevelError
	}
	// The log keeps the whole summary; the status row what fits.
	s.action.Note(level, logStatusText(full))
	if s.action.Release() {
		m.actionEnded(s.action)
	}
	m.refreshLiveLog()
	effect := m.setStatus(summary, isErr)
	if !isErr {
		// The reloads the run's own writes cause keep the summary, as
		// they keep a single update's.
		m.lastWriteNotice = m.ctx.StatusLine
		m.lastWriteNoticeUntil = time.Now().Add(5 * time.Second)
	}
	return effect
}

// shownSummary is the run's status line: "✓ Updated 24 packages (NuGet 6
// · npm 11 · Go 4 · Cargo 3) in 14s · 3 lockfiles behind · skipped 3
// pinned; R restores", or with failures "✗ Updated 22 of 24 packages · 2
// failed: axios (...), serde (...) · l for logs". Packages that move only
// inside their declared specs wait for r: "2 wait for r".
func (m *App) shownSummary(s *shownUpdate) (fit, full string, isErr bool) {
	updated := 0
	var counts []ecoCount
	for _, id := range append([]ecosystem.ID{""}, ecosystemOrder...) {
		if n := s.updated[id]; n > 0 {
			updated += n
			if id != "" {
				counts = append(counts, ecoCount{id, n})
			}
		}
	}
	// " in 14s"; a run under a second says no time, not "in 0ms".
	elapsed := ""
	if took := m.timeNow().Sub(s.since); took >= time.Second {
		elapsed = " in " + toolrun.FormatDuration(took.Truncate(time.Second))
	}
	head := fmt.Sprintf("Updated %s", plural(updated, "package"))
	if updated < s.total {
		head = fmt.Sprintf("Updated %d of %s", updated, plural(s.total, "package"))
	}
	if len(counts) > 0 {
		head += " (" + m.countsText(counts) + ")"
	}
	parts := []string{head + elapsed}
	// What the run leaves for r: the moves inside declared specs, and the
	// lockfiles behind the edits.
	var behind []string
	if s.waiting == 1 {
		behind = append(behind, "1 waits for r")
	} else if s.waiting > 1 {
		behind = append(behind, fmt.Sprintf("%d wait for r", s.waiting))
	}
	if n := m.shownLockfilesBehind(s); n > 0 {
		behind = append(behind, plural(n, "lockfile")+" behind")
	}
	switch len(s.linked) {
	case 0:
	case 1:
		behind = append(behind, "linked "+s.linked[0]+" stays lower")
	default:
		behind = append(behind, fmt.Sprintf("%d linked projects stay lower", len(s.linked)))
	}
	switch len(s.passed) {
	case 0:
	case 1:
		behind = append(behind, s.passed[0])
	default:
		behind = append(behind, fmt.Sprintf("linked projects need %d updates", len(s.passed)))
	}
	switch len(s.undone) {
	case 0:
	case 1:
		behind = append(behind, s.undone[0])
	default:
		behind = append(behind, fmt.Sprintf("%d warnings, l for logs", len(s.undone)))
	}
	parts = append(parts, behind...)
	if len(s.failed) > 0 {
		parts = append(parts, fmt.Sprintf("%d failed: %s", problemCount(s.failed), problemsText(s.failed)))
	}
	if len(s.refused) > 0 {
		parts = append(parts, fmt.Sprintf("%d not updated: %s", problemCount(s.refused), problemsText(s.refused)))
	}
	if len(s.heldBack) > 0 {
		parts = append(parts, fmt.Sprintf("%d kept in some projects: %s", problemCount(s.heldBack), problemsText(s.heldBack)))
	}
	skipped := s.skipped.skippedText()
	if skipped != "" {
		parts = append(parts, "skipped "+skipped)
	}
	if s.unread != "" && updated > 0 {
		parts = append(parts, s.unread)
	}
	glyph := "✓ "
	switch {
	case len(s.failed) > 0:
		glyph, isErr = "✗ ", true
	case len(s.refused) > 0 || len(s.heldBack) > 0 || len(s.linked)+len(s.passed)+len(s.undone) > 0 || s.skipped.unanswered > 0 || s.unread != "" && updated > 0:
		// Something was left, or written without a check: not a plain ✓.
		glyph = "▲ "
	}
	text := glyph + strings.Join(parts, " · ")
	hint := ""
	if updated > 0 {
		hint = m.shownHint(s)
	}
	text += hint
	if isErr {
		text += " · l for logs"
	}
	// A narrow row drops detail the log keeps, in this order: why each
	// package failed, the counts per ecosystem, the names that failed,
	// then the time and what was skipped, and last the pointer to the
	// log. The hint for what to run next stays.
	width := m.statusRoom()
	full = text
	if style.Width(text) <= width {
		return text, full, isErr
	}
	plain := fmt.Sprintf("Updated %s", plural(updated, "package"))
	if updated < s.total {
		plain = fmt.Sprintf("Updated %d of %s", updated, plural(s.total, "package"))
	}
	// The counts, and with them the first failure's reason while it fits:
	// "10 failed: npm is not installed or not on PATH".
	// What r is for stays as long as the hint does.
	problems := slices.Clone(behind)
	problemsWhy := slices.Clone(problems)
	var problemsNamed []string
	if len(s.failed) > 0 {
		// The names alone, without their reasons, outlast the counts
		// per ecosystem: "2 failed: express, typescript".
		var names []string
		for _, p := range s.failed {
			names = append(names, p.names...)
		}
		if len(names) <= 3 {
			problemsNamed = append(slices.Clone(problems), fmt.Sprintf("%d failed: %s", len(names), strings.Join(names, ", ")))
		}
		problems = append(problems, fmt.Sprintf("%d failed", problemCount(s.failed)))
		why := fmt.Sprintf("%d failed: %s", problemCount(s.failed), s.failed[0].reason)
		if len(s.failed) > 1 {
			why += fmt.Sprintf(" (+%d more)", len(s.failed)-1)
		}
		problemsWhy = append(problemsWhy, why)
	}
	more := func(text string) {
		problems = append(problems, text)
		problemsWhy = append(problemsWhy, text)
		if problemsNamed != nil {
			problemsNamed = append(problemsNamed, text)
		}
	}
	if len(s.refused) > 0 {
		more(fmt.Sprintf("%d not updated", problemCount(s.refused)))
	}
	if len(s.heldBack) > 0 {
		more(fmt.Sprintf("%d kept in some projects", problemCount(s.heldBack)))
	}
	// What was skipped, then just how many: the question said which.
	var skippedLong, skippedShort []string
	if skipped != "" {
		skippedLong = []string{"skipped " + skipped}
		skippedShort = []string{fmt.Sprintf("skipped %d", s.skipped.total())}
	}
	// The fewest words for the count, before what was skipped goes:
	// "Updated 24 · skipped 3; R restores".
	terse := fmt.Sprintf("Updated %d", updated)
	if updated < s.total {
		terse = fmt.Sprintf("Updated %d of %d", updated, s.total)
	}
	candidate := func(lead string, pointer bool, hint string, rest ...[]string) string {
		parts := []string{lead}
		for _, r := range rest {
			parts = append(parts, r...)
		}
		text := glyph + strings.Join(parts, " · ") + hint
		if pointer {
			text += statusLogPointer
		}
		return text
	}
	// A success needs the pointer to the log less than what was skipped;
	// a failure names its packages only there.
	var withWhy []string
	if len(s.failed) > 0 {
		if problemsNamed != nil {
			withWhy = append(withWhy,
				candidate(plain+elapsed, true, hint, problemsNamed, skippedLong),
				candidate(plain, true, hint, problemsNamed, skippedLong),
				candidate(plain, true, hint, problemsNamed, skippedShort))
		}
		withWhy = append(withWhy,
			candidate(parts[0], true, hint, problemsWhy, skippedLong),
			candidate(plain+elapsed, true, hint, problemsWhy, skippedLong),
			candidate(plain, true, hint, problemsWhy, skippedLong),
			candidate(plain, true, hint, problemsWhy, skippedShort),
			candidate(terse, true, hint, problemsWhy, skippedShort),
			candidate(terse, false, hint, problemsWhy, skippedShort),
			candidate(terse, false, hint, problemsWhy),
		)
	}
	for _, c := range append(withWhy,
		candidate(parts[0], true, hint, problems, skippedLong),
		candidate(plain+elapsed, true, hint, problems, skippedLong),
		candidate(plain, true, hint, problems, skippedLong),
		candidate(plain, isErr, hint, problems, skippedLong),
		candidate(plain, isErr, hint, problems, skippedShort),
		candidate(terse, isErr, hint, problems, skippedShort),
		candidate(plain, true, hint, problems),
		candidate(plain, false, hint, problems),
	) {
		text = c
		if style.Width(c) <= width {
			break
		}
	}
	return text, full, isErr
}

// shownHint is the one key that makes the run's projects ready to build,
// bringing their lockfiles up to date and making the moves that wait:
// "; r restores" (dotnet restore, npm install, uv sync). On All Projects r
// does what R does; in a project it covers that project.
func (m *App) shownHint(s *shownUpdate) string {
	unique := m.shownProjects(s)
	restores := slices.ContainsFunc(unique, restoresWithDotnet)
	var others []*ecoProject
	for _, p := range unique {
		if !workspaceRestore(p) {
			others = append(others, p)
		}
	}
	steps := restoreRefreshes(others, nil, s.moves)
	if !restores && len(steps) == 0 {
		if packagesConfigWarning(unique, nil) != "" {
			return packagesConfigHint // as in ecoLockfileHint
		}
		return ""
	}
	key := "r"
	if m.selectedEco() != nil && (len(unique) > 1 || (restores && len(steps) > 0)) {
		key = "R"
	}
	return "; " + key + " restores"
}

// shownLockfilesBehind counts the lockfiles the run left behind: those of
// the projects it edited, and those its moves wait to change.
func (m *App) shownLockfilesBehind(s *shownUpdate) int {
	var paths []string
	for _, p := range m.shownProjects(s) {
		if p.project.Lockfile != "" && !workspaceRestore(p) && !lockedIn(p, s.locked) && !slices.Contains(paths, p.project.Lockfile) {
			paths = append(paths, p.project.Lockfile)
		}
	}
	for _, move := range s.moves {
		if !slices.Contains(paths, move.lockfile) {
			paths = append(paths, move.lockfile)
		}
	}
	return len(paths)
}

// shownProjects are the projects the run edited or left moves waiting in,
// each once, as loaded now.
func (m *App) shownProjects(s *shownUpdate) []*ecoProject {
	touched := slices.Clone(s.touched)
	for _, move := range s.moves {
		for _, p := range m.eco.projects {
			if slices.Contains(move.manifests, p.project.Manifest) {
				touched = append(touched, p)
			}
		}
	}
	// Each update's reload loads the projects anew, so the run can hold
	// several copies of one project: count each once, as loaded now.
	var unique []*ecoProject
	seen := map[string]bool{}
	for _, p := range touched {
		key := ecoProjectKey(p)
		if seen[key] {
			continue
		}
		seen[key] = true
		for _, current := range m.eco.projects {
			if ecoProjectKey(current) == key {
				p = current
				break
			}
		}
		unique = append(unique, p)
	}
	return unique
}

// shownProgress is the run's part of a busy line: "ctrl+u · 24
// packages" while it writes.
func (m *App) shownProgress() string {
	s := m.shown
	if s == nil {
		return ""
	}
	return shownUpdateKey + " · " + plural(len(s.items), "package")
}

// confirmShown asks before Ctrl+U runs. Cancel has the focus,
// so enter alone changes nothing; y, or moving to Update and enter, runs.
type confirmShown struct {
	sectionBase
	plan shownUpdatePlan
	// focus is the focused button: 0 Cancel, 1 Update.
	focus int
}

func newConfirmShown(m *App, plan shownUpdatePlan) confirmShown {
	return confirmShown{
		sectionBase: sectionBase{app: m, baseWidth: 60, minWidth: 44, maxMargin: 4, active: true, requestID: m.nextRequestID()},
		plan:        plan,
	}
}

func (s *confirmShown) FooterKeys() []kv {
	return []kv{{"←→", "choose"}, {"enter", "press"}, {"y", "update"}, {"esc", "cancel"}}
}

func (s *confirmShown) HandleKey(msg ui.KeyEvent) ui.Effect {
	switch msg.String() {
	case "[":
		s.Resize(-4)
	case "]":
		s.Resize(4)
	case "left", "right", "tab", "shift+tab", "h", "l":
		s.focus = 1 - s.focus
	case "esc", "n", "q":
		s.closeOverlay()
	case "enter":
		if s.focus == 0 {
			s.closeOverlay()
			return nil
		}
		return s.confirm()
	case "y":
		return s.confirm()
	}
	return nil
}

func (s *confirmShown) confirm() ui.Effect {
	plan := s.plan
	s.closeOverlay()
	s.plan = shownUpdatePlan{}
	if !s.app.canMutate() || s.app.actionBusy() || s.app.refreshJob != nil {
		return s.app.noticeStatus(shownUpdateKey + ": wait for the running change to finish, then press it again")
	}
	return s.app.startShownUpdate(plan)
}

// question is the dialog's title: "Update 24 packages?".
func (p shownUpdatePlan) question() string {
	return "Update " + plural(len(p.rows), "package") + "?"
}

func (s *confirmShown) Render() string {
	m := s.app
	w := s.Width()
	innerW := w - 6
	plan := s.plan
	where := "in All Projects"
	if p := m.selectedEco(); p != nil {
		where = "in " + ecoProjectName(p)
	}
	if m.eco.filter != "" {
		where += ", " + m.ecosystemName(m.eco.filter) + " shown"
	}
	lines := []string{
		overlayTitleLine(plan.question(), innerW),
	}
	for _, line := range strings.Split(wordWrap(m.countsText(plan.counts), innerW), "\n") {
		lines = append(lines, styleSubtle.Render(line))
	}
	lines = append(lines, styleSubtle.Render(truncate("to the update target, "+where, innerW)))
	for _, line := range wrapParts(plan.riskText(), innerW) {
		// Wrapped, not cut: the compatibility count follows the majors.
		lines = append(lines, styleYellow.Render(line))
	}
	if skipped := plan.skippedText(); skipped != "" {
		lines = append(lines, styleYellow.Render(truncate("Skipped: "+skipped, innerW)))
	}
	if plan.pinned > 0 && m.overlayHeight() >= 12 {
		lines = append(lines, styleSubtle.Render(truncate("A pin moves with u, U, or v, which ask first.", innerW)))
	}
	lines = append(lines, "")
	buttons := []overlayButton{
		{label: "Cancel", code: ui.KeyEscape},
		{label: "Update " + fmt.Sprint(len(plan.rows)), code: 'y'},
	}
	buttonLine, buttonRegions := renderOverlayButtons(innerW, len(lines), s.HandleKey, buttons...)
	lines = append(lines, markFocusedButton(buttonLine, buttons, s.focus))
	regions := []mouseRegion{overlayCloseRegion(w, s.HandleKey)}
	regions = append(regions, buttonRegions...)
	box := styleOverlay.
		Width(w).
		Render(strings.Join(lines, "\n"))
	return s.centerOverlayInteractive(box, regions)
}
