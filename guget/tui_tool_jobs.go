package main

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/nulifyer/guget/internal/history"
	"github.com/nulifyer/guget/internal/logging"
	"github.com/nulifyer/guget/internal/toolrun"
	ui "github.com/nulifyer/guget/internal/ui"
	style "github.com/nulifyer/guget/internal/ui/style"
)

// A restore or lockfile update runs external tools that can take minutes,
// or hang, on a slow or locked-down machine. While one runs, the footer
// says which command runs on what, the step, and the elapsed time, and esc
// stops it. Each run is a toolJob; dotnet restore and the lockfile updates
// are separate jobs, because R starts both.

// Footer timing: the elapsed time appears once a command has run for
// jobElapsedAfter, and the esc hint once it has run for jobHintAfter.
const (
	jobElapsedAfter = 2 * time.Second
	jobHintAfter    = 10 * time.Second
)

// A command that writes nothing for jobSilentAfter makes the running line
// say so, with the time limit and the sources guget's own lookups found
// unreachable; at jobSilentLogAfter the log says it is still running.
const (
	jobSilentAfter    = 30 * time.Second
	jobSilentLogAfter = 60 * time.Second
)

// toolJob is one run of external commands the TUI started.
type toolJob struct {
	id     int
	cancel context.CancelFunc
	// step is the running command's place among total steps, from 1.
	step, total int
	// command is the running command line, such as "npm install
	// --package-lock-only"; target is what it works on, such as
	// "web/package-lock.json".
	command, target string
	// since is when the running command started.
	since    time.Time
	stopping bool
	// action is the history entry the job's commands are steps of.
	action *history.Action
	// lastOutput is when the running command last wrote a line, in Unix
	// nanoseconds; the tool's output goroutine sets it.
	lastOutput atomic.Int64
	// manifests are the projects each target's commands work on, for the
	// sources they likely wait for.
	manifests map[string][]string
	// silentLogged and sourcesLogged are set once the log has said that
	// the running command is silent, and which sources did not answer.
	silentLogged, sourcesLogged bool
}

// toolStepMsg reports that a job's next command started.
type toolStepMsg struct {
	job             int
	step            int
	command, target string
}

// startToolJob starts tracking a run of total steps whose first command is
// command on target, as part of the history action title describes (see
// actionFor). It returns the context that stops the run and records its
// commands in the action, and the function the run calls, off the event
// loop, as each command starts.
func (m *App) startToolJob(title string, total int, command, target string) (*toolJob, context.Context, func(step int, command, target string)) {
	parent := m.lifecycle
	if parent == nil {
		parent = context.Background()
	}
	// A command can change what an update's plan read.
	m.forgetPlans()
	action := m.actionFor(title)
	action.Hold()
	ctx, cancel := context.WithCancel(history.WithAction(parent, action))
	// A new command's line shows its own news, not the last action's.
	m.flash = ""
	m.lastToolJob++
	job := &toolJob{id: m.lastToolJob, cancel: cancel, step: 1, total: total, command: command, target: target, since: m.timeNow(), action: action}
	clock := m.timeNow
	ctx = toolrun.WithOutput(ctx, func() { job.lastOutput.Store(clock().UnixNano()) })
	send, id, first := m.send, job.id, true
	report := func(step int, command, target string) {
		if first {
			// The job already shows its first command.
			first = false
			return
		}
		if send != nil {
			send(toolStepMsg{job: id, step: step, command: command, target: target})
		}
	}
	return job, ctx, report
}

func (m *App) handleToolStep(msg toolStepMsg) {
	for _, job := range m.toolJobs() {
		if job.id == msg.job {
			job.step, job.command, job.target = msg.step, msg.command, msg.target
			job.since = m.timeNow()
			job.silentLogged, job.sourcesLogged = false, false
		}
	}
}

// toolJobs are the running jobs, oldest first.
func (m *App) toolJobs() []*toolJob {
	var jobs []*toolJob
	for _, job := range []*toolJob{m.restoreJob, m.refreshJob} {
		if job != nil {
			jobs = append(jobs, job)
		}
	}
	if len(jobs) == 2 && jobs[1].id < jobs[0].id {
		jobs[0], jobs[1] = jobs[1], jobs[0]
	}
	return jobs
}

// endToolJob releases a finished job's context.
func endToolJob(job **toolJob) {
	if *job != nil {
		(*job).cancel()
		*job = nil
	}
}

// stopToolJobs is esc while restore or lockfile commands run: it stops
// every running job and the processes its tools started. Each job reports
// what it stopped when it ends. A queued restore is dropped too.
func (m *App) stopToolJobs() ui.Effect {
	for _, job := range m.toolJobs() {
		if job.stopping {
			continue
		}
		job.stopping = true
		job.cancel()
		job.action.Note(logging.LevelInfo, "esc: stopping "+job.command+" ("+job.target+")")
	}
	if len(m.queuedRestore) > 0 {
		m.queuedRestore = nil
		logging.Info("Dropped the restore queued after the save")
	}
	// The stop's summary names the queued changes it drops: stopping a
	// stuck command is the natural way to let them through. Ctrl+U's
	// packages are counted by its own summary.
	m.droppedOnStop = append(m.droppedOnStop, m.queuedNames()...)
	m.clearActionQueue()
	m.dropWaitingLockfiles()
	return nil
}

// droppedNote is the stop summary's note of the queued changes esc
// dropped: " · 1 queued change dropped (Newtonsoft.Json)", without the
// names when they would not fit in room cells.
func droppedNote(names []string, room int) string {
	if len(names) == 0 {
		return ""
	}
	note := " · " + plural(len(names), "queued change") + " dropped"
	if named := note + " (" + strings.Join(names, ", ") + ")"; len(names) <= 3 && style.Width(named) <= room {
		return named
	}
	return note
}

// jobAlternate is how long the running line shows each job when several
// run, before it shows the next.
const jobAlternate = 2 * time.Second

// toolJobStatus is the footer's status row while jobs run, at most width
// cells wide: "⠋ 2/3 npm install --package-lock-only · web/package-lock.json
// · 12s · esc to stop · l for logs". With several jobs it shows each in
// turn. A job that ended while another runs adds its result, then come a
// status set meanwhile and the queued actions. It drops the hint, then
// shortens the command, then the rest, to fit; while the command is
// silent it keeps "esc stop" ahead of the rest, since that is when the
// key matters.
func (m *App) toolJobStatus(width int) string {
	jobs := m.toolJobs()
	job := jobs[0]
	now := m.timeNow()
	if len(jobs) > 1 && m.jobBatch != nil {
		job = jobs[int(now.Sub(m.jobBatch.since)/jobAlternate)%len(jobs)]
	}
	elapsed := now.Sub(job.since)
	sep := styleMuted.Render(" · ")
	lead := m.ctx.Spinner.View()
	if job.total > 1 {
		lead += styleAccent.Render(fmt.Sprintf(" %d/%d", job.step, job.total))
	}
	// The parts after what runs: the elapsed time, with the limit when
	// there is room ("2m of 10m"); the silence; the sources guget's own
	// lookups found unreachable, in a long or a short form.
	took, limited := "", ""
	if job.stopping {
		took = styleAccent.Render("stopping…")
	} else if elapsed >= jobElapsedAfter {
		d := toolrun.FormatDuration(elapsed.Truncate(time.Second))
		took = styleAccent.Render(d)
		if limit := m.toolLimit(); limit > 0 && elapsed >= jobSilentAfter {
			limited = styleAccent.Render(d + " of " + toolrun.FormatDuration(limit))
		}
	}
	silence, sourceLong, sourceShort := "", "", ""
	if silent := m.jobSilence(job); !job.stopping && silent >= jobSilentAfter {
		silence = styleYellow.Render("no output for " + toolrun.FormatDuration(silent.Truncate(time.Second)))
		if hosts := m.unansweredSources(job.manifests[job.target]); len(hosts) > 0 {
			sourceLong, sourceShort = styleYellow.Render(notAnsweredEither(hosts)), styleYellow.Render(hosts[0]+" not answering")
		}
	}
	// "+1 more running: dotnet restore" names the other job when it fits;
	// otherwise, and with more jobs, the count alone.
	var rest, restNamed []string
	if len(jobs) > 1 {
		more := fmt.Sprintf("+%d more running", len(jobs)-1)
		rest = append(rest, styleSubtle.Render(more))
		if len(jobs) == 2 {
			other := jobs[0]
			if other == job {
				other = jobs[1]
			}
			if name := shortCommand(other.command); name != "" {
				restNamed = append(restNamed, styleSubtle.Render(more+": "+name))
			}
		}
	}
	busy := m.busyTail()
	more := slices.Clone(rest)
	rest = append(rest, busy...)
	restVariants := [][]string{rest}
	if len(restNamed) > 0 {
		restVariants = [][]string{append(restNamed, busy...), rest}
	}
	// An answer to a key outranks the names of the packages a run moves:
	// when the line cannot hold both, the names go first.
	answer := rest
	if text, _ := m.flashText(); text != "" {
		answer = append(slices.Clone(more), m.busyTailWith(true)...)
		restVariants = append(restVariants, answer)
		if m.shown != nil && job == m.refreshJob {
			// The job's own "1/5" already counts the run's steps.
			answer = append(slices.Clone(more), m.busyTailFor(true, false)...)
			restVariants = append(restVariants, answer)
		}
	}
	tail := func(withLimit, longSource, withTook bool) []string {
		var out []string
		if withLimit && limited != "" {
			out = append(out, limited)
		} else if took != "" && (withTook || silence == "") {
			out = append(out, took)
		}
		if silence != "" {
			out = append(out, silence)
		}
		if longSource && sourceLong != "" {
			out = append(out, sourceLong)
		} else if sourceShort != "" {
			out = append(out, sourceShort)
		}
		return out
	}
	var hints [][]string
	if !job.stopping && elapsed >= jobHintAfter {
		long := []string{styleAccentBold.Render("esc") + styleSubtle.Render(" to stop")}
		short := []string{styleAccentBold.Render("esc") + styleSubtle.Render(" stop")}
		if !m.ctx.ShowLogs {
			long = append(long, styleAccentBold.Render("l")+styleSubtle.Render(" for logs"))
			short = append(short, styleAccentBold.Render("l")+styleSubtle.Render(" logs"))
		}
		hints = [][]string{long, short}
	}
	escOnly := []string{styleAccentBold.Render("esc") + styleSubtle.Render(" stop")}
	if silence != "" && len(hints) > 0 {
		hints = append(hints, escOnly)
	} else {
		hints = append(hints, nil)
	}
	what := func(command, target string) string {
		var parts []string
		if command != "" {
			parts = append(parts, styleAccent.Render(command))
		}
		if target != "" {
			parts = append(parts, styleAccent.Render(target))
		}
		return strings.Join(parts, sep)
	}
	compose := func(command, target string, tail, hint, rest []string) string {
		parts := append([]string{what(command, target)}, tail...)
		if silence != "" {
			parts = append(append(parts, hint...), rest...)
		} else {
			parts = append(append(parts, rest...), hint...)
		}
		return lead + " " + strings.Join(parts, sep)
	}
	// What gives way, in order: the keys, the limit, the command's
	// options, its arguments, the long form of the source note, the
	// target's folder, the target, the elapsed time when the silence says
	// as much, and last the command: "npm install" says more than the
	// lockfile's path.
	full, bare, short := job.command, commandWords(job.command), shortCommand(job.command)
	target, base := job.target, filepath.Base(job.target)
	if job.target == "" {
		base = ""
	}
	forms := []struct {
		command, target         string
		limit, longSource, took bool
	}{
		{full, target, true, true, true}, {full, target, false, true, true},
		// Without its options the command keeps the packages it names:
		// "npm update alpha beta".
		{bare, target, true, true, true}, {bare, target, false, true, true},
		{short, target, true, true, true}, {short, target, false, true, true}, {short, target, false, false, true},
		{short, base, false, false, true}, {short, "", false, false, true}, {short, "", false, false, false},
		{"", base, false, false, false},
	}
	for _, f := range forms {
		for _, hint := range hints {
			for _, rest := range restVariants {
				if s := compose(f.command, f.target, tail(f.limit, f.longSource, f.took), hint, rest); style.Width(s) <= width {
					return s
				}
			}
		}
	}
	// An answer to a key outranks the other jobs' count and then the
	// command: "⠋ r: the restore is already running; esc stops it" at 71
	// columns, rather than the answer cut after "r: the res".
	// While the command is silent, "esc stop" and the silence come first,
	// as above.
	if text, _ := m.flashText(); text != "" && silence == "" {
		alone := m.busyTailWith(true)
		if m.shown != nil && job == m.refreshJob {
			alone = m.busyTailFor(true, false)
		}
		for _, s := range []string{
			compose(short, "", tail(false, false, true), nil, alone),
			compose(short, "", tail(false, false, false), nil, alone),
			lead + " " + strings.Join(alone, sep),
			// The step count goes before a word of the answer does.
			m.ctx.Spinner.View() + " " + strings.Join(alone, sep),
		} {
			if style.Width(s) <= width {
				return s
			}
		}
		return clipStyled(lead+" "+strings.Join(alone, sep), width)
	}
	if silence != "" && len(hints) > 1 {
		return clipStyled(compose(short, "", tail(false, false, false), escOnly, answer), width)
	}
	return clipStyled(compose(short, "", tail(false, false, false), nil, answer), width)
}

// toolLimit is each command's time limit: the tool-timeout setting, or 0
// when it sets none.
func (m *App) toolLimit() time.Duration {
	switch {
	case m.toolTimeout < 0:
		return 0
	case m.toolTimeout == 0:
		return toolrun.DefaultTimeout
	}
	return m.toolTimeout
}

// jobSilence is how long job's running command has written nothing.
func (m *App) jobSilence(job *toolJob) time.Duration {
	since := job.since
	if last := job.lastOutput.Load(); last != 0 && time.Unix(0, last).After(since) {
		since = time.Unix(0, last)
	}
	return max(0, m.timeNow().Sub(since))
}

// notAnsweredEither says that the sources hosts did not answer guget's
// own lookups: "registry.npmjs.org has not answered guget either".
func notAnsweredEither(hosts []string) string {
	verb := " has"
	if len(hosts) > 1 {
		verb = " have"
	}
	listed := hosts
	if len(listed) > 2 {
		listed = append(slices.Clone(hosts[:2]), "…")
	}
	return strings.Join(listed, ", ") + verb + " not answered guget either"
}

// noteSilentJobs logs, in each running job's action, that its command has
// written nothing for a while: at jobSilentAfter the sources guget's own
// lookups for its projects found unreachable, at jobSilentLogAfter that it
// still runs. Each once per command.
func (m *App) noteSilentJobs() {
	for _, job := range m.toolJobs() {
		if job.stopping {
			continue
		}
		silent := m.jobSilence(job)
		if silent < jobSilentAfter {
			continue
		}
		where := shortCommand(job.command)
		if job.target != "" {
			where += " (" + job.target + ")"
		}
		if !job.sourcesLogged {
			if hosts := m.unansweredSources(job.manifests[job.target]); len(hosts) > 0 {
				job.sourcesLogged = true
				job.action.Note(logging.LevelWarn, where+" has written nothing for "+toolrun.FormatDuration(silent.Truncate(time.Second))+"; "+notAnsweredEither(hosts))
				m.refreshLiveLog()
			}
		}
		if !job.silentLogged && silent >= jobSilentLogAfter {
			job.silentLogged = true
			text := where + " is still running and has written nothing for " + toolrun.FormatDuration(silent.Truncate(time.Second))
			if limit := m.toolLimit(); limit > 0 {
				text += "; it is stopped at " + toolrun.FormatDuration(limit) + " (tool-timeout setting), or esc stops it now"
			} else {
				text += "; esc stops it"
			}
			job.action.Note(logging.LevelInfo, text)
			m.refreshLiveLog()
		}
	}
}

// busyTail are the parts a busy line adds after what runs: a status set
// meanwhile, the results of jobs that ended while others run, and the
// queued actions.
func (m *App) busyTail() []string { return m.busyTailFor(false, true) }

// busyTailWith is busyTail; with answerFirst, a status set meanwhile (the
// answer to a key) comes first and the update of every package shown
// gives only its step, not its packages' names, so a narrow line keeps
// the answer.
func (m *App) busyTailWith(answerFirst bool) []string { return m.busyTailFor(answerFirst, true) }

// busyTailFor is busyTailWith, leaving out the update of every package
// shown unless progress.
func (m *App) busyTailFor(answerFirst, progressShown bool) []string {
	var tail []string
	progress := m.shownProgressWith(!answerFirst)
	if !progressShown {
		progress = ""
	}
	flash := ""
	if text, isErr := m.flashText(); text != "" {
		flash = statusStyle(text, isErr).Render(text)
	}
	if answerFirst && flash != "" {
		tail = append(tail, flash)
	}
	if progress != "" {
		tail = append(tail, styleAccent.Render(progress))
	}
	if !answerFirst && flash != "" {
		tail = append(tail, flash)
	}
	for _, note := range m.jobNotes() {
		failed := !strings.HasPrefix(note, "✓") && !strings.HasPrefix(note, "■")
		tail = append(tail, statusStyle(note, failed).Render(note))
	}
	if note := m.queuedNote(); note != "" && !m.flashingQueue() {
		tail = append(tail, styleSubtle.Render(note))
	}
	if note := m.lockWaitingNote(); note != "" {
		tail = append(tail, styleSubtle.Render(note))
	}
	return tail
}

// shortCommand is a command line's program and first word when that word
// is not an option or a path: "npm install" for "npm install
// --package-lock-only".
func shortCommand(command string) string {
	fields := strings.Fields(command)
	if len(fields) == 0 {
		return ""
	}
	if len(fields) > 1 && !strings.HasPrefix(fields[1], "-") && !strings.ContainsAny(fields[1], `/\`) {
		return fields[0] + " " + fields[1]
	}
	return fields[0]
}

// commandWords is command without its options: "npm update alpha beta"
// for "npm update alpha beta --package-lock-only --no-audit".
func commandWords(command string) string {
	var words []string
	for _, field := range strings.Fields(command) {
		if !strings.HasPrefix(field, "-") {
			words = append(words, field)
		}
	}
	return strings.Join(words, " ")
}

// toolCommandText is a command line for the footer and status: the
// program's base name and its arguments.
func toolCommandText(argv []string) string {
	if len(argv) == 0 {
		return ""
	}
	parts := append([]string{filepath.Base(argv[0])}, argv[1:]...)
	return strings.Join(parts, " ")
}

// workspacePath is path relative to the workspace root when it is inside
// it, for the footer.
func (m *App) workspacePath(path string) string {
	if path == "" || m.projectDir == "" {
		return path
	}
	if rel, err := filepath.Rel(m.projectDir, path); err == nil && rel != "." && !strings.HasPrefix(rel, "..") {
		return filepath.ToSlash(rel)
	}
	return path
}

// timedOutText says that a command passed the time limit and which
// setting sets it: "timed out after 20s (tool-timeout setting)".
func timedOutText(limit time.Duration) string {
	return "timed out after " + toolrun.FormatDuration(limit) + " (tool-timeout setting)"
}

// stoppedText is the status line part that says what a stop ended:
// "Stopped npm install (web/package-lock.json) after 12s".
func stoppedText(command, target string, after time.Duration) string {
	text := "Stopped " + shortCommand(command)
	if target != "" {
		text += " (" + target + ")"
	}
	if after > 0 {
		text += " after " + toolrun.FormatDuration(after)
	}
	return text
}
