//go:build integration

package pypi

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// TestRestoreWithMovesMatchesUV checks the restore guget runs when a move
// inside a declared requirement waits (r, R, or --restore after an
// update): guget's one uv sync, which takes the move, leaves the files and
// the environment uv alone leaves when the user makes the move with uv
// lock --upgrade-package and then syncs. A manifest edit waits too.
func TestRestoreWithMovesMatchesUV(t *testing.T) {
	uv := tool(t, "uv")
	srv := httptest.NewServer(oracleIndex(t))
	defer srv.Close()
	home := t.TempDir()
	env := toolEnv(t, home, srv.URL+"/simple/")
	dir := filepath.Join(home, "start", "demo")
	// rich is locked at 13.0.0 under >=13, whose newest is 13.7.1.
	writeFile(t, filepath.Join(dir, "pyproject.toml"), uvHead+"dependencies = [\"rich==13.0.0\"]\n\n[tool.uv]\npackage = false\n")
	run(t, env, dir, uv, "lock")
	writeFile(t, filepath.Join(dir, "pyproject.toml"), uvHead+"dependencies = [\"rich>=13\"]\n\n[tool.uv]\npackage = false\n")
	run(t, env, dir, uv, "lock")
	if lock := readFile(t, filepath.Join(dir, "uv.lock")); !strings.Contains(lock, "name = \"rich\"\nversion = \"13.0.0\"") {
		t.Fatalf("rich is not locked at 13.0.0:\n%s", lock)
	}
	// A manifest edit waits too: idna is added.
	writeFile(t, filepath.Join(dir, "pyproject.toml"), uvHead+"dependencies = [\"rich>=13\", \"idna>=3\"]\n\n[tool.uv]\npackage = false\n")
	toolDir, gugetDir := filepath.Join(home, "tool", "demo"), filepath.Join(home, "guget", "demo")
	for _, to := range []string{toolDir, gugetDir} {
		for _, name := range []string{"pyproject.toml", "uv.lock"} {
			writeFile(t, filepath.Join(to, name), readFile(t, filepath.Join(dir, name)))
		}
	}

	// uv alone: the move, then the sync.
	run(t, env, toolDir, uv, "lock", "--upgrade-package", "rich==13.7.1")
	run(t, env, toolDir, uv, "sync")

	// guget: u plans the move, and the restore makes it in one uv sync.
	a := oracleAdapter(srv, home, nil)
	project := loadOne(t, a, filepath.Join(gugetDir, "pyproject.toml"))
	index := slices.IndexFunc(project.Dependencies, func(d ecosystem.Dependency) bool { return d.Name == "rich" })
	up, err := a.UpdateVersion(context.Background(), nil, project, index, "13.7.1")
	if err != nil || len(up.Changes) > 0 || len(up.Commands) != 1 {
		t.Fatalf("update = %+v, %v; want a lockfile move", up, err)
	}
	steps := a.Restore(ecosystem.RestoreRequest{Projects: []ecosystem.Project{project}, Requested: []int{0}, Install: true})
	if len(steps) != 1 {
		t.Fatalf("steps = %+v", steps)
	}
	step := ecosystem.WithMoves(a, steps[0], [][]ecosystem.Command{up.Commands})
	if len(step.Commands) != 1 || strings.Join(step.Commands[0].Argv, " ") != "uv sync --upgrade-package rich==13.7.1" {
		t.Fatalf("the restore runs %+v, want one uv sync", step.Commands)
	}
	for _, c := range step.Commands {
		run(t, append(slices.Clone(env), c.Env...), c.Dir, append([]string{uv}, c.Argv[1:]...)...)
	}

	for _, name := range []string{"pyproject.toml", "uv.lock"} {
		if got, want := readFile(t, filepath.Join(gugetDir, name)), readFile(t, filepath.Join(toolDir, name)); got != want {
			t.Errorf("%s differs\nguget:\n%s\nuv:\n%s", name, got, want)
		}
	}
	if got, want := installed(t, gugetDir), installed(t, toolDir); !slices.Equal(got, want) || !slices.Contains(got, "rich-13.7.1.dist-info") {
		t.Errorf("guget's environment has %q, uv's %q", got, want)
	}
	run(t, env, gugetDir, uv, "lock", "--locked")
}

// TestRefusedMoveFallsBackInUV checks what uv does with a move another
// requirement rules out: it refuses the exact version and writes nothing,
// and takes the fallback, which locks the run's manifest edit.
func TestRefusedMoveFallsBackInUV(t *testing.T) {
	uv := tool(t, "uv")
	srv := httptest.NewServer(oracleIndex(t))
	defer srv.Close()
	home := t.TempDir()
	env := toolEnv(t, home, srv.URL+"/simple/")
	dir := filepath.Join(home, "demo")
	tail := "\n[tool.uv]\npackage = false\nconstraint-dependencies = [\"rich<13.1\"]\n"
	writeFile(t, filepath.Join(dir, "pyproject.toml"), uvHead+"dependencies = [\"rich>=13\"]\n"+tail)
	run(t, env, dir, uv, "lock")
	writeFile(t, filepath.Join(dir, "pyproject.toml"), uvHead+"dependencies = [\"rich>=13\", \"idna>=3\"]\n"+tail)
	before := readFile(t, filepath.Join(dir, "uv.lock"))

	a := oracleAdapter(srv, home, nil)
	project := loadOne(t, a, filepath.Join(dir, "pyproject.toml"))
	index := slices.IndexFunc(project.Dependencies, func(d ecosystem.Dependency) bool { return d.Name == "rich" })
	up, err := a.UpdateVersion(context.Background(), nil, project, index, "13.7.1")
	if err != nil || len(up.Commands) != 1 {
		t.Fatalf("update = %+v, %v; want a lockfile move", up, err)
	}
	steps := a.Restore(ecosystem.RestoreRequest{Projects: []ecosystem.Project{project}, Requested: []int{0}, Install: true})
	step := ecosystem.WithMoves(a, steps[0], [][]ecosystem.Command{up.Commands})
	if len(step.Commands) != 1 || len(step.Fallbacks[0]) != 1 {
		t.Fatalf("step = %+v", step)
	}
	if out, err := runErr(env, dir, append([]string{uv}, step.Commands[0].Argv[1:]...)...); err == nil {
		t.Fatalf("uv took a version the constraint rules out:\n%s", out)
	}
	if readFile(t, filepath.Join(dir, "uv.lock")) != before {
		t.Error("the refused sync wrote uv.lock")
	}
	run(t, env, dir, append([]string{uv}, step.Fallbacks[0][0].Argv[1:]...)...)
	lock := readFile(t, filepath.Join(dir, "uv.lock"))
	if !strings.Contains(lock, "name = \"rich\"\nversion = \"13.0.0\"") || !strings.Contains(lock, "name = \"idna\"") {
		t.Errorf("uv.lock:\n%s", lock)
	}
}

// installed lists the .dist-info folders of dir's .venv.
func installed(t *testing.T, dir string) []string {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(dir, ".venv", "lib", "python*", "site-packages", "*.dist-info"))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, m := range matches {
		if info, err := os.Stat(m); err == nil && info.IsDir() {
			names = append(names, filepath.Base(m))
		}
	}
	slices.Sort(names)
	return names
}

// TestPoetryRestoreAfterAnEditInstalls checks the restore guget plans for
// a Poetry project whose manifest an edit changed: poetry install alone
// refuses the old poetry.lock ("pyproject.toml changed significantly"), so
// guget's restore runs poetry lock first, and the install then succeeds.
func TestPoetryRestoreAfterAnEditInstalls(t *testing.T) {
	poetry := tool(t, "poetry")
	srv := httptest.NewServer(oracleIndex(t))
	defer srv.Close()
	home := t.TempDir()
	env := toolEnv(t, home, srv.URL+"/simple/")
	head := "[project]\nname = \"demo\"\nversion = \"0.1.0\"\nrequires-python = \">=3.9\"\n"
	tail := "\n[tool.poetry]\npackage-mode = false\n" + poetrySource(srv.URL+"/simple/")
	dir := filepath.Join(home, "demo")
	writeFile(t, filepath.Join(dir, "pyproject.toml"), head+"dependencies = [\"rich (>=13.0,<14.0)\"]\n"+tail)
	run(t, env, dir, poetry, "lock")
	// The edit: idna is added.
	writeFile(t, filepath.Join(dir, "pyproject.toml"), head+"dependencies = [\"rich (>=13.0,<14.0)\", \"idna\"]\n"+tail)
	if out, err := runErr(env, dir, poetry, "install"); err == nil {
		t.Fatalf("poetry install accepted a lockfile behind the manifest; the lock first is not needed:\n%s", out)
	}

	a := oracleAdapter(srv, home, nil)
	project := loadOne(t, a, filepath.Join(dir, "pyproject.toml"))
	steps := a.Restore(ecosystem.RestoreRequest{Projects: []ecosystem.Project{project}, Requested: []int{0}, Install: true})
	if len(steps) != 1 || len(steps[0].Commands) != 2 || strings.Join(steps[0].Commands[0].Argv, " ") != "poetry lock" {
		t.Fatalf("steps = %+v", steps)
	}
	for _, c := range steps[0].Commands {
		run(t, append(slices.Clone(env), c.Env...), c.Dir, append([]string{poetry}, c.Argv[1:]...)...)
	}
	if lock := readFile(t, filepath.Join(dir, "poetry.lock")); !strings.Contains(lock, "name = \"idna\"") {
		t.Errorf("poetry.lock lacks idna:\n%s", lock)
	}
	run(t, env, dir, poetry, "check", "--lock")
}
