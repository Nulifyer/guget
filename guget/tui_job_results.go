package main

import (
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/nulifyer/guget/internal/history"
	"github.com/nulifyer/guget/internal/logging"
	"github.com/nulifyer/guget/internal/toolrun"
	ui "github.com/nulifyer/guget/internal/ui"
	style "github.com/nulifyer/guget/internal/ui/style"
)

// R starts a .NET restore and the lockfile updates as two jobs, and a save
// can start a lockfile update while a restore runs. Jobs that overlap form
// a batch: a job that ends while another runs adds a note to the running
// line, and the status row gets one summary, naming every failure and
// every stop, when the last job of the batch ends.

// jobOutcome is how one tool job ended.
type jobOutcome struct {
	// status is the status line when the job ran alone.
	status string
	isErr  bool
	// part is the job's part of a combined summary, without a glyph:
	// "Restored 2 projects", "2 of 3 lockfiles failed (package-lock.json,
	// Cargo.lock)". short is the same with fewer names, for a narrow row.
	part, short string
	// note is the job's result on the running line while other jobs run:
	// "✗ dotnet restore failed (1 of 2)".
	note string
	// failed is set when a command failed or timed out.
	failed bool
	// stops are the commands esc stopped.
	stops []stoppedCommand
	// restore is set for a .NET restore, whose part leads the summary as
	// R starts it first.
	restore bool
	// restored is how many projects a successful part says it restored,
	// "Restored Api.csproj" as much as "Restored 2 projects", so R's
	// summary adds the halves up (sumRestored). For a failed restore it is
	// how many projects it did restore, which the summary's one count
	// includes. 0 for any other part.
	restored int
	// action is the history entry the job's commands are steps of.
	action *history.Action
	// progress is how far a stopped job got, the start of its part: "0 of
	// 3 projects restored". A stop summary too long for the row drops it
	// first; the log keeps it.
	progress string
	// notice is what a success hides that the user must know, such as
	// install scripts a restore skipped: "npm skipped esbuild's install
	// script (allowScripts)". It follows the parts of a combined summary,
	// with the pointer to the log.
	notice string
}

// stoppedCommand is one command esc stopped, for the summary.
type stoppedCommand struct {
	text  string // "npm install (src/client/package-lock.json)"
	short string // "npm install"
	after time.Duration
}

// jobBatch collects the outcomes of overlapping jobs.
type jobBatch struct {
	since    time.Time
	outcomes []jobOutcome
}

// beginJobBatch starts a batch when no job runs yet; a job that starts
// while another runs joins the running batch.
func (m *App) beginJobBatch() {
	if m.jobBatch == nil || len(m.toolJobs()) == 0 {
		m.jobBatch = &jobBatch{since: m.timeNow()}
	}
}

// finishJob records how a job ended. While other jobs still run, the
// running line shows its note; when it was the last, the status row gets
// the batch's summary.
func (m *App) finishJob(o jobOutcome) ui.Effect {
	if m.shown != nil && o.action == m.shown.action {
		// A lockfile move of Ctrl+U: its result is the run's.
		m.shown.capturing = true
		defer func() {
			if m.shown != nil {
				m.shown.capturing = false
			}
		}()
	}
	m.logActionEnd(o.action, o.status, o.isErr)
	if m.jobBatch == nil {
		m.jobBatch = &jobBatch{since: m.timeNow()}
	}
	m.jobBatch.outcomes = append(m.jobBatch.outcomes, o)
	if len(m.toolJobs()) > 0 {
		return nil
	}
	batch := m.jobBatch
	m.jobBatch = nil
	// Each job's result is a note of its history entry; the combined
	// summary is for the status row.
	width := m.statusRoom()
	// The summary leaves room for the changes the stop dropped, which it
	// must not lose to the row's cut.
	status, isErr := batch.summary(m.timeNow(), width-style.Width(droppedNote(m.droppedOnStop, 0)))
	if len(m.droppedOnStop) > 0 {
		dropped := droppedNote(m.droppedOnStop, width-style.Width(status))
		// Right after what was stopped: a narrow row cuts the middle of
		// the summary, and the dropped changes are what the log alone
		// would otherwise tell.
		if i := strings.Index(status, " · "); i >= 0 {
			status = status[:i] + dropped + status[i:]
		} else {
			status += dropped
		}
		m.droppedOnStop = nil
	}
	if none := m.noRestore; len(none) > 0 && !isErr && !strings.HasPrefix(status, "■") {
		// What R could not restore, when the row has room; the log names
		// each.
		m.noRestore = nil
		note := " · " + none[0] + " has no restore"
		if len(none) > 1 {
			note = fmt.Sprintf(" · %d projects have no restore", len(none))
		}
		logging.Info("No restore for %s", strings.Join(none, ", "))
		if style.Width(status+note) <= width {
			status += note
		}
	}
	m.noRestore = nil
	return m.setStatus(status, isErr)
}

// summary is the status line once every job of the batch ended, at most
// width cells when it can be: "✗ Restore failed: Api.Tests.csproj · 2 of
// 3 lockfiles failed (package-lock.json, Cargo.lock) · l for logs", or
// "✓ Restored 2 projects · updated 3 lockfiles in 14s".
func (b *jobBatch) summary(now time.Time, width int) (string, bool) {
	if len(b.outcomes) == 1 {
		return b.outcomes[0].status, b.outcomes[0].isErr
	}
	var stops []stoppedCommand
	failed := false
	for _, o := range b.outcomes {
		stops = append(stops, o.stops...)
		failed = failed || o.failed
	}
	slices.SortStableFunc(stops, func(a, b stoppedCommand) int { return int(b.after - a.after) })
	// A failure leads, so the ✗ is in front of what failed; then the
	// restore, as R starts it first.
	outcomes := slices.Clone(b.outcomes)
	slices.SortStableFunc(outcomes, func(a, b jobOutcome) int {
		switch {
		case a.failed != b.failed:
			if a.failed {
				return -1
			}
			return 1
		case a.restore == b.restore:
			return 0
		case a.restore:
			return -1
		}
		return 1
	})
	took := ""
	if d := now.Sub(b.since); d >= time.Second {
		took = " in " + toolrun.FormatDuration(d.Truncate(time.Second))
	}
	// A notice follows the time, which belongs to the parts before it.
	var notices []string
	for _, o := range outcomes {
		if o.notice != "" && !slices.Contains(notices, o.notice) {
			notices = append(notices, o.notice)
		}
	}
	end := took
	if len(notices) > 0 && !failed && len(stops) == 0 {
		end = took + " · " + strings.Join(notices, " · ") + "; l for logs"
	}
	compose := func(short bool) string {
		var parts []string
		if len(stops) > 0 {
			texts := make([]string, len(stops))
			for i, stop := range stops {
				texts[i] = stop.text
				if short && stop.short != "" {
					texts[i] = stop.short
				}
				if stop.after > 0 {
					texts[i] += " after " + toolrun.FormatDuration(stop.after.Truncate(time.Second))
				}
			}
			parts = append(parts, "Stopped "+joinAnd(texts))
		}
		counts := make([]int, len(parts))
		// A failed restore's part is its failure; what it did restore
		// joins the one count after the failures.
		extra, afterFailed := 0, len(parts)
		for _, o := range outcomes {
			part := o.part
			if short && o.short != "" {
				part = o.short
			}
			// R pressed again re-runs a job; its result is said once.
			if part != "" && !slices.Contains(parts, part) {
				parts = append(parts, part)
				if o.failed {
					counts = append(counts, 0)
					extra += o.restored
					afterFailed = len(parts)
				} else {
					counts = append(counts, o.restored)
				}
			}
		}
		if len(stops) > 0 {
			// A stopped job counts what it restored in its own part ("0 of
			// 3 projects restored"); a second count would contradict it.
			extra = 0
		}
		parts = sumRestored(parts, counts, extra, afterFailed)
		for i := range parts {
			if i == 0 {
				parts[i] = upperFirst(parts[i])
			} else {
				parts[i] = lowerFirst(parts[i])
			}
		}
		text := strings.Join(parts, " · ")
		switch {
		case len(stops) > 0:
			text = "■ " + text
		case failed:
			text = "✗ " + text
		default:
			text = "✓ " + text + end
		}
		if failed {
			text += " · l for logs"
		}
		return text
	}
	text := compose(false)
	if style.Width(text) > width {
		text = compose(true)
	}
	// Still too wide: each part loses its asides, a success's first, so
	// both halves of R stay ("Restored Api.csproj · updated 2 lockfiles")
	// rather than the row cutting the second.
	for _, failedToo := range []bool{false, true} {
		if style.Width(text) <= width {
			break
		}
		for i := range outcomes {
			if failedToo || !outcomes[i].failed {
				outcomes[i].part, outcomes[i].short = dropAsides(outcomes[i].part), dropAsides(outcomes[i].short)
			}
		}
		text = compose(true)
	}
	// Still too wide with a stop: the stopped jobs' progress goes, so the
	// row keeps what was stopped and what failed whole.
	if style.Width(text) > width && len(stops) > 0 {
		for i := range outcomes {
			if p := outcomes[i].progress; p != "" {
				outcomes[i].part = strings.TrimPrefix(strings.TrimPrefix(outcomes[i].part, p), " · ")
				outcomes[i].short = strings.TrimPrefix(strings.TrimPrefix(outcomes[i].short, p), " · ")
			}
		}
		text = compose(true)
	}
	// Still too wide for a success: the time and the notice stay and the
	// parts before them are cut, "✓ Restored 2 projects · updated 3 lockf…
	// in 12s"; a notice too long for that is said in fewer words.
	if style.Width(text) > width && !failed && len(stops) == 0 && end != "" {
		if width-style.Width(end) < 24 && len(notices) > 0 {
			end = took + " · install scripts skipped; l for logs"
		}
		if room := width - style.Width(end); room >= 12 {
			text = clipText(strings.TrimSuffix(compose(true), end), room) + end
		}
	}
	return text, failed
}

// dropAsides removes the parenthesized asides of a summary part:
// "Restored Api.csproj (1 affected by package edits)" becomes "Restored
// Api.csproj". The log keeps them.
func dropAsides(s string) string {
	for {
		open := strings.Index(s, " (")
		if open < 0 {
			return s
		}
		depth, end := 0, -1
		for i := open + 1; i < len(s) && end < 0; i++ {
			switch s[i] {
			case '(':
				depth++
			case ')':
				if depth--; depth == 0 {
					end = i
				}
			}
		}
		if end < 0 {
			return s
		}
		s = s[:open] + s[end+1:]
	}
}

// jobNotes are the running line's notes of the jobs that ended while
// others run.
func (m *App) jobNotes() []string {
	if m.jobBatch == nil {
		return nil
	}
	var notes []string
	for _, o := range m.jobBatch.outcomes {
		if o.note != "" && !slices.Contains(notes, o.note) {
			notes = append(notes, o.note)
		}
	}
	return notes
}

// restoreOutcome is how a dotnet restore job ended.
func restoreOutcome(msg restoreResultMsg) jobOutcome {
	status, isErr := restoreSummary(msg)
	o := jobOutcome{status: status, isErr: isErr, failed: msg.failed > 0, restore: true, action: msg.action}
	switch {
	case msg.stopped:
		o.stops = []stoppedCommand{stoppedCommandOf(msg.stoppedCommand, msg.stoppedTarget, msg.stoppedAfter)}
		if msg.planned > 1 {
			o.part = fmt.Sprintf("%d of %d projects restored", msg.done, msg.planned)
			o.progress = o.part
		}
		if msg.failed > 0 {
			o.part, o.short = joinParts(o.part, restoreFailurePart(msg, true)), joinParts(o.part, restoreFailurePart(msg, false))
		}
		o.note = "■ dotnet restore stopped"
	case msg.failed > 0 || msg.err != nil:
		o.failed = true
		o.part, o.short = restoreFailurePart(msg, true), restoreFailurePart(msg, false)
		o.note = fmt.Sprintf("✗ dotnet restore failed (%d of %d)", max(1, msg.failed), max(1, msg.projects))
		o.restored = msg.done
	default:
		o.part = strings.TrimPrefix(status, "✓ ")
		o.note = "✓ " + lowerFirst(o.part)
		o.restored = msg.projects
	}
	return o
}

// restoreFailurePart names the projects whose restore failed, up to three:
// "Restore failed: Api.Tests.csproj"; or counts them.
func restoreFailurePart(msg restoreResultMsg, names bool) string {
	if names && len(msg.failedNames) > 0 && len(msg.failedNames) <= 3 {
		return "Restore failed: " + strings.Join(msg.failedNames, ", ")
	}
	return fmt.Sprintf("Restore failed for %d of %d projects", max(1, msg.failed), max(1, msg.projects))
}

// lockfileOutcome is how a lockfile update job ended.
func lockfileOutcome(msg lockfilesRefreshedMsg, status string, isErr bool) jobOutcome {
	o := jobOutcome{status: status, isErr: isErr, failed: msg.failed > 0, action: msg.action}
	what, done := "lockfile update", "lockfiles updated"
	if msg.restoring() {
		what, done = "restore", "projects restored"
	}
	if msg.stopped {
		o.stops = []stoppedCommand{stoppedCommandOf(msg.stoppedCommand, msg.stoppedTarget, msg.stoppedAfter)}
		if msg.planned > 1 {
			o.part = fmt.Sprintf("%d of %d %s", msg.done, msg.planned, done)
			o.progress = o.part
		}
		if msg.failed > 0 {
			o.part, o.short = joinParts(o.part, lockfileFailurePart(msg, true)), joinParts(o.part, lockfileFailurePart(msg, false))
		}
		o.note = "■ " + what + " stopped"
		return o
	}
	if msg.failed > 0 {
		o.part, o.short = lockfileFailurePart(msg, true), lockfileFailurePart(msg, false)
		o.note = fmt.Sprintf("✗ %s failed (%d of %d)", what, msg.failed, msg.runs)
		if msg.restoring() {
			o.restored = msg.done
		}
		return o
	}
	o.part = strings.TrimPrefix(status, "✓ ")
	o.note = "✓ " + lowerFirst(o.part)
	if msg.restoring() && strings.HasPrefix(status, "✓ Restored ") {
		o.restored = msg.runs
	}
	return o
}

// lockfileFailurePart names the lockfiles whose update failed: "2 of 3
// lockfiles failed (package-lock.json, Cargo.lock)", or the projects whose
// restore did: "1 of 2 restores failed (web)". A single failed restore
// leads with what failed, as dotnet restore's does, so a summary that
// capitalizes its first part never changes the project's name:
// "Restore failed: bookshelf-client", not "Bookshelf-client failed".
func lockfileFailurePart(msg lockfilesRefreshedMsg, names bool) string {
	if msg.runs == 1 && len(msg.failedNames) == 1 {
		name := msg.failedNames[0]
		if target, after, ok := strings.Cut(name, " timed out "); ok {
			if msg.restoring() {
				return "Restore timed out " + after + ": " + target
			}
			return name
		}
		if msg.restoring() {
			return "Restore failed: " + name
		}
		return name + " failed"
	}
	text := fmt.Sprintf("%d of %d lockfiles failed", msg.failed, msg.runs)
	if msg.restores == msg.runs {
		text = fmt.Sprintf("%d of %d restores failed", msg.failed, msg.runs)
	}
	if names && len(msg.failedNames) > 0 {
		text += " (" + strings.Join(msg.failedNames, ", ") + ")"
	}
	return text
}

// stoppedCommandOf is a command esc stopped, for the summary.
func stoppedCommandOf(command, target string, after time.Duration) stoppedCommand {
	return stoppedCommand{text: stoppedCommandText(command, target), short: shortCommand(command), after: after}
}

// stoppedCommandText is "npm install (web/package-lock.json)".
func stoppedCommandText(command, target string) string {
	text := shortCommand(command)
	if target != "" {
		text += " (" + target + ")"
	}
	return text
}

func joinParts(parts ...string) string {
	var kept []string
	for _, part := range parts {
		if part != "" {
			kept = append(kept, part)
		}
	}
	return strings.Join(kept, " · ")
}

// joinAnd joins items as "a", "a and b", or "a, b and c".
func joinAnd(items []string) string {
	switch len(items) {
	case 0:
		return ""
	case 1:
		return items[0]
	}
	return strings.Join(items[:len(items)-1], ", ") + " and " + items[len(items)-1]
}

// upperFirst capitalizes a sentence. A file name is left as it is:
// "package-lock.json timed out".
func upperFirst(s string) string {
	word, _, _ := strings.Cut(s, " ")
	if s == "" || strings.ContainsAny(word, "./\\") {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// lowerFirst lowers the first letter of a sentence that continues another:
// "Restored 2 projects" to "restored 2 projects". A file name is left as
// it is.
func lowerFirst(s string) string {
	word, _, _ := strings.Cut(s, " ")
	if s == "" || strings.ContainsAny(word, "./\\") || strings.ToUpper(word) == word {
		return s
	}
	return strings.ToLower(s[:1]) + s[1:]
}

// markProjects records which projects a job failed to bring up to date,
// for the Projects panel, and clears those it brought up to date.
func (m *App) markProjects(failed, done []string, problem string) {
	for _, manifest := range done {
		delete(m.failedProjects, manifest)
	}
	if len(failed) == 0 {
		return
	}
	if m.failedProjects == nil {
		m.failedProjects = make(map[string]string)
	}
	for _, manifest := range failed {
		m.failedProjects[manifest] = problem
	}
}

// projectProblem is the Projects panel's note for a project whose last
// restore or lockfile update failed, or "".
func (m *App) projectProblem(p *ecoProject) string {
	if p == nil {
		return ""
	}
	return m.failedProjects[p.project.Manifest]
}

// toolErrorLine is the line of a failed tool's output that says what went
// wrong, for the status row: the message of the first "Error: ..." line,
// else the first line that reports an error, else the first line, else
// how the tool ended. Prefixes that only name the tool are dropped.
func toolErrorLine(tail []string, err error) string {
	if conflict := npmConflict(tail); conflict != "" {
		return conflict
	}
	for _, line := range tail {
		if _, message, ok := strings.Cut(line, "Error: "); ok && strings.TrimSpace(message) != "" {
			return strings.TrimSpace(message)
		}
	}
	for _, line := range tail {
		lower := strings.ToLower(line)
		at := strings.Index(lower, "error")
		if at < 0 {
			continue
		}
		message := strings.TrimLeft(line[at+len("error"):], ": ")
		// npm's header lines name a field, not the problem.
		if field, _, _ := strings.Cut(message, " "); slices.Contains([]string{"code", "syscall", "path", "dest", "errno"}, field) {
			continue
		}
		if message = strings.TrimSpace(message); message != "" {
			return message
		}
	}
	for _, line := range tail {
		if line = strings.TrimSpace(line); line != "" {
			return line
		}
	}
	if err != nil {
		return err.Error()
	}
	return ""
}

// npmPeer is npm's line under "Could not resolve dependency:":
// peer react@"^18.0.0" from @tanstack/react-query@5.24.1.
var npmPeer = regexp.MustCompile(`^(peer\s+)?(\S+?)@"([^"]*)" from (\S+)$`)

// npmConflict names the package behind npm's ERESOLVE, which its first
// line does not: "@tanstack/react-query@5.24.1 needs peer react@^18.0.0".
// Empty when the output is not an ERESOLVE or does not say.
func npmConflict(tail []string) string {
	if !slices.ContainsFunc(tail, func(line string) bool { return strings.Contains(line, "ERESOLVE") }) {
		return ""
	}
	for i, line := range tail {
		if !strings.Contains(line, "Could not resolve dependency:") || i+1 == len(tail) {
			continue
		}
		next := tail[i+1]
		for _, prefix := range []string{"npm error ", "npm ERR! "} {
			if _, rest, ok := strings.Cut(next, prefix); ok {
				next = rest
				break
			}
		}
		next = strings.TrimSpace(next)
		if match := npmPeer.FindStringSubmatch(next); match != nil {
			return fmt.Sprintf("%s needs %s%s@%s", match[4], match[1], match[2], match[3])
		}
		if next != "" {
			return "could not resolve " + next
		}
	}
	return ""
}

// unrestoredEdit is what guget edited of a project outside NuGet since its last
// restore.
type unrestoredEdit struct {
	files []string
	// covers are the manifests the project's restore covers: those of the
	// workspace members with its lockfile.
	covers []string
	// behind is the lockfile the last edit left behind, or empty.
	behind string
}

// noteEcoPendingRestore adds an edit of touched that changed the files changed
// to m.eco.unrestored, for the projects lockfilesBehind would list: those with
// something to restore. The lockfiles guget wrote, locked, are not behind.
func (m *App) noteEcoPendingRestore(touched []*ecoProject, changed, locked []string) {
	for _, p := range touched {
		if workspaceRestore(p) {
			continue
		}
		manifest, lock := p.project.Manifest, p.project.Lockfile
		files := slices.DeleteFunc(slices.Clone(changed), func(file string) bool {
			return slices.Contains(locked, file) || file == lock ||
				!samePath(file, manifest) && !slices.ContainsFunc(p.project.Inputs, func(in string) bool { return samePath(in, file) })
		})
		if len(files) == 0 {
			continue
		}
		steps := restoreRefreshes([]*ecoProject{p}, nil, nil)
		if len(steps) == 0 {
			continue
		}
		e := unrestoredEdit{files: append(files, m.eco.unrestored[manifest].files...), covers: steps[0].manifests}
		if lock != "" && !lockedIn(p, locked) {
			e.behind = lock
		}
		if m.eco.unrestored == nil {
			m.eco.unrestored = map[string]unrestoredEdit{}
		}
		m.eco.unrestored[manifest] = e
	}
}

// pendingRestoreNote is the status row's reminder of package edits no
// restore has covered yet: "2 edited files not restored · r", and the
// lockfiles they leave behind: "1 edited file not restored, 1 lockfile
// behind · r". A lock file guget wrote with the edit is neither. The edited
// projects guget cannot restore follow without a key: "App.csproj: restore in
// Visual Studio".
func (m *App) pendingRestoreNote() string {
	locks := m.lockfilesBehindEdits(m.pendingRestoreChanges)
	files := slices.DeleteFunc(slices.Clone(m.pendingRestoreChanges), func(file string) bool { return slices.Contains(locks, file) })
	key := m.restoreKeyFor(files)
	behind := slices.Clone(m.pendingLocksBehind)
	selected := m.selectedEco()
	for _, e := range m.eco.unrestored {
		files = append(files, e.files...)
		if e.behind != "" {
			behind = append(behind, e.behind)
		}
		if selected != nil && !slices.Contains(e.covers, selected.project.Manifest) {
			key = "R"
		}
	}
	slices.Sort(files)
	files = slices.Compact(files)
	elsewhere := ""
	switch n := len(m.pendingElsewhere); {
	case n == 1:
		elsewhere = styleYellow.Render(m.pendingElsewhere[0] + ": restore in Visual Studio")
	case n > 1:
		elsewhere = styleYellow.Render(plural(n, "project") + ": restore in Visual Studio")
	}
	if len(files) == 0 {
		return elsewhere
	}
	what := plural(len(files), "edited file") + " not restored"
	slices.Sort(behind)
	if n := len(slices.Compact(behind)); n > 0 {
		what += ", " + plural(n, "lockfile") + " behind"
	}
	note := styleYellow.Render(what) + styleMuted.Render(" · ") + styleAccentBold.Render(key)
	if elsewhere != "" {
		note += styleMuted.Render(" · ") + elsewhere
	}
	return note
}

// notePendingRestore adds changed, the files an edit wrote, to the edits
// no restore has covered yet. The packages.lock.json of each .NET project
// that reads them is behind unless the edit wrote it too. Files of a project
// guget cannot restore, its content files too, are no such edits: the project
// goes to pendingElsewhere.
func (m *App) notePendingRestore(changed []string) {
	changed = slices.DeleteFunc(slices.Clone(changed), m.restoredElsewhere)
	m.pendingRestoreChanges = append(m.pendingRestoreChanges, changed...)
	for _, lock := range m.lockfilesBehindEdits(changed) {
		written := slices.Contains(changed, lock)
		at := slices.Index(m.pendingLocksBehind, lock)
		switch {
		case written && at >= 0:
			m.pendingLocksBehind = slices.Delete(m.pendingLocksBehind, at, at+1)
		case !written && at < 0:
			m.pendingLocksBehind = append(m.pendingLocksBehind, lock)
		}
	}
}

// restoredElsewhere reports whether no restore of guget's covers file, of a
// project that uses packages.config, and notes the project when it reads file.
func (m *App) restoredElsewhere(file string) bool {
	reads := func(p *ecoProject) bool {
		return samePath(file, p.project.Manifest) || slices.ContainsFunc(p.project.Inputs, func(in string) bool { return samePath(in, file) })
	}
	if slices.ContainsFunc(m.nugetProjects(), reads) {
		return false
	}
	found := false
	for _, p := range m.eco.projects {
		if restoreRefusal(p) == "" {
			continue
		}
		if reads(p) {
			found = true
			if name := ecoProjectName(p); !slices.Contains(m.pendingElsewhere, name) {
				m.pendingElsewhere = append(m.pendingElsewhere, name)
			}
		}
		rel, err := filepath.Rel(filepath.Dir(p.project.Manifest), file)
		found = found || err == nil && filepath.IsLocal(rel)
	}
	return found
}

// lockfilesBehindEdits are the packages.lock.json files of the .NET
// projects that read files, or reference one that does through
// ProjectReference: a restore brings them along.
func (m *App) lockfilesBehindEdits(files []string) []string {
	projects := m.nugetProjects()
	var readers []string
	for _, p := range projects {
		if slices.ContainsFunc(files, func(file string) bool {
			return samePath(file, p.project.Manifest) || slices.ContainsFunc(p.project.Inputs, func(in string) bool { return samePath(in, file) })
		}) {
			readers = append(readers, p.project.Manifest)
		}
	}
	var locks []string
	for _, p := range projects {
		locker, ok := p.adapter.(interface{ LockFileOf(string) string })
		if !ok {
			continue
		}
		affected := slices.Contains(readers, p.project.Manifest) ||
			slices.ContainsFunc(p.project.References, func(ref string) bool {
				return slices.ContainsFunc(readers, func(r string) bool { return samePath(r, ref) })
			})
		if lock := locker.LockFileOf(p.project.Manifest); affected && lock != "" && !slices.Contains(locks, lock) {
			locks = append(locks, lock)
		}
	}
	return locks
}

// restoreKeyFor is the key that restores every project files feed: r, or R
// when a project other than the selected one reads them, as the update's
// own hint says (shownHint). On All Projects r does what R does.
func (m *App) restoreKeyFor(files []string) string {
	selected := m.selectedEco()
	if selected == nil {
		return "r"
	}
	for _, p := range m.nugetProjects() {
		if p == selected {
			continue
		}
		for _, file := range files {
			if samePath(file, p.project.Manifest) || slices.ContainsFunc(p.project.Inputs, func(in string) bool { return samePath(in, file) }) {
				return "R"
			}
		}
	}
	return "r"
}

// parenList is " (a, b)", or "" for no items.
func parenList(items []string) string {
	if len(items) == 0 {
		return ""
	}
	return " (" + strings.Join(items, ", ") + ")"
}

// sumRestored folds the parts that each say they restored projects into
// one, so R over .NET and other ecosystems reads "Restored 5 projects", not
// "Restored 2 projects · restored 3 projects" or "Restored 2 projects ·
// restored web". restored[i], when above 0, is how many projects parts[i]
// restored, a part that names its one project included; otherwise a part
// counts when it reads "restored N projects". extra is what failed parts
// restored besides: it joins the count, which goes at index at of parts
// (after the failures) when no part counts.
func sumRestored(parts []string, restored []int, extra, at int) []string {
	total, first, counts := 0, -1, 0
	var out []string
	for i, part := range parts {
		var n int
		var noun string
		// "Restored 2 projects (2 affected by package edits)" counts too;
		// summed with another count, its aside goes, and the log keeps it.
		base := dropAsides(part)
		if i < len(restored) && restored[i] > 0 {
			n = restored[i]
		} else if c, err := fmt.Sscanf(strings.ToLower(base), "restored %d %s", &n, &noun); err != nil || c != 2 || noun != "projects" && noun != "project" || strings.Count(base, " ") != 2 {
			n = 0
		}
		if n > 0 {
			total += n
			counts++
			if first < 0 {
				first = len(out)
				out = append(out, part)
			}
			continue
		}
		out = append(out, part)
	}
	total += extra
	switch {
	case counts > 1 || counts == 1 && extra > 0:
		out[first] = "restored " + plural(total, "project")
	case counts == 0 && extra > 0:
		at = min(max(at, 0), len(out))
		out = slices.Insert(out, at, "restored "+plural(total, "project"))
	}
	return out
}
