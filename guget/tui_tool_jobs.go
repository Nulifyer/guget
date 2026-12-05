package main

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"time"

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
}

// toolStepMsg reports that a job's next command started.
type toolStepMsg struct {
	job             int
	step            int
	command, target string
}

// startToolJob starts tracking a run of total steps whose first command is
// command on target. It returns the context that stops the run and the
// function the run calls, off the event loop, as each command starts.
func (m *App) startToolJob(total int, command, target string) (*toolJob, context.Context, func(step int, command, target string)) {
	parent := m.lifecycle
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithCancel(parent)
	// A new command's line shows its own news, not the last action's.
	m.flash = ""
	m.lastToolJob++
	job := &toolJob{id: m.lastToolJob, cancel: cancel, step: 1, total: total, command: command, target: target, since: m.timeNow()}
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
	var stopping []string
	for _, job := range m.toolJobs() {
		if job.stopping {
			continue
		}
		job.stopping = true
		job.cancel()
		stopping = append(stopping, job.command+" ("+job.target+")")
	}
	if len(stopping) > 0 {
		logging.Info("Stopping %s at your request", strings.Join(stopping, " and "))
	}
	if len(m.queuedRestore) > 0 {
		m.queuedRestore = nil
		logging.Info("Dropped the restore queued after the save")
	}
	m.clearActionQueue()
	return nil
}

// jobAlternate is how long the running line shows each job when several
// run, before it shows the next.
const jobAlternate = 2 * time.Second

// toolJobStatus is the footer's status row while jobs run, at most width
// cells wide: "⠋ 2/3 npm install --package-lock-only · web/package-lock.json
// · 12s · esc to stop · l for logs". With several jobs it shows each in
// turn. A job that ended while another runs adds its result, then come a
// status set meanwhile and the queued actions. It drops the hint, then
// shortens the command, then the rest, to fit.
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
	var tail []string
	if job.stopping {
		tail = append(tail, styleAccent.Render("stopping…"))
	} else if elapsed >= jobElapsedAfter {
		tail = append(tail, styleAccent.Render(toolrun.FormatDuration(elapsed.Truncate(time.Second))))
	}
	if len(jobs) > 1 {
		tail = append(tail, styleSubtle.Render(fmt.Sprintf("+%d more running", len(jobs)-1)))
	}
	tail = append(tail, m.busyTail()...)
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
	hints = append(hints, nil)
	what := func(command string) string {
		var parts []string
		if command != "" {
			parts = append(parts, styleAccent.Render(command))
		}
		if job.target != "" {
			parts = append(parts, styleAccent.Render(job.target))
		}
		return strings.Join(parts, sep)
	}
	compose := func(command string, hint []string) string {
		parts := append([]string{what(command)}, tail...)
		parts = append(parts, hint...)
		return lead + " " + strings.Join(parts, sep)
	}
	commands := []string{job.command, shortCommand(job.command), ""}
	for _, command := range commands {
		for _, hint := range hints {
			if s := compose(command, hint); style.Width(s) <= width {
				return s
			}
		}
	}
	return truncateStyled(compose("", nil), width)
}

// busyTail are the parts a busy line adds after what runs: a status set
// meanwhile, the results of jobs that ended while others run, and the
// queued actions.
func (m *App) busyTail() []string {
	var tail []string
	if text, isErr := m.flashText(); text != "" {
		s := styleGreen
		if isErr {
			s = styleRed
		}
		tail = append(tail, s.Render(text))
	}
	for _, note := range m.jobNotes() {
		s := styleGreen
		if !strings.HasPrefix(note, "✓") {
			s = styleRed
		}
		tail = append(tail, s.Render(note))
	}
	if queued := m.queuedNames(); len(queued) > 0 {
		tail = append(tail, styleSubtle.Render("queued: "+strings.Join(queued, ", ")))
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

// stoppedText is the status line part that says what a stop ended:
// "Stopped npm install (web/package-lock.json) after 12s".
func stoppedText(command, target string, after time.Duration) string {
	text := "Stopped " + shortCommand(command)
	if target != "" {
		text += " (" + target + ")"
	}
	if after > 0 {
		text += " after " + toolrun.FormatDuration(after.Truncate(time.Second))
	}
	return text
}

// logActionEnd logs the status line that ends an action: at info level, or
// warn level for a failure, without the status icon.
func logActionEnd(status string, failed bool) {
	for _, icon := range []string{"✓ ", "✗ ", "■ ", "▲ "} {
		status = strings.TrimPrefix(status, icon)
	}
	if failed {
		logging.Warn("%s", status)
		return
	}
	logging.Info("%s", status)
}
