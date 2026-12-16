package ecosystem_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/cargo"
	"github.com/nulifyer/guget/internal/ecosystem/npm"
	"github.com/nulifyer/guget/internal/ecosystem/pypi"
)

func move(dir string, argv ...string) []ecosystem.Command {
	return []ecosystem.Command{{Dir: dir, Argv: argv}}
}

// runsText is each run as "dir: argv [moves]".
func runsText(runs []ecosystem.MoveRun) []string {
	var out []string
	for _, run := range runs {
		var parts []string
		for _, c := range run.Commands {
			parts = append(parts, c.Dir+": "+strings.Join(c.Argv, " "))
		}
		out = append(out, fmt.Sprintf("%s %v", strings.Join(parts, " && "), run.Moves))
	}
	return out
}

func sameRuns(t *testing.T, got []ecosystem.MoveRun, want ...string) {
	t.Helper()
	text := runsText(got)
	if strings.Join(text, "\n") != strings.Join(want, "\n") {
		t.Fatalf("runs:\n%s\nwant:\n%s", strings.Join(text, "\n"), strings.Join(want, "\n"))
	}
}

// npm update names every package of one lockfile in one run; another
// lockfile's moves are a run of their own.
func TestNpmBatchesMovesPerLockfile(t *testing.T) {
	a := npm.New(npm.Options{})
	tail := []string{"--package-lock-only", "--ignore-scripts", "--no-save"}
	up := func(dir, name string) []ecosystem.Command {
		return move(dir, append([]string{"npm", "update", name}, tail...)...)
	}
	sameRuns(t, ecosystem.BatchMoves(a, [][]ecosystem.Command{up("/web", "left-pad"), up("/api", "axios"), up("/web", "react"), up("/web", "left-pad")}),
		"/web: npm update left-pad react --package-lock-only --ignore-scripts --no-save [0 2 3]",
		"/api: npm update axios --package-lock-only --ignore-scripts --no-save [1]",
	)
}

// uv takes each package as its own --upgrade-package; Poetry and PDM take
// several names.
func TestPythonBatchesMovesPerLockfile(t *testing.T) {
	a := pypi.New(pypi.Options{})
	sameRuns(t, ecosystem.BatchMoves(a, [][]ecosystem.Command{
		move("/uv", "uv", "lock", "--upgrade-package", "requests==2.32.0"),
		move("/poetry", "poetry", "update", "httpx", "--lock"),
		move("/uv", "uv", "lock", "--upgrade-package", "rich==13.0.0"),
		move("/poetry", "poetry", "update", "anyio", "--lock"),
		move("/pdm", "pdm", "update", "click", "--no-sync"),
	}),
		"/uv: uv lock --upgrade-package requests==2.32.0 --upgrade-package rich==13.0.0 [0 2]",
		"/poetry: poetry update httpx anyio --lock [1 3]",
		"/pdm: pdm update click --no-sync [4]",
	)
}

// cargo update --precise moves one crate per run: each move runs on its
// own, and a repeated move once.
func TestCargoMovesRunOneByOne(t *testing.T) {
	a := cargo.New(cargo.Options{})
	if _, ok := any(a).(ecosystem.MoveBatcher); ok {
		t.Fatal("cargo update --precise takes one package; Cargo must not batch")
	}
	serde := move("/rs", "cargo", "update", "-p", "serde@1.0.0", "--precise", "1.0.200")
	sameRuns(t, ecosystem.BatchMoves(a, [][]ecosystem.Command{serde, move("/rs", "cargo", "update", "-p", "regex@1.0.0", "--precise", "1.5.0"), serde}),
		"/rs: cargo update -p serde@1.0.0 --precise 1.0.200 [0 2]",
		"/rs: cargo update -p regex@1.0.0 --precise 1.5.0 [1]",
	)
}

// stepText is step's commands as "dir: argv && ...".
func stepText(step ecosystem.RestoreStep) string {
	var parts []string
	for _, c := range step.Commands {
		parts = append(parts, c.Dir+": "+strings.Join(c.Argv, " "))
	}
	return strings.Join(parts, " && ")
}

// A restore with moves waiting makes them: npm folds its batched npm update
// into the install, which it replaces; uv takes the moves on its uv sync;
// Cargo runs each move before the restore. With no moves the step is as it
// was.
func TestWithMovesMakesTheMovesInTheRestore(t *testing.T) {
	npmInstall := ecosystem.RestoreStep{Installs: true, Commands: move("/web", "npm", "install", "--no-audit", "--no-fund")}
	npmUp := func(name string) []ecosystem.Command {
		return move("/web", "npm", "update", name, "--package-lock-only", "--ignore-scripts", "--no-save", "--no-audit", "--no-fund")
	}
	uvSync := ecosystem.RestoreStep{Installs: true, Commands: move("/py", "uv", "sync")}
	cargoRestore := ecosystem.RestoreStep{Installs: true, Commands: append(move("/rs", "cargo", "update", "--workspace"), move("/rs", "cargo", "fetch")...)}
	poetryRestore := ecosystem.RestoreStep{Installs: true, Commands: append(move("/po", "poetry", "lock"), move("/po", "poetry", "install")...)}
	for _, c := range []struct {
		name    string
		adapter ecosystem.Adapter
		step    ecosystem.RestoreStep
		moves   [][]ecosystem.Command
		want    string
	}{
		{"npm", npm.New(npm.Options{}), npmInstall, [][]ecosystem.Command{npmUp("left-pad"), npmUp("react")},
			"/web: npm update left-pad react --no-save --no-audit --no-fund"},
		{"npm, no moves", npm.New(npm.Options{}), npmInstall, nil, "/web: npm install --no-audit --no-fund"},
		// The lockfile-only update is not an install: the moves go first.
		{"npm lockfile only", npm.New(npm.Options{}), ecosystem.RestoreStep{Commands: move("/web", "npm", "install", "--package-lock-only")}, [][]ecosystem.Command{npmUp("left-pad")},
			"/web: npm update left-pad --package-lock-only --ignore-scripts --no-save --no-audit --no-fund && /web: npm install --package-lock-only"},
		// Another folder's npm install does not take the move.
		{"npm elsewhere", npm.New(npm.Options{}), ecosystem.RestoreStep{Installs: true, Commands: move("/api", "npm", "install", "--no-audit", "--no-fund")}, [][]ecosystem.Command{npmUp("left-pad")},
			"/web: npm update left-pad --package-lock-only --ignore-scripts --no-save --no-audit --no-fund && /api: npm install --no-audit --no-fund"},
		{"uv", pypi.New(pypi.Options{}), uvSync, [][]ecosystem.Command{move("/py", "uv", "lock", "--upgrade-package", "rich==13.7.1"), move("/py", "uv", "lock", "--upgrade-package", "idna==3.7")},
			"/py: uv sync --upgrade-package rich==13.7.1 --upgrade-package idna==3.7"},
		{"poetry", pypi.New(pypi.Options{}), poetryRestore, [][]ecosystem.Command{move("/po", "poetry", "update", "httpx", "--lock")},
			"/po: poetry update httpx --lock && /po: poetry lock && /po: poetry install"},
		{"cargo", cargo.New(cargo.Options{}), cargoRestore, [][]ecosystem.Command{move("/rs", "cargo", "update", "-p", "serde@1.0.0", "--precise", "1.0.200")},
			"/rs: cargo update -p serde@1.0.0 --precise 1.0.200 && /rs: cargo update --workspace && /rs: cargo fetch"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := stepText(ecosystem.WithMoves(c.adapter, c.step, c.moves)); got != c.want {
				t.Errorf("restore runs %q, want %q", got, c.want)
			}
		})
	}
}

// Each command that makes a move the tool can refuse says what runs in its
// place, and no other command does.
func TestRestoreFallbacks(t *testing.T) {
	move := func(dir string, argv ...string) []ecosystem.Command {
		return []ecosystem.Command{{Dir: dir, Argv: argv}}
	}
	uvMoves := [][]ecosystem.Command{move("/py", "uv", "lock", "--upgrade-package", "rich==13.7.1"), move("/py", "uv", "lock", "--upgrade-package", "idna==3.7")}
	cargoMoves := [][]ecosystem.Command{move("/rs", "cargo", "update", "-p", "a@1.0.0", "--precise", "1.1.0"), move("/rs", "cargo", "update", "-p", "b@1.0.0", "--precise", "1.2.0")}
	for _, c := range []struct {
		name    string
		adapter ecosystem.Adapter
		step    ecosystem.RestoreStep
		moves   [][]ecosystem.Command
		want    map[int]string
	}{
		{"uv sync", pypi.New(pypi.Options{}), ecosystem.RestoreStep{Installs: true, Commands: move("/py", "uv", "sync")}, uvMoves,
			map[int]string{0: "/py: uv sync --upgrade-package rich<=13.7.1 --upgrade-package idna<=3.7"}},
		{"uv lock", pypi.New(pypi.Options{}), ecosystem.RestoreStep{Commands: move("/py", "uv", "lock")}, uvMoves,
			map[int]string{0: "/py: uv lock --upgrade-package rich<=13.7.1 --upgrade-package idna<=3.7"}},
		{"cargo", cargo.New(cargo.Options{}), ecosystem.RestoreStep{Installs: true, Commands: move("/rs", "cargo", "fetch")}, cargoMoves,
			map[int]string{0: "", 1: ""}},
		{"poetry", pypi.New(pypi.Options{}), ecosystem.RestoreStep{Installs: true, Commands: move("/po", "poetry", "install")}, [][]ecosystem.Command{move("/po", "poetry", "update", "httpx", "--lock")}, nil},
		{"no moves", pypi.New(pypi.Options{}), ecosystem.RestoreStep{Installs: true, Commands: move("/py", "uv", "sync")}, nil, nil},
	} {
		got := ecosystem.WithMoves(c.adapter, c.step, c.moves).Fallbacks
		if len(got) != len(c.want) {
			t.Errorf("%s: fallbacks %+v, want %v", c.name, got, c.want)
			continue
		}
		for i, want := range c.want {
			instead, ok := got[i]
			if text := stepText(ecosystem.RestoreStep{Commands: instead}); !ok || text != want {
				t.Errorf("%s: command %d falls back to %q (%v), want %q", c.name, i, text, ok, want)
			}
		}
	}
}
