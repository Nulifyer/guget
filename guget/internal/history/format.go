package history

import (
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nulifyer/guget/internal/logging"
)

// Style says how the log panel colours a span: only the clock, the key and
// the glyphs have one, so a message reads as plain text. The plain-text
// form ignores it.
type Style int

const (
	Plain Style = iota
	Muted
	Key
	Good
	Bad
	Warn
	Accent
)

// Span is a run of text with one style.
type Span struct {
	Text  string
	Style Style
}

// Row is one line of an action as the log shows it: Lead and Body on the
// left; when the width allows, Right (a duration) ends at a column
// AfterWidth cells before the right edge, so durations line up, and After
// (an outcome glyph or exit status) follows it. Spans are written as they
// are, separators included. Body is the part that wraps.
type Row struct {
	Indent int
	Lead   []Span
	Body   string
	Right  []Span
	After  []Span
}

// AfterWidth is the room kept right of the duration column for After and
// the two spaces before it: "  exit 1".
const AfterWidth = 9

// Arrange returns how many spaces go between the row's left part and its
// Right part so the columns line up at width, measuring text with
// measure, and false when the row does not fit on one line that way.
// After always follows Right after two spaces.
func (r Row) Arrange(width int, measure func(string) int) (int, bool) {
	left := r.Indent + measure(spansText(r.Lead)) + measure(r.Body)
	right := measure(spansText(r.Right))
	after := 0
	if len(r.After) > 0 {
		after = 2 + measure(spansText(r.After))
	}
	if right == 0 && after == 0 {
		return 0, left <= width
	}
	end := width - max(AfterWidth, after)
	if right == 0 {
		end = width - after
	}
	pad := end - right - left
	return pad, pad >= 2
}

// Indents of the rows under an action's header.
const (
	StepIndent = 3
	TailIndent = 7
)

// KeyWidth is the width of a header's key column, so titles line up with
// the messages of the log's other entries ("22:38:24  ERROR  ...").
const KeyWidth = 5

// SilentAfter is how long a running command must be silent before the
// running block says so.
const SilentAfter = 5 * time.Second

// Format is how rows are written.
type Format struct {
	// Root is the workspace folder: paths below it are written relative
	// to it.
	Root string
	// Now is the time running durations are measured to.
	Now time.Time
}

// Clock is t as the log shows it: local wall-clock time to the second.
func Clock(t time.Time) string { return t.Local().Format("15:04:05") }

// FileClock is t as a log file stamps its lines, as the logger does: local
// wall-clock time to the millisecond.
func FileClock(t time.Time) string { return t.Local().Format("15:04:05.000") }

// StartRow is the line a log file gets when the action starts, or, given
// one of its steps, when that step starts: the header stamped with that
// time, then "started". A step's row puts its command, indented, in place
// of the title, which the action's own row gave: a long title such as
// Ctrl+U's would push every command far to the right. A log file written
// as things happen keeps a record of what a killed guget was running.
//
//	22:38:24.512  R      restore all                              started
//	22:38:24.530  R        npm install   src/client               started
func (v View) StartRow(f Format, step *Step) Row {
	row := v.header(f)
	row.Lead[0].Text = FileClock(v.Start)
	if step != nil {
		row.Lead[0].Text = FileClock(step.Start)
		row.Body = "  " + f.command(*step)
	}
	row.Right, row.After = nil, []Span{{"started", Muted}}
	return row
}

// EndRows are the action's rows as a log file gets them when it ends:
// Rows, with the header stamped with when it ended (f.Now while it runs),
// so the file stays in time order after the action's StartRow.
func (v View) EndRows(f Format) []Row {
	rows := v.Rows(f)
	end := v.End
	if v.Running() {
		end = f.Now
	}
	rows[0].Lead[0].Text = FileClock(end)
	return rows
}

// Rows lays out the action: a header with the clock time, the key, the
// title, the duration and the outcome glyph, then each step with its
// glyph, command, folder, duration and exit status and, when it did not
// succeed, its last output lines, and each note.
//
//	22:38:24  R  restore all                                 14s  ✗
//	   ✓ dotnet restore src/Shop.Api/Shop.Api.csproj           5s
//	   ✗ npm install --package-lock-only   src/client          3s  exit 1
//	       npm error code EPERM
func (v View) Rows(f Format) []Row {
	rows := []Row{v.header(f)}
	for _, item := range v.Items {
		switch {
		case item.Step != nil:
			rows = append(rows, f.stepRows(*item.Step)...)
		case item.Note != nil:
			rows = append(rows, f.noteRow(*item.Note))
		}
	}
	return rows
}

func (v View) header(f Format) Row {
	key := v.Key
	if key == "" {
		key = "·"
	}
	end := v.End
	if v.Running() {
		end = f.Now
	}
	return Row{
		Lead:  []Span{{Clock(v.Start), Muted}, {"  ", Plain}, {key, Key}, {strings.Repeat(" ", max(2, KeyWidth+2-utf8.RuneCountInString(key))), Plain}},
		Body:  f.rel(v.Title),
		Right: []Span{{FormatDuration(nonNegative(end.Sub(v.Start))), Muted}},
		After: []Span{{v.Outcome.Glyph(), outcomeStyle(v.Outcome)}},
	}
}

func (f Format) stepRows(s Step) []Row {
	end := s.End
	if s.Outcome == Running {
		end = f.Now
	}
	var after []Span
	if s.Exit != "" {
		after = []Span{{s.Exit, Muted}}
	}
	rows := []Row{{
		Indent: StepIndent,
		Lead:   []Span{{s.Outcome.Glyph(), outcomeStyle(s.Outcome)}, {" ", Plain}},
		Body:   f.command(s),
		Right:  []Span{{FormatDuration(nonNegative(end.Sub(s.Start))), Muted}},
		After:  after,
	}}
	if s.Outcome != Succeeded {
		for _, line := range s.Tail {
			rows = append(rows, Row{Indent: TailIndent, Body: f.rel(strings.TrimRight(line, " \t"))})
		}
	}
	return rows
}

func (f Format) noteRow(n Note) Row {
	lead := Span{"·", Muted}
	switch n.Level {
	case logging.LevelError:
		lead = Span{"✗", Bad}
	case logging.LevelWarn:
		lead = Span{"▲", Warn}
	}
	return Row{Indent: StepIndent, Lead: []Span{lead, {" ", Plain}}, Body: f.rel(n.Text)}
}

// command is a step's command line with paths below the root made
// relative, and its folder after it unless the command already names it.
func (f Format) command(s Step) string {
	command := f.rel(s.Command)
	if dir := f.dir(s.Dir); dir != "" && !strings.Contains(command, dir) {
		command += "   " + dir
	}
	return command
}

// RunningRows is the action's part of the running block the log panel
// pins above the history: each running command with its elapsed time,
// folder, and how long it has written nothing, or the action itself
// between commands.
//
//	RUNNING  22s  npm install --package-lock-only   src/client   no output for 22s
func (v View) RunningRows(f Format) []Row {
	if !v.Running() {
		return nil
	}
	var rows []Row
	for _, item := range v.Items {
		s := item.Step
		if s == nil || s.Outcome != Running {
			continue
		}
		row := Row{
			Lead: []Span{{"RUNNING", Accent}, {"  ", Plain}, {FormatDuration(nonNegative(f.Now.Sub(s.Start)).Truncate(time.Second)), Muted}, {"  ", Plain}},
			Body: f.rel(s.Command),
		}
		if dir := f.dir(s.Dir); dir != "" {
			row.Body += "   (" + dir + ")"
		}
		silentSince := s.LastOutput
		if silentSince.IsZero() {
			silentSince = s.Start
		}
		if silent := f.Now.Sub(silentSince); silent >= SilentAfter {
			row.After = []Span{{"no output for " + FormatDuration(silent.Truncate(time.Second)), Muted}}
		}
		rows = append(rows, row)
	}
	if len(rows) == 0 {
		key := v.Key
		if key == "" {
			key = "·"
		}
		rows = append(rows, Row{
			Lead: []Span{{"RUNNING", Accent}, {"  ", Plain}, {FormatDuration(nonNegative(f.Now.Sub(v.Start)).Truncate(time.Second)), Muted}, {"  ", Plain}, {key, Key}, {"  ", Plain}},
			Body: f.rel(v.Title),
		})
	}
	return rows
}

// Text is the action in plain text for a log file: its rows, the right
// columns aligned at width (0 writes them two spaces after the body).
func (v View) Text(f Format, width int) string {
	return strings.Join(PlainRows(v.Rows(f), width), "\n")
}

// PlainRows writes rows without styles, the right columns aligned at
// width when they fit (see Row.Arrange), else two spaces after the body.
func PlainRows(rows []Row, width int) []string {
	out := make([]string, len(rows))
	for i, row := range rows {
		left := strings.Repeat(" ", row.Indent) + spansText(row.Lead) + row.Body
		right, after := spansText(row.Right), spansText(row.After)
		pad := 2
		if p, ok := row.Arrange(width, utf8.RuneCountInString); width > 0 && ok {
			pad = p
		}
		line := left
		if right != "" {
			line += strings.Repeat(" ", pad) + right
		}
		if after != "" {
			if right == "" {
				line += strings.Repeat(" ", pad-2)
			}
			line += "  " + after
		}
		out[i] = line
	}
	return out
}

func spansText(spans []Span) string {
	var b strings.Builder
	for _, s := range spans {
		b.WriteString(s.Text)
	}
	return b.String()
}

func outcomeStyle(o Outcome) Style {
	switch o {
	case Succeeded:
		return Good
	case Failed, TimedOut:
		return Bad
	case Stopped:
		return Warn
	}
	return Accent
}

func nonNegative(d time.Duration) time.Duration { return max(d, 0) }

// rel writes paths below the root relative to it, with "/" between their
// parts on every system, as the step's folder is written.
func (f Format) rel(s string) string {
	root := strings.TrimRight(f.Root, `/\`)
	if root == "" {
		return s
	}
	s = strings.ReplaceAll(s, root+"/", "")
	prefix := root + `\`
	var b strings.Builder
	for {
		i := strings.Index(s, prefix)
		if i < 0 {
			b.WriteString(s)
			return b.String()
		}
		b.WriteString(s[:i])
		s = s[i+len(prefix):]
		// The path runs to the next space, quote, or bracket.
		end := strings.IndexAny(s, " \t\"'()[],;")
		if end < 0 {
			end = len(s)
		}
		b.WriteString(strings.ReplaceAll(s[:end], `\`, "/"))
		s = s[end:]
	}
}

// dir is a step's folder relative to the root, "" for the root itself.
func (f Format) dir(dir string) string {
	if dir == "" {
		return ""
	}
	if f.Root != "" {
		if rel, err := filepath.Rel(f.Root, dir); err == nil && !strings.HasPrefix(rel, "..") {
			if rel == "." {
				return ""
			}
			return filepath.ToSlash(rel)
		}
	}
	return dir
}
