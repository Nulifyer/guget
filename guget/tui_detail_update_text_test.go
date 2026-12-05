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
