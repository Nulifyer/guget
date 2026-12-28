//go:build integration

package cargo

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// editOp is one cargo add or cargo remove, and guget's counterpart.
type editOp struct {
	dir   string   // where cargo runs, relative to the tree
	cargo []string // cargo's arguments
	// add is name, version, kind for guget's AddDependency; remove is
	// key, kind, target for RemoveDependency. The manifest is dir's.
	add, remove []string
}

type editScenario struct {
	name  string
	files map[string]string
	ops   []editOp
	// crlf compares with line endings normalized: cargo rewrites a CRLF
	// file with LF line endings, and guget keeps the file's own.
	crlf bool
}

func addOp(dir, name, version, kind string, cargo ...string) editOp {
	return editOp{dir: dir, cargo: append([]string{"add"}, cargo...), add: []string{name, version, kind}}
}

func removeOp(dir, key, kind, target string, cargo ...string) editOp {
	return editOp{dir: dir, cargo: append([]string{"remove"}, cargo...), remove: []string{key, kind, target}}
}

const pkgHeader = "[package]\nname = \"probe\"\nversion = \"0.1.0\"\nedition = \"2021\"\n"

const rmManifest = pkgHeader + `
[features]
default = ["log"]
extra = ["dep:rand", "serde/std", "anyhow?/std"]

[dependencies]
# comment above anyhow
anyhow = { version = "1", optional = true } # trailing
rand = { version = "0.8", optional = true }
serde = "1"

[dependencies.log]
version = "0.4"
optional = true

[dev-dependencies]
tokio = "1"

[target.'cfg(unix)'.dependencies]
tokio = "1"
`

const featManifest = pkgHeader + `
[features]
multi = [
    "rand/std",
    # keep this note
    "log",
]
last = [
    "anyhow",
    "rand?/std", # trailing note
]
first = [ "rand", "anyhow" ]
trail = ["anyhow", "rand",]
only = [
  "rand"
]
named = ["log/std"]

[dependencies]
anyhow = { version = "1", optional = true }
rand = { version = "0.8", optional = true }
log = { version = "0.4", optional = true }
`

const wsRoot = `[workspace]
members = ["a", "b"]
resolver = "2"

[workspace.dependencies]
# log for everyone
log = "0.4.20"
tokio = { version = "1" }   # unused
rand07 = { package = "rand", version = "0.7" }
serde = "1"
anyhow = "=1.0.80"
`

const wsA = `[package]
name = "a"
version = "0.1.0"
edition = "2021"

[dependencies]
anyhow = "1"
log.workspace = true
serde = { workspace = true, optional = true }
`

const wsB = `[package]
name = "b"
version = "0.1.0"
edition = "2021"

[dependencies]
log = { workspace = true }

[dev-dependencies]
serde.workspace = true
`

func editScenarios() []editScenario {
	ws := map[string]string{"Cargo.toml": wsRoot, "a/Cargo.toml": wsA, "b/Cargo.toml": wsB}
	return []editScenario{
		{name: "add sorted", files: map[string]string{"Cargo.toml": pkgHeader + "\n[dependencies]\nanyhow = \"1\"\nrand = \"0.8\"\n"},
			ops: []editOp{addOp(".", "log", "0.4.20", "dependencies", "log@0.4.20")}},
		{name: "add before a commented key", files: map[string]string{"Cargo.toml": pkgHeader + "\n[dependencies]\nanyhow = \"1\"\n\n# about rand\nrand = \"0.8\"\ntokio = \"1\"   # keep\n"},
			ops: []editOp{addOp(".", "log", "0.4.20", "dependencies", "log@0.4.20")}},
		{name: "add unsorted", files: map[string]string{"Cargo.toml": pkgHeader + "\n[dependencies]\nrand = \"0.8\"\nanyhow = \"1\"\n\n[dependencies.tokio]\nversion = \"1\"\n\n[dev-dependencies]\n"},
			ops: []editOp{addOp(".", "log", "0.4.20", "dependencies", "log@0.4.20"), addOp(".", "log", "0.4.20", "dev-dependencies", "--dev", "log@0.4.20")}},
		{name: "add ignores subtables when checking order", files: map[string]string{"Cargo.toml": pkgHeader + "\n[dependencies]\nanyhow = \"1\"\ntokio = \"1\"\n\n[dependencies.rand]\nversion = \"0.8\"\n"},
			ops: []editOp{addOp(".", "log", "0.4.20", "dependencies", "log@0.4.20")}},
		{name: "add sorts dotted keys", files: map[string]string{"Cargo.toml": pkgHeader + "\n[dependencies]\nanyhow = \"1\"\ntokio.version = \"1\"\ntokio.default-features = false\n"},
			ops: []editOp{addOp(".", "log", "0.4.20", "dependencies", "log@0.4.20")}},
		{name: "add to an implicit table", files: map[string]string{"Cargo.toml": pkgHeader + "\n# about anyhow\n[dependencies.anyhow]\nversion = \"1\"\n\n[dev-dependencies]\nrand = \"0.8\"\n"},
			ops: []editOp{addOp(".", "log", "0.4.20", "dependencies", "log@0.4.20")}},
		{name: "add a table before closing comments", files: map[string]string{"Cargo.toml": pkgHeader + "\n[dev-dependencies]\nrand = \"0.8\"\n\n# end of file comment\n"},
			ops: []editOp{addOp(".", "log", "0.4.20", "dependencies", "log@0.4.20"), addOp(".", "tokio", "1.40.0", "dev-dependencies", "--dev", "tokio@1.40.0")}},
		{name: "add build table at the end", files: map[string]string{"Cargo.toml": pkgHeader + "\n[features]\nx = []\n\n[lints.rust]\nunsafe_code = \"forbid\"\n"},
			ops: []editOp{addOp(".", "log", "0.4.20", "build-dependencies", "--build", "log@0.4.20")}},
		{name: "add without a final newline", files: map[string]string{"Cargo.toml": strings.TrimSuffix(pkgHeader, "\n")},
			ops: []editOp{addOp(".", "log", "0.4.20", "dependencies", "log@0.4.20")}},
		{name: "add among indented keys", files: map[string]string{"Cargo.toml": pkgHeader + "\n[dependencies]\n  anyhow   =   \"1\"\n  rand = \"0.8\" # r\n[dev-dependencies]\n"},
			ops: []editOp{addOp(".", "log", "0.4.20", "dependencies", "log@0.4.20"), addOp(".", "tokio", "1.40.0", "dependencies", "tokio@1.40.0")}},
		{name: "add a prerelease", files: map[string]string{"Cargo.toml": pkgHeader + "\n[dependencies]\nanyhow = \"1\"\n"},
			ops: []editOp{addOp(".", "serde", "2.0.0-alpha.1", "dependencies", "serde@2.0.0-alpha.1")}},
		{name: "add with CRLF", crlf: true, files: map[string]string{"Cargo.toml": strings.ReplaceAll(pkgHeader+"\n[dependencies]\nanyhow = \"1\"\nrand = \"0.8\"\n", "\n", "\r\n")},
			ops: []editOp{addOp(".", "log", "0.4.20", "dependencies", "log@0.4.20")}},
		{name: "add inherits from the workspace", files: ws,
			ops: []editOp{addOp("b", "serde", "1.0.200", "dependencies", "serde"), addOp("b", "tokio", "1.40.0", "build-dependencies", "--build", "tokio")}},
		{name: "add outside the workspace requirement", files: ws,
			ops: []editOp{addOp("b", "anyhow", "1.0.90", "dependencies", "anyhow@1.0.90")}},
		{name: "add under a different workspace key", files: ws,
			ops: []editOp{addOp("b", "rand", "0.8.5", "dependencies", "rand@0.8.5")}},
		{name: "add in a root package", files: map[string]string{"Cargo.toml": pkgHeader + "\n[workspace]\n\n[workspace.dependencies]\nlog = \"0.4\"\n\n[dependencies]\nanyhow = \"1\"\n"},
			ops: []editOp{addOp(".", "log", "0.4.22", "dependencies", "log")}},

		{name: "remove forms", files: map[string]string{"Cargo.toml": rmManifest},
			ops: []editOp{removeOp(".", "anyhow", "dependencies", "", "anyhow")}},
		{name: "remove a subtable", files: map[string]string{"Cargo.toml": rmManifest},
			ops: []editOp{removeOp(".", "log", "dependencies", "", "log")}},
		{name: "remove the first array element", files: map[string]string{"Cargo.toml": rmManifest},
			ops: []editOp{removeOp(".", "rand", "dependencies", "", "rand"), removeOp(".", "serde", "dependencies", "", "serde")}},
		{name: "remove the last key of a table", files: map[string]string{"Cargo.toml": rmManifest},
			ops: []editOp{removeOp(".", "tokio", "dev-dependencies", "", "--dev", "tokio"), removeOp(".", "tokio", "dependencies", "cfg(unix)", "--target", "cfg(unix)", "tokio")}},
		{name: "remove with leading comments", files: map[string]string{"Cargo.toml": pkgHeader + "\n[dependencies]\nanyhow = \"1\"\n\n# about rand\nrand = \"0.8\"\ntokio = \"1\"   # keep\n"},
			ops: []editOp{removeOp(".", "rand", "dependencies", "", "rand")}},
		{name: "remove dotted keys", files: map[string]string{"Cargo.toml": pkgHeader + "\n[dependencies]\nanyhow = \"1\"\ntokio.version = \"1\"\ntokio.features = [\"rt\"]\n"},
			ops: []editOp{removeOp(".", "tokio", "dependencies", "", "tokio")}},
		{name: "remove an implicit table's only subtable", files: map[string]string{"Cargo.toml": pkgHeader + "\n# about anyhow\n[dependencies.anyhow]\nversion = \"1\"\n\n[dev-dependencies]\nrand = \"0.8\"\n"},
			ops: []editOp{removeOp(".", "anyhow", "dependencies", "", "anyhow")}},
		{name: "remove an indented key", files: map[string]string{"Cargo.toml": pkgHeader + "\n[dependencies]\n  anyhow   =   \"1\"\n  rand = \"0.8\" # r\n[dev-dependencies]\n"},
			ops: []editOp{removeOp(".", "rand", "dependencies", "", "rand")}},
		{name: "remove with CRLF", crlf: true, files: map[string]string{"Cargo.toml": strings.ReplaceAll(pkgHeader+"\n[dependencies]\nanyhow = \"1\"\nrand = \"0.8\"\n", "\n", "\r\n")},
			ops: []editOp{removeOp(".", "anyhow", "dependencies", "", "anyhow")}},
		{name: "remove fixes features, none left", files: map[string]string{"Cargo.toml": featManifest},
			ops: []editOp{removeOp(".", "rand", "dependencies", "", "rand"), removeOp(".", "log", "dependencies", "", "log")}},
		{name: "remove fixes features, required left", files: map[string]string{"Cargo.toml": featManifest + "\n[dev-dependencies]\nrand = \"0.8\"\n"},
			ops: []editOp{removeOp(".", "rand", "dependencies", "", "rand")}},
		{name: "remove keeps features, optional left", files: map[string]string{"Cargo.toml": featManifest + "\n[dev-dependencies]\nrand = \"0.8\"\n"},
			ops: []editOp{removeOp(".", "rand", "dev-dependencies", "", "--dev", "rand")}},
		{name: "remove with explicit dep: features", files: map[string]string{"Cargo.toml": pkgHeader + "\n[features]\nx = [\"dep:rand\", \"rand/std\"]\ny = [\"rand?/std\", \"x\"]\nrand = []\n\n[dependencies]\nrand = { version = \"0.8\", optional = true }\n\n[dev-dependencies]\nrand = \"0.8\"\n"},
			ops: []editOp{removeOp(".", "rand", "dependencies", "", "rand")}},
		{name: "remove an unrelated member dependency", files: ws,
			ops: []editOp{removeOp("a", "anyhow", "dependencies", "", "anyhow")}},
		{name: "remove a shared workspace dependency", files: ws,
			ops: []editOp{removeOp("a", "log", "dependencies", "", "log"), removeOp("b", "log", "dependencies", "", "log")}},
		{name: "remove an optional inherited dependency", files: ws,
			ops: []editOp{removeOp("b", "serde", "dev-dependencies", "", "--dev", "serde"), removeOp("a", "serde", "dependencies", "", "serde")}},
		{name: "remove in a root package", files: map[string]string{"Cargo.toml": pkgHeader + "\n[workspace]\n\n[workspace.dependencies]\nlog = \"0.4\"\nanyhow = \"1\"\n\n[dependencies]\nanyhow.workspace = true\nlog = { workspace = true }\n"},
			ops: []editOp{removeOp(".", "log", "dependencies", "", "log")}},
	}
}

// TestOracleAddRemove applies the same additions and removals with cargo
// and with guget to copies of one tree, and compares every manifest byte
// for byte (line endings aside for CRLF files). It then refreshes guget's
// copy with refreshCommands and checks cargo accepts the lockfile with
// --locked.
func TestOracleAddRemove(t *testing.T) {
	o := newOracle(t, "")
	t.Logf("%s", cargoVersion(t))
	for _, sc := range editScenarios() {
		t.Run(sc.name, func(t *testing.T) {
			base := o.tree(sc.files)
			o.mustCargo(t, base, "generate-lockfile")
			cargoDir, gugetDir := copyTree(t, base), copyTree(t, base)
			a := o.adapter()
			for _, op := range sc.ops {
				if out, err := o.cargo(filepath.Join(cargoDir, op.dir), op.cargo...); err != nil && !strings.Contains(out, "Removing") && !strings.Contains(out, "Adding") {
					t.Fatalf("cargo %v: %v\n%s", op.cargo, err, out)
				}
				manifest := filepath.Join(gugetDir, op.dir, "Cargo.toml")
				project := projectAt(t, loadAll(t, a, gugetDir), manifest)
				switch {
				case op.add != nil:
					changes, err := a.AddDependency(context.Background(), nil, project, op.add[0], op.add[1], op.add[2])
					if err != nil {
						t.Fatalf("add %v: %v", op.add, err)
					}
					apply(t, changes)
				default:
					i := declIndex(t, manifest, op.remove[0], op.remove[1], op.remove[2])
					changes, err := a.RemoveDependency(context.Background(), nil, project, i)
					if err != nil {
						t.Fatalf("remove %v: %v", op.remove, err)
					}
					apply(t, changes)
				}
			}
			want, got := manifests(t, cargoDir), manifests(t, gugetDir)
			if sc.crlf {
				for name, g := range got {
					if !strings.Contains(g, "\r\n") || strings.Count(g, "\n") != strings.Count(g, "\r\n") {
						t.Errorf("%s lost its CRLF line endings:\n%q", name, g)
					}
					got[name] = strings.ReplaceAll(g, "\r\n", "\n")
				}
			}
			diffManifests(t, want, got)
			runRefresh(t, o, a, gugetDir, filepath.Join(gugetDir, sc.ops[0].dir, "Cargo.toml"))
		})
	}
}

// TestOracleAddDefaultRegistry checks that guget follows Cargo's
// registry.default the way cargo add does, naming the registry on the new
// dependency.
func TestOracleAddDefaultRegistry(t *testing.T) {
	o := newOracle(t, "\n[registry]\ndefault = \"fake\"\n")
	base := o.tree(map[string]string{"Cargo.toml": pkgHeader + "\n[dependencies]\nanyhow = \"1\"\n"})
	cargoDir, gugetDir := copyTree(t, base), copyTree(t, base)
	o.mustCargo(t, cargoDir, "add", "log@0.4.20")
	a := o.adapter()
	project := loadAll(t, a, gugetDir)[0]
	changes, err := a.AddDependency(context.Background(), nil, project, "log", "0.4.20", "dependencies")
	if err != nil {
		t.Fatal(err)
	}
	apply(t, changes)
	diffManifests(t, manifests(t, cargoDir), manifests(t, gugetDir))
}

// TestOracleRefusesUnderscoreTables checks that guget refuses the old
// [dev_dependencies] spelling, as cargo add and cargo remove do.
func TestOracleRefusesUnderscoreTables(t *testing.T) {
	o := newOracle(t, "")
	dir := o.tree(map[string]string{"Cargo.toml": pkgHeader + "\n[dev_dependencies]\nrand = \"0.8\"\n"})
	if out, err := o.cargo(dir, "add", "--dev", "log@0.4.20"); err == nil {
		t.Fatalf("cargo add accepted [dev_dependencies]:\n%s", out)
	}
	if out, err := o.cargo(dir, "remove", "--dev", "rand"); err == nil {
		t.Fatalf("cargo remove accepted [dev_dependencies]:\n%s", out)
	}
	a := o.adapter()
	project := loadAll(t, a, dir)[0]
	if _, err := a.AddDependency(context.Background(), nil, project, "log", "0.4.20", "dev-dependencies"); err == nil || !strings.Contains(err.Error(), "dev_dependencies") {
		t.Errorf("add: %v", err)
	}
	if _, err := a.RemoveDependency(context.Background(), nil, project, 0); err == nil || !strings.Contains(err.Error(), "dev_dependencies") {
		t.Errorf("remove: %v", err)
	}
}

// declIndex finds the dependency Load reports for a declaration.
func declIndex(t *testing.T, manifest, key, kind, target string) int {
	t.Helper()
	data, err := os.ReadFile(manifest)
	if err != nil {
		t.Fatal(err)
	}
	m, err := parseManifest(manifest, data)
	if err != nil {
		t.Fatal(err)
	}
	for i, e := range m.deps {
		if e.key == key && e.kind == kind && e.target == target {
			return i
		}
	}
	t.Fatalf("%s declares no %s in %s %s", manifest, key, kind, target)
	return -1
}
