package main

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// What update PACKAGE must be told yes to, it asks once on a terminal, as u
// and v do, and only yes writes. Where nobody can answer it exits 4 with the
// pins as data and the flag, except for a failed source: it writes, warns and
// exits 7.
func TestUpdateAsksWhatTheKeysAsk(t *testing.T) {
	pinned, failed := bulkCase{files: pinInOne, answers: newMajor}, bulkCase{files: cratesOf("1.0.0"), answers: oneSourceFails}
	both := bulkCase{files: cratesOf("=1.0.0"), answers: oneSourceFails}
	inTwo := bulkCase{files: cratesOf("=1.0.0", "=1.0.0"), answers: newMajor}
	bounded := bulkCase{files: boundedInOne, answers: newMajor}
	json := []string{"--format", "json"}
	for _, tc := range []struct {
		name string
		bulkCase
		terminal bool
		answer   string
		args     []string
		code     ExitCode
		writes   bool
		asked    int
		says     []string
	}{
		{"pin, yes", pinned, true, "y\n", nil, ExitSuccess, true, 1, []string{"a is pinned:", "=1.0.0 -> 2.0.0  one/Cargo.toml", "Move this pin? [y/N]"}},
		{"pin, no", pinned, true, "n\n", nil, ExitRefused, false, 1, []string{"nothing changed"}},
		{"pin, enter", pinned, true, "\n", nil, ExitRefused, false, 1, nil},
		{"pin, the flag", pinned, true, "", []string{"--include-pinned"}, ExitSuccess, true, 0, nil},
		{"pin, no terminal", pinned, false, "", nil, ExitRefused, false, 0, []string{`a is pinned at "=1.0.0" in `, "pass --include-pinned to update it"}},
		{"pin, JSON on a terminal", pinned, true, "y\n", json, ExitRefused, false, 0, []string{"pass --include-pinned"}},
		{"pin, dry run", pinned, true, "", []string{"--dry-run"}, ExitSuccess, false, 0, []string{`a is pinned at "=1.0.0" in `, "pass --include-pinned to update it"}},
		{"bounded range, dry run", bounded, true, "", []string{"--version", "2.0.0", "--dry-run"}, ExitRefused, false, 0, []string{"by hand"}},
		{"pin, a version named, yes", pinned, true, "y\n", []string{"--version", "2.0.0"}, ExitSuccess, true, 1, []string{"Move this pin? [y/N]"}},
		{"pin, a version named, no terminal", pinned, false, "", []string{"--version", "2.0.0"}, ExitRefused, false, 0, []string{"pass --include-pinned"}},
		{"pins, yes", inTwo, true, "y\n", nil, ExitSuccess, true, 1, []string{"=1.0.0 -> 2.0.0  two/Cargo.toml", "Move these 2 pins? [y/N]"}},
		{"pins, no terminal", inTwo, false, "", nil, ExitRefused, false, 0, []string{`a is pinned at "=1.0.0" in `, `, "=1.0.0" in `, "to update them"}},
		{"bounded range, a version named", bounded, true, "y\n", []string{"--version", "2.0.0", "--include-pinned"}, ExitRefused, false, 0, []string{"by hand"}},
		{"failed source, yes", failed, true, "y\n", nil, ExitPartial, true, 1, []string{"corp.example", "Newer versions of a may be missing", "Update anyway? [y/N]"}},
		{"failed source, no", failed, true, "n\n", nil, ExitRefused, false, 1, []string{"nothing changed"}},
		{"failed source, enter", failed, true, "\n", nil, ExitRefused, false, 1, nil},
		{"failed source, no terminal", failed, false, "", nil, ExitPartial, true, 0, []string{"metadata for a may be incomplete"}},
		{"failed source, JSON on a terminal", failed, true, "n\n", json, ExitPartial, true, 0, []string{"metadata for a may be incomplete"}},
		{"failed source, dry run", failed, true, "", []string{"--dry-run"}, ExitPartial, false, 0, nil},
		{"failed source and pin, one question", both, true, "y\n", nil, ExitPartial, true, 1, []string{"a is pinned:", "newer versions may be missing"}},
		{"failed source and pin, the flag", both, true, "n\n", []string{"--include-pinned"}, ExitRefused, false, 1, []string{"Update anyway? [y/N]"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.serve(t)
			root := tc.write(t)
			before := declaredIn(t, root)
			r := &cliRuntime{refresh: hermeticRefresh(), stdin: strings.NewReader(tc.answer)}
			if tc.terminal {
				r = answerOnTerminal(t, tc.answer)
			}
			code, stdout, stderr := runCLIWith(t, r, append([]string{"update", "a", "--project", root}, tc.args...)...)
			moved := movedIn(t, root, before, nil)
			if code != tc.code || (len(moved) == len(before)) != tc.writes || !tc.writes && len(moved) > 0 {
				t.Errorf("exit %d, want %d; moved %q of %q, want all: %t", code, tc.code, moved, before, tc.writes)
			}
			if asked := strings.Count(stderr, "[y/N]"); asked != tc.asked {
				t.Errorf("asked %d times, want %d", asked, tc.asked)
			}
			for _, want := range tc.says {
				if !strings.Contains(stderr, want) {
					t.Errorf("does not say %q", want)
				}
			}
			if t.Failed() {
				t.Logf("stdout %s\nstderr %s", stdout, stderr)
			}
		})
	}
}

// A dry run plans what yes writes, lists the pin and notes the flag, in every
// project as in one named with --file.
func TestDryRunPlansAPinAsYesWritesIt(t *testing.T) {
	for _, args := range [][]string{nil, {"--file", "one/Cargo.toml"}, {"--version", "2.0.0"}} {
		tc := bulkCase{files: pinInOne, answers: newMajor}
		tc.serve(t)
		root := tc.write(t)
		run := func(flags ...string) (ExitCode, planDocument) {
			code, stdout, _ := runHermetic(t, slices.Concat([]string{"update", "a", "--project", root, "--format", "json"}, args, flags)...)
			return code, decodePlan(t, stdout)
		}
		code, plan := run("--dry-run")
		if note := strings.Join(plan.Notes, "\n"); code != ExitSuccess || neededText(plan.AlsoUpdates) != "a 1.0.0 > 2.0.0 pinned" ||
			!strings.Contains(note, `a is pinned at "=1.0.0" in `) || !strings.Contains(note, "--include-pinned") {
			t.Errorf("%q: exit %d, alsoUpdates %q, notes %q", args, code, neededText(plan.AlsoUpdates), plan.Notes)
		}
		if code, _ := run(); code != ExitRefused {
			t.Errorf("%q: the run exits %d", args, code)
		}
		if code, written := run("--include-pinned"); code != ExitSuccess || planSummary(plan) != planSummary(written) {
			t.Errorf("%q: planned %s, exit %d and wrote %s", args, planSummary(plan), code, planSummary(written))
		}
	}
}

// The refusal's document names each pin, with the file it is in.
func TestUpdateRefusedForAPinListsIt(t *testing.T) {
	tc := bulkCase{files: cratesOf("~1.0.0", "~1.0.0"), answers: newMajor}
	tc.serve(t)
	root := tc.write(t)
	code, stdout, _ := runHermetic(t, "update", "a", "--project", root, "--format", "json")
	doc := decodePlan(t, stdout)
	var rows []string
	for _, row := range doc.AlsoUpdates {
		rel, _ := filepath.Rel(root, row.Path)
		if !row.Pinned {
			t.Errorf("%+v is not marked as pinned", row)
		}
		rows = append(rows, filepath.ToSlash(rel)+" "+row.Package+" "+row.From+" "+row.To)
	}
	if want := []string{"one/Cargo.toml a 1.0.0 2.0.0", "two/Cargo.toml a 1.0.0 2.0.0"}; code != ExitRefused || !slices.Equal(rows, want) || len(doc.Changes) > 0 {
		t.Errorf("exit %d, alsoUpdates %q, changes %s", code, rows, planSummary(doc))
	}
}
