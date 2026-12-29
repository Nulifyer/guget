package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

var ansiSequence = regexp.MustCompile("\x1b\\[[0-9;]*m")

// helpScreens renders every help screen with pen: guget help, each
// command's help, and the TUI's option help.
func helpScreens(t *testing.T, pen helpPen) map[string]string {
	t.Helper()
	screens := map[string]string{"help": cliUsageWith(pen)}
	for _, spec := range cliVerbsInOrder() {
		screens["help "+spec.Name] = verbHelpWith(pen, spec)
	}
	resetCLIParserForTest(t)
	registerCLIFlags(effectiveSettings())
	oldEpilogue := usageEpilogue
	usageEpilogue = tuiUsageEpilogue
	t.Cleanup(func() { usageEpilogue = oldEpilogue })
	screens["--help"] = tuiOptionsHelp(pen)
	return screens
}

// Color adds escape sequences and nothing else: with them removed, a
// colored screen is the plain screen, so no line needs color to read.
func TestHelpColorChangesNoText(t *testing.T) {
	for _, width := range []int{70, 80, 120} {
		plain := helpScreens(t, plainHelpPen(width))
		colored := helpScreens(t, colorHelpPen(width, themes["auto-dark"]))
		for name, screen := range colored {
			if !strings.Contains(screen, "\x1b[") {
				t.Errorf("%s at %d columns has no color", name, width)
			}
			if stripped := ansiSequence.ReplaceAllString(screen, ""); stripped != plain[name] {
				t.Errorf("%s at %d columns differs from its plain text:\n%s\n---\n%s", name, width, stripped, plain[name])
			}
			if strings.Contains(plain[name], "\x1b") {
				t.Errorf("plain %s has an escape sequence", name)
			}
		}
	}
}

func TestHelpWrapsToItsWidth(t *testing.T) {
	for _, width := range []int{40, 70, 80, 100, 200} {
		pen := plainHelpPen(width)
		limit := min(max(width, helpMinWidth), helpMaxWidth) - 2
		for name, screen := range helpScreens(t, pen) {
			for _, line := range strings.Split(screen, "\n") {
				// Only a single word that cannot break may pass the limit.
				if utf8.RuneCountInString(line) > limit && strings.Contains(strings.TrimSpace(line), " ") {
					t.Errorf("%s at %d columns: line of %d columns: %q", name, width, utf8.RuneCountInString(line), line)
				}
				if line != strings.TrimRight(line, " ") {
					t.Errorf("%s at %d columns: trailing space: %q", name, width, line)
				}
			}
		}
	}
}

// helpHeadings are the lines that start at the left edge and end with a
// colon, without the colon.
func helpHeadings(screen string) []string {
	var headings []string
	for _, line := range strings.Split(screen, "\n") {
		if line != "" && !strings.HasPrefix(line, " ") && strings.HasSuffix(line, ":") {
			headings = append(headings, strings.TrimSuffix(line, ":"))
		}
	}
	return headings
}

// Every command's help has the same sections in the same order.
func TestVerbHelpSectionsKeepOneOrder(t *testing.T) {
	// The rank of each kind of section; a command's own topics sit
	// between its options and the ecosystem table.
	rank := func(spec *cliVerbSpec, heading string) int {
		switch {
		case heading == "Aliases":
			return 1
		case heading == "Options" || strings.HasSuffix(heading, " options"):
			return 2
		case heading == "In each ecosystem":
			return 4
		case heading == "In the TUI":
			return 5
		case heading == "Exit status":
			return 6
		case heading == "Templates":
			return 7
		case heading == "Template fields":
			return 8
		}
		for _, topic := range spec.Topics {
			if topic.Title == heading {
				return 3
			}
		}
		return -1
	}
	for _, spec := range cliVerbsInOrder() {
		help := verbHelp(spec)
		if !strings.HasPrefix(help, "Usage: guget "+spec.Name) {
			t.Errorf("%s help does not start with its usage line", spec.Name)
		}
		last := 0
		var groups []string
		for _, heading := range helpHeadings(help) {
			at := rank(spec, heading)
			if at < last {
				t.Errorf("%s help: section %q is out of order", spec.Name, heading)
			}
			last = at
			if group, ok := strings.CutSuffix(heading, " options"); ok {
				groups = append(groups, group)
			}
		}
		var order []int
		for _, group := range groups {
			order = append(order, slices.Index(flagGroupOrder, group))
		}
		if !slices.IsSorted(order) || slices.Contains(order, -1) {
			t.Errorf("%s help: option groups %v are not in the shared order", spec.Name, groups)
		}
		// Grouping lists every flag once, in the option sections.
		options := false
		listed := map[string]int{}
		for _, line := range strings.Split(help, "\n") {
			if line != "" && !strings.HasPrefix(line, " ") {
				options = line == "Options:" || strings.HasSuffix(line, " options:")
			}
			for _, flag := range spec.Flags {
				if label := "  " + flagLabel(flag); options && (line == label || strings.HasPrefix(line, label+" ")) {
					listed[flag.Name]++
				}
			}
		}
		for _, flag := range spec.Flags {
			if listed[flag.Name] != 1 {
				t.Errorf("%s help lists --%s %d times", spec.Name, flag.Name, listed[flag.Name])
			}
		}
	}
}

// A heading is set off by a blank line above and has indented text below,
// which is what marks it as a heading in plain text.
func TestHelpHeadingsStandApart(t *testing.T) {
	for name, screen := range helpScreens(t, plainHelpPen(helpDefaultWidth)) {
		lines := strings.Split(screen, "\n")
		for i, line := range lines {
			if line == "" || strings.HasPrefix(line, " ") || !strings.HasSuffix(line, ":") {
				continue
			}
			if i == 0 || lines[i-1] != "" {
				t.Errorf("%s: heading %q has no blank line above", name, line)
			}
			if i+1 >= len(lines) || !strings.HasPrefix(lines[i+1], "  ") {
				t.Errorf("%s: heading %q has no indented text below", name, line)
			}
		}
		if strings.Contains(screen, "\n\n\n") || !strings.HasSuffix(screen, "\n") || strings.HasSuffix(screen, "\n\n") {
			t.Errorf("%s: uneven blank lines", name)
		}
	}
}

func TestGugetHelpListsEveryCommandUnderAGroup(t *testing.T) {
	usage := cliUsage()
	headings := helpHeadings(usage)
	for _, group := range verbGroupOrder {
		if !slices.Contains(headings, group) {
			t.Errorf("guget help has no %q section", group)
		}
	}
	for _, spec := range cliVerbsInOrder() {
		if !slices.Contains(verbGroupOrder, spec.Group) {
			t.Errorf("%s has no command group", spec.Name)
		}
		if strings.Count(usage, "\n  "+verbLabel(spec)+" ") != 1 {
			t.Errorf("guget help does not list %s once", spec.Name)
		}
	}
}

// Output that is not a terminal gets plain help 80 columns wide, whatever
// the settings say.
func TestWriteHelpIsPlainOffATerminal(t *testing.T) {
	var out bytes.Buffer
	writeHelp(&out, Settings{Color: true, Theme: "auto-dark"}, false, cliUsageWith)
	if out.String() != cliUsage() {
		t.Fatalf("help written to a buffer is not the plain 80-column help:\n%s", out.String())
	}
}

func TestArgsDisableColor(t *testing.T) {
	for _, test := range []struct {
		args []string
		want bool
	}{
		{[]string{"--help"}, false},
		{[]string{"--help", "--no-color"}, true},
		{[]string{"-nc", "--help"}, true},
		{[]string{"--", "--no-color"}, false},
	} {
		if got := argsDisableColor(test.args); got != test.want {
			t.Errorf("argsDisableColor(%q) = %v", test.args, got)
		}
	}
}

// A term too long for the left column takes its own line, and the text
// still starts in the column.
func TestHelpTableGivesALongTermItsOwnLine(t *testing.T) {
	d := &helpDoc{pen: plainHelpPen(helpDefaultWidth)}
	d.rows([]helpRow{{Term: "short", Text: "one"}, {Term: strings.Repeat("x", helpTermCap+1), Text: "two", Meta: "(default: three)"}, {Term: "alone"}}, 2)
	want := "  short  one\n  " + strings.Repeat("x", helpTermCap+1) + "\n         two (default: three)\n  alone\n"
	if d.b.String() != want {
		t.Fatalf("table:\n%s\nwant:\n%s", d.b.String(), want)
	}
}

// The tools a restore runs are asked for no color when the user wants none
// or their output goes to no terminal, unless the user forces color there.
func TestRestoreToolsPrintNoColorWhenAsked(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake npm is a shell script")
	}
	dir := t.TempDir()
	mustWriteFile(t, filepath.Join(dir, "npm"), "#!/bin/sh\necho \"no=$NO_COLOR force=$FORCE_COLOR.\" >&2\n")
	if err := os.Chmod(filepath.Join(dir, "npm"), 0o755); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	mustWriteFile(t, filepath.Join(root, "package.json"), `{"name":"web","dependencies":{"a":"^1.0.0"}}`)
	for _, tc := range []struct {
		name, force string
		terminal    bool
		args        []string
		want        string
	}{
		{"terminal", "", true, nil, "no= force=."},
		{"terminal, --no-color", "", true, []string{"--no-color"}, "no=1 force=."},
		{"terminal, --no-color over FORCE_COLOR", "1", true, []string{"--no-color"}, "no=1 force=0."},
		{"pipe", "", false, nil, "no=1 force=."},
		{"pipe, FORCE_COLOR", "1", false, nil, "no= force=1."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			noDotnet(t)
			t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
			for name, value := range map[string]string{"NO_COLOR": "", "FORCE_COLOR": tc.force} {
				t.Setenv(name, value)
				if value == "" {
					os.Unsetenv(name)
				}
			}
			writer := isTerminalWriter
			isTerminalWriter = func(io.Writer) bool { return tc.terminal }
			t.Cleanup(func() { isTerminalWriter = writer })
			code, _, stderr := runCLIWith(t, &cliRuntime{}, append([]string{"restore", "--project", root}, tc.args...)...)
			if code != ExitSuccess || !strings.Contains(stderr, tc.want) {
				t.Fatalf("code %d, want %q in:\n%s", code, tc.want, stderr)
			}
		})
	}
}

// The help of add, update, and remove says that guget writes the lockfiles
// it can, and leaves none to a restore outright.
func TestEditHelpSaysGugetWritesLockfiles(t *testing.T) {
	writes := map[string][]string{
		"add":    {"npm", "Go", "Cargo", "Python", "Maven/Gradle"},
		"update": {"Maven/Gradle"},
		"remove": {"npm", "Go", "Cargo", "Python"},
	}
	for verb, ecosystems := range writes {
		for _, row := range verbEcosystemHelp[verb] {
			if slices.Contains(ecosystems, row.Ecosystem) && !strings.Contains(row.Text, "where guget can write it") {
				t.Errorf("%s, %s: %q", verb, row.Ecosystem, row.Text)
			}
			if strings.Contains(row.Text, "guget restore") || strings.Contains(row.Text, "waits for restore") {
				t.Errorf("%s, %s leaves the lockfile to a restore: %q", verb, row.Ecosystem, row.Text)
			}
		}
	}
}
