package cargo

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// Inside its requirement, a crate Cargo.lock resolves moves in the lockfile
// alone, as cargo update --precise moves it; anything else edits the
// manifest as before.
func TestUpdateVersionMovesTheLockfileInRange(t *testing.T) {
	root := workspaceTree(t)
	a := newTestAdapter(t, Options{})
	projects, _ := a.Load(root, []string{filepath.Join(root, "Cargo.toml"), filepath.Join(root, "crates/app/Cargo.toml")})
	var app ecosystem.Project
	for _, p := range projects {
		if p.Manifest == filepath.Join(root, "crates/app/Cargo.toml") {
			app = p
		}
	}
	update := func(p ecosystem.Project, kind, name, spec, version string) ecosystem.Update {
		t.Helper()
		u, err := a.UpdateVersion(context.Background(), nil, p, depIndex(t, p, kind, name, spec), version)
		if err != nil {
			t.Fatalf("%s %s: %v", name, version, err)
		}
		return u
	}

	moves := []struct {
		kind, name, spec, version string
		argv                      []string
	}{
		// Inherited from [workspace.dependencies]: the lockfile is the
		// workspace's, so the command runs at the root.
		{"dependencies", "serde", "workspace", "1.0.200", []string{"cargo", "update", "-p", "serde@1.0.193", "--precise", "1.0.200"}},
		{"dependencies", "anyhow", "1.0", "1.0.80", []string{"cargo", "update", "-p", "anyhow@1.0.75", "--precise", "1.0.80"}},
		// A tilde requirement allows patch moves.
		{"dependencies", "regex", "~1.9", "1.9.9", []string{"cargo", "update", "-p", "regex@1.9.6", "--precise", "1.9.9"}},
	}
	for _, tt := range moves {
		u := update(app, tt.kind, tt.name, tt.spec, tt.version)
		if len(u.Changes) != 0 || len(u.Commands) != 1 {
			t.Errorf("%s %s = %d edits, %v; want one command", tt.name, tt.version, len(u.Changes), u.Commands)
			continue
		}
		if c := u.Commands[0]; c.Dir != root || !slices.Equal(c.Argv, tt.argv) {
			t.Errorf("%s %s = %v in %s, want %v in %s", tt.name, tt.version, c.Argv, c.Dir, tt.argv, root)
		}
		// guget writes Cargo.lock itself: cargo update's move.
		if want := []ecosystem.LockMove{{Name: tt.name, Version: tt.version, Refresh: true}}; !slices.Equal(u.Lock, want) {
			t.Errorf("%s %s Lock = %+v, want %+v", tt.name, tt.version, u.Lock, want)
		}
	}

	edits := []struct {
		kind, name, spec, version, owner, want string
	}{
		// Past the requirement: the manifest moves, keeping its operator.
		{"dependencies", "regex", "~1.9", "1.10.0", "crates/app/Cargo.toml", `version = "~1.10.0"`},
		{"dependencies", "anyhow", "1.0", "2.0.0", "crates/app/Cargo.toml", `anyhow = "2.0.0" # comment`},
		// An exact pin matches its own version alone: moving it edits the
		// manifest and keeps the pin.
		{"dependencies", "log", "=0.4.19", "0.4.22", "crates/app/Cargo.toml", `version = "=0.4.22"`},
	}
	for _, tt := range edits {
		u := update(app, tt.kind, tt.name, tt.spec, tt.version)
		if len(u.Commands) != 0 || len(u.Changes) != 1 {
			t.Errorf("%s %s = %d edits, %v; want one edit", tt.name, tt.version, len(u.Changes), u.Commands)
			continue
		}
		if c := u.Changes[0]; c.Path != filepath.Join(root, tt.owner) || !strings.Contains(string(c.After), tt.want) {
			t.Errorf("%s %s edits %s:\n%s\nwant %q", tt.name, tt.version, c.Path, c.After, tt.want)
		}
		// A manifest edit pins the version it writes.
		if want := []ecosystem.LockMove{{Name: tt.name, Version: tt.version}}; !slices.Equal(u.Lock, want) {
			t.Errorf("%s %s Lock = %+v, want %+v", tt.name, tt.version, u.Lock, want)
		}
	}

	// Without a lockfile there is nothing to move: the manifest is edited.
	unlocked := app
	unlocked.Lockfile = ""
	if u := update(unlocked, "dependencies", "anyhow", "1.0", "1.0.80"); len(u.Commands) != 0 || len(u.Changes) != 1 || len(u.Lock) != 0 {
		t.Errorf("without Cargo.lock: %d edits, %v, Lock %+v; want one edit", len(u.Changes), u.Commands, u.Lock)
	}
}
