package main

import (
	"strings"
	"testing"
)

// The detail panel's Updating text names every file u edits and, for a
// pin, says the key asks first: on All Projects as in a project.
func TestDetailUpdateTextNamesEveryFileAndThePin(t *testing.T) {
	m, root := newEcoFilesApp(t, map[string]string{
		"a-pinned/Cargo.toml": "[package]\nname = \"pinned\"\nversion = \"0.1.0\"\n\n[dependencies]\nserde = \"=1.0.0\"\n",
		"b-free/Cargo.toml":   "[package]\nname = \"free\"\nversion = \"0.1.0\"\n\n[dependencies]\nserde = \"1.0.0\"\n",
	}, map[string][]string{"serde": {"2.0.0", "1.5.0", "1.0.0"}})
	explain := func(projectKey string) string {
		m.selectProjectByKey(projectKey)
		m.rebuildPackageRows()
		row := m.packages.rows[rowNamed(t, m, "serde")]
		p := row.eco.project()
		got := m.ecoUpdateExplanation(row.eco, p, p.project.Dependencies[row.eco.refs[0].index])
		return strings.Join(strings.Fields(got), " ")
	}

	all := explain("")
	for _, want := range []string{"in 2 files: a-pinned/Cargo.toml, b-free/Cargo.toml.", "asks first, with Cancel focused", "exact pin =1.0.0 in pinned"} {
		if !strings.Contains(all, want) {
			t.Errorf("All Projects text lacks %q:\n%s", want, all)
		}
	}

	pinned := explain(ecoProjectKey(ecoProjectAt(t, m, root, "a-pinned/Cargo.toml")))
	if !strings.Contains(pinned, "Only Cargo.toml changes.") || !strings.Contains(pinned, "the exact pin =1.0.0.") {
		t.Errorf("pinned project text:\n%s", pinned)
	}
	free := explain(ecoProjectKey(ecoProjectAt(t, m, root, "b-free/Cargo.toml")))
	if !strings.Contains(free, "Only Cargo.toml changes.") || strings.Contains(free, "asks first") {
		t.Errorf("free project text:\n%s", free)
	}
}

// An update the package manager makes in the lockfile alone says so: the
// lockfile moves and the manifest keeps its requirement. u's target stays
// inside the requirement here because serde 2.0.0 needs a newer Rust; the
// move waits for r. The a key, which leaves the requirement, rewrites the
// manifest alone, and r brings the lockfile along.
func TestDetailUpdateTextSaysALockfileMoveKeepsTheManifest(t *testing.T) {
	m, _ := newEcoFilesApp(t, map[string]string{
		"Cargo.toml": moveManifest,
		"Cargo.lock": moveLock,
	}, map[string][]string{"serde": {"2.0.0~x", "1.0.200", "1.0.193", "1.0.190"}})
	row := m.packages.rows[rowNamed(t, m, "serde")]
	p := row.eco.project()
	got := strings.Join(strings.Fields(m.ecoUpdateExplanation(row.eco, p, p.project.Dependencies[row.eco.refs[0].index])), " ")
	for _, want := range []string{
		"Press u to move Cargo.lock to 1.0.200 with the next r; Cargo.toml stays 1.0.190.",
		"Press a to rewrite 1.0.190 to 2.0.0. Only Cargo.toml changes. Then r runs cargo update --workspace && cargo fetch to update Cargo.lock.",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("text lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "u to rewrite") {
		t.Errorf("text says u rewrites the manifest:\n%s", got)
	}
}

// pnpm's install loads the project's .pnpmfile.cjs, and the Updating text
// says so where it names the command r runs.
func TestDetailUpdateTextNamesThePnpmfile(t *testing.T) {
	m, _ := newEcoFilesApp(t, map[string]string{
		"web/package.json":   `{"name":"web","packageManager":"pnpm@9.0.0","dependencies":{"lodash":"^4.17.20"}}`,
		"web/pnpm-lock.yaml": "lockfileVersion: '9.0'\n",
		"web/.pnpmfile.cjs":  "module.exports = { hooks: {} }\n",
	}, map[string][]string{"lodash": {"5.0.0", "4.17.21", "4.17.20"}})
	m.selectProjectByKey("")
	m.rebuildPackageRows()
	row := m.packages.rows[rowNamed(t, m, "lodash")]
	p := row.eco.project()
	got := strings.Join(strings.Fields(m.ecoUpdateExplanation(row.eco, p, p.project.Dependencies[row.eco.refs[0].index])), " ")
	if !strings.Contains(got, "pnpm runs the project's web/.pnpmfile.cjs to do it.") {
		t.Errorf("text does not name the pnpmfile:\n%s", got)
	}
}
