package main

import (
	"fmt"
	"strings"

	"github.com/nulifyer/guget/internal/history"
	"github.com/nulifyer/guget/internal/logging"
	"github.com/nulifyer/guget/internal/ui"

	style "github.com/nulifyer/guget/internal/ui/style"
	text "github.com/nulifyer/guget/internal/ui/text"
)

const maxLogLines = 2000

// logEntry is one entry of the log panel: a logger entry, such as "[INFO]
// 22:38:24.123 Saved: ...", or an action of the history (a key the user
// pressed or a job guget started, with the commands it ran).
type logEntry struct {
	line   string
	action *history.Action
	// repeats is how many times more the logger wrote the same message
	// right after it; the entry then has the last one's time and says
	// "(x26)".
	repeats int
}

// text is a logger entry's line as the panel and the plain log show it.
func (e logEntry) text() string {
	if e.repeats > 0 {
		return fmt.Sprintf("%s (x%d)", e.line, e.repeats+1)
	}
	return e.line
}

// sameLogMessage reports whether two logger lines have the same level and
// message, whatever their times.
func sameLogMessage(a, b string) bool {
	levelA, _, messageA, okA := parseLogEntry(a)
	levelB, _, messageB, okB := parseLogEntry(b)
	if !okA || !okB {
		return a == b
	}
	return levelA == levelB && messageA == messageB
}

// problem reports whether the entry is a warning or an error: a logger
// entry at that level, or an action that failed or noted a problem.
func (e logEntry) problem() bool {
	if e.action == nil {
		level, _, _, ok := parseLogEntry(e.line)
		return ok && (level == "WARN" || level == "ERROR" || level == "FATAL")
	}
	v := e.action.View()
	if v.Outcome == history.Failed || v.Outcome == history.TimedOut {
		return true
	}
	for _, item := range v.Items {
		if item.Note != nil && item.Note.Level != logging.LevelNone && item.Note.Level <= logging.LevelWarn {
			return true
		}
	}
	return false
}

// logLines makes logger entries of lines.
func logLines(lines ...string) []logEntry {
	entries := make([]logEntry, len(lines))
	for i, line := range lines {
		entries[i] = logEntry{line: line}
	}
	return entries
}

// appendCapped appends v, dropping the oldest items to keep at most
// maxLogLines.
func appendCapped[T any](items []T, v T) []T {
	if len(items) >= maxLogLines {
		copy(items, items[len(items)-maxLogLines+1:])
		items = items[:maxLogLines-1]
	}
	return append(items, v)
}

func appendLogLine(lines []string, line string) []string { return appendCapped(lines, line) }

// appendLog adds a logger entry.
func (m *App) appendLog(line string) { m.appendLogEntry(logEntry{line: line}) }

// appendLogEntry adds an entry. While the panel is shown, the entry's row
// count is recorded with it, so a refresh never has to revisit the buffer.
// A logger entry that repeats the one before it, as a held key's refusal
// does, adds to that entry's count instead.
func (m *App) appendLogEntry(entry logEntry) {
	if !m.ctx.ShowLogs && entry.problem() {
		m.log.unseenProblem = true
	}
	if n := len(m.ctx.Log); n > 0 && entry.action == nil && m.ctx.Log[n-1].action == nil && sameLogMessage(m.ctx.Log[n-1].line, entry.line) {
		last := &m.ctx.Log[n-1]
		last.line = entry.line
		last.repeats++
		if p := &m.log; m.ctx.ShowLogs && len(p.heights) == n {
			h := len(m.logEntryRows(*last, p.wrapWidth, false))
			p.rows += h - p.heights[n-1]
			p.heights[n-1] = h
		}
		return
	}
	m.ctx.Log = appendCapped(m.ctx.Log, entry)
	p := &m.log
	if !m.ctx.ShowLogs || p.heights == nil {
		p.heights = nil
		return
	}
	if len(p.heights) >= maxLogLines {
		drop := len(p.heights) - maxLogLines + 1
		for _, h := range p.heights[:drop] {
			p.rows -= h
		}
		copy(p.heights, p.heights[drop:])
		p.heights = p.heights[:maxLogLines-1]
	}
	h := len(m.logEntryRows(entry, p.wrapWidth, false))
	p.heights = append(p.heights, h)
	p.rows += h
	if entry.action.Running() {
		p.live = append(p.live, entry.action)
	}
}

// updateLogView recounts every entry for the current panel width and
// refreshes the view. Opening the panel and a width change need it; new
// entries only need refreshLogView.
func (m *App) updateLogView() {
	m.log.heights = nil
	m.refreshLogView()
}

// refreshLogView shows the current log entries, following the tail unless
// the reader scrolled away from it. Long entries, such as an edit refusal
// or a command's output with full paths, wrap so the panel can show the
// part the status row cut off. Only the visible rows are wrapped and
// styled (see logPanel.window), and of the rest only the entries of
// running actions, which change as their commands run, are counted again:
// a refresh costs the entries added since the last one, not the whole
// buffer.
func (m *App) refreshLogView() {
	p := &m.log
	// Read before the fit: a running command's row shortens the viewport,
	// which alone would put its last row out of view.
	follow := p.vp.AtBottom()
	m.fitLogViewport()
	offset := p.vp.YOffset()
	if width := p.vp.Width(); p.heights == nil || p.wrapWidth != width || len(p.heights) != len(m.ctx.Log) {
		p.wrapWidth = width
		p.heights = make([]int, len(m.ctx.Log), max(len(m.ctx.Log), maxLogLines))
		p.rows = 0
		for i, entry := range m.ctx.Log {
			p.heights[i] = len(m.logEntryRows(entry, width, false))
			p.rows += p.heights[i]
		}
		p.live = p.live[:0]
		for _, entry := range m.ctx.Log {
			if entry.action.Running() {
				p.live = append(p.live, entry.action)
			}
		}
	} else {
		m.recountLiveEntries()
	}
	p.vp.SetWindow(p.rows, p.window)
	if follow {
		p.vp.GotoBottom()
	} else {
		p.vp.SetYOffset(offset)
	}
}

// recountLiveEntries counts the rows of the actions that were running at
// the last count again: a command started or ended, or a duration grew a
// digit. An action that has ended is counted one last time and dropped.
func (m *App) recountLiveEntries() {
	p := &m.log
	if len(p.live) == 0 {
		return
	}
	kept := p.live[:0]
	for _, action := range p.live {
		running := action.Running()
		for i := len(m.ctx.Log) - 1; i >= 0; i-- {
			if m.ctx.Log[i].action != action {
				continue
			}
			h := len(m.logEntryRows(m.ctx.Log[i], p.wrapWidth, false))
			p.rows += h - p.heights[i]
			p.heights[i] = h
			break
		}
		if running {
			kept = append(kept, action)
		}
	}
	p.live = kept
}

// window returns the n styled panel rows from row start. It finds the entry
// holding that row from whichever end of the buffer is nearer, by adding row
// counts, and wraps and styles only the entries it returns.
func (p *logPanel) window(start, n int) []string {
	entries := p.app.ctx.Log
	if n <= 0 || start < 0 || start >= p.rows || len(p.heights) != len(entries) {
		return nil
	}
	entry, skip := 0, start
	if start > p.rows/2 {
		entry, skip = len(entries), start-p.rows
		for skip < 0 {
			entry--
			skip += p.heights[entry]
		}
	} else {
		for skip >= p.heights[entry] {
			skip -= p.heights[entry]
			entry++
		}
	}
	out := make([]string, 0, n)
	for ; entry < len(entries) && len(out) < n; entry++ {
		rows := p.app.logEntryRows(entries[entry], p.wrapWidth, true)
		for _, row := range rows[min(skip, len(rows)):] {
			if len(out) == n {
				break
			}
			out = append(out, row)
		}
		skip = 0
	}
	return out
}

// logEntryRows returns the panel rows of one entry at width, styled or
// plain. A logger entry is written as its clock time, its level and its
// message, with wrapped and further lines indented under the message:
//
//	22:38:24  WARN   Not updated: read-only, "github:x/y" does not name a
//	                 registry version
//
// An action is written as history.View.Rows lays it out.
func (m *App) logEntryRows(entry logEntry, width int, styled bool) []string {
	if entry.action != nil {
		return m.actionRows(entry.action.View().Rows(m.historyFormat()), width, styled)
	}
	return loggerEntryRows(entry.text(), width, styled)
}

// scrollLogToNewestProblem shows the newest warning or error at the top
// of the history, for a panel opened after one was logged unseen.
func (m *App) scrollLogToNewestProblem() {
	p := &m.log
	if len(p.heights) != len(m.ctx.Log) {
		return
	}
	for i := len(m.ctx.Log) - 1; i >= 0; i-- {
		if !m.ctx.Log[i].problem() {
			continue
		}
		offset := 0
		for _, h := range p.heights[:i] {
			offset += h
		}
		p.vp.SetYOffset(offset)
		return
	}
}

// logPrefixWidth is the width of a logger entry's clock and level columns:
// "22:38:24  ERROR  ".
const logPrefixWidth = 17

// loggerEntryRows lays out a logger entry; see logEntryRows. An entry
// without a level tag is written as it is.
func loggerEntryRows(line string, width int, styled bool) []string {
	level, clock, message, ok := parseLogEntry(line)
	if !ok {
		rows := logEntryLines(line, width)
		if styled {
			for i, row := range rows {
				rows[i] = styleText.Render(row)
			}
		}
		return rows
	}
	prefix := padRight(clock, 8) + "  " + padRight(level, 5) + "  "
	if styled {
		prefix = styleMuted.Render(padRight(clock, 8)) + "  " + logLevelStyle(level).Render(padRight(level, 5)) + "  "
	}
	bodyWidth := width - logPrefixWidth
	if width > 0 && bodyWidth < 12 {
		// Too narrow for a hanging indent: the clock and level take a
		// row, and the message wraps under them.
		out := []string{strings.TrimRight(prefix, " ")}
		for _, row := range logEntryLines(message, width) {
			out = append(out, renderLogText(row, styled))
		}
		return out
	}
	rows := logEntryLines(message, bodyWidth)
	for i, row := range rows {
		if i == 0 {
			rows[i] = prefix + renderLogText(row, styled)
		} else {
			rows[i] = strings.Repeat(" ", logPrefixWidth) + renderLogText(row, styled)
		}
	}
	return rows
}

func renderLogText(s string, styled bool) string {
	if styled {
		return styleText.Render(s)
	}
	return s
}

// parseLogEntry splits a logger entry, "[INFO] 22:38:24.123 message", into
// its level, its clock time to the second, and its message. An entry the
// logger did not stamp has no clock time.
func parseLogEntry(line string) (level, clock, message string, ok bool) {
	if !strings.HasPrefix(line, "[") {
		return "", "", "", false
	}
	end := strings.IndexByte(line, ']')
	if end < 0 {
		return "", "", "", false
	}
	level = line[1:end]
	switch level {
	case "TRACE", "DEBUG", "INFO", "WARN", "ERROR", "FATAL":
	default:
		return "", "", "", false
	}
	rest := strings.TrimPrefix(line[end+1:], " ")
	if stamp, after, found := strings.Cut(rest, " "); found && isLogClock(stamp) {
		clock, rest = stamp[:8], after
	} else if isLogClock(rest) {
		clock, rest = rest[:8], ""
	}
	return level, clock, rest, true
}

// isLogClock reports whether s is a logger timestamp: "22:38:24.123".
func isLogClock(s string) bool {
	if len(s) < 8 || s[2] != ':' || s[5] != ':' {
		return false
	}
	for i, c := range s {
		if i == 2 || i == 5 || (i == 8 && c == '.') {
			continue
		}
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// logEntryLines returns the rows of text at width: its own lines, each
// wrapped.
func logEntryLines(s string, width int) []string {
	if !strings.ContainsAny(s, "\r\n") {
		return wrapLogLine(s, width)
	}
	var rows []string
	for _, line := range strings.Split(text.Normalize(s), "\n") {
		rows = append(rows, wrapLogLine(line, width)...)
	}
	return rows
}

// wrapLogLine splits an entry wider than the panel at spaces, or mid-word
// when a path leaves no space. Printable-ASCII entries, the common case, take
// a byte-wise path; anything else gets the exact, slower wrap.
func wrapLogLine(line string, width int) []string {
	if width <= 0 || len(line) <= width {
		return []string{line}
	}
	for i := 0; i < len(line); i++ {
		if line[i] < 0x20 || line[i] >= 0x7f {
			return text.Wrap(line, width)
		}
	}
	var pieces []string
	for len(line) > width {
		cut := strings.LastIndexByte(line[:width+1], 0x20)
		if cut <= 0 {
			pieces = append(pieces, line[:width])
			line = line[width:]
			continue
		}
		pieces = append(pieces, line[:cut])
		line = line[cut+1:]
	}
	return append(pieces, line)
}

// actionRows lays out an action's rows at width. A row whose columns fit
// is one line with its duration column aligned; a longer one wraps, with
// its duration and outcome after the text.
func (m *App) actionRows(rows []history.Row, width int, styled bool) []string {
	var out []string
	for _, row := range rows {
		indent := strings.Repeat(" ", row.Indent)
		lead := spansString(row.Lead, styled)
		right, after := spansString(row.Right, styled), spansString(row.After, styled)
		if pad, fits := row.Arrange(width, style.Width); fits || width <= 0 {
			line := indent + lead + renderLogText(row.Body, styled)
			if right != "" {
				line += strings.Repeat(" ", max(2, pad)) + right
			}
			if after != "" {
				if right == "" {
					line += strings.Repeat(" ", max(0, pad-2))
				}
				line += "  " + after
			}
			out = append(out, line)
			continue
		}
		hang := row.Indent + style.Width(spansString(row.Lead, false))
		bodyWidth := width - hang
		if bodyWidth < 12 {
			hang, bodyWidth = 0, width
		}
		tailText := strings.TrimSpace(spansString(row.Right, false) + "  " + spansString(row.After, false))
		pieces := logEntryLines(row.Body, bodyWidth)
		for i, piece := range pieces {
			line := renderLogText(piece, styled)
			if i == 0 {
				line = indent + lead + line
			} else {
				line = strings.Repeat(" ", hang) + line
			}
			out = append(out, line)
		}
		if tailText != "" {
			last := len(out) - 1
			tail := strings.TrimSpace(right + "  " + after)
			if style.Width(out[last])+2+style.Width(tailText) <= width {
				out[last] += "  " + tail
			} else {
				out = append(out, strings.Repeat(" ", max(0, width-style.Width(tailText)))+tail)
			}
		}
	}
	return out
}

func spansString(spans []history.Span, styled bool) string {
	var b strings.Builder
	for _, s := range spans {
		if styled {
			b.WriteString(historyStyle(s.Style).Render(glyph(s.Text)))
		} else {
			b.WriteString(glyph(s.Text))
		}
	}
	return b.String()
}

func historyStyle(s history.Style) style.Style {
	switch s {
	case history.Muted:
		return styleMuted
	case history.Key:
		return styleAccentBold
	case history.Good:
		return styleGreen
	case history.Bad:
		return styleRed
	case history.Warn:
		return styleYellow
	case history.Accent:
		return styleAccent
	}
	return styleText
}

// logLevelStyle colours a level tag; the message stays plain, so a failure
// stands out by its tag.
func logLevelStyle(level string) style.Style {
	switch level {
	case "TRACE":
		return styleMuted
	case "DEBUG":
		return styleCyan
	case "INFO":
		return styleGreen
	case "WARN":
		return styleYellow
	case "ERROR", "FATAL":
		return styleRed
	}
	return styleText
}

// runningRows is the running block the panel pins above the history while
// commands run: one styled row per running command, at most
// maxRunningRows, each cut to width.
func (m *App) runningRows(width int) []string {
	var rows []history.Row
	f := m.historyFormat()
	for _, action := range m.liveActions {
		rows = append(rows, action.View().RunningRows(f)...)
	}
	if len(rows) == 0 {
		return nil
	}
	var out []string
	for i, row := range rows {
		if i == maxRunningRows-1 && len(rows) > maxRunningRows {
			out = append(out, styleAccent.Render("RUNNING")+"  "+styleSubtle.Render(fmt.Sprintf("%d more commands", len(rows)-i)))
			break
		}
		// One line each: aligned when it fits, else cut.
		lineWidth := width
		if _, fits := row.Arrange(width, style.Width); !fits {
			lineWidth = 0
		}
		out = append(out, truncateStyled(m.actionRows([]history.Row{row}, lineWidth, true)[0], width))
	}
	return out
}

// maxRunningRows bounds the running block.
const maxRunningRows = 3

// historyFormat is how the panel and the log file write actions: paths
// relative to the workspace, durations up to now.
func (m *App) historyFormat() history.Format {
	return history.Format{Root: m.projectDir, Now: m.timeNow()}
}

// fitLogViewport gives the history the panel's rows the running block
// leaves. Before the first layout there is no panel to fit.
func (m *App) fitLogViewport() {
	if m.log.contentHeight == 0 {
		return
	}
	h := max(1, m.log.contentHeight-len(m.runningRows(m.log.vp.Width())))
	if m.log.vp.Height() != h {
		m.log.vp.SetHeight(h)
	}
}

// rememberFocusOutsideLog notes the focused panel, before an input can
// move the focus to the log.
func (m *App) rememberFocusOutsideLog() {
	if m.focus != focusLog {
		m.log.returnFocus = m.focus
	}
}

// focusAfterLog is the panel that gets the focus when the log closes: the
// one that had it before. A narrow terminal shows the detail again if
// that was it.
func (m *App) focusAfterLog() focusPanel {
	if m.log.returnFocus == focusLog {
		return focusPackages
	}
	return m.log.returnFocus
}

func (p *logPanel) Draw(r ui.Rect) string {
	m := p.app
	s := stylePanel
	if m.focus == focusLog {
		s = s.BorderForeground(colorAccent)
	}

	title := styleAccentBold.Render("Logs")
	div := styleBorder.Render(strings.Repeat("─", m.layoutWidth()-4))
	parts := []string{title}
	if m.logOuterHeight() >= 5 {
		parts = append(parts, div)
	}
	parts = append(parts, m.runningRows(m.log.vp.Width())...)
	parts = append(parts, m.log.vp.View())
	content := style.JoinVertical(style.Left, parts...)

	return renderToPanel(s, r.W, r.H, content)
}
