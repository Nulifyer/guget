package main

import (
	"strings"
	"testing"

	text "github.com/nulifyer/guget/internal/ui/text"
)

// selectedDetail is the detail of the row named name, with its runs of
// blanks collapsed.
func selectedDetail(t *testing.T, m *App, name string) string {
	t.Helper()
	m.detail.vp.SetWidth(70)
	return strings.Join(strings.Fields(text.Strip(m.renderDetail(m.packages.rows[rowNamed(t, m, name)]))), " ")
}

// The files table has every declaration u edits with its old and new
// request and, for a pin, the key's row says that it moves: on All
// Projects as in a project.
func TestDetailFilesNameEveryDeclarationAndThePin(t *testing.T) {
	m, root := newEcoFilesApp(t, map[string]string{
		"a-pinned/Cargo.toml": "[package]\nname = \"pinned\"\nversion = \"0.1.0\"\n\n[dependencies]\nserde = \"=1.0.0\"\n",
		"b-free/Cargo.toml":   "[package]\nname = \"free\"\nversion = \"0.1.0\"\n\n[dependencies]\nserde = \"1.0.0\"\n",
	}, map[string][]string{"serde": {"2.0.0", "1.5.0", "1.0.0"}})
	detail := func(projectKey string) string {
		m.selectProjectByKey(projectKey)
		m.rebuildPackageRows()
		return selectedDetail(t, m, "serde")
	}

	all := detail("")
	for _, want := range []string{"2.0.0 major moves pin", "pinned =1.0.0 → =2.0.0 pinned", "free 1.0.0 → 2.0.0"} {
		if !strings.Contains(all, want) {
			t.Errorf("All Projects detail lacks %q:\n%s", want, all)
		}
	}
	pinned := detail(ecoProjectKey(ecoProjectAt(t, m, root, "a-pinned/Cargo.toml")))
	for _, want := range []string{"pinned pinned u a 2.0.0 major moves pin", "Cargo.toml =1.0.0 → =2.0.0"} {
		if !strings.Contains(pinned, want) {
			t.Errorf("pinned project detail lacks %q:\n%s", want, pinned)
		}
	}
	free := detail(ecoProjectKey(ecoProjectAt(t, m, root, "b-free/Cargo.toml")))
	if !strings.Contains(free, "Cargo.toml 1.0.0 → 2.0.0") || strings.Contains(free, "pin") {
		t.Errorf("free project detail:\n%s", free)
	}
}

// An update the package manager makes in the lockfile alone moves the
// lockfile's version and keeps the manifest's request. u's target stays
// inside the requirement here because serde 2.0.0 needs a newer Rust.
func TestDetailFilesShowALockfileMoveKeepsTheManifest(t *testing.T) {
	m, _ := newEcoFilesApp(t, map[string]string{
		"Cargo.toml": moveManifest,
		"Cargo.lock": moveLock,
	}, map[string][]string{"serde": {"2.0.0~x", "1.0.200", "1.0.193", "1.0.190"}})
	got := selectedDetail(t, m, "serde")
	for _, want := range []string{"u 1.0.200 patch", "a 2.0.0 major ! not", "Cargo.toml 1.0.190 Cargo.lock 1.0.193 → 1.0.200 then r"} {
		if !strings.Contains(got, want) {
			t.Errorf("detail lacks %q:\n%s", want, got)
		}
	}
}

// pnpm's install loads the project's .pnpmfile.cjs, and the lockfile's row
// says so.
func TestDetailFilesNameThePnpmfile(t *testing.T) {
	m, _ := newEcoFilesApp(t, map[string]string{
		"web/package.json":   `{"name":"web","packageManager":"pnpm@9.0.0","dependencies":{"lodash":"^4.17.20"}}`,
		"web/pnpm-lock.yaml": "lockfileVersion: '9.0'\n",
		"web/.pnpmfile.cjs":  "module.exports = { hooks: {} }\n",
	}, map[string][]string{"lodash": {"5.0.0", "4.17.21", "4.17.20"}})
	m.selectProjectByKey("")
	m.rebuildPackageRows()
	if got := selectedDetail(t, m, "lodash"); !strings.Contains(got, "runs web/.pnpmfile.cjs") {
		t.Errorf("detail does not name the pnpmfile:\n%s", got)
	}
}
