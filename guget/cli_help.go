package main

import (
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"unicode/utf8"

	style "github.com/nulifyer/guget/internal/ui/style"
	uiterm "github.com/nulifyer/guget/internal/ui/term"
	xterm "golang.org/x/term"
)

// This file lays out every help screen: guget help, a command's help, and
// the TUI's option help. They share one layout. A heading starts at the
// left edge and ends with a colon; everything under it is indented, so the
// structure reads the same with and without color.

const (
	helpDefaultWidth = 80
	// Help wraps to the terminal, within these limits: narrower than
	// helpMinWidth the two-column tables stop working, and lines wider
	// than helpMaxWidth are hard to read.
	helpMinWidth = 60
	helpMaxWidth = 100
	// helpTermCap is the widest left column of a table. A longer term
	// takes a line of its own.
	helpTermCap = 24
)

// helpPen is how a help screen is drawn: the wrap width and the three
// styles. A plain pen's styles return their text unchanged.
type helpPen struct {
	width   int
	heading func(string) string // section headings
	term    func(string) string // the left column: flags, commands, keys
	meta    func(string) string // defaults and other asides
}

func plainText(s string) string { return s }

// plainHelpPen draws help as plain text at width columns.
func plainHelpPen(width int) helpPen {
	return helpPen{width: min(max(width, helpMinWidth), helpMaxWidth), heading: plainText, term: plainText, meta: plainText}
}

// colorHelpPen draws help with the theme's accent for headings, bold terms,
// and muted asides: the styles the TUI uses.
func colorHelpPen(width int, theme Theme) helpPen {
	pen := plainHelpPen(width)
	pen.heading = style.NewStyle().Bold(true).Foreground(theme.Accent).Render
	pen.term = style.NewStyle().Bold(true).Render
	pen.meta = style.NewStyle().Foreground(theme.Muted).Render
	return pen
}

// writeHelp renders a help screen for w and writes it. The screen is
// colored only when w is a terminal that takes color and the color setting
// (NO_COLOR included) and --no-color allow it. Anything else, such as a
// pipe or a file, gets the same layout as plain text 80 columns wide.
func writeHelp(w io.Writer, settings Settings, noColor bool, render func(helpPen) string) {
	file, ok := w.(*os.File)
	if !ok || !isTerminalWriter(w) {
		fmt.Fprint(w, render(plainHelpPen(helpDefaultWidth)))
		return
	}
	width, _, err := xterm.GetSize(int(file.Fd()))
	if err != nil || width <= 0 {
		width = helpDefaultWidth
	}
	if noColor || !settings.Color || os.Getenv("TERM") == "dumb" {
		fmt.Fprint(w, render(plainHelpPen(width)))
		return
	}
	// A Windows console draws escape sequences only when asked to.
	restore, err := uiterm.EnableOutput(int(file.Fd()))
	if err != nil {
		fmt.Fprint(w, render(plainHelpPen(width)))
		return
	}
	defer restore()
	fmt.Fprint(w, render(colorHelpPen(width, resolveTheme(settings.Theme))))
}

// argsDisableColor reports --no-color among args, before any "--".
func argsDisableColor(args []string) bool {
	for _, arg := range args {
		switch arg {
		case "--":
			return false
		case "--no-color", "-nc":
			return true
		}
	}
	return false
}

// helpRow is one line of a two-column table: a term and what it means.
// Meta is an aside after the text, such as a flag's default.
type helpRow struct {
	Term string
	Text string
	Meta string
}

// helpTopic is one headed section of a command's help. Text is paragraphs,
// one per line. A line that starts with two spaces is a table row, its
// term and text separated by a tab; without a tab it is printed as it is.
type helpTopic struct {
	Title string
	Text  string
}

// helpDoc builds one help screen.
type helpDoc struct {
	pen helpPen
	b   strings.Builder
}

// lineWidth leaves the last two columns free, so a full line never wraps
// in a terminal that wraps at its last column.
func (d *helpDoc) lineWidth() int { return d.pen.width - 2 }

func (d *helpDoc) blank() {
	if d.b.Len() > 0 {
		d.b.WriteString("\n")
	}
}

// heading starts a section.
func (d *helpDoc) heading(title string) {
	d.blank()
	d.b.WriteString(d.pen.heading(title+":") + "\n")
}

// usage writes the Usage block, one synopsis per line.
func (d *helpDoc) usage(synopses ...string) {
	for i, synopsis := range synopses {
		if i == 0 {
			d.b.WriteString(d.pen.heading("Usage:") + " " + synopsis + "\n")
		} else {
			d.b.WriteString("       " + synopsis + "\n")
		}
	}
}

// paragraph writes text wrapped at indent.
func (d *helpDoc) paragraph(text string, indent int) {
	for _, line := range wrapHelpWords(strings.Fields(text), d.lineWidth()-indent) {
		d.b.WriteString(strings.Repeat(" ", indent) + strings.Join(line, " ") + "\n")
	}
}

// helpTermWidth is the left column of tables holding rows: as wide as the
// longest term, up to helpTermCap. Tables of one screen that belong
// together share it, so their text starts in one column.
func helpTermWidth(tables ...[]helpRow) int {
	width := 0
	for _, rows := range tables {
		for _, row := range rows {
			if n := utf8.RuneCountInString(row.Term); n <= helpTermCap {
				width = max(width, n)
			}
		}
	}
	return width
}

// rows writes a two-column table at indent.
func (d *helpDoc) rows(rows []helpRow, indent int) { d.table(rows, indent, helpTermWidth(rows)) }

// table writes a two-column table at indent with a left column of
// termWidth.
func (d *helpDoc) table(rows []helpRow, indent, termWidth int) {
	column := indent + termWidth + 2
	pad := strings.Repeat(" ", indent)
	for _, row := range rows {
		words := strings.Fields(row.Text)
		metaFrom := len(words)
		words = append(words, strings.Fields(row.Meta)...)
		lines := wrapHelpWords(words, max(20, d.lineWidth()-column))
		termLen := utf8.RuneCountInString(row.Term)
		if len(lines) == 0 {
			d.b.WriteString(pad + d.pen.term(row.Term) + "\n")
			continue
		}
		seen := 0
		for i, line := range lines {
			// The words from metaFrom on are the aside, styled as one run.
			plain := min(max(metaFrom-seen, 0), len(line))
			seen += len(line)
			text := strings.Join(line[:plain], " ")
			if plain < len(line) {
				if plain > 0 {
					text += " "
				}
				text += d.pen.meta(strings.Join(line[plain:], " "))
			}
			switch {
			case i == 0 && termLen <= termWidth:
				d.b.WriteString(pad + d.pen.term(row.Term) + strings.Repeat(" ", termWidth-termLen+2))
			case i == 0:
				d.b.WriteString(pad + d.pen.term(row.Term) + "\n" + strings.Repeat(" ", column))
			default:
				d.b.WriteString(strings.Repeat(" ", column))
			}
			d.b.WriteString(text + "\n")
		}
	}
}

// body writes a topic's text at indent: paragraphs and tables, with a blank
// line between them.
func (d *helpDoc) body(text string, indent int) {
	var table []helpRow
	first := true
	gap := func() {
		if !first {
			d.b.WriteString("\n")
		}
		first = false
	}
	flush := func() {
		if len(table) > 0 {
			gap()
			d.rows(table, indent)
			table = nil
		}
	}
	for _, line := range strings.Split(text, "\n") {
		switch {
		case strings.TrimSpace(line) == "":
		case strings.HasPrefix(line, "  "):
			term, rest, _ := strings.Cut(strings.TrimPrefix(line, "  "), "\t")
			table = append(table, helpRow{Term: term, Text: rest})
		default:
			flush()
			gap()
			d.paragraph(line, indent)
		}
	}
	flush()
}

// topic writes a headed section.
func (d *helpDoc) topic(topic helpTopic) {
	d.heading(topic.Title)
	d.body(topic.Text, 2)
}

// wrapHelpWords breaks words into lines of at most width columns. A word
// longer than width takes a line of its own.
func wrapHelpWords(words []string, width int) [][]string {
	var lines [][]string
	var line []string
	used := 0
	for _, word := range words {
		n := utf8.RuneCountInString(word)
		if len(line) > 0 && used+1+n > width {
			lines = append(lines, line)
			line, used = nil, 0
		}
		if len(line) > 0 {
			used++
		}
		line = append(line, word)
		used += n
	}
	if len(line) > 0 {
		lines = append(lines, line)
	}
	return lines
}

func verbSynopsis(spec *cliVerbSpec) string {
	var b strings.Builder
	b.WriteString("guget ")
	b.WriteString(spec.Name)
	for _, positional := range spec.Positionals {
		if positional.Optional {
			fmt.Fprintf(&b, " [%s]", positional.Name)
		} else {
			fmt.Fprintf(&b, " %s", positional.Name)
		}
	}
	if len(spec.Flags) > 0 {
		b.WriteString(" [options]")
	}
	return b.String()
}

// Option groups, in the order help prints them. Every command uses the
// same names, so a flag is under the same heading wherever it appears.
const (
	groupWorkspace = "Workspace"
	groupTarget    = "Target"
	groupVersion   = "Version"
	groupFilter    = "Filter"
	groupRun       = "Run"
	groupOutput    = "Output"
	groupGeneral   = "General"
)

var flagGroupOrder = []string{groupWorkspace, groupTarget, groupVersion, groupFilter, groupRun, groupOutput, groupGeneral}

// flagGroups is the group of each flag that does not name its own.
var flagGroups = map[string]string{
	"project": groupWorkspace, includeIgnoredFlag: groupWorkspace, "ecosystem": groupWorkspace,
	"file": groupTarget, "all": groupTarget, "kind": groupTarget,
	"version": groupVersion, "latest": groupVersion, "latest-stable": groupVersion, "latest-compatible": groupVersion,
	"update-target": groupVersion, "include-pinned": groupVersion, includeNeededFlag: groupVersion,
	"framework": groupFilter, "direct": groupFilter, "include-transitive": groupFilter, "outdated": groupFilter,
	"vulnerable": groupFilter, "deprecated": groupFilter, "metadata": groupFilter, "versions": groupFilter,
	"source": groupFilter, "prerelease": groupFilter,
	"dry-run": groupRun, "restore": groupRun, "interactive": groupRun, "timeout": groupRun,
	"format": groupOutput, "output": groupOutput, "no-headers": groupOutput,
	"no-color": groupGeneral, "help": groupGeneral,
}

func flagGroup(flag cliFlagSpec) string {
	if flag.Group != "" {
		return flag.Group
	}
	if group, ok := flagGroups[flag.Name]; ok {
		return group
	}
	return groupGeneral
}

// helpGroupedFlags is how many flags a command needs before its options
// are split into groups. Fewer are one short list under Options.
const helpGroupedFlags = 6

func flagLabel(flag cliFlagSpec) string {
	label := "--" + flag.Name
	if flag.takesValue() {
		label += " " + flag.Value
	}
	if flag.Short != "" {
		label = "-" + flag.Short + ", " + label
	}
	return label
}

func flagHelpRow(flag cliFlagSpec, example string) helpRow {
	row := helpRow{Term: flagLabel(flag), Text: strings.ReplaceAll(flag.Description, "{{.package}}", example)}
	var meta []string
	if flag.Repeatable {
		meta = append(meta, "(repeatable)")
	}
	if flag.Default != "" && flag.Default != "none" {
		meta = append(meta, "(default: "+flag.Default+")")
	}
	row.Meta = strings.Join(meta, " ")
	return row
}

// options writes a command's flags: one Options section, or one section
// for each group when there are many.
func (d *helpDoc) options(flags []cliFlagSpec, example string) {
	if len(flags) == 0 {
		return
	}
	if len(flags) < helpGroupedFlags {
		rows := make([]helpRow, len(flags))
		for i, flag := range flags {
			rows[i] = flagHelpRow(flag, example)
		}
		d.heading("Options")
		d.rows(rows, 2)
		return
	}
	groups := make([][]helpRow, len(flagGroupOrder))
	for _, flag := range flags {
		at := slices.Index(flagGroupOrder, flagGroup(flag))
		groups[at] = append(groups[at], flagHelpRow(flag, example))
	}
	termWidth := helpTermWidth(groups...)
	for i, rows := range groups {
		if len(rows) > 0 {
			d.heading(flagGroupOrder[i] + " options")
			d.table(rows, 2, termWidth)
		}
	}
}

// verbHelp is a command's help as plain text, 80 columns wide.
func verbHelp(spec *cliVerbSpec) string { return verbHelpWith(plainHelpPen(helpDefaultWidth), spec) }

// verbHelpWith renders `guget VERB --help` and `guget help VERB`. Every
// command has the same sections in the same order: usage, what the command
// does, aliases, options, the command's own topics, each ecosystem, the
// TUI keys, exit status, then template fields.
func verbHelpWith(pen helpPen, spec *cliVerbSpec) string {
	d := &helpDoc{pen: pen}
	d.usage(verbSynopsis(spec))
	description := spec.Description
	if description == "" {
		description = strings.ToUpper(spec.Summary[:1]) + spec.Summary[1:] + "."
	}
	d.blank()
	d.body(description, 0)
	if aliases := aliasHelp(spec.Name); aliases != "" {
		d.topic(helpTopic{Title: "Aliases", Text: aliases})
	}
	// The --format example names a field this verb's rows have.
	example := "{{.package}}"
	if spec.Row != nil {
		if keys := cliRowKeys(spec.Row(&cliInvocation{args: cliArgs{bools: map[string]bool{"dry-run": true}, values: map[string][]string{}}})); len(keys) > 0 && !slices.Contains(keys, "package") {
			example = "{{." + keys[0] + "}}"
		}
	}
	d.options(spec.Flags, example)
	for _, topic := range spec.Topics {
		d.topic(topic)
	}
	if rows := ecosystemHelp(spec.Name); len(rows) > 0 {
		d.heading("In each ecosystem")
		d.rows(rows, 2)
	}
	if rows := tuiHelp(spec.Name); len(rows) > 0 {
		d.heading("In the TUI")
		d.rows(rows, 2)
	}
	if len(spec.Exits) > 0 {
		d.heading("Exit status")
		d.rows(spec.Exits, 2)
	}
	if spec.hasFlag("format") && spec.Row != nil {
		d.topic(helpTopic{Title: "Templates", Text: "--format '" + example + "' prints one line per row, and a 'table ' prefix adds an aligned header row. Type \\t for a tab. Template fields are the JSON keys of one row; null prints as empty text. Funcs: json, join, lower, upper."})
		rowKeys := func(dryRun bool) string {
			keys := cliTemplateKeys(spec.Row(&cliInvocation{args: cliArgs{bools: map[string]bool{"dry-run": dryRun}, values: map[string][]string{}}}))
			return strings.Join(keys, ", ")
		}
		applyKeys, dryRunKeys := rowKeys(false), rowKeys(true)
		d.heading("Template fields")
		if applyKeys == dryRunKeys {
			d.paragraph(applyKeys, 2)
		} else {
			d.rows([]helpRow{{Term: "with --dry-run", Text: dryRunKeys}, {Term: "when applying", Text: applyKeys}}, 2)
		}
	}
	return d.b.String()
}

// Command groups of guget help, in the order it prints them.
const (
	verbGroupInspect = "Inspect packages"
	verbGroupChange  = "Change packages"
	verbGroupOther   = "Settings and setup"
)

var verbGroupOrder = []string{verbGroupInspect, verbGroupChange, verbGroupOther}

func verbLabel(spec *cliVerbSpec) string {
	if spec.Label != "" {
		return spec.Label
	}
	label := spec.Name
	for _, positional := range spec.Positionals {
		if positional.Optional {
			label += " [" + positional.Name + "]"
		} else {
			label += " " + positional.Name
		}
	}
	return label
}

// aliasRows is the alias table: each alias and the command it runs.
func aliasRows() []helpRow {
	rows := make([]helpRow, len(cliAliases))
	for i, alias := range cliAliases {
		rows[i] = helpRow{Term: alias.Name, Text: strings.Join(append([]string{alias.Verb}, alias.Args...), " ")}
	}
	return rows
}

// cliUsage is guget help as plain text, 80 columns wide.
func cliUsage() string { return cliUsageWith(plainHelpPen(helpDefaultWidth)) }

// cliUsageWith is `guget help`: every command by what it is for, the
// aliases, then where to find the rest.
func cliUsageWith(pen helpPen) string {
	d := &helpDoc{pen: pen}
	d.usage("guget <command> [options]", "guget [TUI options] [DIRECTORY]")
	groups := make([][]helpRow, len(verbGroupOrder))
	for _, spec := range cliVerbsInOrder() {
		at := slices.Index(verbGroupOrder, spec.Group)
		groups[at] = append(groups[at], helpRow{Term: verbLabel(spec), Text: spec.Summary})
	}
	termWidth := helpTermWidth(groups...)
	for i, rows := range groups {
		d.heading(verbGroupOrder[i])
		d.table(rows, 2, termWidth)
	}
	d.heading("Aliases, for words from other package managers")
	d.rows(aliasRows(), 2)
	d.heading("More help")
	d.rows([]helpRow{
		{Term: "guget help COMMAND", Text: "a command's options; guget COMMAND --help prints the same"},
		{Term: "guget --help", Text: "the full TUI option list"},
	}, 2)
	d.topic(helpTopic{Title: "Options before the command", Text: "Options such as --project, --include-ignored, and --no-color may also appear before the command."})
	d.topic(helpTopic{Title: "The TUI", Text: "Without a command, guget starts the interactive TUI in DIRECTORY or the current directory. TUI options include --project, --select, --theme, --sort-by, --no-mouse, --no-color, --log-file, --verbose, --no-update-check, and --include-ignored."})
	return d.b.String()
}

// tuiUsageEpilogue ends `guget --help` with the CLI commands.
func tuiUsageEpilogue(d *helpDoc) {
	d.heading("Commands")
	d.body(strings.Join(cliVerbNames(), ", ")+"\nRun \"guget help\" for the command-line interface or \"guget help COMMAND\" for one command.", 2)
	d.heading("Aliases, for words from other package managers")
	d.rows(aliasRows(), 2)
}
