package main

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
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
// each package is a queued action (tui_action_queue.go) that runs the
// same update u and a run, one after another; the run is one entry of the
// history, and the status row gets one summary when the last one ends.
// Exact pins and read-only rows are skipped: a pin moves only when its own
// key asks first.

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
	// rows whose data has not arrived.
	pinned, readOnly, loading int
	// majors counts the rows whose move crosses a major version, and
	// unusable those whose target a project's platforms cannot use, as
	// their assessments already say; platforms are those projects'
	// platforms ("net8.0").
	majors, unusable int
	platforms        []string
}

type ecoCount struct {
	id ecosystem.ID
	n  int
}

// planShownUpdate is the plan for the rows the list shows.
func (m *App) planShownUpdate(stable bool) shownUpdatePlan {
	plan := shownUpdatePlan{stable: stable}
	byEco := map[ecosystem.ID]int{}
	pick := func(r model.Row) (string, bool) {
		if r.State == model.Loading {
			return "", true
		}
		return r.UpdateTo(stable), false
	}
	for _, row := range m.packages.rows {
		if row.rule != nil || row.eco == nil {
			continue
		}
		if row.loading {
			plan.loading++
			continue
		}
		if row.eco.UpdateTo(stable) == "" {
			continue
		}
		if row.eco.readOnly() {
			plan.readOnly++
			continue
		}
		up := chooseEcoUpdate(row.eco.refs, true, pick)
		if len(up.edited) == 0 {
			if up.pinned > 0 {
				plan.pinned++
			} else if up.readOnly > 0 {
				plan.readOnly++
			}
			continue
		}
		plan.rows = append(plan.rows, row)
		byEco[row.eco.project().project.Ecosystem]++
		change, compat := targetRisk(row.eco.Row, stable)
		if change == ecosystem.ChangeMajor {
			plan.majors++
		}
		if compat == ecosystem.Incompatible {
			plan.unusable++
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
	switch target := r.UpdateTo(stable); {
	case target == "":
	case !stable && target == o.Update:
		return o.UpdateChange, o.Compat
	case target == o.LatestUpdate:
		return o.LatestChange, o.LatestCompat
	case target == o.Update:
		return o.UpdateChange, o.Compat
	}
	return ecosystem.ChangeUnknown, ecosystem.CompatUnknown
}

// riskText is "12 major versions · 2 do not support net8.0", or "" when
// no move is known to cross a major version or miss a platform.
func (p shownUpdatePlan) riskText() string {
	var parts []string
	if p.majors > 0 {
		parts = append(parts, plural(p.majors, "major version"))
	}
	if p.unusable > 0 {
		verb := "do not support"
		if p.unusable == 1 {
			verb = "does not support"
		}
		what := "what their projects declare"
		if len(p.platforms) > 0 && len(p.platforms) <= 2 {
			what = strings.Join(p.platforms, ", ")
		}
		parts = append(parts, fmt.Sprintf("%d %s %s", p.unusable, verb, what))
	}
	return strings.Join(parts, " · ")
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
		return m.errorStatus("Workspace is out of date; fix files and Ctrl+R before updating")
	case m.shown != nil:
		return m.noticeStatus(key + ": the update of every package shown is running; esc stops it")
	case m.actionBusy() || m.eco.loading:
		return m.noticeStatus(key + ": wait for the running change to finish, then press it again")
	}
	plan := m.planShownUpdate(stable)
	if len(plan.rows) == 0 {
		what := "the update target"
		if stable {
			what = "the latest stable version"
		}
		text := "Nothing shown to update to " + what
		if skipped := plan.skippedText(); skipped != "" {
			text += "; skipped: " + skipped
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
	// done counts the packages whose update ended; current is the one
	// running.
	done       int
	current    string
	currentEco ecosystem.ID
	// updated are the packages updated, per ecosystem; failed and
	// refused name those that were not, with why.
	updated                   map[ecosystem.ID]int
	failed, refused           []string
	pinned, readOnly, loading int
	// dropped counts the packages esc took off the queue.
	dropped int
	// touched are the projects whose manifests the run edited, for the
	// hint that brings their lockfiles along.
	touched []*ecoProject
	// capturing is set while an update of the run reports: its status
	// lines are the run's, not the status row's.
	capturing bool
	// errored is set when the current package's update reported an error.
	errored bool
	// result is the current package's last status line.
	result string
}

// startShownUpdate runs a confirmed plan.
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
	m.shown = &shownUpdate{key: key, stable: plan.stable, action: action, since: m.timeNow(), total: len(plan.rows),
		updated: map[ecosystem.ID]int{}, pinned: plan.pinned, readOnly: plan.readOnly, loading: plan.loading}
	if skipped := plan.skippedText(); skipped != "" {
		action.Note(logging.LevelInfo, "skipped: "+skipped)
	}
	item := m.selectedItemKey()
	for _, row := range plan.rows {
		a := queuedAction{key: key, name: row.name, item: item, ecosystem: row.eco.project().project.Ecosystem, shown: true}
		a.run = func(m *App) ui.Effect {
			found, ok := m.queuedRow(a)
			if !ok {
				m.shownStep(a.name, a.ecosystem)
				m.shown.refused = append(m.shown.refused, a.name+" (no longer listed)")
				m.shownStepEnd()
				return nil
			}
			return m.updateShownRow(found)
		}
		// The queue holds the run; its own limit is for presses.
		m.actionQueue = append(m.actionQueue, a)
	}
	return m.runQueuedActions()
}

// shownStep begins the update of name, a package of id.
func (m *App) shownStep(name string, id ecosystem.ID) {
	s := m.shown
	s.current, s.currentEco, s.result, s.errored = name, id, "", false
}

// shownStepEnd records how the current package's update ended.
func (m *App) shownStepEnd() {
	s := m.shown
	if s == nil || s.current == "" {
		return
	}
	s.done++
	s.current = ""
}

// updateShownRow updates one row of the run, as u or a would, without the
// questions: pins are left alone and read-only declarations skipped.
func (m *App) updateShownRow(row packageRow) ui.Effect {
	s := m.shown
	e := row.eco
	m.shownStep(row.name, e.project().project.Ecosystem)
	pick := func(r model.Row) (string, bool) {
		if r.State == model.Loading {
			return "", true
		}
		return r.UpdateTo(s.stable), false
	}
	up := chooseEcoUpdate(e.refs, true, pick)
	switch {
	case len(up.edited) == 0:
		// An earlier update of the run moved it, through a shared entry.
		m.shownStepEnd()
		return nil
	case !s.stable && len(e.Blockers) > 0:
		s.refused = append(s.refused, row.name+" (needs "+e.Blockers[0].Name+" first)")
		s.action.Note(logging.LevelWarn, row.name+": "+blockerConflict(e.Blockers[0]))
		m.shownStepEnd()
		return nil
	}
	written := up.targets[0]
	if len(up.targets) > 1 {
		written = "the newest in range"
		if s.stable {
			written = "the latest stable version"
		}
	}
	m.actionKey = s.key
	s.capturing = true
	defer func() { s.capturing = false }()
	return m.applyEcoUpdate(up, row.name, written, s.key, false)
}

// captureShown takes a status line of the running update for the run's
// summary; it reports false when the line is the status row's.
func (m *App) captureShown(text string, isErr bool) bool {
	s := m.shown
	if s == nil || !s.capturing {
		return false
	}
	if text == "" {
		return true
	}
	s.result = text
	s.errored = s.errored || isErr
	return true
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

// shownQueued reports whether packages of the run still wait in the queue.
func (m *App) shownQueued() bool {
	return slices.ContainsFunc(m.actionQueue, func(a queuedAction) bool { return a.shown })
}

// settleShown is called after each event: once the current package's
// update has ended it is counted, and once the last has, the run ends.
func (m *App) settleShown() ui.Effect {
	s := m.shown
	if s == nil || m.actionBusy() || len(m.toolJobs()) > 0 {
		return nil
	}
	if s.current != "" {
		name, text := s.current, s.result
		switch {
		case s.errored && strings.HasPrefix(text, "▲ ") && !strings.HasPrefix(text, "▲ Save failed"):
			// A refusal: nothing was written.
			s.refused = append(s.refused, name+" ("+shownReason(text)+")")
		case s.errored:
			s.failed = append(s.failed, name+" ("+shownReason(text)+")")
		case strings.HasPrefix(text, "✓ ") || strings.HasPrefix(text, "Updated "):
			s.updated[s.currentEco]++
		case text != "":
			s.refused = append(s.refused, name+" ("+shownReason(text)+")")
		}
		m.shownStepEnd()
	}
	if m.shownQueued() {
		return nil
	}
	return m.finishShown()
}

// shownReason shortens a status line to why a package was not updated:
// "▲ Not updated: wait for ..." to "wait for ...".
func shownReason(text string) string {
	text = logStatusText(text)
	for _, lead := range []string{"Not updated: ", "Save failed: "} {
		if _, rest, ok := strings.Cut(text, lead); ok {
			return rest
		}
	}
	if _, rest, ok := strings.Cut(text, " not updated: "); ok {
		return rest
	}
	return text
}

// finishShown ends the run with one summary on the status row and one
// hint that brings the lockfiles along.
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
// · npm 11 · Go 4 · Cargo 3) in 14s · skipped 3 pinned; r restores and
// updates the lockfiles", or with failures "✗ Updated 22 of 24 packages
// · 2 failed: axios (...), serde (...) · l for logs".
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
	if s.dropped > 0 {
		parts = append(parts, fmt.Sprintf("stopped: %d not started", s.dropped))
	}
	if len(s.failed) > 0 {
		parts = append(parts, fmt.Sprintf("%d failed: %s", len(s.failed), strings.Join(s.failed, ", ")))
	}
	if len(s.refused) > 0 {
		parts = append(parts, fmt.Sprintf("%d not updated: %s", len(s.refused), strings.Join(s.refused, ", ")))
	}
	var skipped []string
	if s.pinned > 0 {
		skipped = append(skipped, fmt.Sprintf("%d pinned", s.pinned))
	}
	if s.readOnly > 0 {
		skipped = append(skipped, fmt.Sprintf("%d read-only", s.readOnly))
	}
	if s.loading > 0 {
		skipped = append(skipped, fmt.Sprintf("%d still loading", s.loading))
	}
	if len(skipped) > 0 {
		parts = append(parts, "skipped "+strings.Join(skipped, ", "))
	}
	glyph := "✓ "
	switch {
	case len(s.failed) > 0:
		glyph, isErr = "✗ ", true
	case s.dropped > 0:
		glyph = "■ "
	case len(s.refused) > 0:
		glyph = "▲ "
	}
	text := glyph + strings.Join(parts, " · ")
	if updated > 0 {
		text += m.shownHint(s.touched)
	}
	if isErr {
		text += " · l for logs"
	}
	// A narrow row drops detail the log keeps, in this order: the names
	// that failed, the counts per ecosystem, then the time and what was
	// skipped, and last the pointer to the log. The hint for what to run
	// next stays.
	width := m.layoutWidth() - 6
	if m.multiEcosystem() {
		width -= 16 // the short ecosystem filter, "e/E ‹all› 1/6"
	}
	full = text
	if style.Width(text) <= width {
		return text, full, isErr
	}
	plain := fmt.Sprintf("Updated %s", plural(updated, "package"))
	if updated < s.total {
		plain = fmt.Sprintf("Updated %d of %s", updated, plural(s.total, "package"))
	}
	var problems []string
	if s.dropped > 0 {
		problems = append(problems, fmt.Sprintf("stopped: %d not started", s.dropped))
	}
	if len(s.failed) > 0 {
		problems = append(problems, fmt.Sprintf("%d failed", len(s.failed)))
	}
	if len(s.refused) > 0 {
		problems = append(problems, fmt.Sprintf("%d not updated", len(s.refused)))
	}
	// What was skipped, then just how many: the question said which.
	var skippedLong, skippedShort []string
	if len(skipped) > 0 {
		skippedLong = []string{"skipped " + strings.Join(skipped, ", ")}
		skippedShort = []string{fmt.Sprintf("skipped %d", s.pinned+s.readOnly+s.loading)}
	}
	hint := ""
	if updated > 0 {
		hint = m.shownHint(s.touched)
	}
	// The fewest words for the count, before what was skipped goes:
	// "Updated 24 · skipped 3; r restores + lockfiles".
	terse := fmt.Sprintf("Updated %d", updated)
	if updated < s.total {
		terse = fmt.Sprintf("Updated %d of %d", updated, s.total)
	}
	// The footer's own words for r's two halves, when the hint's are too
	// long: "; r restores + lockfiles".
	short := strings.Replace(hint, " and updates the lockfiles", " + lockfiles", 1)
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
	for _, c := range []string{
		candidate(parts[0], true, hint, problems, skippedLong),
		candidate(plain+elapsed, true, hint, problems, skippedLong),
		candidate(plain, true, hint, problems, skippedLong),
		candidate(plain, isErr, hint, problems, skippedLong),
		candidate(plain, isErr, hint, problems, skippedShort),
		candidate(plain, isErr, short, problems, skippedShort),
		candidate(terse, isErr, short, problems, skippedShort),
		candidate(plain, true, hint, problems),
		candidate(plain, false, hint, problems),
		candidate(plain, false, short, problems),
	} {
		text = c
		if style.Width(c) <= width {
			break
		}
	}
	return text, full, isErr
}

// shownHint is the one key that brings the run's edits along: "; r
// restores", "; r updates package-lock.json", "; r restores and updates
// the lockfiles". On All Projects r does what R does; in a project it
// covers that project.
func (m *App) shownHint(touched []*ecoProject) string {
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
	restores := slices.ContainsFunc(unique, workspaceRestore)
	var others []*ecoProject
	for _, p := range unique {
		if !workspaceRestore(p) {
			others = append(others, p)
		}
	}
	steps := lockfileRefreshes(others, nil)
	key := "r"
	if m.selectedEco() != nil && (len(unique) > 1 || (restores && len(steps) > 0)) {
		key = "R"
	}
	switch {
	case restores && len(steps) > 0:
		return "; " + key + " restores and updates the lockfiles"
	case restores:
		return "; " + key + " restores"
	case len(steps) == 1:
		return "; " + key + " " + steps[0].verb() + "s " + steps[0].lockfile
	case len(steps) > 1 && allRestore(steps):
		return "; " + key + " restores their LibMan libraries"
	case len(steps) > 1:
		return "; " + key + " updates the lockfiles"
	}
	return ""
}

// shownProgress is the run's part of a busy line: "update shown 5/24 ·
// vite".
func (m *App) shownProgress() string {
	s := m.shown
	if s == nil {
		return ""
	}
	text := fmt.Sprintf("%s %d/%d", s.key, min(s.done+1, s.total), s.total)
	if s.current != "" {
		text += " · " + s.current
	}
	return text
}

// dropShown counts the run's packages esc took off the queue.
func (m *App) dropShown(n int) {
	if m.shown != nil {
		m.shown.dropped += n
	}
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
	if !s.app.canMutate() || s.app.actionBusy() {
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
		styleSubtle.Render(truncate(m.countsText(plan.counts), innerW)),
		styleSubtle.Render(truncate(target+", "+where, innerW)),
	}
	if risk := plan.riskText(); risk != "" {
		lines = append(lines, styleYellow.Render(truncate(risk, innerW)))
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
