package main

import (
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
// lockfile move (cargo update --precise here). Neither the CLI nor the TUI
// runs it at the update: the manifest stays as written, and the move waits
// for a restore (--restore, r or R), which makes it. These tests put a fake
// cargo on PATH that records how it was run.

const moveManifest = "[package]\nname = \"app\"\nversion = \"0.1.0\"\nedition = \"2021\"\n\n[dependencies]\nserde = \"1.0.190\"\n"

// moveLock has no version line and no checksums: Cargo reads it as
// Cargo.lock version 1, which guget leaves to cargo, so the move stays
// cargo's own (Update.Commands).
const moveLock = `[[package]]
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
// directory and the recording. crates.io is a fake that has serde.
func cargoMoveWorkspace(t *testing.T, mode string) (string, string) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("CARGO_HOME", t.TempDir())
	root := t.TempDir()
	mustWriteFile(t, filepath.Join(root, "Cargo.toml"), moveManifest)
	mustWriteFile(t, filepath.Join(root, "Cargo.lock"), moveLock)
	useCrateIndex(t, root, "serde", "1.0.190", "1.0.193", "1.0.200", "2.0.0")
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

func TestCLIUpdateInRangeWaitsForRestore(t *testing.T) {
	resetEcosystemsAfter(t)
	root, calls := cargoMoveWorkspace(t, "record")
	useCrateIndex(t, root, "serde", "1.0.190", "1.0.193", "1.0.200")
	manifest, lockfile := filepath.Join(root, "Cargo.toml"), filepath.Join(root, "Cargo.lock")
	args := []string{"update", "serde", "--project", root, "--file", "Cargo.toml", "--format", "json"}

	// The dry run of the move lists it and runs nothing.
	code, stdout, stderr := runHermetic(t, append(args, "--restore", "--dry-run")...)
	if code != ExitSuccess {
		t.Fatalf("dry run: code %d: %s", code, stderr)
	}
	plan := decodePlan(t, stdout)
	want := nuget.PlanRow{Operation: "update lockfile", Package: "serde", Version: "1.0.200", Path: lockfile}
	if len(plan.Changes) != 1 || plan.Changes[0] != want {
		t.Fatalf("dry-run changes = %+v, want %+v", plan.Changes, want)
	}
	if got := recordedCalls(t, calls); got != nil {
		t.Fatalf("the dry run ran %q", got)
	}

	// Without --restore nothing runs and nothing is written; the document
	// says what waits, and the command that makes it. It exits 0.
	code, stdout, stderr = runHermetic(t, args...)
	if code != ExitSuccess {
		t.Fatalf("update: code %d: %s", code, stderr)
	}
	if got := recordedCalls(t, calls); got != nil {
		t.Fatalf("cargo ran %q", got)
	}
	plan = decodePlan(t, stdout)
	move := pendingMoveRow{Package: "serde", Version: "1.0.200", Command: "guget update serde --file Cargo.toml --restore"}
	if plan.Status != "unchanged" || len(plan.Changes) != 0 || len(plan.Changed) != 0 || len(plan.LockfilesBehind) != 1 || plan.LockfilesBehind[0].Edited ||
		plan.LockfilesBehind[0].Lockfile != lockfile || len(plan.LockfilesBehind[0].PendingMoves) != 1 || plan.LockfilesBehind[0].PendingMoves[0] != move {
		t.Errorf("status %q, changed %q, lockfilesBehind %+v", plan.Status, plan.Changed, plan.LockfilesBehind)
	}
	if !strings.Contains(stderr, "no files changed: the update moves only lockfiles, which takes --restore") ||
		!strings.Contains(stderr, "Make the move with: "+move.Command) {
		t.Errorf("stderr:\n%s", stderr)
	}
	if data, _ := os.ReadFile(manifest); string(data) != moveManifest {
		t.Errorf("Cargo.toml changed:\n%s", data)
	}

	// With --restore the move runs, then the restore, in the lockfile's
	// directory.
	code, stdout, stderr = runHermetic(t, append(args, "--restore")...)
	if code != ExitSuccess {
		t.Fatalf("update --restore: code %d: %s", code, stderr)
	}
	plan = decodePlan(t, stdout)
	if plan.Status != "changed" || len(plan.Changed) != 1 || plan.Changed[0] != lockfile || plan.Restore != "succeeded" || len(plan.LockfilesBehind) != 0 {
		t.Errorf("status %q, changed %q, restore %q, behind %+v", plan.Status, plan.Changed, plan.Restore, plan.LockfilesBehind)
	}
	wantRuns := []string{root + "\tcargo update -p serde@1.0.193 --precise 1.0.200", root + "\tcargo update --workspace", root + "\tcargo fetch"}
	if got := recordedCalls(t, calls); strings.Join(got, "\n") != strings.Join(wantRuns, "\n") {
		t.Errorf("cargo ran %q, want %q", got, wantRuns)
	}
	if data, _ := os.ReadFile(manifest); string(data) != moveManifest {
		t.Errorf("Cargo.toml changed:\n%s", data)
	}

	// Past the requirement the manifest moves, and nothing runs.
	useCrateIndex(t, root, "serde", "1.0.190", "1.0.193", "1.0.200", "2.0.0")
	code, _, stderr = runHermetic(t, append(args, "--version", "2.0.0")...)
	if code != ExitSuccess {
		t.Fatalf("update past the requirement: code %d: %s", code, stderr)
	}
	if data, _ := os.ReadFile(manifest); !strings.Contains(string(data), `serde = "2.0.0"`) {
		t.Errorf("Cargo.toml:\n%s", data)
	}
	if got := recordedCalls(t, calls); len(got) != len(wantRuns) {
		t.Errorf("cargo ran %q after the edit", got[len(wantRuns):])
	}
}

func TestCLIUpdateInRangeRestoreFailureExitsAsARestoreFailure(t *testing.T) {
	resetEcosystemsAfter(t)
	root, _ := cargoMoveWorkspace(t, "fail")
	useCrateIndex(t, root, "serde", "1.0.190", "1.0.193", "1.0.200")
	code, stdout, stderr := runHermetic(t, "update", "serde", "--project", root, "--file", "Cargo.toml", "--restore", "--format", "json")
	if code != ExitRestore {
		t.Fatalf("code %d, want %d: %s", code, ExitRestore, stderr)
	}
	plan := decodePlan(t, stdout)
	if plan.Restore != "failed" || len(plan.Changed) != 0 || plan.Error == nil {
		t.Errorf("restore %q, changed %q, error %v", plan.Restore, plan.Changed, plan.Error)
	}
}

// u inside the requirement runs nothing: the row says the lockfile is
// behind and which key makes the move, and r makes it with the restore.
func TestTUIUpdateInRangeWaitsForR(t *testing.T) {
	root, calls := cargoMoveWorkspace(t, "record")
	m, _, _ := newActionTestApp(t, "")
	m.ctx.Width, m.ctx.Height = 160, 40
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

	effect := afterSettle(m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u'})))
	if effect == nil {
		t.Fatalf("u did nothing: %q", m.ctx.StatusLine)
	}
	written, ok := effect().(writeResultMsg)
	if !ok || written.err != nil || written.written != 0 || len(written.moves) != 1 {
		t.Fatalf("write result = %+v", written)
	}
	m.HandleEvent(written)
	if m.refreshJob != nil || m.eco.refreshing != 0 {
		t.Fatal("u started a tool job")
	}
	if got := recordedCalls(t, calls); got != nil {
		t.Fatalf("cargo ran %q", got)
	}
	if status := m.ctx.StatusLine; !strings.Contains(status, "serde 1.0.200 waits for r") || !strings.Contains(status, "nothing ran yet") {
		t.Errorf("status = %q", status)
	}
	m.rebuildPackageRows()
	frame := text.Strip(m.Render().Content)
	if !strings.Contains(frame, "1.0.200 on r") || !strings.Contains(frame, "lock") || !strings.Contains(frame, "1 move waits") {
		t.Errorf("the row and the footer do not say the move waits:\n%s", frame)
	}
	detail := strings.Join(strings.Fields(text.Strip(m.renderEcoDetail(m.packages.rows[rowNamed(t, m, "serde")]))), " ")
	for _, want := range []string{"Cargo.toml 1.0.190", "Cargo.lock 1.0.193 → 1.0.200 on r"} {
		if !strings.Contains(detail, want) {
			t.Errorf("the detail panel lacks %q:\n%s", want, detail)
		}
	}

	// r makes the move as part of the restore: one step, the move first.
	refreshed, ok := firstEvent[lockfilesRefreshedMsg](t, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'r'})))
	if !ok {
		t.Fatalf("r started no restore; status %q", m.ctx.StatusLine)
	}
	want := []string{root + "\tcargo update -p serde@1.0.193 --precise 1.0.200", root + "\tcargo update --workspace", root + "\tcargo fetch"}
	if got := recordedCalls(t, calls); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("cargo ran %q, want %q", got, want)
	}
	m.HandleEvent(refreshed)
	if len(m.eco.moves) != 0 {
		t.Errorf("moves left after r: %+v", m.eco.moves)
	}
	if data, _ := os.ReadFile(filepath.Join(root, "Cargo.toml")); string(data) != moveManifest {
		t.Errorf("Cargo.toml changed:\n%s", data)
	}
}

// When Cargo refuses the move, r restores the rest and says the package
// stayed.
func TestTUIRestoreSaysWhichMoveWasRefused(t *testing.T) {
	root, _ := cargoMoveWorkspace(t, "record")
	t.Setenv("GUGET_FAKE_TOOL_REFUSE", "--precise")
	m, _, _ := newActionTestApp(t, "")
	m.ctx.Width, m.ctx.Height = 160, 40
	m.projectDir = root
	a := cargo.New(cargo.Options{Home: t.TempDir(), Env: func(string) string { return "" }})
	projects, _ := a.Load(root, []string{filepath.Join(root, "Cargo.toml")})
	p := &ecoProject{adapter: a, project: projects[0],
		assessments: []ecosystem.Assessment{{Versions: serdeMoveVersions(a.Versioning())}}}
	m.eco.projects = []*ecoProject{p}
	m.refreshProjectItems()
	m.selectProjectByKey(ecoProjectKey(p))
	m.rebuildPackageRows()
	m.focus = focusPackages
	m.HandleEvent(afterSettle(m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u'})))())
	refreshed, ok := firstEvent[lockfilesRefreshedMsg](t, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'r'})))
	if !ok || refreshed.failed != 0 {
		t.Fatalf("restore %+v; status %q", refreshed, m.ctx.StatusLine)
	}
	m.HandleEvent(refreshed)
	if status := m.ctx.StatusLine; !strings.Contains(status, "serde stays at 1.0.193") {
		t.Errorf("status = %q", status)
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
	if effect := afterSettle(m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u'}))); effect != nil || !m.confirmUpdate.active {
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
	if afterSettle(m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u'}))) != nil || !m.confirmUpdate.active {
		t.Fatalf("u in the project did not ask before moving the pin: %q", m.ctx.StatusLine)
	}
	effect := m.HandleEvent(ui.KeyPress(ui.Key{Code: 'y'}))
	if effect == nil {
		t.Fatalf("confirming did nothing: %q", m.ctx.StatusLine)
	}
	// The edit changes Cargo.toml only.
	if written, ok := effect().(writeResultMsg); !ok || written.err != nil || written.written != 1 || len(written.moves) != 0 {
		t.Fatalf("write result = %+v", written)
	}
	if data, _ := os.ReadFile(filepath.Join(root, "Cargo.toml")); !strings.Contains(string(data), `serde = "=2.0.0"`) {
		t.Errorf("Cargo.toml:\n%s", data)
	}
	if got := recordedCalls(t, calls); got != nil {
		t.Errorf("cargo ran %q", got)
	}
}

// Ctrl+U runs no tool: a move inside the requirement waits for r, and the
// summary says so.
func TestCtrlURunsNoToolAndLeavesTheMoveForR(t *testing.T) {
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

	afterSettle(m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u', Mod: ui.ModCtrl})))
	written, ok := m.HandleEvent(ui.KeyPress(ui.Key{Code: 'y'}))().(shownWrittenMsg)
	if !ok || len(written.moves) != 1 || len(written.changed) != 0 {
		t.Fatalf("write result = %+v", written)
	}
	m.HandleEvent(written)
	if m.refreshJob != nil || m.eco.refreshing != 0 {
		t.Fatal("Ctrl+U started a tool job")
	}
	if got := recordedCalls(t, calls); got != nil {
		t.Errorf("cargo ran %q", got)
	}
	if status := m.ctx.StatusLine; !strings.Contains(status, "1 waits for r") || m.shown != nil {
		t.Fatalf("status %q", status)
	}
	if len(m.eco.moves) != 1 || m.eco.moves[0].name != "serde" || m.eco.moves[0].version != "1.0.200" {
		t.Errorf("moves = %+v", m.eco.moves)
	}
	if data, _ := os.ReadFile(filepath.Join(root, "Cargo.toml")); string(data) != moveManifest {
		t.Errorf("Cargo.toml changed:\n%s", data)
	}
}
