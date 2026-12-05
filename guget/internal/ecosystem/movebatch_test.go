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
