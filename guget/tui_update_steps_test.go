package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/cargo"
	ui "github.com/nulifyer/guget/internal/ui"
)

// cargoMoveApp is the action test app with the Cargo project of
// cargoMoveWorkspace selected, its serde row under the cursor, and a fake
// cargo running mode on PATH.
func cargoMoveApp(t *testing.T, mode string) (*App, string) {
	t.Helper()
	root, _ := cargoMoveWorkspace(t, mode)
	m, _, _ := newActionTestApp(t, "")
	a := cargo.New(cargo.Options{Home: t.TempDir(), Env: func(string) string { return "" }})
	projects, _ := a.Load(root, []string{filepath.Join(root, "Cargo.toml")})
	if len(projects) != 1 {
		t.Fatalf("projects %+v", projects)
	}
	p := &ecoProject{adapter: a, project: projects[0],
		assessments: []ecosystem.Assessment{{Versions: serdeMoveVersions(a.Versioning())}}}
	m.eco.projects = []*ecoProject{p}
	m.projectDir = root // the workspace is the crate
	m.refreshProjectItems()
	m.selectProjectByKey(ecoProjectKey(p))
	m.rebuildPackageRows()
	m.focus = focusPackages
	m.packages.cursor = rowNamed(t, m, "serde")
	return m, root
}

// startLockfileMove presses u, which leaves the move waiting and runs
// nothing, then r, which makes it with the restore; it returns a channel
// that receives the restore job's end. The job runs in the background, as
// the event loop runs it.
func startLockfileMove(t *testing.T, m *App) <-chan lockfilesRefreshedMsg {
	t.Helper()
	effect := afterSettle(m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u'})))
	if effect == nil {
		t.Fatalf("u did nothing: %q", m.ctx.StatusLine)
	}
	written, ok := effect().(writeResultMsg)
	if !ok || written.err != nil || written.written != 0 || len(written.moves) != 1 {
		t.Fatalf("write result = %+v", written)
	}
	m.HandleEvent(written)
	if m.refreshJob != nil {
		t.Fatal("u started a tool job")
	}
	job := m.HandleEvent(ui.KeyPress(ui.Key{Code: 'r'}))
	if m.refreshJob == nil {
		t.Fatalf("r started no restore; status %q", m.ctx.StatusLine)
	}
	done := make(chan lockfilesRefreshedMsg, 1)
	go func() {
		if msg, ok := firstEvent[lockfilesRefreshedMsg](t, job); ok {
			done <- msg
		}
	}()
	return done
}

func awaitLockfileMove(t *testing.T, done <-chan lockfilesRefreshedMsg) lockfilesRefreshedMsg {
	t.Helper()
	select {
	case msg := <-done:
		return msg
	case <-time.After(15 * time.Second):
		t.Fatal("the lockfile job did not end")
	}
	return lockfilesRefreshedMsg{}
}

// r with a lockfile move waiting runs through toolrun as a tool job: the
// footer names the command and offers esc and l, the keys still work
// while it runs, an edit of the project waits for it, esc stops it, and a
// stopped or failed restore leaves the move waiting.
func TestTUILockfileMoveRunsAsAToolJob(t *testing.T) {
	t.Run("stop", func(t *testing.T) {
		m, root := cargoMoveApp(t, "hang")
		clock := &fakeClock{}
		m.clock = clock.now
		done := startLockfileMove(t, m)
		if status := footerText(m); !strings.Contains(status, "cargo update -p serde@1.0.193 --precise 1.0.200") {
			t.Errorf("the footer does not say what runs: %q", status)
		}
		clock.advance(12 * time.Second)
		status := footerText(m)
		// The hint's words shorten with the width: "esc to stop · l for
		// logs" here, "esc stop · l logs" on a narrow screen.
		for _, want := range []string{"cargo update", "12s", "esc to stop", "l for logs"} {
			if !strings.Contains(status, want) {
				t.Errorf("footer %q lacks %q", status, want)
			}
		}
		// An edit of the project waits for its restore.
		afterSettle(m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u'})))
		if len(m.actionQueue) != 1 || m.ctx.Saving {
			t.Errorf("u did not wait for the restore: %q", m.ctx.StatusLine)
		}
		m.HandleEvent(ui.KeyPress(ui.Key{Code: ui.KeyEscape}))
		if !strings.Contains(footerText(m), "stopping…") {
			t.Errorf("the footer does not show the stop: %q", footerText(m))
		}
		m.HandleEvent(awaitLockfileMove(t, done))
		if m.refreshJob != nil || m.eco.refreshing != 0 {
			t.Error("the job did not end")
		}
		if !strings.HasPrefix(m.ctx.StatusLine, "■ Stopped") {
			t.Errorf("status %q", m.ctx.StatusLine)
		}
		if len(m.eco.moves) != 1 {
			t.Errorf("the stop dropped the move: %+v", m.eco.moves)
		}
		if data, _ := os.ReadFile(filepath.Join(root, "Cargo.toml")); string(data) != moveManifest {
			t.Errorf("Cargo.toml changed:\n%s", data)
		}
	})

	t.Run("failure", func(t *testing.T) {
		m, _ := cargoMoveApp(t, "fail")
		m.HandleEvent(awaitLockfileMove(t, startLockfileMove(t, m)))
		if !m.ctx.StatusIsErr || !strings.HasSuffix(m.ctx.StatusLine, "l for logs") {
			t.Errorf("status %q", m.ctx.StatusLine)
		}
		if len(m.eco.moves) != 1 {
			t.Errorf("the failure dropped the move: %+v", m.eco.moves)
		}
	})
}

// U moves every declaration of the package in the row's ecosystem, in each
// ecosystem alike, matching names as All Projects merges rows (Python's
// requests_oauthlib is requests-oauthlib); a package of the same name in
// another ecosystem is left alone. Each moves to the newest version, 2.0.0,
// past its range, keeping the range's style.
func TestUUpdatesEveryProjectOfTheRowsEcosystem(t *testing.T) {
	files := map[string]string{
		"rust-a/Cargo.toml":         "[package]\nname = \"rust-a\"\nversion = \"0.1.0\"\n\n[dependencies]\nshared = \"1.0.0\"\n",
		"rust-b/Cargo.toml":         "[package]\nname = \"rust-b\"\nversion = \"0.1.0\"\n\n[dependencies]\nshared = \"1.0.0\"\n",
		"web-a/package.json":        `{"name": "web-a", "dependencies": {"shared": "^1.0.0"}}` + "\n",
		"web-b/package.json":        `{"name": "web-b", "dependencies": {"shared": "^1.0.0"}}` + "\n",
		"py-a/requirements.txt":     "requests_oauthlib~=1.0\n",
		"py-b/requirements.txt":     "requests-oauthlib~=1.0\n",
		"py-c/requirements-dev.txt": "shared==1.0.0\n",
	}
	versions := map[string][]string{
		"shared":            {"2.0.0", "1.5.0", "1.0.0"},
		"requests_oauthlib": {"2.0.0", "1.5.0", "1.0.0"},
		"requests-oauthlib": {"2.0.0", "1.5.0", "1.0.0"},
	}
	cases := []struct {
		project string // the project U is pressed in
		pkg     string
		moved   map[string]string // file: what it reads after U
	}{
		{"rust-a/Cargo.toml", "shared", map[string]string{
			"rust-a/Cargo.toml": `shared = "2.0.0"`, "rust-b/Cargo.toml": `shared = "2.0.0"`,
		}},
		{"web-b/package.json", "shared", map[string]string{
			"web-a/package.json": `"shared": "^2.0.0"`, "web-b/package.json": `"shared": "^2.0.0"`,
		}},
		{"py-b/requirements.txt", "requests-oauthlib", map[string]string{
			// ~=1.0 is a hold: U moves inside it, as u does, keeping its form.
			"py-a/requirements.txt": "requests_oauthlib~=1.5\n", "py-b/requirements.txt": "requests-oauthlib~=1.5\n",
		}},
	}
	for _, tc := range cases {
		t.Run(tc.project, func(t *testing.T) {
			m, root := newEcoFilesApp(t, files, versions)
			p := ecoProjectAt(t, m, root, tc.project)
			if !pressUpdate(t, m, ecoProjectKey(p), tc.pkg, 'U') {
				t.Fatalf("U wrote nothing: %q", m.ctx.StatusLine)
			}
			if !strings.Contains(m.ctx.StatusLine, "(2 files)") {
				t.Errorf("status = %q", m.ctx.StatusLine)
			}
			for name, content := range files {
				got := readFile(t, filepath.Join(root, filepath.FromSlash(name)))
				if want, moves := tc.moved[name]; moves {
					if !strings.Contains(got, want) {
						t.Errorf("%s:\n%s\nwant %s", name, got, want)
					}
				} else if got != content {
					t.Errorf("U in %s changed %s:\n%s", tc.project, name, got)
				}
			}
		})
	}
}

// A version picked for a package that is refused leaves the package's
// earlier move waiting: r still makes it.
func TestARefusedUpdateKeepsTheWaitingMove(t *testing.T) {
	m, root := cargoMoveApp(t, "record")
	write := func(effect ui.Effect) writeResultMsg {
		t.Helper()
		if effect == nil {
			t.Fatalf("no write: %q", m.ctx.StatusLine)
		}
		written, ok := effect().(writeResultMsg)
		if !ok {
			t.Fatal("no write result")
		}
		m.HandleEvent(written)
		return written
	}
	write(afterSettle(m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u'}))))
	if len(m.eco.moves) != 1 {
		t.Fatalf("moves = %+v", m.eco.moves)
	}
	// Another program took serde out of Cargo.toml, and no reload has read
	// it yet.
	manifest := filepath.Join(root, "Cargo.toml")
	if err := os.WriteFile(manifest, []byte(strings.Split(moveManifest, "serde")[0]), 0o600); err != nil {
		t.Fatal(err)
	}
	row := m.packages.rows[rowNamed(t, m, "serde")]
	if written := write(afterSettle(m, m.applyEcoVersion(row, "2.0.0", scopeSelected))); written.refused == "" {
		t.Fatalf("not refused: %+v", written)
	}
	if err := os.WriteFile(manifest, []byte(moveManifest), 0o600); err != nil {
		t.Fatal(err)
	}
	if len(m.eco.moves) != 1 || m.eco.moves[0].version != "1.0.200" {
		t.Errorf("status %q; the refused update dropped the move: %+v", m.ctx.StatusLine, m.eco.moves)
	}
	// An edit that is written takes the package past the move.
	if written := write(afterSettle(m, m.applyEcoVersion(row, "2.0.0", scopeSelected))); written.written != 1 {
		t.Fatalf("not written: %+v", written)
	}
	if len(m.eco.moves) != 0 {
		t.Errorf("the edit left the move waiting: %+v", m.eco.moves)
	}
}

// Ctrl+U on a package it cannot update leaves the package's earlier move
// waiting: r still makes it.
func TestARefusedCtrlUKeepsTheWaitingMove(t *testing.T) {
	m, root := cargoMoveApp(t, "record")
	written, ok := afterSettle(m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u'})))().(writeResultMsg)
	if !ok {
		t.Fatal("no write result")
	}
	m.HandleEvent(written)
	if len(m.eco.moves) != 1 {
		t.Fatalf("moves = %+v", m.eco.moves)
	}
	// The target is an edit of Cargo.toml now, which another program took
	// serde out of; no reload has read it yet.
	target := &m.eco.projects[0].assessments[0]
	target.Versions = slices.Clone(target.Versions) // settleRows may be reading them
	target.Versions[0].Compat = ecosystem.Compatible
	m.rebuildPackageRows()
	manifest := filepath.Join(root, "Cargo.toml")
	mustWriteFile(t, manifest, strings.Split(moveManifest, "serde")[0])
	afterSettle(m, m.HandleEvent(ctrl('u')))
	if !m.confirmShown.active {
		t.Fatalf("no question: %q", m.ctx.StatusLine)
	}
	shown, ok := m.HandleEvent(ui.KeyPress(ui.Key{Code: 'y'}))().(shownWrittenMsg)
	if !ok || len(shown.refused) != 1 {
		t.Fatalf("not refused: %+v", shown)
	}
	m.HandleEvent(shown)
	mustWriteFile(t, manifest, moveManifest)
	if len(m.eco.moves) != 1 || m.eco.moves[0].version != "1.0.200" {
		t.Fatalf("status %q; the refused update dropped the move: %+v", m.ctx.StatusLine, m.eco.moves)
	}
	job := m.HandleEvent(ui.KeyPress(ui.Key{Code: 'r'}))
	if m.refreshJob == nil {
		t.Fatalf("r started no restore; status %q", m.ctx.StatusLine)
	}
	if _, ok := firstEvent[lockfilesRefreshedMsg](t, job); !ok {
		t.Fatal("no end of the restore")
	}
	if ran := strings.Join(recordedCalls(t, os.Getenv("GUGET_FAKE_TOOL_LOG")), "\n"); !strings.Contains(ran, "1.0.200") {
		t.Errorf("r ran %q, not the move", ran)
	}
}
