package cargo

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// privateTree is a crate that takes pub from crates.io and corpdep from an
// alternate registry; each requires a crate of its own registry, and a git
// crate requires nothing.
func privateTree(t *testing.T, config string) string {
	return writeTree(t, map[string]string{
		".cargo/config.toml": config,
		"Cargo.toml": `[package]
name = "app"
version = "0.1.0"

[dependencies]
pub = "1"
corpdep = { version = "2", registry = "corp" }
mygit = { git = "https://github.com/x/y" }
`,
		"Cargo.lock": `version = 3

[[package]]
name = "app"
version = "0.1.0"
dependencies = ["corpdep", "mygit", "pub"]

[[package]]
name = "corpdep"
version = "2.0.0"
source = "sparse+https://cargo.corp.example/index/"
dependencies = ["secret"]

[[package]]
name = "secret"
version = "0.3.0"
source = "sparse+https://cargo.corp.example/index/"

[[package]]
name = "mygit"
version = "0.2.0"
source = "git+https://github.com/x/y#abc"

[[package]]
name = "pub"
version = "1.0.0"
source = "registry+https://github.com/rust-lang/crates.io-index"
dependencies = ["inner"]

[[package]]
name = "inner"
version = "0.5.0"
source = "registry+https://github.com/rust-lang/crates.io-index"
`,
	})
}

// Graph nodes carry the source Load gives a declaration from the same
// registry, so a crate from an alternate registry is never looked up on
// crates.io.
func TestGraphNodesCarryTheirRegistry(t *testing.T) {
	for _, tc := range []struct {
		name, config, mirror string
	}{
		{"crates.io", "[registries.corp]\nindex = \"sparse+https://cargo.corp.example/index/\"\n", ""},
		{"replaced crates.io", "[registries.corp]\nindex = \"sparse+https://cargo.corp.example/index/\"\n[source.crates-io]\nreplace-with = \"mirror\"\n[source.mirror]\nregistry = \"sparse+https://mirror.corp.example/\"\n", "mirror.corp.example"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := privateTree(t, tc.config)
			a := newTestAdapter(t, Options{})
			projects, _ := a.Load(root, []string{filepath.Join(root, "Cargo.toml")})
			if len(projects) != 1 {
				t.Fatalf("projects = %+v", projects)
			}
			declared := map[string]string{}
			for _, d := range projects[0].Dependencies {
				declared[d.Name] = d.Source
			}
			g, err := a.Graph(context.Background(), projects[0])
			if err != nil {
				t.Fatal(err)
			}
			sources := map[string]string{}
			for _, n := range g.Nodes {
				sources[n.Name] = n.Source
			}
			want := map[string]string{
				"secret": declared["corpdep"], "corpdep": declared["corpdep"],
				"inner": declared["pub"], "pub": declared["pub"], "mygit": "", "app": "",
			}
			for name, w := range want {
				if sources[name] != w {
					t.Errorf("%s source = %q, want %q", name, sources[name], w)
				}
			}
			if !strings.Contains(sources["secret"], "cargo.corp.example") {
				t.Errorf("secret source = %q", sources["secret"])
			}
			if tc.mirror != "" && !strings.Contains(sources["inner"], tc.mirror) {
				t.Errorf("inner source = %q, want the mirror", sources["inner"])
			}
		})
	}
}

func TestLockMovePinsTheLockedEntry(t *testing.T) {
	root := workspaceTree(t)
	a := newTestAdapter(t, Options{})
	project := ecosystem.Project{Name: "app", Manifest: filepath.Join(root, "crates/app/Cargo.toml"), Lockfile: filepath.Join(root, "Cargo.lock")}
	for _, tc := range []struct {
		name, version string
		argv          []string
		err           string
	}{
		{"anyhow", "1.0.80", []string{"cargo", "update", "-p", "anyhow@1.0.75", "--precise", "1.0.80"}, ""},
		// Cargo.lock holds rand twice: the move replaces the one in the
		// same compatible series.
		{"rand", "0.7.4", []string{"cargo", "update", "-p", "rand@0.7.3", "--precise", "0.7.4"}, ""},
		{"rand", "0.8.6", []string{"cargo", "update", "-p", "rand@0.8.5", "--precise", "0.8.6"}, ""},
		{"rand", "1.0.0", nil, "none is the one"},
		{"mygit", "0.3.0", nil, "does not lock mygit from a registry"},
		{"anyhow", "1.0.75", nil, "already locked at 1.0.75"},
		{"--offline", "1.0.0", nil, "not a crate name"},
	} {
		cmds, err := a.LockMove(project, tc.name, tc.version)
		if tc.err != "" {
			if err == nil || !strings.Contains(err.Error(), tc.err) {
				t.Errorf("%s %s: err = %v, want %q", tc.name, tc.version, err, tc.err)
			}
			continue
		}
		if err != nil || len(cmds) != 1 || cmds[0].Dir != root || !slices.Equal(cmds[0].Argv, tc.argv) {
			t.Errorf("%s %s = %+v, %v; want %v", tc.name, tc.version, cmds, err, tc.argv)
		}
	}
}

func TestCargoHasNoOverride(t *testing.T) {
	a := newTestAdapter(t, Options{})
	_, err := a.Override(context.Background(), nil, ecosystem.Project{}, "serde", "1.0.200")
	if !errors.Is(err, ecosystem.ErrUnsupportedFix) || !strings.Contains(err.Error(), "[patch]") {
		t.Errorf("err = %v", err)
	}
	if slices.Contains(a.Fixes(), ecosystem.FixOverride) {
		t.Errorf("fixes = %v", a.Fixes())
	}
}
