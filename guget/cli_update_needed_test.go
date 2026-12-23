package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// vitestCLIRoot is a project whose vitest packages move only together:
// each version of one asks for the same version of vitest, and vitest's
// optional ones back. The registry has 3.2.4 and 4.0.18 of each, and only
// vitest itself says that 4.0.18 needs Node.js 20.
func vitestCLIRoot(t *testing.T, manifest string, broken ...string) (root, path string) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	registry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			io.WriteString(w, `{}`)
			return
		}
		name := strings.NewReplacer("%2f", "/", "%2F", "/").Replace(strings.TrimPrefix(r.URL.Path, "/"))
		for _, b := range broken {
			if name == b {
				http.Error(w, "down", http.StatusForbidden)
				return
			}
		}
		peers, engines := func(v string) string { return `"vitest":"` + v + `"` }, "{}"
		switch name {
		case "vitest":
			peers, engines = func(string) string { return "" }, `{"node":">=20"}`
		case "@vitest/ui", "@vitest/coverage-v8":
		case "left-pad":
			peers = func(string) string { return "" }
		default:
			http.NotFound(w, r)
			return
		}
		fmt.Fprintf(w, `{"name":%q,"dist-tags":{"latest":"4.0.18"},"versions":{"3.2.4":{"peerDependencies":{%s}},"4.0.18":{"peerDependencies":{%s},"engines":%s}}}`, name, peers("3.2.4"), peers("4.0.18"), engines)
	}))
	t.Cleanup(registry.Close)
	t.Setenv("npm_config_registry", registry.URL)
	root = t.TempDir()
	path = filepath.Join(root, "package.json")
	mustWriteFile(t, path, manifest)
	return root, path
}

// answerOnTerminal makes the CLI's streams a terminal someone types answer
// into.
func answerOnTerminal(t *testing.T, answer string) *cliRuntime {
	t.Helper()
	reader, writer := isTerminalReader, isTerminalWriter
	isTerminalReader = func(io.Reader) bool { return true }
	isTerminalWriter = func(io.Writer) bool { return true }
	t.Cleanup(func() { isTerminalReader, isTerminalWriter = reader, writer })
	return &cliRuntime{refresh: hermeticRefresh(), stdin: strings.NewReader(answer)}
}

type neededDoc struct {
	Status      string          `json:"status"`
	Error       *string         `json:"error"`
	AlsoUpdates []alsoUpdateRow `json:"alsoUpdates"`
	Notes       []string        `json:"notes"`
	Changes     []struct{ Package, Version, RaisedBy string }
}

func neededText(rows []alsoUpdateRow) string {
	var out []string
	for _, row := range rows {
		text := row.Package + " " + row.From + " > " + row.To
		if row.Pinned {
			text += " pinned"
		}
		out = append(out, text)
	}
	return strings.Join(out, ", ")
}

const (
	looseVitest  = `{"devDependencies":{"@vitest/coverage-v8":"^3.2.4","@vitest/ui":"^3.2.4","left-pad":"^3.2.4","vitest":"^3.2.4"}}`
	movedVitest  = `{"devDependencies":{"@vitest/coverage-v8":"^4.0.18","@vitest/ui":"^4.0.18","left-pad":"^3.2.4","vitest":"^4.0.18"}}`
	pinnedVitest = `{"devDependencies":{"@vitest/coverage-v8":"^3.2.4","@vitest/ui":"~3.2.4","left-pad":"^3.2.4","vitest":"^3.2.4"}}`
	movedPins    = `{"devDependencies":{"@vitest/coverage-v8":"^4.0.18","@vitest/ui":"~4.0.18","left-pad":"^3.2.4","vitest":"^4.0.18"}}`
)

// update PACKAGE is u in the TUI: when other packages must move with it,
// one question on a terminal lists every one, yes writes them all, and
// anything else writes nothing.
func TestCLIUpdateAsksOnceForEveryPackageThatMustMove(t *testing.T) {
	for _, tc := range []struct {
		name, manifest, answer string
		args                   []string
		code                   ExitCode
		want                   string
		asks                   []string
	}{
		{"yes", looseVitest, "y\n", nil, ExitSuccess, movedVitest, []string{"vitest 4.0.18 also updates", "@vitest/coverage-v8", "@vitest/ui", "Update all 3? [y/N]"}},
		{"no", looseVitest, "n\n", nil, ExitRefused, looseVitest, []string{"nothing changed"}},
		{"enter", looseVitest, "\n", nil, ExitRefused, looseVitest, nil},
		{"end of input", looseVitest, "", nil, ExitRefused, looseVitest, nil},
		{"yes covers a pin it names", pinnedVitest, "yes\n", nil, ExitSuccess, movedPins, []string{"pinned at ~3.2.4"}},
		{"flag", looseVitest, "", []string{"--include-needed"}, ExitSuccess, movedVitest, nil},
		{"json never asks", looseVitest, "y\n", []string{"--format", "json"}, ExitRefused, looseVitest, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, path := vitestCLIRoot(t, tc.manifest)
			noDotnet(t)
			code, _, stderr := runCLIWith(t, answerOnTerminal(t, tc.answer), append([]string{"update", "vitest", "--all", "--project", root}, tc.args...)...)
			if code != tc.code {
				t.Fatalf("code %d, want %d: %s", code, tc.code, stderr)
			}
			if got, _ := os.ReadFile(path); string(got) != tc.want {
				t.Errorf("package.json %s\nwant %s", got, tc.want)
			}
			for _, want := range tc.asks {
				if !strings.Contains(stderr, want) {
					t.Errorf("stderr lacks %q:\n%s", want, stderr)
				}
			}
			asked := strings.Count(stderr, "[y/N]")
			if want := map[bool]int{true: 0, false: 1}[len(tc.args) > 0]; asked != want {
				t.Errorf("asked %d times, want %d:\n%s", asked, want, stderr)
			}
			if strings.Contains(stderr, "left-pad") {
				t.Errorf("names a package that need not move:\n%s", stderr)
			}
		})
	}
}

// On an older Node.js the whole group stays at the newest versions that
// work together, whichever way it is updated, and nothing is left listed
// as outdated.
func TestCLIUpdateStopsWhereAPartnerMust(t *testing.T) {
	const at = `{"engines":{"node":">=18"},"devDependencies":{"@vitest/coverage-v8":"^3.2.4","@vitest/ui":"^3.2.4","vitest":"^3.2.4"}}`
	for _, args := range [][]string{{"update"}, {"update", "vitest", "--include-needed"}, {"update", "@vitest/ui", "--include-needed"}} {
		root, path := vitestCLIRoot(t, at)
		noDotnet(t)
		code, _, stderr := runCLIWith(t, &cliRuntime{refresh: hermeticRefresh()}, append(args, "--all", "--project", root)...)
		if got, _ := os.ReadFile(path); string(got) != at || code != ExitSuccess {
			t.Errorf("%v: exit %d, package.json %s\n%s", args, code, got, stderr)
		}
	}
	root, _ := vitestCLIRoot(t, at)
	if code, stdout, stderr := runCLIWith(t, &cliRuntime{refresh: hermeticRefresh()}, "list", "--outdated", "--project", root); code != ExitSuccess || strings.Contains(stdout, "vitest") {
		t.Errorf("list --outdated: exit %d\n%s%s", code, stdout, stderr)
	}
}

// Without a terminal nothing waits for an answer: the command is refused,
// its document lists every package and its error the flags that say yes.
func TestCLIUpdateNeededWithoutATerminal(t *testing.T) {
	both := "@vitest/coverage-v8 3.2.4 > 4.0.18, @vitest/ui 3.2.4 > 4.0.18"
	for _, tc := range []struct {
		name, manifest string
		args           []string
		code           ExitCode
		want, needed   string
		says           string // the error, or the note of a dry run
	}{
		{"refused", looseVitest, nil, ExitRefused, looseVitest, both, "pass --include-needed to"},
		{"flag", looseVitest, []string{"--include-needed"}, ExitSuccess, movedVitest, both, ""},
		{"dry run", looseVitest, []string{"--dry-run"}, ExitSuccess, looseVitest, both, "pass --include-needed to"},
		{"dry run with the flag", looseVitest, []string{"--dry-run", "--include-needed"}, ExitSuccess, looseVitest, both, ""},
		{"a pin", pinnedVitest, nil, ExitRefused, pinnedVitest, both + " pinned", "pass --include-needed --include-pinned to"},
		{"a pin takes its own flag", pinnedVitest, []string{"--include-needed"}, ExitRefused, pinnedVitest, both + " pinned", "pass --include-pinned to"},
		{"a pin with both", pinnedVitest, []string{"--include-needed", "--include-pinned"}, ExitSuccess, movedPins, both + " pinned", ""},
		{"nothing else to move", `{"devDependencies":{"vitest":"^3.2.4"}}`, nil, ExitSuccess, `{"devDependencies":{"vitest":"^4.0.18"}}`, "", ""},
		{"a version named is written alone", `{"devDependencies":{"@vitest/ui":"^3.2.4","vitest":"^3.2.4"}}`, []string{"--version", "4.0.18"}, ExitSuccess, `{"devDependencies":{"@vitest/ui":"^3.2.4","vitest":"^4.0.18"}}`, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, path := vitestCLIRoot(t, tc.manifest)
			code, stdout, stderr := runHermetic(t, append([]string{"update", "vitest", "--all", "--project", root, "--format", "json"}, tc.args...)...)
			if code != tc.code {
				t.Fatalf("code %d, want %d: %s", code, tc.code, stderr)
			}
			if got, _ := os.ReadFile(path); string(got) != tc.want {
				t.Errorf("package.json %s\nwant %s", got, tc.want)
			}
			var doc neededDoc
			if err := json.Unmarshal([]byte(stdout), &doc); err != nil {
				t.Fatalf("%v\n%s", err, stdout)
			}
			if got := neededText(doc.AlsoUpdates); got != tc.needed {
				t.Errorf("alsoUpdates %q, want %q", got, tc.needed)
			}
			said := strings.Join(doc.Notes, "\n")
			if doc.Error != nil {
				said = *doc.Error
			}
			if tc.says == "" && said != "" || !strings.Contains(said, tc.says) {
				t.Errorf("says %q, want %q", said, tc.says)
			}
			if tc.code == ExitSuccess && tc.needed != "" {
				raised := 0
				for _, row := range doc.Changes {
					if row.RaisedBy == "vitest" {
						raised++
					}
				}
				if raised != 2 {
					t.Errorf("changes %+v, want the 2 others raised by vitest", doc.Changes)
				}
			}
		})
	}
}

// A needed package no registry answers for stops the update; an unrelated
// one only warns.
func TestCLIUpdateNeededPackageNotRead(t *testing.T) {
	root, path := vitestCLIRoot(t, `{"devDependencies":{"@vitest/ui":"^3.2.4","left-pad":"^3.2.4"}}`, "left-pad")
	code, _, stderr := runHermetic(t, "update", "@vitest/ui", "--all", "--project", root)
	if code != ExitSuccess || !strings.Contains(stderr, "could not read left-pad") {
		t.Fatalf("code %d: %s", code, stderr)
	}
	if got, _ := os.ReadFile(path); !strings.Contains(string(got), `"@vitest/ui":"^4.0.18"`) {
		t.Fatalf("package.json %s", got)
	}
}

func TestCLIIncludeNeededIsForAPackagesUpdateTarget(t *testing.T) {
	for _, args := range [][]string{
		{"update", "--all", "--include-needed"},
		{"update", "vitest", "--all", "--include-needed", "--version", "4.0.18"},
		{"update", "vitest", "--all", "--include-needed", "--latest-stable"},
	} {
		if code, _, stderr := runHermetic(t, args...); code != ExitUsage || !strings.Contains(stderr, "--include-needed") {
			t.Errorf("%v: code %d, %s", args, code, stderr)
		}
	}
}

// .NET projects ask the same: Design 2.0.0 needs Relational 2.0.0, which
// central transitive pinning keeps at 1.0.0.
func TestCLIUpdateNeededNuGet(t *testing.T) {
	const before, after = "Design 1.0.0, Relational 1.0.0", "Design 2.0.0, Relational 2.0.0"
	for _, tc := range []struct {
		name string
		args []string
		code ExitCode
		want string
	}{
		{"refused", nil, ExitRefused, before},
		{"flag", []string{"--include-needed"}, ExitSuccess, after},
		{"dry run", []string{"--dry-run"}, ExitSuccess, before},
		{"latest stable is written alone", []string{"--latest-stable"}, ExitSuccess, "Design 2.0.0, Relational 1.0.0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := linkedCLIRoot(t, centralPinFiles("true", false), centralPinFeed())
			code, stdout, stderr := runHermetic(t, append([]string{"update", "Design", "--all", "--project", root, "--format", "json"}, tc.args...)...)
			if code != tc.code {
				t.Fatalf("code %d: %s", code, stderr)
			}
			if got := centralVersionsIn(t, root); got != tc.want {
				t.Errorf("versions %s, want %s", got, tc.want)
			}
			var doc neededDoc
			if err := json.Unmarshal([]byte(stdout), &doc); err != nil {
				t.Fatal(err)
			}
			want := "Relational 1.0.0 > 2.0.0"
			if tc.name == "latest stable is written alone" {
				want = ""
			}
			if got := neededText(doc.AlsoUpdates); got != want {
				t.Errorf("alsoUpdates %q, want %q", got, want)
			}
			if tc.code == ExitSuccess && want != "" && len(doc.Changes) != 2 {
				t.Errorf("changes %+v", doc.Changes)
			}
		})
	}
}
