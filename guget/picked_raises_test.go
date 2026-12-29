package main

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ui"
)

// A version picked with --version or v goes into the declaration as named, and
// the lockfile holds it, the same in every ecosystem.

// pickRow is one ecosystem's declaration, and what a picked version inside its
// range makes of it.
type pickRow struct {
	name, pkg, version string
	project            func(*testing.T) (root, lockfile string)
	manifest           string
	declares, holds    string // in the manifest and the lockfile afterwards
}

func pickRows() []pickRow {
	idna := func(tool, spec string) func(*testing.T) (string, string) {
		return func(t *testing.T) (string, string) {
			return idnaProject(t, tool, spec, "3.22", "3.6", "3.7", "3.8", "3.22")
		}
	}
	semver := func(lock string) func(*testing.T) (string, string) {
		return func(t *testing.T) (string, string) {
			root, lockfile := semverProject(t, lock)
			for _, path := range []string{filepath.Join(root, "package.json"), lockfile} {
				mustWriteFile(t, path, strings.ReplaceAll(readFile(t, path), "^7.6.0", "^7.0.0"))
			}
			return root, lockfile
		}
	}
	log := func(spec string) func(*testing.T) (string, string) {
		return func(t *testing.T) (string, string) {
			root, lockfile := logProject(t)
			useCrateIndex(t, root, "log", "0.4.17", "0.4.20", "0.4.25", "0.4.35")
			manifest := filepath.Join(root, "Cargo.toml")
			mustWriteFile(t, manifest, strings.Replace(readFile(t, manifest), "0.4.20", spec, 1))
			return root, lockfile
		}
	}
	return []pickRow{
		{"npm", "semver", "7.6.0", semver("package-lock.json"), "package.json", `"^7.6.0"`, "semver-7.6.0.tgz"},
		{"pnpm", "semver", "7.6.0", semver("pnpm-lock.yaml"), "package.json", `"^7.6.0"`, "semver@7.6.0"},
		{"yarn", "semver", "7.6.0", semver("yarn.lock"), "package.json", `"^7.6.0"`, `version "7.6.0"`},
		{"bun", "semver", "7.6.0", semver("bun.lock"), "package.json", `"^7.6.0"`, "semver@7.6.0"},
		{"poetry", "idna", "3.7", idna("poetry", ">=3.6"), "pyproject.toml", `"idna>=3.7"`, `version = "3.7"`},
		{"pdm", "idna", "3.7", idna("pdm", ">=3.6"), "pyproject.toml", `"idna>=3.7"`, `version = "3.7"`},
		{"uv", "idna", "3.7", idna("uv", ">=3.6"), "pyproject.toml", `"idna>=3.7"`, `version = "3.7"`},
		{"cargo", "log", "0.4.25", log("0.4.20"), "Cargo.toml", `log = "0.4.25"`, `version = "0.4.25"`},
		// A hold keeps its form, and one that says the version already stays.
		{"uv, a wildcard", "idna", "3.7", idna("uv", "==3.*"), "pyproject.toml", `"idna==3.*"`, `version = "3.7"`},
		{"cargo, a wildcard", "log", "0.4.25", log("0.4.*"), "Cargo.toml", `log = "0.4.*"`, `version = "0.4.25"`},
		{"cargo, a tilde", "log", "0.4.25", log("~0.4.20"), "Cargo.toml", `log = "~0.4.25"`, `version = "0.4.25"`},
		{"cargo, no form to rewrite", "log", "0.4.25", log(">=0.4.17, <0.5"), "Cargo.toml", `log = ">=0.4.17, <0.5"`, `version = "0.4.25"`},
	}
}

func TestAPickInsideTheRangeRaisesItsFloor(t *testing.T) {
	for _, c := range pickRows() {
		t.Run(c.name, func(t *testing.T) {
			root, lockfile := c.project(t)
			manifest := filepath.Join(root, c.manifest)
			edited := !strings.Contains(readFile(t, manifest), c.declares)
			code, stdout, stderr := runHermetic(t, "update", c.pkg, "--version", c.version, "--project", root, "--format", "json")
			if code != ExitSuccess {
				t.Fatalf("code %d: %s", code, stderr)
			}
			if got := readFile(t, manifest); !strings.Contains(got, c.declares) {
				t.Errorf("%s does not declare %s:\n%s", c.manifest, c.declares, got)
			}
			if got := readFile(t, lockfile); !strings.Contains(got, c.holds) {
				t.Errorf("%s does not hold %s:\n%s", filepath.Base(lockfile), c.holds, got)
			}
			want := filepath.Base(lockfile) + " update lockfile " + c.pkg + " " + c.version
			if edited {
				want = c.manifest + " update version " + c.pkg + " " + c.version + " | " + want
			}
			if got := planSummary(decodePlan(t, stdout)); got != want {
				t.Errorf("rows %s, want %s", got, want)
			}
		})
	}
}

// v writes what --version writes.
func TestAVersionPickedInTheTUIRaisesTheFloor(t *testing.T) {
	for _, c := range pickRows() {
		if c.name != "uv" && c.name != "cargo" {
			continue
		}
		t.Run(c.name, func(t *testing.T) {
			root, lockfile := c.project(t)
			g := newGoldenApp(t, root, 200, 40)
			g.m.focus = focusPackages
			g.selectPackage(c.pkg)
			g.run(g.m.applyEcoVersion(selectedRow(g.m), c.version, scopeSelected))
			g.settle()
			if g.m.confirmUpdate.active {
				g.handle(ui.KeyPress(ui.Key{Code: 'y', Text: "y"}))
				g.settle()
			}
			if got := readFile(t, filepath.Join(root, c.manifest)); !strings.Contains(got, c.declares) {
				t.Errorf("status %q, manifest:\n%s", g.m.ctx.StatusLine, got)
			}
			if got := readFile(t, lockfile); !strings.Contains(got, c.holds) {
				t.Errorf("status %q, lockfile:\n%s", g.m.ctx.StatusLine, got)
			}
		})
	}
}

// Without a version, an update inside the range is the tool's own move, and
// the declaration stays.
func TestAnUpdateWithoutAVersionKeepsTheFloor(t *testing.T) {
	for _, c := range pickRows() {
		if c.name != "uv" && c.name != "cargo" {
			continue
		}
		t.Run(c.name, func(t *testing.T) {
			for _, args := range [][]string{{"update", c.pkg}, {"update"}} {
				root, lockfile := c.project(t)
				manifest, newest := filepath.Join(root, c.manifest), map[string]string{"uv": "3.22", "cargo": "0.4.35"}[c.name]
				if c.name == "uv" {
					// Locked below the newest.
					mustWriteFile(t, lockfile, strings.ReplaceAll(readFile(t, lockfile), "3.22", "3.8"))
				} else {
					mustWriteFile(t, lockfile, strings.ReplaceAll(readFile(t, lockfile), "0.4.35", "0.4.25"))
				}
				before := readFile(t, manifest)
				code, stdout, stderr := runHermetic(t, append(args, "--project", root, "--format", "json")...)
				if got := planSummary(decodePlan(t, stdout)); code != ExitSuccess || got != filepath.Base(lockfile)+" update lockfile "+c.pkg+" "+newest {
					t.Errorf("%q: code %d, rows %q: %s", args, code, got, stderr)
				}
				if readFile(t, manifest) != before {
					t.Errorf("%q changed %s", args, c.manifest)
				}
			}
		})
	}
}

// Where guget leaves the lockfile to cargo, the declaration takes the picked
// version and a warning names cargo's command that locks exactly it, which
// --restore runs: a restore alone would take the newest.
func TestAPickLeftToTheToolIsLockedByItsOwnMove(t *testing.T) {
	resetEcosystemsAfter(t)
	for _, restore := range []bool{false, true} {
		root, calls := cargoMoveWorkspace(t, "record")
		useCrateIndex(t, root, "serde", "1.0.190", "1.0.193", "1.0.195", "1.0.200")
		args := []string{"update", "serde", "--version", "1.0.195", "--project", root, "--file", "Cargo.toml", "--format", "json"}
		if restore {
			args = append(args, "--restore")
		}
		code, stdout, stderr := runHermetic(t, args...)
		doc := decodePlan(t, stdout)
		if code != ExitSuccess || !strings.Contains(readFile(t, filepath.Join(root, "Cargo.toml")), `serde = "1.0.195"`) {
			t.Errorf("restore %t: code %d: %s", restore, code, stderr)
		}
		move := []string{"cargo update --workspace", "cargo update -p serde@1 --precise 1.0.195"}
		runs := recordedCalls(t, calls)
		if restore {
			if len(runs) != 4 || !strings.HasSuffix(runs[0], move[0]) || !strings.HasSuffix(runs[1], move[1]) {
				t.Errorf("cargo ran %q", runs)
			}
			continue
		}
		if got := planSummary(doc); got != "Cargo.toml update version serde 1.0.195" || len(runs) != 0 {
			t.Errorf("rows %q, cargo ran %q", got, runs)
		}
		if !slices.Contains(doc.Warnings, "restore alone may lock another serde than 1.0.195; to lock 1.0.195, run: "+strings.Join(move, " && ")) {
			t.Errorf("warnings %q", doc.Warnings)
		}
		if len(doc.LockfilesBehind) != 1 || !doc.LockfilesBehind[0].Edited || len(doc.LockfilesBehind[0].PendingMoves) != 0 {
			t.Errorf("lockfilesBehind %+v", doc.LockfilesBehind)
		}
	}
}
