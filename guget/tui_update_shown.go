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

// Ctrl+U and Ctrl+A update every outdated package the list shows: Ctrl+U
// to its update target, as u does, and Ctrl+A to the latest stable
// version, as a does. They follow what the list shows, so the e filter and
// the selected project choose the packages. One question comes first,
// Cancel focused, with the count per ecosystem and what is skipped. Then
// the run is one batch: each package is planned as u and a plan it, the
// manifest edits of each project are written in one transaction, and the
// workspace reloads once at the end. It runs no tool: the lockfiles stay
// behind, and the moves inside declared specs wait for r or R, as u's do.
// The run is one entry of the history, and the status row gets one
// summary, which counts the lockfiles left behind. Exact pins and
// read-only rows are skipped: a pin moves only when its own key asks
// first.

// shownUpdateKey is the history key of the run: "ctrl+u" or "ctrl+a".
func shownUpdateKey(stable bool) string {
	if stable {
		return "ctrl+a"
	}
	return "ctrl+u"
}

// shownUpdatePlan is what Ctrl+U or Ctrl+A would update.
type shownUpdatePlan struct {
	stable bool
	// rows are the packages to update, in list order.
	rows []packageRow
	// counts are the packages per ecosystem, in ecosystemOrder.
	counts []ecoCount
	// pinned and readOnly are the outdated rows left alone; loading the
	// rows whose data has not arrived; waiting the rows whose every move
	// needs another package first, which the run does not move far
	// enough (settleShownItems).
	pinned, readOnly, loading, waiting int
	// limited are the rows whose every move another installed package
	// caps with a limit no version of it lifts (Blocker.Limit).
	limited int
	// unanswered are the outdated rows left alone because one of their
	// sources did not answer: the target was chosen without its versions.
	unanswered int
	// unread says what was not read to check what the updates need
	// (readFailureNote), or is empty.
	unread string
	// majors counts the rows whose move crosses a major version, and
	// unusable those whose target a project's platforms cannot use, as
	// their assessments already say; platforms are those projects'
	// platforms ("net8.0").
	majors, unusable int
	platforms        []string
	// dropped counts the rows whose target stopped building for a project's
	// platform (ecosystem.Dropped), and droppedWhy is their one reason, or
	// "" when they differ.
	dropped    int
	droppedWhy string
	// shared counts the rows that take their version from one definition
	// with another package, and have no newer version in common with it.
	shared int
	// platformsOf is the ecosystem the platforms belong to, and mixed is
	// set when they belong to several: a Go version and a Python range
	// side by side say nothing.
	platformsOf ecosystem.ID
	mixed       bool
}

type ecoCount struct {
	id ecosystem.ID
	n  int
}

// planShownUpdate is the plan for the rows the list shows.
func (m *App) planShownUpdate(stable bool) shownUpdatePlan {
	plan := shownUpdatePlan{stable: stable}
	byEco := map[ecosystem.ID]int{}
	var candidates []packageRow
	var ups []ecoUpdate
	pick := shownPick(stable)
	for _, row := range m.packages.rows {
		if row.rule != nil || row.eco == nil {
			continue
		}
		if row.loading {
			plan.loading++
			continue
		}
		if row.eco.UpdateTo(stable) == "" {
			if !stable && row.eco.PastHold != "" && !row.eco.readOnly() {
				// Nothing newer inside its hold; it stays pinned.
				plan.pinned++
			}
			continue
		}
		if row.eco.readOnly() {
			plan.readOnly++
			continue
		}
		if len(row.eco.Unanswered) > 0 {
			plan.unanswered++
			continue
		}
		up := chooseEcoUpdate(row.eco.refs, model.UpdateOptions{SkipPins: true}, pick)
		if len(up.edited) == 0 {
			if up.pinned > 0 {
				plan.pinned++
			} else if up.readOnly > 0 {
				plan.readOnly++
			}
			continue
		}
		candidates = append(candidates, row)
		ups = append(ups, up)
	}
	// A row every move of which waits for another package is no update:
	// the run would leave it where it is.
	held, lowered := m.heldShownMoves(ups, stable)
	for i, row := range candidates {
		if len(held[i]) > 0 && len(held[i]) == len(ups[i].edited) {
			// Every move waits: for another package, or on a limit no
			// version of it lifts.
			limited, shared := true, true
			for _, need := range held[i] {
				limited = limited && need.Minimum == "" && need.Limit != ""
				shared = shared && need.Shares
			}
			if limited {
				plan.limited++
			} else if shared {
				plan.shared++
			} else {
				plan.waiting++
			}
			continue
		}
		up := ups[i]
		plan.rows = append(plan.rows, row)
		byEco[row.eco.project().project.Ecosystem]++
		change, compat := targetRisk(row.eco.Row, stable)
		if stable && !slices.Contains(up.targets, row.eco.UpdateTo(true)) {
			// Every declaration moves inside its hold: u's move, not a's.
			change, compat = row.eco.UpdateChange, row.eco.UpdateCompat
		}
		if len(lowered[i]) > 0 {
			// Not the row's own target, but the one it shares.
			change, compat = ecosystem.ChangeUnknown, ecosystem.CompatUnknown
			for _, to := range up.targets {
				if ecosystem.UpdateType(row.eco.Versioning(), row.eco.Current, to) == ecosystem.ChangeMajor {
					change = ecosystem.ChangeMajor
				}
			}
		}
		if change == ecosystem.ChangeMajor {
			plan.majors++
		}
		if stable && compat == ecosystem.Dropped && row.eco.StableReason != "" {
			plan.dropped++
			if plan.dropped == 1 {
				plan.droppedWhy = row.eco.StableReason
			} else if plan.droppedWhy != row.eco.StableReason {
				plan.droppedWhy = ""
			}
		}
		if compat == ecosystem.Incompatible {
			plan.unusable++
			eco := row.eco.project().project.Ecosystem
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

// targetRisk is how far the row's Ctrl+U (stable false) or Ctrl+A target
// moves it, and whether its projects' platforms can use it, from what the
// assessment already knows; unknown when it does not say.
func targetRisk(r model.Row, stable bool) (ecosystem.Change, ecosystem.Compatibility) {
	o := r.Offer
	// u's own change and compatibility: for a row whose projects each
	// get their own target, the largest move and the worst of theirs.
	switch target := r.UpdateTo(stable); {
	case target == "":
	case !stable && target == r.Update:
		return r.UpdateChange, r.UpdateCompat
	case target == o.LatestUpdate:
		return o.LatestChange, o.LatestCompat
	case target == r.Update:
		return r.UpdateChange, r.UpdateCompat
	}
	return ecosystem.ChangeUnknown, ecosystem.CompatUnknown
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
	if p.dropped > 0 {
		verb, why := "have", p.droppedWhy
		if p.dropped == 1 {
			verb = "has"
		}
		if why == "" {
			why = "no build for what their projects target"
		}
		parts = append(parts, fmt.Sprintf("%d %s %s", p.dropped, verb, why))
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

// skippedText is "3 pinned, 2 read-only", or "".
func (p shownUpdatePlan) skippedText() string {
	var parts []string
	if p.pinned > 0 {
		parts = append(parts, fmt.Sprintf("%d pinned", p.pinned))
	}
	if p.readOnly > 0 {
		parts = append(parts, fmt.Sprintf("%d read-only", p.readOnly))
	}
	if p.unanswered > 0 {
		parts = append(parts, fmt.Sprintf("%d not fully checked", p.unanswered))
	}
	if p.waiting > 0 {
		parts = append(parts, fmt.Sprintf("%d %s another package first", p.waiting, map[bool]string{true: "needs", false: "need"}[p.waiting == 1]))
	}
	if p.limited > 0 {
		parts = append(parts, fmt.Sprintf("%d capped by another package", p.limited))
	}
	if p.shared > 0 {
		parts = append(parts, fmt.Sprintf("%d sharing a version with no newer one in common", p.shared))
	}
	if p.loading > 0 {
		parts = append(parts, fmt.Sprintf("%d still loading", p.loading))
	}
	return strings.Join(parts, ", ")
}

// countsText is "NuGet 6 · npm 11 · Go 4".
func (m *App) countsText(counts []ecoCount) string {
	parts := make([]string, len(counts))
	for i, c := range counts {
		parts[i] = fmt.Sprintf("%s %d", m.ecosystemName(c.id), c.n)
	}
	return strings.Join(parts, " · ")
}

// pressUpdateShown is Ctrl+U (stable false) or Ctrl+A: it asks first.
func (m *App) pressUpdateShown(stable bool) ui.Effect {
	key := shownUpdateKey(stable)
	switch {
	case m.workspaceStale:
		return m.errorStatus(staleStatus)
	case m.shown != nil:
		// Short, so the running line has room for it beside the run.
		if m.shown.key == key {
			return m.noticeStatus(key + " is already running; esc stops it")
		}
		return m.noticeStatus(key + ": " + m.shown.key + " is running; esc stops it")
	case m.actionBusy() || m.eco.loading || m.refreshJob != nil:
		return m.noticeStatus(key + ": wait for the running change to finish, then press it again")
	}
	plan := m.planShownUpdate(stable)
	if !stable {
		ups := make([]ecoUpdate, len(plan.rows))
		for i, row := range plan.rows {
			ups[i] = chooseEcoUpdate(row.eco.refs, model.UpdateOptions{SkipPins: true}, shownPick(false))
			ups[i].everyProject = m.updatesEveryProject(scopeSelected)
		}
		again := queuedAction{key: key, name: key, item: m.selectedItemKey(), run: func(m *App) ui.Effect { return m.pressUpdateShown(false) }}
		if effect, ok := m.readForUpdate(ups, again); ok {
			return effect
		}
		plan.unread = m.takeUnreadNote()
	}
	if len(plan.rows) == 0 {
		what := "the update target"
		if stable {
			what = "the latest stable version"
		}
		text := "Nothing shown to update to " + what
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

// shownUpdate is a running Ctrl+U or Ctrl+A.
type shownUpdate struct {
	key    string
	stable bool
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
	// others need another package first (settleShownItems).
	heldBack []shownProblem
	// linked are the projects outside the run that stay lower than one it
	// moves and that they are linked to by project references: restore may
	// refuse them.
	linked                    []string
	pinned, readOnly, loading int
	unanswered                int
	unread                    string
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
	key := shownUpdateKey(plan.stable)
	what := "update target"
	if plan.stable {
		what = "latest stable"
	}
	title := fmt.Sprintf("update %s to the %s (%s)", plural(len(plan.rows), "package"), what, m.countsText(plan.counts))
	action := history.New(key, title, m.timeNow)
	action.Hold()
	m.liveActions = append(m.liveActions, action)
	m.appendLogEntry(logEntry{action: action})
	m.actionStarted(action)
	s := &shownUpdate{key: key, stable: plan.stable, action: action, since: m.timeNow(), total: len(plan.rows),
		updated: map[ecosystem.ID]int{}, pinned: plan.pinned, readOnly: plan.readOnly, loading: plan.loading, unanswered: plan.unanswered, unread: plan.unread}
	m.shown = s
	if skipped := plan.skippedText(); skipped != "" {
		action.Note(logging.LevelInfo, "skipped: "+skipped)
	}
	pick := shownPick(plan.stable)
	for _, row := range plan.rows {
		up := chooseEcoUpdate(row.eco.refs, model.UpdateOptions{SkipPins: true}, pick)
		for _, note := range up.capped {
			action.Note(logging.LevelWarn, row.name+": "+note)
		}
		for _, note := range limitStops(row.name, up, plan.stable) {
			action.Note(logging.LevelInfo, note)
		}
		if len(up.edited) == 0 {
			// Nothing left to move: count it as not updated.
			s.refused = addProblem(s.refused, "already at its target", row.name)
			continue
		}
		s.items = append(s.items, shownItem{name: row.name, eco: row.eco.project().project.Ecosystem, up: up, all: m.ecoScopeRefs(row.eco, scopeAll), scope: row.eco.refs})
	}
	// A move that needs another package updated first goes along when the
	// run moves that one far enough in the same project; otherwise it
	// waits, as u refuses it, and so do the moves that need it. Ctrl+A
	// settles too, so every bulk update leaves a workspace that restores.
	m.settleShownItems(s)
	for _, it := range s.items {
		names, _ := leftBehind(it.name, it.all, it.scope, it.up.edited, it.up.versions)
		for _, name := range names {
			if !slices.Contains(s.linked, name) {
				s.linked = append(s.linked, name)
			}
		}
	}
	if len(s.linked) > 0 {
		action.Note(logging.LevelWarn, "linked projects stay lower: "+strings.Join(s.linked, ", "))
	}
	if len(s.items) == 0 {
		return nil // settleShown ends the run
	}
	// Remember the edits for the next lockfile update. A write that fails
	// leaves extra names here, which only widen that update. Each update
	// replaces a move of its package that waits for r.
	if m.eco.edited == nil {
		m.eco.edited = pendingChanges{}
	}
	for _, it := range s.items {
		touchedByUpdate(it.up.edited, m.eco.projects, m.eco.edited.add)
		m.eco.moves = m.eco.moves.without(it.eco, it.name, refManifests(it.up.edited))
	}
	s.writing = true
	m.ctx.Saving = true
	m.savingSince = m.timeNow()
	m.saveKey = key
	action.Note(logging.LevelInfo, fmt.Sprintf("Writing the edits of %s", plural(len(s.items), "package")))
	items := slices.Clone(s.items)
	projects := m.eco.projects
	ctx := m.ecoContext()
	return func() ui.Event { return writeShownBatch(ctx, key, items, projects) }
}

// shownPick is the version Ctrl+U (stable false) or Ctrl+A moves a
// declaration's row to: its update target, or the latest stable version,
// stopping below an update limit at the newest version the limit allows
// (model.Row.UpdateUnderLimits). When the limit allows nothing newer, it
// is the version past the limit, which the settling then holds back and
// counts as capped by another package.
func shownPick(stable bool) model.UpdatePick {
	return func(r model.Row) (string, bool) {
		if r.State == model.Loading {
			return "", true
		}
		if under := r.UpdateUnderLimits(stable); under != "" {
			return under, false
		}
		return r.UpdateTo(stable), false
	}
}

// limitStops say where up stops below an update limit, as update --all
// does: "Sub stops at 1.5.0 in T.csproj, not 2.0.0: Auto 1.0.0 allows
// Sub < 2.0.0 only (T.csproj)".
func limitStops(name string, up ecoUpdate, stable bool) []string {
	var notes []string
	for i, ref := range up.edited {
		row := newEcoPackageRow(ref.project, ref.index).eco
		passed, limits := row.Offer.Capped, row.Limits
		if stable && row.Offer.LatestCapped != "" {
			passed, limits = row.Offer.LatestUpdate, row.StableLimits
		}
		if passed == "" || len(limits) == 0 || i >= len(up.versions) || !ecosystem.Newer(row.Versioning(), passed, up.versions[i]) {
			continue
		}
		note := fmt.Sprintf("%s stops at %s in %s, not %s: %s", name, up.versions[i], ecoProjectName(ref.project), passed, blockerConflict(limits[0]))
		if !slices.Contains(notes, note) {
			notes = append(notes, note)
		}
	}
	return notes
}

// settleShownItems holds back the moves of the run that need another
// package in their project at a version the run does not write
// (model.SettleBulk): a package one project holds back still moves in the
// others. A package held back everywhere is not updated; one held back in
// some projects is updated in the rest, and the log says where it stayed.
func (m *App) settleShownItems(s *shownUpdate) {
	ups := make([]ecoUpdate, len(s.items))
	for i, it := range s.items {
		ups[i] = it.up
	}
	drop, lowered := m.heldShownMoves(ups, s.stable)
	kept := s.items[:0:0]
	for i, it := range s.items {
		it.up = ups[i]
		needs := drop[i]
		if len(needs) < len(it.up.edited) {
			for _, note := range lowered[i] {
				s.action.Note(logging.LevelInfo, it.name+" "+note)
			}
		}
		if len(needs) == 0 {
			kept = append(kept, it)
			continue
		}
		var first *model.Blocker
		for j, ref := range it.up.edited {
			need := needs[j]
			if need == nil {
				continue
			}
			if first == nil {
				first = need
			}
			s.action.Note(logging.LevelWarn, fmt.Sprintf("%s stays in %s: %s", it.name, ecoProjectName(ref.project), blockerConflict(*need)))
		}
		if len(needs) == len(it.up.edited) {
			s.refused = addProblem(s.refused, waitReason(*first), it.name)
			continue
		}
		it.up = it.up.without(needs)
		s.heldBack = addProblem(s.heldBack, waitReason(*first), it.name)
		kept = append(kept, it)
	}
	s.items = kept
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
	if b.Minimum == "" && b.Limit != "" {
		return b.Name + " allows " + b.Limit + " only"
	}
	return "needs " + b.Name + " first"
}

// heldShownMoves settles the moves of ups together (model.SettleBulk):
// for each update, the edits it holds back by index, with the need that
// holds each. Packages that take their version from one definition first get
// one version (model.SettleShared): ups then hold it, and lowered says, for
// each update, where that is less far than the package's own target.
func (m *App) heldShownMoves(ups []ecoUpdate, stable bool) (drop map[int]map[int]*model.Blocker, lowered map[int][]string) {
	ws := &model.Workspace{}
	byProject := map[*ecoProject]*model.Project{}
	for _, p := range m.eco.projects {
		mp := p.modelProject()
		ws.Projects = append(ws.Projects, mp)
		byProject[p] = mp
	}
	type at struct{ item, ref int }
	var refs []model.Ref
	var versions []string
	var where []at
	for i, up := range ups {
		for j, ref := range up.edited {
			mp := byProject[ref.project]
			if mp == nil {
				continue
			}
			refs = append(refs, model.Ref{Project: mp, Dep: ref.index})
			versions = append(versions, up.versions[j])
			where = append(where, at{i, j})
		}
	}
	lowered = map[int][]string{}
	shared := model.SettleShared(ws, refs, versions, "", stable, shownPick(stable))
	for k, move := range shared {
		if move.With == "" {
			continue
		}
		up, ref := &ups[where[k].item], where[k].ref
		note := fmt.Sprintf("stops at %s in %s, not %s: it shares its version with %s", move.To, ecoProjectName(up.edited[ref].project), versions[k], move.With)
		lowered[where[k].item] = append(lowered[where[k].item], note)
		versions[k] = move.To
		up.versions = slices.Clone(up.versions)
		up.versions[ref] = move.To
		up.targets = nil
		for _, version := range up.versions {
			if !slices.Contains(up.targets, version) {
				up.targets = append(up.targets, version)
			}
		}
	}
	moves := model.BulkMovesOf(ws, refs, versions, m.updatesEveryProject(scopeSelected))
	for k, move := range shared {
		if move.Held != nil {
			moves[k].Needs = append([]model.Blocker{*move.Held}, moves[k].Needs...)
		}
	}
	held := model.SettleBulk(moves)
	drop = map[int]map[int]*model.Blocker{}
	for k, need := range held {
		if need == nil {
			continue
		}
		if drop[where[k].item] == nil {
			drop[where[k].item] = map[int]*model.Blocker{}
		}
		drop[where[k].item][where[k].ref] = need
	}
	return drop, lowered
}

// blockerMet reports whether version meets a Blocker's Minimum
// (model.MeetsMinimum).
func blockerMet(v ecosystem.Versioning, minimum, version string) bool {
	return model.MeetsMinimum(v, version, minimum)
}

// shownWrittenMsg is the end of the run's writing: what each package's
// edits came to, and the moves that wait for r.
type shownWrittenMsg struct {
	// refused and failed say why packages, by index into the run's
	// items, were not updated: refused planned nothing, failed wrote
	// nothing.
	refused, failed map[int]string
	// saves are the transactions written.
	saves []shownSave
	// changed are the files written; restoreChanged, those of them a
	// .NET restore reads; paths, the written files as the adapters named
	// them, which the watcher may report rather than changed's resolved
	// paths.
	changed, restoreChanged, paths []string
	touched                        []*ecoProject
	// moves are the moves inside declared specs, and moved the packages,
	// by index into the run's items, whose only change they are.
	moves []pendingMove
	moved map[int]bool
	// locked are the lockfiles guget wrote with the edits, which are not
	// behind; lockNotes say what they could not move and why others were
	// left to r.
	locked, lockNotes []string
}

// shownSave is one transaction the run wrote.
type shownSave struct {
	files []string
	items []int
}

// writeShownBatch plans every package of the run and writes the edits, off
// the event loop. Projects that share a written file (a catalog, a
// Directory.Packages.props) are one transaction; each other project is
// its own, so one project's failure leaves the others written. A package
// whose edit of a file overlaps another's is planned again on top of the
// others (ecosystem.FollowUpdater), or, when its adapter cannot, left for
// another press of key: packages sharing a version definition already have
// one version (model.SettleShared). It
// runs no command: the moves inside declared specs come back to wait for
// r, and the lockfiles of the edited projects stay behind.
func writeShownBatch(ctx context.Context, key string, items []shownItem, projects []*ecoProject) shownWrittenMsg {
	msg := shownWrittenMsg{refused: map[int]string{}, failed: map[int]string{}, moved: map[int]bool{}}
	type planned struct {
		item    int
		change  edit.Change
		project *ecoProject
		index   int // the declaration change writes, in project
		version string
	}
	var changes []planned
	ups := make([]ecoUpdate, len(items))
	for i, it := range items {
		up := it.up
		// The lockfiles are written below, once for every package of a
		// transaction.
		up.deferLocks = true
		up.sharers = projects
		if err := up.makeChanges(ctx); err != nil {
			msg.refused[i] = err.Error()
			continue
		}
		ups[i] = up
		for j, change := range up.changes {
			changes = append(changes, planned{i, change, up.changeRefs[j].project, up.changeRefs[j].index, up.changeVersions[j]})
		}
	}
	// Projects joined by a file they both write are one transaction.
	parent := map[*ecoProject]*ecoProject{}
	var find func(p *ecoProject) *ecoProject
	find = func(p *ecoProject) *ecoProject {
		if q, ok := parent[p]; ok && q != p {
			root := find(q)
			parent[p] = root
			return root
		}
		parent[p] = p
		return p
	}
	byFile := map[string]*ecoProject{}
	join := func(path string, p *ecoProject) {
		path = filepath.Clean(path)
		if q, ok := byFile[path]; ok {
			parent[find(p)] = find(q)
		} else {
			byFile[path] = p
			find(p)
		}
	}
	for _, c := range changes {
		join(c.change.Path, c.project)
	}
	// A lockfile guget writes joins the projects it locks too.
	type lockedItem struct {
		item int
		plan *lockPlan
	}
	for i := range ups {
		for _, plan := range ups[i].lockPlans {
			for _, e := range plan.entries {
				join(plan.lockfile, e.ref.project)
				if e.via.project != nil {
					// A sharer's or a dependent's lockfile follows the
					// edit's project.
					join(plan.lockfile, e.via.project)
				}
			}
		}
	}
	var order []*ecoProject
	groups := map[*ecoProject][]planned{}
	groupLocks := map[*ecoProject][]lockedItem{}
	for _, c := range changes {
		root := find(c.project)
		if _, seen := groups[root]; !seen {
			order = append(order, root)
		}
		groups[root] = append(groups[root], c)
	}
	for i := range ups {
		for _, plan := range ups[i].lockPlans {
			root := find(plan.entries[0].ref.project)
			if _, seen := groups[root]; !seen && !slices.Contains(order, root) {
				order = append(order, root)
			}
			groupLocks[root] = append(groupLocks[root], lockedItem{i, plan})
		}
	}
	notDone := func(item int) bool {
		_, refused := msg.refused[item]
		_, failed := msg.failed[item]
		return !refused && !failed
	}
	for _, root := range order {
		group := slices.DeleteFunc(groups[root], func(c planned) bool { return !notDone(c.item) })
		var merged []edit.Change
		// held are the edits of the packages whose edits overlap others',
		// by package, in order.
		var held [][]planned
		for len(group) > 0 {
			list := make([]edit.Change, len(group))
			for i, c := range group {
				list[i] = c.change
			}
			var conflicts []int
			merged, conflicts = edit.Merge(list)
			if len(conflicts) == 0 {
				break
			}
			// A package whose edit overlaps another's leaves the
			// transaction whole, and follows the others below.
			out := map[int]bool{}
			for _, k := range conflicts {
				item := group[k].item
				if out[item] {
					continue
				}
				out[item] = true
				var edits []planned
				for _, c := range group {
					if c.item == item {
						edits = append(edits, c)
					}
				}
				held = append(held, edits)
			}
			group = slices.DeleteFunc(group, func(c planned) bool { return out[c.item] })
		}
		for _, edits := range held {
			next := slices.Clone(merged)
			var refusal string
			for _, c := range edits {
				follower, ok := c.project.adapter.(ecosystem.FollowUpdater)
				if !ok {
					refusal = "it edits the same part of " + filepath.Base(c.change.Path) + " as another package; press " + key + " again"
					break
				}
				change, err := follower.UpdateVersionAfter(ctx, next, c.project.project, c.index, c.version)
				if ctx.Err() != nil {
					return msg
				}
				if err != nil {
					refusal = err.Error()
					break
				}
				same := func(o edit.Change) bool { return filepath.Clean(o.Path) == filepath.Clean(change.Path) }
				if at := slices.IndexFunc(next, same); at >= 0 {
					next[at] = change
				} else {
					next = append(next, change)
				}
			}
			if refusal != "" {
				msg.refused[edits[0].item] = refusal
				continue
			}
			merged = next
			group = append(group, edits...)
		}
		locks := slices.DeleteFunc(slices.Clone(groupLocks[root]), func(l lockedItem) bool { return !notDone(l.item) })
		if len(group) == 0 && len(locks) == 0 {
			continue
		}
		if len(group) == 0 {
			merged = nil
		}
		var groupItems []int
		restores := false
		for _, c := range group {
			if !slices.Contains(groupItems, c.item) {
				groupItems = append(groupItems, c.item)
			}
			restores = restores || workspaceRestore(c.project)
		}
		// Each lockfile of the transaction, written once after all its
		// edits, with every package's moves.
		var lockfiles []string
		for _, l := range locks {
			if !slices.Contains(lockfiles, l.plan.lockfile) {
				lockfiles = append(lockfiles, l.plan.lockfile)
			}
		}
		manifests := slices.Clone(merged)
		for _, lockfile := range lockfiles {
			var writer ecosystem.LockWriter
			var moves []ecosystem.LockMove
			var users []lockedItem
			for _, l := range locks {
				if l.plan.lockfile == lockfile {
					writer = l.plan.writer
					users = append(users, l)
					for _, e := range l.plan.entries {
						moves = append(moves, e.moves...)
					}
				}
			}
			change, held, left, err := writeLockfile(ctx, writer, lockfile, manifests, moves)
			if err != nil {
				return msg // the context ended
			}
			for _, note := range append(held, left) {
				if note != "" && !slices.Contains(msg.lockNotes, note) {
					msg.lockNotes = append(msg.lockNotes, note)
				}
			}
			if left != "" {
				// The tool's moves wait for the restore, as before.
				for _, l := range users {
					for _, e := range l.plan.entries {
						if len(e.commands) > 0 {
							ups[l.item].addMove(e.ref, e.version, e.commands)
						}
						// A dependent whose lockfile only followed the
						// edit is left to its restore too.
						if e.ref.index < 0 && !slices.Contains(msg.touched, e.ref.project) {
							msg.touched = append(msg.touched, e.ref.project)
						}
					}
				}
				continue
			}
			msg.locked = append(msg.locked, lockfile)
			if change.Path != "" {
				merged = append(merged, change)
			}
			for _, l := range users {
				if !slices.Contains(groupItems, l.item) {
					groupItems = append(groupItems, l.item)
				}
				for _, e := range l.plan.entries {
					if !slices.Contains(msg.touched, e.ref.project) {
						msg.touched = append(msg.touched, e.ref.project)
					}
				}
			}
		}
		if len(merged) == 0 {
			continue
		}
		transaction, err := edit.NewPlan(merged...)
		var result edit.Result
		if err == nil {
			result, err = transaction.ApplyContextBuffered(ctx)
			if len(result.Unrecovered) > 0 {
				err = fmt.Errorf("%w; inspect unrecovered files before retrying: %s", err, strings.Join(result.Unrecovered, ", "))
			}
		}
		if err != nil {
			for _, item := range groupItems {
				msg.failed[item] = "save failed: " + logging.RedactCredentials(err.Error())
			}
			continue
		}
		msg.changed = append(msg.changed, result.Changed...)
		for _, change := range merged {
			if !change.ReadOnly {
				msg.paths = append(msg.paths, change.Path)
			}
		}
		if restores {
			msg.restoreChanged = append(msg.restoreChanged, result.Changed...)
		}
		if len(result.Changed) > 0 {
			msg.saves = append(msg.saves, shownSave{files: result.Changed, items: groupItems})
		}
	}
	for i := range items {
		if !notDone(i) {
			continue
		}
		for _, p := range touchedByUpdate(ups[i].changeRefs, projects, nil) {
			if !slices.Contains(msg.touched, p) {
				msg.touched = append(msg.touched, p)
			}
		}
		msg.moves = append(msg.moves, ups[i].moves...)
		if len(ups[i].moves) > 0 && len(ups[i].changes) == 0 {
			msg.moved[i] = true
		}
	}
	return msg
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
			s.refused = addProblem(s.refused, reason, it.name)
			s.action.Note(logging.LevelWarn, it.name+" not updated: "+reason)
		} else if reason, ok := msg.failed[i]; ok {
			it.ended = true
			s.failed = addProblem(s.failed, reason, it.name)
		}
	}
	for _, save := range msg.saves {
		files := make([]string, len(save.files))
		for i, file := range save.files {
			files[i] = m.workspacePath(file)
		}
		names := make([]string, len(save.items))
		for i, item := range save.items {
			names[i] = s.items[item].name
		}
		s.action.Note(logging.LevelInfo, "Saved "+strings.Join(files, ", ")+": "+strings.Join(names, ", "))
	}
	for _, problem := range s.failed {
		s.action.Note(logging.LevelError, strings.Join(problem.names, ", ")+": "+problem.reason)
	}
	s.wrote = len(msg.changed) > 0
	s.touched = msg.touched
	s.locked = append(s.locked, msg.locked...)
	for _, note := range msg.lockNotes {
		s.action.Note(logging.LevelInfo, note)
	}
	m.notePendingRestore(msg.restoreChanged)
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
	m.lastShownKey, m.lastShownUntil = s.key, m.timeNow().Add(shownReloadAfter)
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
	var skipped []string
	if s.pinned > 0 {
		skipped = append(skipped, fmt.Sprintf("%d pinned", s.pinned))
	}
	if s.readOnly > 0 {
		skipped = append(skipped, fmt.Sprintf("%d read-only", s.readOnly))
	}
	if s.unanswered > 0 {
		skipped = append(skipped, fmt.Sprintf("%d not fully checked", s.unanswered))
	}
	if s.loading > 0 {
		skipped = append(skipped, fmt.Sprintf("%d still loading", s.loading))
	}
	if len(skipped) > 0 {
		parts = append(parts, "skipped "+strings.Join(skipped, ", "))
	}
	if s.unread != "" && updated > 0 {
		parts = append(parts, s.unread)
	}
	glyph := "✓ "
	switch {
	case len(s.failed) > 0:
		glyph, isErr = "✗ ", true
	case len(s.refused) > 0 || len(s.heldBack) > 0 || len(s.linked) > 0 || s.unanswered > 0 || s.unread != "" && updated > 0:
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
	if len(skipped) > 0 {
		skippedLong = []string{"skipped " + strings.Join(skipped, ", ")}
		skippedShort = []string{fmt.Sprintf("skipped %d", s.pinned+s.readOnly+s.loading+s.unanswered)}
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
	restores := slices.ContainsFunc(unique, workspaceRestore)
	var others []*ecoProject
	for _, p := range unique {
		if !workspaceRestore(p) {
			others = append(others, p)
		}
	}
	steps := restoreRefreshes(others, nil, s.moves)
	if !restores && len(steps) == 0 {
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
	return s.key + " · " + plural(len(s.items), "package")
}

// confirmShown asks before Ctrl+U or Ctrl+A runs. Cancel has the focus,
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
		return s.app.noticeStatus(shownUpdateKey(plan.stable) + ": wait for the running change to finish, then press it again")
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
	target := "to the update target"
	if plan.stable {
		target = "to the latest stable version"
	}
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
	lines = append(lines, styleSubtle.Render(truncate(target+", "+where, innerW)))
	for _, line := range wrapParts(plan.riskText(), innerW) {
		// Wrapped, not cut: the compatibility count follows the majors.
		lines = append(lines, styleYellow.Render(line))
	}
	if skipped := plan.skippedText(); skipped != "" {
		lines = append(lines, styleYellow.Render(truncate("Skipped: "+skipped, innerW)))
	}
	if plan.pinned > 0 && m.overlayHeight() >= 12 {
		lines = append(lines, styleSubtle.Render(truncate("A pin moves with u, a, U, or A, which ask first.", innerW)))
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
