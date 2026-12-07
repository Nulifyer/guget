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
// manifest edits of each project are written in one transaction, each
// lockfile's moves run in as few tool runs as its tool allows
// (ecosystem.BatchMoves), and the workspace reloads once at the end. The
// run is one entry of the history, and the status row gets one summary.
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
		up := chooseEcoUpdate(row.eco.refs, model.UpdateOptions{SkipPins: true}, pick)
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
		if stable && !slices.Contains(up.targets, row.eco.UpdateTo(true)) {
			// Every declaration moves inside its hold: u's move, not a's.
			change, compat = row.eco.UpdateChange, row.eco.UpdateCompat
		}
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
		// Short, so the running line has room for it beside the run.
		if m.shown.key == key {
			return m.noticeStatus(key + " is already running; esc stops it")
		}
		return m.noticeStatus(key + ": " + m.shown.key + " is running; esc stops it")
	case m.actionBusy() || m.eco.loading || m.lockfileBusy() || len(m.lockWaiting) > 0:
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
	// items are the packages of the run, in list order.
	items []shownItem
	// writing is set while the manifest edits are planned and written;
	// stopAsked, when esc was pressed meanwhile: the lockfile moves then
	// do not start.
	writing, stopAsked bool
	// wrote is set once the run changed a file, so that it ends with a
	// reload.
	wrote bool
	// runs are the lockfile tool runs, in order, once the edits are
	// written.
	runs []shownRun
	// updated are the packages updated, per ecosystem; failed and
	// refused name those that were not, with why; stopped names those
	// whose lockfile move esc stopped or kept from starting.
	updated                   map[ecosystem.ID]int
	failed, refused           []shownProblem
	stopped                   []string
	pinned, readOnly, loading int
	// touched are the projects whose manifests the run edited, for the
	// hint that brings their lockfiles along.
	touched []*ecoProject
	// lockfilesFailed say which lockfile updates after the edits failed
	// and why: "web/package-lock.json (npm install failed)";
	// lockfilesStopped name those esc stopped or kept from starting.
	lockfilesFailed, lockfilesStopped []string
	// capturing is set while a part of the run reports: its status lines
	// are the run's, not the status row's.
	capturing bool
}

// shownItem is one package of the run.
type shownItem struct {
	name string
	eco  ecosystem.ID
	up   ecoUpdate
	// runs counts the lockfile runs the package's moves are part of that
	// have not ended; ended is set once the package is counted in the
	// summary.
	runs  int
	ended bool
}

// shownRun is one lockfile tool run of the run: the moves of every package
// of one lockfile that its tool can make at once, or the lockfile update
// the manifest edits of one lockfile need.
type shownRun struct {
	step lockfileRefresh
	// items are the packages it moves, or whose edits it brings into the
	// lockfile, as indexes into the run's items.
	items []int
	// edits is set for the lockfile update after the manifest edits. Its
	// packages are updated once their edits are saved; its failure or
	// stop is the lockfile's, which the summary names.
	edits bool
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
		updated: map[ecosystem.ID]int{}, pinned: plan.pinned, readOnly: plan.readOnly, loading: plan.loading}
	m.shown = s
	if skipped := plan.skippedText(); skipped != "" {
		action.Note(logging.LevelInfo, "skipped: "+skipped)
	}
	pick := func(r model.Row) (string, bool) {
		if r.State == model.Loading {
			return "", true
		}
		return r.UpdateTo(plan.stable), false
	}
	for _, row := range plan.rows {
		up := chooseEcoUpdate(row.eco.refs, model.UpdateOptions{SkipPins: true}, pick)
		if len(up.edited) == 0 {
			// Nothing left to move: count it as not updated.
			s.refused = addProblem(s.refused, "already at its target", row.name)
			continue
		}
		s.items = append(s.items, shownItem{name: row.name, eco: row.eco.project().project.Ecosystem, up: up})
	}
	if !plan.stable {
		// A package that needs another updated first goes along when
		// the run moves that one far enough; otherwise it waits, as u
		// refuses it.
		s.items = slices.DeleteFunc(s.items, func(it shownItem) bool {
			e := m.shownRow(plan, it.name, it.eco)
			if e == nil {
				return false
			}
			for _, b := range e.Blockers {
				if !s.clears(b, it.eco) {
					s.refused = addProblem(s.refused, "needs "+b.Name+" first", it.name)
					action.Note(logging.LevelWarn, it.name+": "+blockerConflict(b))
					return true
				}
			}
			return false
		})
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
	m.forgetPlans()
	m.ctx.Saving = true
	m.savingSince = m.timeNow()
	m.saveKey = key
	action.Note(logging.LevelInfo, fmt.Sprintf("Writing the edits of %s", plural(len(s.items), "package")))
	items := slices.Clone(s.items)
	projects := m.eco.projects
	pending := m.eco.edited.clone()
	ctx := m.ecoContext()
	root := m.projectDir
	return func() ui.Event { return writeShownBatch(ctx, key, items, root, projects, pending) }
}

// shownRow is the row of the plan named name in ecosystem id.
func (m *App) shownRow(plan shownUpdatePlan, name string, id ecosystem.ID) *ecoRow {
	for _, row := range plan.rows {
		if row.name == name && row.eco.project().project.Ecosystem == id {
			return row.eco
		}
	}
	return nil
}

// clears reports whether the run moves blocker b's package, in b's
// project, to at least the version b needs.
func (s *shownUpdate) clears(b model.Blocker, id ecosystem.ID) bool {
	for _, it := range s.items {
		if it.eco != id || !model.SamePackage(id, it.name, b.Name) {
			continue
		}
		for i, ref := range it.up.edited {
			if ref.project.project.Manifest != b.Project {
				continue
			}
			minimum, strict := strings.CutPrefix(b.Minimum, ">")
			minimum, orEqual := strings.CutPrefix(minimum, "=")
			strict = strict && !orEqual
			c, ok := ref.project.adapter.Versioning().Compare(it.up.versions[i], minimum)
			if ok && (c > 0 || (c == 0 && !strict)) {
				return true
			}
		}
	}
	return false
}

// shownWrittenMsg is the end of the run's writing: what each package's
// edits came to, and the lockfile runs that follow.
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
	runs                           []shownRun
}

// shownSave is one transaction the run wrote.
type shownSave struct {
	files []string
	items []int
}

// writeShownBatch plans every package of the run and writes the edits, off
// the event loop. Projects that share a written file (a catalog, a
// Directory.Packages.props) are one transaction; each other project is
// its own, so one project's failure leaves the others written. Packages
// whose edits of one file overlap are left for another press of key. It
// runs no command: it returns the lockfile moves, joined per lockfile,
// then one lockfile-only update for each lockfile whose manifests it
// edited (editRefreshesAsWritten, planned with pending from the files as
// written), so each lockfile is brought along once at the end of the
// batch. root is the workspace root.
func writeShownBatch(ctx context.Context, key string, items []shownItem, root string, projects []*ecoProject, pending pendingChanges) shownWrittenMsg {
	msg := shownWrittenMsg{refused: map[int]string{}, failed: map[int]string{}}
	type planned struct {
		item    int
		change  edit.Change
		project *ecoProject
	}
	var changes []planned
	ups := make([]ecoUpdate, len(items))
	for i, it := range items {
		up := it.up
		if err := up.makeChanges(ctx); err != nil {
			msg.refused[i] = err.Error()
			continue
		}
		ups[i] = up
		for j, change := range up.changes {
			changes = append(changes, planned{i, change, up.changeRefs[j].project})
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
	for _, c := range changes {
		path := filepath.Clean(c.change.Path)
		if q, ok := byFile[path]; ok {
			parent[find(c.project)] = find(q)
		} else {
			byFile[path] = c.project
			find(c.project)
		}
	}
	var order []*ecoProject
	groups := map[*ecoProject][]planned{}
	for _, c := range changes {
		root := find(c.project)
		if _, seen := groups[root]; !seen {
			order = append(order, root)
		}
		groups[root] = append(groups[root], c)
	}
	notDone := func(item int) bool {
		_, refused := msg.refused[item]
		_, failed := msg.failed[item]
		return !refused && !failed
	}
	for _, root := range order {
		group := slices.DeleteFunc(groups[root], func(c planned) bool { return !notDone(c.item) })
		var merged []edit.Change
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
			// transaction whole, for the next press.
			out := map[int]bool{}
			for _, k := range conflicts {
				if !out[group[k].item] {
					out[group[k].item] = true
					msg.refused[group[k].item] = "it edits the same part of " + filepath.Base(group[k].change.Path) + " as another package; press " + key + " again"
				}
			}
			group = slices.DeleteFunc(group, func(c planned) bool { return out[c.item] })
		}
		if len(group) == 0 {
			continue
		}
		var groupItems []int
		restores := false
		for _, c := range group {
			if !slices.Contains(groupItems, c.item) {
				groupItems = append(groupItems, c.item)
			}
			restores = restores || workspaceRestore(c.project)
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
	// touchedBy are the packages whose edits each touched project's
	// manifest holds.
	touchedBy := map[*ecoProject][]int{}
	for i := range items {
		if notDone(i) {
			for _, p := range touchedByUpdate(ups[i].changeRefs, projects, nil) {
				if !slices.Contains(msg.touched, p) {
					msg.touched = append(msg.touched, p)
				}
				touchedBy[p] = append(touchedBy[p], i)
			}
		}
	}
	// The moves of each lockfile, joined where its tool takes several
	// packages in one run.
	type lockGroup struct {
		adapter ecosystem.Adapter
		moves   []lockfileRefresh
		items   []int
	}
	var locks []*lockGroup
	byLock := map[string]*lockGroup{}
	for i := range items {
		if !notDone(i) {
			continue
		}
		for _, move := range ups[i].moves {
			key := move.path + "\x00" + move.lockfile
			g := byLock[key]
			if g == nil {
				g = &lockGroup{adapter: ups[i].edited[0].project.adapter}
				byLock[key] = g
				locks = append(locks, g)
			}
			g.moves = append(g.moves, move)
			g.items = append(g.items, i)
		}
	}
	for _, g := range locks {
		lists := make([][]ecosystem.Command, len(g.moves))
		for i, move := range g.moves {
			lists[i] = move.commands
		}
		for _, run := range ecosystem.BatchMoves(g.adapter, lists) {
			first := g.moves[run.Moves[0]]
			step := lockfileRefresh{commands: run.Commands, lockfile: first.lockfile, restores: first.restores, path: first.path}
			var runItems []int
			for _, k := range run.Moves {
				for _, manifest := range g.moves[k].manifests {
					if !slices.Contains(step.manifests, manifest) {
						step.manifests = append(step.manifests, manifest)
					}
				}
				if !slices.Contains(runItems, g.items[k]) {
					runItems = append(runItems, g.items[k])
				}
			}
			msg.runs = append(msg.runs, shownRun{step: step, items: runItems})
		}
	}
	for _, step := range editRefreshesAsWritten(root, projects, msg.touched, pending) {
		var runItems []int
		for _, p := range msg.touched {
			if slices.Contains(step.manifests, p.project.Manifest) {
				for _, i := range touchedBy[p] {
					if !slices.Contains(runItems, i) {
						runItems = append(runItems, i)
					}
				}
			}
		}
		msg.runs = append(msg.runs, shownRun{step: step, items: runItems, edits: true})
	}
	return msg
}

// handleShownWritten takes the result of the run's writing: it counts the
// packages it settled, logs each transaction, and starts the lockfile runs,
// or reloads when there are none.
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
	m.pendingRestoreChanges = append(m.pendingRestoreChanges, msg.restoreChanged...)
	s.runs = msg.runs
	for _, run := range s.runs {
		if run.edits {
			continue
		}
		for _, item := range run.items {
			s.items[item].runs++
		}
	}
	// A package with no moves left is updated once its edits are written.
	for i := range s.items {
		s.endItem(i)
	}
	if len(s.runs) > 0 && s.stopAsked {
		for _, run := range s.runs {
			s.stopRun(m, run)
		}
		s.runs = nil
	}
	if len(s.runs) == 0 {
		if s.wrote {
			m.requestReload(reloadRequestedMsg{reason: "package files changed", selection: m.asyncReloadSelection()})
		} else {
			m.maybeStartQueuedReload()
		}
		return nil
	}
	steps := make([]lockfileRefresh, len(s.runs))
	for i, run := range s.runs {
		steps[i] = run.step
	}
	m.actionKey = s.key
	effect := m.runLockfileSteps(steps, lockfileJob{})
	// The runs' end reloads once, also for the manifests written before
	// them: the watcher holds what it sees of them meanwhile.
	m.refreshWrites = append(append(m.refreshWrites, msg.changed...), msg.paths...)
	slices.Sort(m.refreshWrites)
	m.refreshWrites = slices.Compact(m.refreshWrites)
	return effect
}

// endItem counts package i once nothing of it is left to run.
func (s *shownUpdate) endItem(i int) {
	it := &s.items[i]
	if it.ended || it.runs > 0 {
		return
	}
	it.ended = true
	s.updated[it.eco]++
}

// stopRun counts the packages of run, which esc stopped or kept from
// starting, as stopped; for the lockfile update after the edits, the
// lockfile.
func (s *shownUpdate) stopRun(m *App, run shownRun) {
	if run.edits {
		s.lockfilesStopped = append(s.lockfilesStopped, m.workspacePath(run.step.path))
		return
	}
	for _, item := range run.items {
		it := &s.items[item]
		if !it.ended {
			it.ended = true
			s.stopped = append(s.stopped, it.name)
		}
	}
}

// shownRunsEnded counts the packages of the run's lockfile runs once the
// job that ran them ends.
func (m *App) shownRunsEnded(msg lockfilesRefreshedMsg) {
	s := m.shown
	for i, run := range s.runs {
		var end stepEnd
		if i < len(msg.ends) {
			end = msg.ends[i]
		}
		switch {
		case run.edits && end.problem != "":
			s.lockfilesFailed = append(s.lockfilesFailed, m.workspacePath(run.step.path)+" ("+end.problem+")")
		case run.edits && end.ok:
		case end.ok:
			for _, item := range run.items {
				s.items[item].runs--
				s.endItem(item)
			}
		case end.problem != "":
			var names []string
			for _, item := range run.items {
				if it := &s.items[item]; !it.ended {
					it.ended = true
					names = append(names, it.name)
				}
			}
			if len(names) > 0 {
				s.failed = addProblem(s.failed, end.problem+" in "+m.workspacePath(run.step.path), names...)
			}
		default:
			// Stopped, or not started after a stop.
			s.stopRun(m, run)
		}
	}
}

// shownStopWrite is esc while the run writes: the writing ends as planned,
// and the lockfile moves do not start.
func (m *App) shownStopWrite() ui.Effect {
	s := m.shown
	if !s.stopAsked {
		s.stopAsked = true
		s.action.Note(logging.LevelInfo, "esc: the edits being written finish; no lockfile move starts")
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
	// What a stop left, said once: "stopped: 14 not updated (…), 1
	// lockfile not updated (…)".
	var stoppedLong, stoppedShort []string
	if len(s.stopped) > 0 {
		stoppedLong = append(stoppedLong, fmt.Sprintf("%d not updated (%s)", len(s.stopped), strings.Join(s.stopped, ", ")))
		stoppedShort = append(stoppedShort, fmt.Sprintf("%d not updated", len(s.stopped)))
	}
	if len(s.lockfilesStopped) > 0 {
		stoppedLong = append(stoppedLong, fmt.Sprintf("%s not updated (%s)", plural(len(s.lockfilesStopped), "lockfile"), strings.Join(s.lockfilesStopped, ", ")))
		stoppedShort = append(stoppedShort, plural(len(s.lockfilesStopped), "lockfile")+" not updated")
	}
	if len(stoppedLong) > 0 {
		parts = append(parts, "stopped: "+strings.Join(stoppedLong, ", "))
	}
	if len(s.failed) > 0 {
		parts = append(parts, fmt.Sprintf("%d failed: %s", problemCount(s.failed), problemsText(s.failed)))
	}
	if len(s.refused) > 0 {
		parts = append(parts, fmt.Sprintf("%d not updated: %s", problemCount(s.refused), problemsText(s.refused)))
	}
	// The packages' edits stand when the lockfile update after them does
	// not finish; the lockfile is behind until r.
	if len(s.lockfilesFailed) > 0 {
		parts = append(parts, fmt.Sprintf("%s failed: %s", plural(len(s.lockfilesFailed), "lockfile update"), strings.Join(s.lockfilesFailed, ", ")))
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
	case len(s.failed) > 0 || len(s.lockfilesFailed) > 0:
		glyph, isErr = "✗ ", true
	case len(s.stopped) > 0 || len(s.lockfilesStopped) > 0:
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
	var problems, problemsWhy, problemsNamed []string
	if len(stoppedShort) > 0 {
		problems = append(problems, "stopped: "+strings.Join(stoppedShort, ", "))
	}
	problemsWhy = slices.Clone(problems)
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
	if len(s.lockfilesFailed) > 0 {
		more(fmt.Sprintf("%s failed", plural(len(s.lockfilesFailed), "lockfile update")))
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

// shownHint is the one key that makes the run's projects ready to build:
// "; r restores" (dotnet restore, npm install, uv sync). On All Projects r
// does what R does; in a project it covers that project.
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
	steps := restoreRefreshes(others, nil)
	if !restores && len(steps) == 0 {
		return ""
	}
	key := "r"
	if m.selectedEco() != nil && (len(unique) > 1 || (restores && len(steps) > 0)) {
		key = "R"
	}
	return "; " + key + " restores"
}

// shownProgress is the run's part of a busy line: "ctrl+u · 24
// packages" while it writes, then "ctrl+u 1/3 · left-pad, react" with the
// packages of the running tool run, of every run.
func (m *App) shownProgress() string { return m.shownProgressWith(true) }

// shownProgressWith is shownProgress, without the packages' names unless
// names: "ctrl+u 1/3", for a line that has an answer to a key to show.
func (m *App) shownProgressWith(names bool) string {
	s := m.shown
	if s == nil {
		return ""
	}
	if len(s.runs) == 0 || m.refreshJob == nil || m.refreshJob.action != s.action {
		return s.key + " · " + plural(len(s.items), "package")
	}
	step := min(max(m.refreshJob.step, 1), len(s.runs))
	if !names {
		return fmt.Sprintf("%s %d/%d", s.key, step, len(s.runs))
	}
	shown := make([]string, 0, 3)
	items := s.runs[step-1].items
	for _, item := range items[:min(len(items), 3)] {
		shown = append(shown, s.items[item].name)
	}
	text := fmt.Sprintf("%s %d/%d · %s", s.key, step, len(s.runs), strings.Join(shown, ", "))
	if len(items) > 3 {
		text += fmt.Sprintf(" +%d", len(items)-3)
	}
	return text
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
	if !s.app.canMutate() || s.app.actionBusy() || s.app.lockfileBusy() || len(s.app.lockWaiting) > 0 {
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
