package main

import (
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/history"
	"github.com/nulifyer/guget/internal/logging"
)

// The log panel is the session's history. Each key that starts commands,
// and each job guget starts on its own, is one history.Action: a header
// with the clock time, the key and what it does, then the commands it ran,
// each with its folder, duration and exit status, and a failed command's
// last output. The tool jobs (tui_tool_jobs.go) run their commands under
// the action's context, so toolrun records them as steps. Everything else
// the session logs is a logger entry with its clock time and level.

// logFileWidth is the width an action's columns are aligned to in
// --log-file.
const logFileWidth = 100

// actionFor is the action a job starting now belongs to: the one the event
// being handled already began, as R begins one for its restore and its
// lockfile updates, or a new one described by title and the key that
// started it. An action begun by a key takes the title the key gave
// (actionTitle) over the job's.
func (m *App) actionFor(title string) *history.Action {
	if m.keyAction != nil {
		return m.keyAction
	}
	if m.shown != nil && m.actionKey == m.shown.key {
		// A command of Ctrl+U or Ctrl+A is a step of its one entry.
		m.keyAction = m.shown.action
		return m.keyAction
	}
	if m.actionTitle != "" {
		title = m.actionTitle
	}
	a := history.New(m.actionKey, title, m.timeNow)
	m.keyAction = a
	m.liveActions = append(m.liveActions, a)
	m.appendLogEntry(logEntry{action: a})
	m.actionStarted(a)
	return a
}

// actionStarted writes the action's start line to --log-file, and has
// each of its commands write one as it starts, so the file holds what a
// guget killed mid-action was running.
func (m *App) actionStarted(action *history.Action) {
	file := m.logFile
	if file == nil {
		return
	}
	format := m.historyFormat()
	line := func(row history.Row) {
		io.WriteString(file, "[INFO] "+history.PlainRows([]history.Row{row}, logFileWidth)[0]+"\n")
	}
	line(action.View().StartRow(format, nil))
	action.OnStepStart(func(step history.Step) {
		line(action.View().StartRow(format, &step))
	})
}

// endEvent forgets the key and action of the event just handled, so a
// job a later event starts is an action of its own.
func (m *App) endEvent() {
	m.actionKey, m.actionTitle, m.keyAction = "", "", nil
}

// logActionEnd records how a job of action ended: status, the line the
// status row shows, becomes a note of the action, at error level for a
// failure. The action ends with its last job. A job outside any action
// (nothing ran) logs the status as a logger entry.
func (m *App) logActionEnd(action *history.Action, status string, failed bool) {
	text := logStatusText(status)
	level := logging.LevelInfo
	if failed {
		level = logging.LevelError
	}
	if action == nil {
		if failed {
			logging.Error("%s", text)
		} else {
			logging.Info("%s", text)
		}
		return
	}
	action.Note(level, text)
	if failed && !m.ctx.ShowLogs {
		m.log.unseenProblem = true
	}
	if action.Release() {
		m.actionEnded(action)
	}
	m.refreshLiveLog()
}

// actionEnded drops an ended action from the running block and writes it
// to the log file.
func (m *App) actionEnded(action *history.Action) {
	m.liveActions = slices.DeleteFunc(m.liveActions, func(a *history.Action) bool { return a == action })
	m.writeActionToLogFile(action)
}

// writeActionToLogFile writes the ended action to --log-file as one
// entry: its level tag, then its rows in plain text, aligned at
// logFileWidth, the header stamped with the time it ended.
func (m *App) writeActionToLogFile(action *history.Action) {
	if m.logFile == nil {
		return
	}
	v := action.View()
	tag := "[INFO]"
	if v.Outcome.Level() == logging.LevelError {
		tag = "[ERROR]"
	}
	rows := history.PlainRows(v.EndRows(m.historyFormat()), logFileWidth)
	io.WriteString(m.logFile, tag+" "+strings.Join(rows, "\n")+"\n")
}

// FlushHistory writes the actions still running to the log file, so a
// session that ends while a command hangs still records it. Called when
// the TUI exits.
func (m *App) FlushHistory() {
	for _, action := range m.liveActions {
		m.writeActionToLogFile(action)
	}
	m.liveActions = nil
}

// refreshLiveLog redraws the panel's running block and running entries.
func (m *App) refreshLiveLog() {
	if m.ctx.ShowLogs {
		m.refreshLogView()
	}
}

// logStatusText is a status line as the log records it: without the
// status icon and without the status row's pointers to the log, such as
// "; l for logs", which only make sense there.
func logStatusText(status string) string {
	for _, icon := range []string{"✓ ", "✗ ", "■ ", "▲ "} {
		status = strings.TrimPrefix(status, icon)
	}
	for _, hint := range []string{"; l for logs", " · l for logs", "; l for the log", " (l for logs)"} {
		status = strings.ReplaceAll(status, hint, "")
	}
	return status
}

// actionTitleFor is a job's title from a verb and what it works on:
// "restore Shop.Api.csproj", "update 3 lockfiles".
func actionTitleFor(verb string, targets []string, many string) string {
	switch {
	case len(targets) == 0:
		return verb
	case len(targets) <= 2:
		return verb + " " + strings.Join(targets, ", ")
	}
	return fmt.Sprintf("%s %d %s", verb, len(targets), many)
}

// logPlainText is the whole log as plain text, one entry after another:
// logger entries as they were written, actions as --log-file gets them.
func (m *App) logPlainText() string {
	lines := make([]string, len(m.ctx.Log))
	for i, entry := range m.ctx.Log {
		if entry.action != nil {
			lines[i] = entry.action.View().Text(m.historyFormat(), 0)
		} else {
			lines[i] = entry.text()
		}
	}
	return strings.Join(lines, "\n")
}
