//go:build integration

package cargo

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/remediation"
)

// fixUniverse: web 1.0.0 pins vuln to 1.0.0, web 1.1.0 asks for ^1.0.5;
// loose 1.0.0 takes any vuln 1.x.
var fixUniverse = []fakeCrate{
	{name: "vuln", version: "1.0.0"},
	{name: "vuln", version: "1.0.5"},
	{name: "web", version: "1.0.0", deps: []fakeDep{{name: "vuln", req: "=1.0.0"}}},
	{name: "web", version: "1.1.0", deps: []fakeDep{{name: "vuln", req: "^1.0.5"}}},
	{name: "loose", version: "1.0.0", deps: []fakeDep{{name: "vuln", req: "^1.0"}}},
}

func newFixOracle(t *testing.T) *oracle {
	t.Helper()
	if _, err := exec.LookPath("cargo"); err != nil {
		t.Skip("cargo is not installed")
	}
	o := &oracle{t: t, reg: newRegistryOf(t, fixUniverse), home: t.TempDir()}
	config := "[source.crates-io]\nreplace-with = \"fake\"\n\n[source.fake]\nregistry = \"sparse+" + o.reg.srv.URL + "/\"\n\n[net]\nretry = 0\n"
	if err := os.WriteFile(filepath.Join(o.home, "config.toml"), []byte(config), 0o644); err != nil {
		t.Fatal(err)
	}
	return o
}

// TestOracleFixPlan plans the fix of a vulnerable transitive crate with
// guget, runs the chosen step's command with the real cargo, and checks
// Cargo.lock then holds the fixed version: a lock move when the parent's
// requirement allows it, the parent's update when it does not.
func TestOracleFixPlan(t *testing.T) {
	for _, tc := range []struct {
		name, parent string
		kind         ecosystem.FixKind
	}{
		{"lock move", "loose", ecosystem.FixLockMove},
		{"parent update", "web", ecosystem.FixBumpParent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := newFixOracle(t)
			dir := o.tree(map[string]string{
				"Cargo.toml": "[package]\nname = \"app\"\nversion = \"0.1.0\"\nedition = \"2021\"\n\n[dependencies]\n" + tc.parent + " = \"1\"\n",
			})
			o.mustCargo(t, dir, "generate-lockfile")
			if tc.parent == "web" {
				o.mustCargo(t, dir, "update", "-p", "web", "--precise", "1.0.0")
			} else {
				o.mustCargo(t, dir, "update", "-p", "vuln", "--precise", "1.0.0")
			}
			a := o.adapter()
			project := projectAt(t, loadAll(t, a, dir), filepath.Join(dir, "Cargo.toml"))
			g, err := a.Graph(context.Background(), project)
			if err != nil {
				t.Fatal(err)
			}
			node := -1
			for i, n := range g.Nodes {
				if n.Name == "vuln" && n.Version == "1.0.0" {
					node = i
				}
			}
			if node < 0 {
				t.Fatalf("vuln 1.0.0 is not in the graph: %+v", g.Nodes)
			}
			steps, notes := remediation.FixPlan(context.Background(), nil, a, project, g, node, []ecosystem.Advisory{{ID: "X", Fixed: "1.0.5"}}, remediation.Options{})
			chosen := remediation.Usable(steps)
			if chosen == nil || chosen.Kind != tc.kind {
				t.Fatalf("steps = %+v, notes %q", steps, notes)
			}
			apply(t, chosen.Changes)
			for _, c := range chosen.Commands {
				if out, err := o.cargo(c.Dir, c.Argv[1:]...); err != nil {
					t.Fatalf("%v: %v\n%s", c.Argv, err, out)
				}
			}
			if len(chosen.Changes) > 0 {
				o.mustCargo(t, dir, "update", "--workspace")
			}
			lock, err := readLock(filepath.Join(dir, "Cargo.lock"))
			if err != nil {
				t.Fatal(err)
			}
			for _, p := range lock.Package {
				if p.Name == "vuln" && p.Version != "1.0.5" {
					t.Errorf("Cargo.lock keeps vuln %s after %s", p.Version, remediation.Describe(chosen.Fix))
				}
			}
		})
	}
}
