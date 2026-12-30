package cargo

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/edit"
	"github.com/nulifyer/guget/internal/logging"
)

// lockScenario is a workspace, the Cargo.lock Cargo writes for it while
// the registry lacks its late versions (lock0), and an update: manifest
// edits and the moves guget asks for, with the cargo command the old
// restore ran for them (cargo update --workspace when none is given).
// The oracle test records what that command leaves (lock1, or error.txt);
// TestLockScenarios checks that WriteLock writes the same bytes.
type lockScenario struct {
	name   string
	crates []lsCrate
	alt    []lsCrate
	files  map[string]string
	// edits are manifests as the update leaves them.
	edits map[string]string
	moves []ecosystem.LockMove
	cargo []string
	// precise is the command for a version picked, run after cargo, and
	// held the note guget gives when Cargo refuses it.
	precise []string
	held    string
	// stays is the note for a crate cargo update leaves below its move.
	stays string
	// log is the crates the log names as old entries that gave way.
	log string
	env []string
	// restoreEnv is set for the recorded cargo alone: the restore guget
	// leaves to Cargo runs with it (restoreEnv), guget's process does not.
	restoreEnv []string
	// lock0 rewrites the first lockfile before the update: an older
	// format, CRLF line ends.
	lock0 func(string) string
	// refuse is the why guget gives when it leaves the lockfile to Cargo.
	refuse string
	// lockDir is the folder of the workspace and its Cargo.lock in the
	// project, "" for the project itself.
	lockDir string
}

func pkgToml(name, version string, extra string) string {
	return "[package]\nname = \"" + name + "\"\nversion = \"" + version + "\"\nedition = \"2021\"\n" + extra
}

func refresh(name, version string) []ecosystem.LockMove {
	return []ecosystem.LockMove{{Name: name, Version: version, Refresh: true}}
}

func pin(name, version string) []ecosystem.LockMove {
	return []ecosystem.LockMove{{Name: name, Version: version}}
}

func picked(name, version string) []ecosystem.LockMove {
	return []ecosystem.LockMove{{Name: name, Version: version, Picked: "Cargo.toml"}}
}

func precise(spec, version string) []string {
	return []string{"update", "-p", spec, "--precise", version}
}

func TestLockScenarios(t *testing.T) {
	for _, sc := range lockScenarios {
		t.Run(sc.name, func(t *testing.T) { replayScenario(t, sc) })
	}
}

func replayScenario(t *testing.T, sc lockScenario) {
	dir := filepath.Join("testdata", "lockfiles", sc.name)
	lock0, err := os.ReadFile(filepath.Join(dir, "lock0"))
	if err != nil {
		t.Skipf("not recorded: %v", err)
	}
	want, wantErr := os.ReadFile(filepath.Join(dir, "lock1"))
	cargoErr, _ := os.ReadFile(filepath.Join(dir, "error.txt"))
	if wantErr != nil && cargoErr == nil {
		t.Fatalf("scenario has neither lock1 nor error.txt")
	}
	reg := serveLsRegistry(t, sc.crates, sc.alt)
	reg.late.Store(true)
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte(reg.cargoConfig()), 0o644); err != nil {
		t.Fatal(err)
	}
	project := t.TempDir()
	writeLockTree(t, project, sc.files)
	lockPath := filepath.Join(project, filepath.FromSlash(sc.lockDir), "Cargo.lock")
	unplace := func(b []byte) []byte { return []byte(strings.ReplaceAll(string(b), registryPlaceholder, reg.base)) }
	if err := os.WriteFile(lockPath, unplace(lock0), 0o644); err != nil {
		t.Fatal(err)
	}
	var changes []edit.Change
	for name, body := range sc.edits {
		path := filepath.Join(project, filepath.FromSlash(name))
		before, _ := os.ReadFile(path)
		changes = append(changes, edit.Change{Path: path, Before: before, After: []byte(body), Mode: 0o644})
	}
	env := map[string]string{"CARGO_HOME": home}
	for _, kv := range sc.env {
		k, v, _ := strings.Cut(kv, "=")
		env[k] = v
	}
	a := New(Options{Home: home, Env: func(k string) string { return env[k] }})
	log := captureLog(t)
	change, held, ok, why, err := a.WriteLock(context.Background(), lockPath, changes, sc.moves)
	if got := oldEntriesLogged(log.String()); got != sc.log {
		t.Errorf("logged old entries %q, want %q", got, sc.log)
	}
	if sc.refuse != "" {
		if ok || err != nil || !strings.Contains(why, sc.refuse) {
			t.Fatalf("WriteLock = ok %v, why %q, err %v; want a refusal %q", ok, why, err, sc.refuse)
		}
		return
	}
	if cargoErr != nil {
		if ok && err == nil {
			t.Fatalf("cargo failed (%s), guget wrote the lockfile (held %q)", strings.TrimSpace(string(cargoErr)), held)
		}
		return
	}
	if err != nil || !ok {
		t.Fatalf("WriteLock = ok %v, why %q, err %v", ok, why, err)
	}
	if got := strings.Join(held, "\n"); sc.precise != nil && got != sc.held {
		t.Errorf("held %q, want %q", got, sc.held)
	}
	if got := strings.Join(held, "\n"); sc.precise == nil && got != sc.stays {
		t.Errorf("held %q, want %q", got, sc.stays)
	}
	got := unplace(lock0)
	if change.Path != "" {
		got = change.After
	}
	if string(got) != string(unplace(want)) {
		t.Errorf("Cargo.lock differs from cargo's\n--- cargo:\n%s\n--- guget:\n%s", unplace(want), got)
	}
}

var lockScenarios = []lockScenario{
	{
		name:   "precise-direct",
		crates: []lsCrate{crate("serde 1.0.1"), crate("serde 1.0.2 late"), crate("serde 1.0.3 late"), crate("log 0.4.1"), crate("log 0.4.2 late")},
		files:  map[string]string{"Cargo.toml": pkgToml("app", "0.1.0", "\n[dependencies]\nserde = \"1\"\nlog = \"0.4\"\n")},
		moves:  refresh("serde", "1.0.3"),
		cargo:  precise("serde@1.0.1", "1.0.3"),
	},
	{
		name: "precise-new-transitive",
		crates: []lsCrate{
			crate("serde 1.0.1"), crate("serde 1.0.9 late"),
			crate("json 1.0.0", "serde ^1.0.1"),
			crate("json 1.1.0 late", "serde ^1.0.5", "itoa ^1", "ryu ^1.0 opt"),
			crate("itoa 1.0.0 late"), crate("itoa 1.0.4 late"), crate("ryu 1.0.0 late"),
		},
		files: map[string]string{"Cargo.toml": pkgToml("app", "0.1.0", "\n[dependencies]\njson = \"1\"\nserde = \"1\"\n")},
		moves: refresh("json", "1.1.0"),
		cargo: precise("json@1.0.0", "1.1.0"),
	},
	{
		name: "precise-transitive",
		crates: []lsCrate{
			crate("rand 0.8.0", "rand_core ^0.6"),
			crate("rand_core 0.6.0"), crate("rand_core 0.6.2 late"), crate("rand_core 0.6.4 late"),
		},
		files: map[string]string{"Cargo.toml": pkgToml("app", "0.1.0", "\n[dependencies]\nrand = \"0.8\"\n")},
		moves: refresh("rand_core", "0.6.2"),
		cargo: precise("rand_core@0.6.0", "0.6.2"),
	},
	{
		name: "edit-past-range",
		crates: []lsCrate{
			crate("tokio 0.1.0", "bytes ^0.4"), crate("tokio 0.2.0 late", "bytes ^0.5", "pin 0.1"),
			crate("bytes 0.4.0"), crate("bytes 0.5.0 late"), crate("bytes 0.5.1 late"), crate("pin 0.1.0 late"),
			crate("log 0.4.0"), crate("log 0.4.5 late"),
		},
		files: map[string]string{"Cargo.toml": pkgToml("app", "0.1.0", "\n[dependencies]\ntokio = \"0.1\"\nlog = \"0.4\"\n")},
		edits: map[string]string{"Cargo.toml": pkgToml("app", "0.1.0", "\n[dependencies]\ntokio = \"0.2.0\"\nlog = \"0.4\"\n")},
		moves: pin("tokio", "0.2.0"),
	},
	{
		name:   "add-dependency",
		crates: []lsCrate{crate("log 0.4.0"), crate("log 0.4.5 late"), crate("anyhow 1.0.0 late", "log ^0.4"), crate("anyhow 1.0.2 late", "log ^0.4")},
		files:  map[string]string{"Cargo.toml": pkgToml("app", "0.1.0", "\n[dependencies]\nlog = \"0.4\"\n")},
		edits:  map[string]string{"Cargo.toml": pkgToml("app", "0.1.0", "\n[dependencies]\nanyhow = \"1.0.2\"\nlog = \"0.4\"\n")},
		moves:  pin("anyhow", "1.0.2"),
	},
	{
		name:   "remove-dependency",
		crates: []lsCrate{crate("log 0.4.0"), crate("log 0.4.5 late"), crate("anyhow 1.0.0", "log ^0.4", "itoa ^1"), crate("itoa 1.0.0")},
		files:  map[string]string{"Cargo.toml": pkgToml("app", "0.1.0", "\n[dependencies]\nanyhow = \"1\"\nlog = \"0.4\"\n")},
		edits:  map[string]string{"Cargo.toml": pkgToml("app", "0.1.0", "\n[dependencies]\nlog = \"0.4\"\n")},
	},
}

// captureLog returns what is logged from here to the end of t.
func captureLog(t *testing.T) *strings.Builder {
	saved := logging.Current()
	t.Cleanup(func() { logging.Restore(saved) })
	log := &strings.Builder{}
	logging.SetOutput(log)
	logging.SetLevel(logging.LevelInfo)
	logging.SetColor(false)
	return log
}

// oldEntriesLogged are the packages log says old lockfile entries gave way
// for.
func oldEntriesLogged(log string) string {
	_, names, _ := strings.Cut(log, "old entries removed to resolve: ")
	names, _, _ = strings.Cut(names, "\n")
	return names
}
