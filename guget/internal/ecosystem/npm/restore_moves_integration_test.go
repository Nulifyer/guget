//go:build integration

package npm

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// TestRestoreWithMovesMatchesNpm checks the restore guget runs when a move
// inside a declared range waits (r, R, or --restore after an update):
// guget's one folded command leaves the files npm alone leaves when the
// user installs after the manifest edit and then runs npm update for the
// package. The project has a manifest edit waiting too, so the restore
// brings both along.
func TestRestoreWithMovesMatchesNpm(t *testing.T) {
	reg := startOracleRegistry(t)
	e := newToolEnv(t, "npm", reg)
	// left-pad is locked at 1.0.0 under ^1.0.0, whose newest is 1.3.0.
	dir := e.newProject(map[string]string{"package.json": `{"name": "app", "version": "1.0.0", "dependencies": {"left-pad": "1.0.0"}}` + "\n"}, nil)
	writeFiles(t, dir, map[string]string{"package.json": `{"name": "app", "version": "1.0.0", "dependencies": {"left-pad": "^1.0.0"}}` + "\n"})
	e.install(dir)
	if v := lockedVersion(t, dir, "left-pad"); v != "1.0.0" {
		t.Fatalf("left-pad locked at %s, want 1.0.0", v)
	}
	// A manifest edit waits too: zeta is added.
	writeFiles(t, dir, map[string]string{"package.json": `{"name": "app", "version": "1.0.0", "dependencies": {"left-pad": "^1.0.0", "zeta": "^1.0.0"}}` + "\n"})
	toolDir, gugetDir := copyProject(t, dir), copyProject(t, dir)

	// The tool alone: install after the edit, then npm update.
	e.must(toolDir, "npm", "install", "--no-audit", "--no-fund")
	e.must(toolDir, "npm", "update", "left-pad", "--no-audit", "--no-fund")

	// guget: u plans the move, and the restore makes it.
	a := oracleAdapter(t)
	project := loadProject(t, a, gugetDir, "")
	index := slices.IndexFunc(project.Dependencies, func(d ecosystem.Dependency) bool { return d.Name == "left-pad" })
	a.picks.Set(project, project.Dependencies[index], "1.3.0")
	up, err := a.UpdateVersion(context.Background(), nil, project, index, "1.3.0")
	if err != nil || len(up.Changes) > 0 || len(up.Commands) != 1 {
		t.Fatalf("update = %+v, %v; want a lockfile move", up, err)
	}
	steps := a.Restore(ecosystem.RestoreRequest{Projects: []ecosystem.Project{project}, Requested: []int{0}, Install: true})
	if len(steps) != 1 {
		t.Fatalf("steps = %+v", steps)
	}
	step := ecosystem.WithMoves(a, steps[0], [][]ecosystem.Command{up.Commands})
	if len(step.Commands) != 1 {
		t.Fatalf("the restore runs %d commands, want one: %+v", len(step.Commands), step.Commands)
	}
	for _, c := range step.Commands {
		e.must(c.Dir, c.Argv...)
	}

	sameFiles(t, toolDir, gugetDir, []string{"package.json", "package-lock.json"})
	for _, name := range []string{"left-pad", "zeta"} {
		if got, want := installedVersion(t, gugetDir, name), installedVersion(t, toolDir, name); got != want || got == "" {
			t.Errorf("node_modules/%s is %q, npm alone installs %q", name, got, want)
		}
	}
	if v := lockedVersion(t, gugetDir, "left-pad"); v != "1.3.0" {
		t.Errorf("left-pad locked at %s, want 1.3.0", v)
	}
	e.frozen(gugetDir)
}

// lockedVersion is name's version in dir's package-lock.json.
func lockedVersion(t *testing.T, dir, name string) string {
	t.Helper()
	var lock struct {
		Packages map[string]struct {
			Version string `json:"version"`
		} `json:"packages"`
	}
	data, err := os.ReadFile(filepath.Join(dir, "package-lock.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &lock); err != nil {
		t.Fatal(err)
	}
	return lock.Packages["node_modules/"+name].Version
}

// installedVersion is the version of name installed in dir's
// node_modules, or "".
func installedVersion(t *testing.T, dir, name string) string {
	t.Helper()
	var manifest struct {
		Version string `json:"version"`
	}
	data, err := os.ReadFile(filepath.Join(dir, "node_modules", name, "package.json"))
	if err != nil {
		return ""
	}
	if err := json.Unmarshal(data, &manifest); err != nil {
		t.Fatal(err)
	}
	return manifest.Version
}
