package main

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	ui "github.com/nulifyer/guget/internal/ui"
)

// An npm peerDependencies range is a hold that no update rewrites, inside its
// range or past it, until the user agrees: v, --version, or --include-pinned.

var peerVersions = peerDocs{"a": {{"1.0.0", ""}, {"1.0.5", ""}, {"2.0.0", ""}}}

func TestPeerRangeIsAHold(t *testing.T) {
	one := func(rest string) bulkCase {
		return bulkCase{file: "one/package.json", npm: peerVersions, files: map[string]string{"one/package.json": packageJSON("one", rest)}}
	}
	named := func(name string, tc bulkCase, moves ...string) bulkCase {
		tc.name, tc.moves = name, moves
		return tc
	}
	both := one(`"dependencies":{"a":"^1.0.0"},"peerDependencies":{"a":"^1.0.0"}`)
	only := one(`"peerDependencies":{"a":"^1.0.0"}`)
	inside := one(`"dependencies":{"a":"~1.0.0"},"peerDependencies":{"a":"^1.0.0"}`)
	inside.npm = peerDocs{"a": {{"1.0.0", ""}, {"1.0.5", ""}}}
	newest := only
	newest.npm = inside.npm
	cases := []singleCase{
		{pkg: "a", flagged: []string{"one a ^2.0.0"}, bulkCase: named("dependency and peer", both, "one a ^2.0.0")},
		{pkg: "a", bulkCase: named("the peer stays inside its range too", inside, "one a ~1.0.5")},
		{pkg: "a", pinned: true, bulkCase: named("only a peer", only, "one a ^2.0.0")},
		{pkg: "a", bulkCase: named("only a peer, nothing newer past it", newest)},
		{pkg: "a", version: "2.0.0", pinned: true, bulkCase: named("v on a dependency and peer", both, "one a ^2.0.0")},
		{pkg: "a", version: "1.0.5", bulkCase: named("v inside the peer's range", only, "one a ^1.0.5")},
	}
	for _, tool := range []string{"pnpm@10.4.0", "yarn@1.22.22", "bun@1.3.0"} {
		of := `"packageManager":"` + tool + `",`
		cases = append(cases,
			singleCase{pkg: "a", flagged: []string{"one a ^2.0.0"}, bulkCase: named(tool+" dependency and peer", one(of+`"devDependencies":{"a":"^1.0.0"},"peerDependencies":{"a":"^1.0.0"}`), "one a ^2.0.0")},
			singleCase{pkg: "a", pinned: true, bulkCase: named(tool+" only a peer", one(of+`"peerDependencies":{"a":"^1.0.0"}`), "one a ^2.0.0")})
	}
	testSingleCases(t, cases, nil)
}

const peerOfTwo = `{
  "name": "web",
  "dependencies": {
    "react": "^17.0.0"
  },
  "peerDependencies": {
    "react": "^17.0.0",
    "vue": ">=3.0.0"
  }
}
`

var peerOfTwoDocs = peerDocs{"react": {{"17.0.0", ""}, {"17.0.2", ""}, {"19.3.1", ""}}, "vue": {{"3.0.0", ""}, {"3.5.0", ""}}}

// The manifest shows which section moved, and that the counts say what stays.
func TestPeerRangeStaysBesideItsDependency(t *testing.T) {
	npmRegistryWith(t, peerOfTwoDocs)
	moved := strings.Replace(peerOfTwo, `"^17.0.0"`, `"^19.3.1"`, 1)
	for _, tc := range []struct {
		args []string
		code ExitCode
		want string
		says string
	}{
		{[]string{"update"}, ExitSuccess, moved, "1 outdated pinned range(s) left unchanged"},
		{[]string{"update", "react"}, ExitSuccess, moved, ""},
		{[]string{"update", "react", "--kind", "peerDependencies"}, ExitRefused, peerOfTwo, "--include-pinned"},
		{[]string{"update", "react", "--version", "19.3.1"}, ExitRefused, peerOfTwo, "--include-pinned"},
		{[]string{"update", "react", "--version", "19.3.1", "--include-pinned"}, ExitSuccess, strings.ReplaceAll(peerOfTwo, "^17.0.0", "^19.3.1"), ""},
		{[]string{"update", "--include-pinned"}, ExitSuccess, strings.ReplaceAll(peerOfTwo, "^17.0.0", "^19.3.1"), ""},
	} {
		root := t.TempDir()
		path := filepath.Join(root, "package.json")
		mustWriteFile(t, path, peerOfTwo)
		code, _, stderr := runHermetic(t, append(tc.args, "--project", root)...)
		if got := readFile(t, path); code != tc.code || got != tc.want || !strings.Contains(stderr, tc.says) {
			t.Errorf("%v: exit %d, wrote:\n%s%s", tc.args, code, got, stderr)
		}
	}
}

// Ctrl+U counts the peer as pinned, its row has the pin tag, and list says it
// is held.
func TestPeerRangeIsShownAsPinned(t *testing.T) {
	m, root := newEcoTestApp(t, map[string]string{"web/package.json": peerOfTwo}, map[string]ecosystem.Assessment{
		"react": {Versions: npmVersions("19.3.1", "17.0.2", "17.0.0")}, "vue": {Versions: npmVersions("3.5.0", "3.0.0")}})
	m.selectProjectByKey(ecoProjectKey(m.eco.projects[0]))
	m.rebuildPackageRows()
	tags := map[string]string{}
	for _, row := range m.packages.rows {
		if row.eco != nil {
			tags[row.eco.Dep.Kind+" "+row.name] = currentVersionText(row)
		}
	}
	if tags["peerDependencies react"] != "^17.0.0 pin" || strings.Contains(tags["dependencies react"]+tags["peerDependencies vue"], "pin") {
		t.Errorf("Requested shows %q", tags)
	}
	m.send = nil
	afterSettle(m, m.HandleEvent(ctrl('u')))
	if plan := m.confirmShown.plan; !m.confirmShown.active || len(plan.rows) != 1 || plan.pinned != 1 {
		t.Fatalf("ctrl+u plan %+v: %q", m.confirmShown.plan, m.ctx.StatusLine)
	}
	executeActionCmd(t, m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'y'})))
	if data := webManifest(t, root); data != strings.Replace(peerOfTwo, `"^17.0.0"`, `"^19.3.1"`, 1) {
		t.Errorf("ctrl+u wrote:\n%s", data)
	}
	npmRegistryWith(t, peerOfTwoDocs)
	_, stdout, _ := runHermetic(t, "list", "--project", root, "--format", "json")
	if n := strings.Count(stdout, `"held": true`); n != 2 {
		t.Errorf("list has %d held rows:\n%s", n, stdout)
	}
}

// The version another section installs is not the one the peer range is at:
// the range is still behind, and --include-pinned moves it.
func TestPeerRangeBehindTheInstalledVersion(t *testing.T) {
	npmRegistryWith(t, peerVersions)
	root := t.TempDir()
	path := filepath.Join(root, "package.json")
	mustWriteFile(t, path, `{"name":"one","dependencies":{"a":"^2.0.0"},"peerDependencies":{"a":"^1.0.0"}}`)
	mustWriteFile(t, filepath.Join(root, "package-lock.json"), `{"name":"one","lockfileVersion":3,"requires":true,"packages":{"":{"name":"one","dependencies":{"a":"^2.0.0"},"peerDependencies":{"a":"^1.0.0"}},"node_modules/a":{"version":"2.0.0"}}}`)
	code, _, stderr := runHermetic(t, "update", "--project", root)
	if code != ExitSuccess || !strings.Contains(stderr, "1 outdated pinned range(s) left unchanged") {
		t.Errorf("update: exit %d: %s", code, stderr)
	}
	code, _, stderr = runHermetic(t, "update", "a", "--include-pinned", "--project", root)
	if got := readFile(t, path); code != ExitSuccess || !strings.Contains(got, `"peerDependencies":{"a":"^2.0.0"}`) {
		t.Errorf("update a --include-pinned: exit %d: %s\n%s", code, stderr, got)
	}
}

// A peer that takes its range from a catalog follows the entry, which moves as
// it does for a dependency.
func TestPeerFromACatalogFollowsIt(t *testing.T) {
	npmRegistryWith(t, peerVersions)
	manifest := packageJSON("one", `"devDependencies":{"a":"catalog:"},"peerDependencies":{"a":"catalog:"}`)
	for _, args := range [][]string{{"update"}, {"update", "a"}} {
		root := t.TempDir()
		mustWriteFile(t, filepath.Join(root, "package.json"), `{"name":"root"}`)
		mustWriteFile(t, filepath.Join(root, "pnpm-workspace.yaml"), "packages:\n  - one\ncatalog:\n  a: ^1.0.0\n")
		mustWriteFile(t, filepath.Join(root, "one", "package.json"), manifest)
		code, _, stderr := runHermetic(t, append(args, "--project", root)...)
		if code != ExitSuccess || !strings.Contains(readFile(t, filepath.Join(root, "pnpm-workspace.yaml")), "a: ^2.0.0") || readFile(t, filepath.Join(root, "one", "package.json")) != manifest {
			t.Errorf("%v: exit %d: %s", args, code, stderr)
		}
	}
}
