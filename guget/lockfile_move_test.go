package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/cargo"
	"github.com/nulifyer/guget/internal/ecosystem/nuget"
	ui "github.com/nulifyer/guget/internal/ui"
	text "github.com/nulifyer/guget/internal/ui/text"
)

// An update inside the declared requirement is the package manager's own
// lockfile move (cargo update --precise here): the CLI and the TUI run it
// through toolrun and leave the manifest alone. These tests put a fake
// cargo on PATH that records how it was run.

const moveManifest = "[package]\nname = \"app\"\nversion = \"0.1.0\"\nedition = \"2021\"\n\n[dependencies]\nserde = \"1.0.190\"\n"

const moveLock = `version = 3

[[package]]
name = "app"
version = "0.1.0"
dependencies = [
 "serde",
]

[[package]]
name = "serde"
version = "1.0.193"
source = "registry+https://github.com/rust-lang/crates.io-index"
`

// cargoMoveWorkspace writes a Cargo project whose lockfile resolves serde
// at 1.0.193, puts a recording cargo on PATH, and returns the project's
// directory and the recording.
func cargoMoveWorkspace(t *testing.T, mode string) (string, string) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("CARGO_HOME", t.TempDir())
	root := t.TempDir()
	mustWriteFile(t, filepath.Join(root, "Cargo.toml"), moveManifest)
	mustWriteFile(t, filepath.Join(root, "Cargo.lock"), moveLock)
	calls := filepath.Join(t.TempDir(), "calls")
	installFakeTool(t, "cargo", mode)
	t.Setenv("GUGET_FAKE_TOOL_LOG", calls)
	return root, calls
}

// serdeMoveVersions are serde's versions for the move tests: 2.0.0 needs a
// newer Rust than the project's, so u's target is 1.0.200, inside the
// requirement, which Cargo moves in Cargo.lock alone.
func serdeMoveVersions(v ecosystem.Versioning) []ecosystem.PublishedVersion {
	versions := published(v, "2.0.0", "1.0.200", "1.0.193", "1.0.190")
	versions[0].Compat, versions[0].Reason = ecosystem.Incompatible, "serde 2.0.0 needs Rust 1.85"
	return versions
}

func recordedCalls(t *testing.T, calls string) []string {
	t.Helper()
	data, err := os.ReadFile(calls)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(data)), "\n")
}

func TestCLIUpdateMovesTheLockfileInRange(t *testing.T) {
	resetEcosystemsAfter(t)
	root, calls := cargoMoveWorkspace(t, "record")
	manifest, lockfile := filepath.Join(root, "Cargo.toml"), filepath.Join(root, "Cargo.lock")
	args := []string{"update", "serde", "--project", root, "--file", "Cargo.toml", "--format", "json"}

	// The dry run lists the move and runs nothing.
	code, stdout, stderr := runHermetic(t, append(args, "--version", "1.0.200", "--dry-run")...)
	if code != ExitSuccess {
		t.Fatalf("dry run: code %d: %s", code, stderr)
	}
	var plan planDocument
	if err := json.Unmarshal([]byte(stdout), &plan); err != nil {
		t.Fatal(err)
	}
	want := nuget.PlanRow{Operation: "update lockfile", Package: "serde", Version: "1.0.200", Path: lockfile}
	if len(plan.Changes) != 1 || plan.Changes[0] != want {
		t.Fatalf("dry-run changes = %+v, want %+v", plan.Changes, want)
	}
	if got := recordedCalls(t, calls); got != nil {
		t.Fatalf("the dry run ran %q", got)
	}

	// The update runs cargo's move in the lockfile's directory.
	code, stdout, stderr = runHermetic(t, append(args, "--version", "1.0.200")...)
	if code != ExitSuccess {
		t.Fatalf("update: code %d: %s", code, stderr)
	}
	plan = planDocument{}
	if err := json.Unmarshal([]byte(stdout), &plan); err != nil {
		t.Fatal(err)
	}
	if plan.Status != "changed" || len(plan.Changed) != 1 || plan.Changed[0] != lockfile {
		t.Errorf("status %q, changed %q; want the lockfile", plan.Status, plan.Changed)
	}
	if got, want := recordedCalls(t, calls), []string{root + "\tcargo update -p serde@1.0.193 --precise 1.0.200"}; strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("cargo ran %q, want %q", got, want)
	}
	if data, _ := os.ReadFile(manifest); string(data) != moveManifest {
		t.Errorf("Cargo.toml changed:\n%s", data)
	}
	if strings.Contains(stderr, "--restore") {
		t.Errorf("a lockfile move needs no lockfile hint: %s", stderr)
	}

	// Past the requirement the manifest moves, and Cargo.lock follows the
	// edit with cargo's lockfile-only update.
	code, _, stderr = runHermetic(t, append(args, "--version", "2.0.0")...)
	if code != ExitSuccess {
		t.Fatalf("update past the requirement: code %d: %s", code, stderr)
	}
	if data, _ := os.ReadFile(manifest); !strings.Contains(string(data), `serde = "2.0.0"`) {
		t.Errorf("Cargo.toml:\n%s", data)
	}
	if got := recordedCalls(t, calls); len(got) != 2 || got[1] != root+"\tcargo update --workspace" {
		t.Errorf("cargo ran %q; want the move, then cargo update --workspace", got)
	}
}

func TestCLIUpdateLockfileMoveFailureExitsAsALockfileFailure(t *testing.T) {
	resetEcosystemsAfter(t)
	root, _ := cargoMoveWorkspace(t, "fail")
	code, stdout, stderr := runHermetic(t, "update", "serde", "--project", root, "--file", "Cargo.toml", "--version", "1.0.200", "--format", "json")
	if code != ExitRestore {
		t.Fatalf("code %d, want %d: %s", code, ExitRestore, stderr)
	}
	var plan planDocument
	if err := json.Unmarshal([]byte(stdout), &plan); err != nil {
		t.Fatal(err)
	}
	if plan.Status != "failed" || len(plan.Changed) != 0 || plan.Error == nil {
		t.Errorf("status %q, changed %q, error %v", plan.Status, plan.Changed, plan.Error)
	}
}

// u inside the requirement runs the move as a lockfile job: the footer
// shows the command, and the status names the package and lockfile.
func TestTUIUpdateMovesTheLockfileInRange(t *testing.T) {
	root, calls := cargoMoveWorkspace(t, "record")
	m, _, _ := newActionTestApp(t, "")
	a := cargo.New(cargo.Options{Home: t.TempDir(), Env: func(string) string { return "" }})
	projects, warnings := a.Load(root, []string{filepath.Join(root, "Cargo.toml")})
	if len(projects) != 1 {
		t.Fatalf("projects %+v, warnings %v", projects, warnings)
	}
	p := &ecoProject{adapter: a, project: projects[0],
		assessments: []ecosystem.Assessment{{Versions: serdeMoveVersions(a.Versioning())}}}
	m.eco.projects = []*ecoProject{p}
	m.refreshProjectItems()
	m.selectProjectByKey(ecoProjectKey(p))
	m.rebuildPackageRows()
	m.focus = focusPackages

	effect := m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u'}))
	if effect == nil {
		t.Fatalf("u did nothing: %q", m.ctx.StatusLine)
	}
	written, ok := effect().(writeResultMsg)
	if !ok || written.err != nil || written.written != 0 || len(written.moves) != 1 {
		t.Fatalf("write result = %+v", written)
	}
	refreshed, ok := firstEvent[lockfilesRefreshedMsg](t, m.HandleEvent(written))
	if !ok {
		t.Fatalf("no lockfile job started; status %q", m.ctx.StatusLine)
	}
	if got := recordedCalls(t, calls); len(got) != 1 || got[0] != root+"\tcargo update -p serde@1.0.193 --precise 1.0.200" {
		t.Errorf("cargo ran %q", got)
	}
	m.HandleEvent(refreshed)
	if m.ctx.StatusLine != "✓ Updated serde to 1.0.200 in Cargo.lock" {
		t.Errorf("status = %q", m.ctx.StatusLine)
	}
	if m.eco.refreshing != 0 || m.refreshJob != nil {
		t.Error("the lockfile job did not end")
	}
	if data, _ := os.ReadFile(filepath.Join(root, "Cargo.toml")); string(data) != moveManifest {
		t.Errorf("Cargo.toml changed:\n%s", data)
	}
}

// firstEvent runs effect, and the effects of any batch it returns, until
// one returns a T. Effects that wait on a timer are left running.
func firstEvent[T ui.Event](t *testing.T, effect ui.Effect) (T, bool) {
	t.Helper()
	var zero T
	if effect == nil {
		return zero, false
	}
	found := make(chan T, 1)
	var run func(ui.Effect)
	run = func(e ui.Effect) {
		switch ev := e().(type) {
		case T:
			select {
			case found <- ev:
			default:
			}
		case ui.Effects:
			for _, inner := range ev {
				go run(inner)
			}
		}
	}
	go run(effect)
	select {
	case ev := <-found:
		return ev, true
	case <-time.After(10 * time.Second):
		return zero, false
	}
}

// An exact pin moves only after a confirmation, from All Projects as from
// its own project, and keeps its form.
func TestTUIUpdateAsksBeforeMovingAnExactPin(t *testing.T) {
	root, calls := cargoMoveWorkspace(t, "record")
	pinned := strings.Replace(moveManifest, `serde = "1.0.190"`, `serde = "=1.0.193"`, 1)
	mustWriteFile(t, filepath.Join(root, "Cargo.toml"), pinned)
	m, _, _ := newActionTestApp(t, "")
	a := cargo.New(cargo.Options{Home: t.TempDir(), Env: func(string) string { return "" }})
	projects, _ := a.Load(root, []string{filepath.Join(root, "Cargo.toml")})
	if len(projects) != 1 || !projects[0].Dependencies[0].Pinned {
		t.Fatalf("projects %+v", projects)
	}
	p := &ecoProject{adapter: a, project: projects[0],
		assessments: []ecosystem.Assessment{{Versions: published(a.Versioning(), "2.0.0", "1.0.200", "1.0.193")}}}
	m.eco.projects = []*ecoProject{p}
	m.refreshProjectItems()
	m.rebuildPackageRows()
	m.focus = focusPackages

	m.selectProjectByKey("")
	m.rebuildPackageRows()
	m.packages.cursor = rowNamed(t, m, "serde")
	if effect := m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u'})); effect != nil || !m.confirmUpdate.active {
		t.Fatalf("u from All Projects did not ask: %q", m.ctx.StatusLine)
	}
	if pins := m.confirmUpdate.pins; len(pins) != 1 || pins[0].spec != "=1.0.193" || pins[0].project == "" {
		t.Fatalf("the question names %+v", pins)
	}
	if effect := m.HandleEvent(ui.KeyPress(ui.Key{Code: ui.KeyEscape})); effect != nil || m.confirmUpdate.active {
		t.Fatal("esc did not cancel")
	}
	if data, _ := os.ReadFile(filepath.Join(root, "Cargo.toml")); !strings.Contains(string(data), `serde = "=1.0.193"`) {
		t.Fatal("cancel moved the pin")
	}

	m.selectProjectByKey(ecoProjectKey(p))
	m.rebuildPackageRows()
	m.packages.cursor = rowNamed(t, m, "serde")
	if m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u'})) != nil || !m.confirmUpdate.active {
		t.Fatalf("u in the project did not ask before moving the pin: %q", m.ctx.StatusLine)
	}
	effect := m.HandleEvent(ui.KeyPress(ui.Key{Code: 'y'}))
	if effect == nil {
		t.Fatalf("confirming did nothing: %q", m.ctx.StatusLine)
	}
	// The edit brings Cargo.lock along right after, lockfile only.
	if written, ok := effect().(writeResultMsg); !ok || written.err != nil || written.written != 1 || len(written.moves) != 0 || len(written.refreshes) != 1 || written.refreshes[0].String() != "cargo update --workspace" {
		t.Fatalf("write result = %+v", written)
	}
	if data, _ := os.ReadFile(filepath.Join(root, "Cargo.toml")); !strings.Contains(string(data), `serde = "=2.0.0"`) {
		t.Errorf("Cargo.toml:\n%s", data)
	}
	if got := recordedCalls(t, calls); got != nil {
		t.Errorf("cargo ran %q", got)
	}
}

// Ctrl+U moves a lockfile as u does; the command is a step of the run's
// one history entry, and the run's summary replaces the move's own.
func TestCtrlUMovesALockfileAsOneHistoryEntry(t *testing.T) {
	root, calls := cargoMoveWorkspace(t, "record")
	m, _, _ := newActionTestApp(t, "")
	m.send = nil
	a := cargo.New(cargo.Options{Home: t.TempDir(), Env: func(string) string { return "" }})
	projects, _ := a.Load(root, []string{filepath.Join(root, "Cargo.toml")})
	p := &ecoProject{adapter: a, project: projects[0],
		assessments: []ecosystem.Assessment{{Versions: serdeMoveVersions(a.Versioning())}}}
	m.eco.projects = []*ecoProject{p}
	m.refreshProjectItems()
	m.selectProjectByKey("")
	m.rebuildPackageRows()
	m.focus = focusPackages
	// The clock stands still, so the run takes no time even under -race.
	now := time.Now()
	m.clock = func() time.Time { return now }

	m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u', Mod: ui.ModCtrl}))
	written, ok := m.HandleEvent(ui.KeyPress(ui.Key{Code: 'y'}))().(shownWrittenMsg)
	if !ok || len(written.runs) != 1 || len(written.changed) != 0 {
		t.Fatalf("write result = %+v", written)
	}
	refreshed, ok := firstEvent[lockfilesRefreshedMsg](t, m.HandleEvent(written))
	if !ok {
		t.Fatal("no lockfile job started")
	}
	if !strings.Contains(text.Strip(m.renderFooter()), "ctrl+u 1/1 · serde") {
		t.Errorf("running line:\n%s", text.Strip(m.renderFooter()))
	}
	m.HandleEvent(refreshed)
	if got := recordedCalls(t, calls); len(got) != 1 || !strings.Contains(got[0], "cargo update -p serde@1.0.193 --precise 1.0.200") {
		t.Errorf("cargo ran %q", got)
	}
	// The move brought Cargo.lock along: no hint to update it. A run under a
	// second says no time.
	if m.ctx.StatusLine != "✓ Updated 1 package (Cargo 1)" || m.shown != nil {
		t.Fatalf("status %q", m.ctx.StatusLine)
	}
	var entries []string
	for _, entry := range m.ctx.Log {
		if entry.action != nil {
			entries = append(entries, entry.action.View().Text(m.historyFormat(), 0))
		}
	}
	if len(entries) != 1 || !strings.Contains(entries[0], "cargo update -p serde@1.0.193 --precise 1.0.200") {
		t.Fatalf("history entries:\n%s", strings.Join(entries, "\n---\n"))
	}
}
