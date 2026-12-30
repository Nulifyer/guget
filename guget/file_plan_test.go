package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/npm"
	"github.com/nulifyer/guget/internal/edit"
	ui "github.com/nulifyer/guget/internal/ui"
)

// tallyAdapter is npm with one more edit in each update: it adds the
// declaration's index to package.json's "edits", so any two updates of one
// manifest edit the same place.
type tallyAdapter struct{ *npm.Adapter }

var tallyText = regexp.MustCompile(`"edits": "([^"]*)`)

func (a tallyAdapter) UpdateVersion(ctx context.Context, pending []edit.Change, p ecosystem.Project, i int, version string) (ecosystem.Update, error) {
	u, err := a.Adapter.UpdateVersion(ctx, pending, p, i, version)
	if err != nil || len(u.Changes) == 0 {
		return u, err
	}
	c := u.Changes[0]
	after := tallyText.ReplaceAll(c.After, fmt.Appendf(nil, `"edits": "${1} %d`, i))
	u.Changes[0], err = edit.NewChange(c.Path, c.Before, after)
	return u, err
}

// tallyManifest is a package.json that declares react twice, and vue.
const tallyManifest = `{
  "name": "app",
  "edits": "%s",
  "dependencies": {"react": "%s", "vue": "%s"},
  "devDependencies": {"react": "%s"}
}
`

// tallyWorkspace is tallyManifest at 1.0.0, a registry whose latest is
// 1.3.0, and tallyAdapter as the one adapter.
func tallyWorkspace(t *testing.T) (root, manifest string) {
	t.Helper()
	isolateEcosystemHome(t)
	registry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch name := strings.TrimPrefix(r.URL.Path, "/"); {
		case r.Method == http.MethodPost:
			io.Copy(io.Discard, r.Body)
			io.WriteString(w, `{}`)
		case name == "react" || name == "vue":
			fmt.Fprintf(w, `{"name":%q,"dist-tags":{"latest":"1.3.0"},"versions":{"1.0.0":{},"1.3.0":{}}}`, name)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(registry.Close)
	t.Setenv("npm_config_registry", registry.URL+"/")
	old := cliEcosystemAdapters
	cliEcosystemAdapters = func() []ecosystem.Adapter {
		var out []ecosystem.Adapter
		for _, a := range newEcosystemAdapters() {
			if n, ok := a.(*npm.Adapter); ok {
				a = tallyAdapter{n}
			}
			out = append(out, a)
		}
		return out
	}
	t.Cleanup(func() { cliEcosystemAdapters = old })
	root = filepath.Join(t.TempDir(), "tally")
	manifest = filepath.Join(root, "package.json")
	mustWriteFile(t, manifest, fmt.Sprintf(tallyManifest, "of", "1.0.0", "1.0.0", "1.0.0"))
	return root, manifest
}

// u and update PACKAGE write every declaration of a package in a file at
// once, also when their edits overlap.
func TestUpdateWritesOverlappingDeclarationsInOneRun(t *testing.T) {
	want := fmt.Sprintf(tallyManifest, "of 0 2", "1.3.0", "1.0.0", "1.3.0")
	t.Run("tui", func(t *testing.T) {
		root, manifest := tallyWorkspace(t)
		g := newGoldenApp(t, root, 140, 40)
		g.selectProject("All Projects")
		g.m.focus = focusPackages
		g.m.selectPackageByName("react")
		g.handleKey("u")
		g.settle()
		if got := readFile(t, manifest); got != want {
			t.Errorf("package.json:\n%s\nstatus %q", got, g.m.ctx.StatusLine)
		}
		if status := g.m.ctx.StatusLine; !strings.Contains(status, "Updated react to 1.3.0") || strings.Contains(status, "again") {
			t.Errorf("status %q", status)
		}
	})
	t.Run("cli", func(t *testing.T) {
		root, manifest := tallyWorkspace(t)
		code, stdout, stderr := runHermetic(t, "update", "react", "--all", "--project", root)
		if got := readFile(t, manifest); code != ExitSuccess || got != want || strings.Contains(stderr, "again") {
			t.Errorf("code %d, package.json:\n%s\nstdout %s\nstderr %s", code, got, stdout, stderr)
		}
	})
}

// One Ctrl+U writes every package of a file, also when their edits overlap.
func TestCtrlUWritesOverlappingUpdatesInOnePress(t *testing.T) {
	root, manifest := tallyWorkspace(t)
	g := newGoldenApp(t, root, 140, 40)
	g.selectProject("All Projects")
	g.m.focus = focusPackages
	g.run(afterSettle(g.m, g.m.HandleEvent(ctrl('u'))))
	g.handle(ui.KeyPress(ui.Key{Code: 'y'}))
	g.pumpUntil("the run", 15*time.Second, func() bool { return g.m.shown == nil })
	g.settle()
	if got := readFile(t, manifest); got != fmt.Sprintf(tallyManifest, "of 0 2 1", "1.3.0", "1.3.0", "1.3.0") {
		t.Errorf("package.json:\n%s", got)
	}
	if status := untimed(g.m.ctx.StatusLine); !strings.HasPrefix(status, "✓ Updated 2 packages (npm 2)") {
		t.Errorf("status %q", status)
	}
}

// A package a NuGet project references in many places is one wide edit,
// with another package's reference inside it: one Ctrl+U writes both.
func TestCtrlUWritesANuGetPackageAmongAnothersPlaces(t *testing.T) {
	const places = 50
	project := func(a, b string) string {
		var s strings.Builder
		s.WriteString("<Project Sdk=\"Microsoft.NET.Sdk\">\n  <PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup>\n")
		for i := range places {
			if i == places/2 {
				fmt.Fprintf(&s, "  <ItemGroup><PackageReference Include=\"B\" Version=\"%s\" /></ItemGroup>\n", b)
			}
			fmt.Fprintf(&s, "  <ItemGroup Condition=\"Exists('$(Unknown%d)/x')\"><PackageReference Include=\"A\" Version=\"%s\" /></ItemGroup>\n", i, a)
		}
		return s.String() + "</Project>\n"
	}
	m, messages, path := newActionTestAppFeed(t, project("1.0.0", "1.0.0"), []goldenFeedPackage{
		{id: "A", versions: []goldenFeedVersion{{version: "1.0.0"}, {version: "2.3.4"}}},
		{id: "B", versions: []goldenFeedVersion{{version: "1.0.0"}, {version: "2.3.4"}}},
	})
	m.rebuildPackageRows()
	afterSettle(m, m.HandleEvent(ctrl('u')))
	executeActionCmd(t, m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'y'})))
	finishActionReload(t, m, messages)
	executeActionCmd(t, m, m.settleShown())
	if got := readFile(t, path); got != project("2.3.4", "2.3.4") {
		t.Errorf("status %q, project:\n%s", m.ctx.StatusLine, got)
	}
}

// U on a central package moves its one entry and leaves nothing for
// another press: Directory.Packages.props lists the same entry over.
func TestUOnACentralPackageLeavesNothingBehind(t *testing.T) {
	m, messages, root := newActionTestAppFiles(t, map[string]string{
		"Directory.Packages.props": "<Project>\n  <PropertyGroup><ManagePackageVersionsCentrally>true</ManagePackageVersionsCentrally></PropertyGroup>\n  <ItemGroup><PackageVersion Include=\"Db\" Version=\"1.0.0\" /></ItemGroup>\n</Project>\n",
		"A/A.csproj":               "<Project Sdk=\"Microsoft.NET.Sdk\"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include=\"Db\" /></ItemGroup></Project>\n",
	}, []goldenFeedPackage{{id: "Db", versions: []goldenFeedVersion{{version: "1.0.0"}, {version: "2.0.0"}}}})
	m.selectProjectByKey("")
	m.rebuildPackageRows()
	m.focus = focusPackages
	m.selectPackageByName("Db")
	executeActionCmd(t, m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'U', Text: "U"})))
	finishActionReload(t, m, messages)
	if props := readFile(t, filepath.Join(root, "Directory.Packages.props")); !strings.Contains(props, `Include="Db" Version="2.0.0"`) {
		t.Errorf("Directory.Packages.props:\n%s", props)
	}
	if status := m.ctx.StatusLine; status != "✓ Updated Db to 2.0.0 (1 file); r restores" {
		t.Errorf("status %q", status)
	}
}

// catalogProject declares each of names, at 1.0.0, from entries of file
// (catalogAdapter): "name" from its own, "name=entry" from entry.
func catalogProject(file, manifest string, adapter ecosystem.Adapter, names ...string) *ecoProject {
	p := &ecoProject{adapter: adapter, project: ecosystem.Project{Ecosystem: ecosystem.Maven, Name: manifest, Manifest: filepath.Join(filepath.Dir(file), manifest)}}
	for _, name := range names {
		name, entry, shared := strings.Cut(name, "=")
		if !shared {
			entry = name
		}
		p.project.Dependencies = append(p.project.Dependencies, ecosystem.Dependency{Name: name, Spec: "1.0.0", EffectiveSpec: "1.0.0",
			VersionOwner: file, Via: ecosystem.ViaCatalog, VersionRef: entry, Edit: ecosystem.EditSupport{Supported: true}})
	}
	return p
}

// Two updates that set one entry to different versions: a run of several
// packages leaves out the second alone, and says why; one update that does
// both writes nothing.
func TestUpdatesOfOneEntryToTwoVersions(t *testing.T) {
	const disk = "\nv: 1.0.0\nc: 1.0.0\n"
	const conflict = "v in versions is already being set to 2.0.0 and cannot also be set to 3.0.0"
	file := filepath.Join(t.TempDir(), "versions")
	mustWriteFile(t, file, disk)
	p := catalogProject(file, "build.gradle", catalogAdapter{}, "a=v", "b=v", "c")
	moves := func(ref int, version string) shownItem {
		return shownItem{up: ecoUpdate{edited: []ecoRef{{p, ref}}, versions: []string{version}}}
	}

	m, _, _ := newActionTestApp(t, "")
	m.eco.projects = []*ecoProject{p}
	effect := m.applyEcoUpdate(ecoUpdate{edited: []ecoRef{{p, 2}, {p, 0}, {p, 1}}, versions: []string{"4.0.0", "2.0.0", "3.0.0"}}, "a", "2.0.0", false)
	if result, ok := effect().(writeResultMsg); !ok || result.problem != conflict || result.written != 0 {
		t.Errorf("one update: %+v", result)
	}
	if got := readFile(t, file); got != disk {
		t.Errorf("a refused update wrote:\n%s", got)
	}

	msg := writeShownBatch(t.Context(), []shownItem{moves(0, "2.0.0"), moves(1, "3.0.0"), moves(2, "4.0.0")}, m.eco.projects)
	if len(msg.refused) != 1 || msg.refused[1] != conflict || len(msg.failed) != 0 {
		t.Errorf("refused %v, failed %v", msg.refused, msg.failed)
	}
	if got := readFile(t, file); got != "\nv: 2.0.0\nc: 4.0.0\n" {
		t.Errorf("wrote:\n%s", got)
	}
}

// staleAdapter is catalogAdapter whose update to 6.6.6 changes stale on
// disk, as another program does while a run is planned.
type staleAdapter struct {
	catalogAdapter
	stale string
}

func (a staleAdapter) UpdateVersion(ctx context.Context, pending []edit.Change, p ecosystem.Project, i int, version string) (ecosystem.Update, error) {
	if version == "6.6.6" {
		if err := os.WriteFile(a.stale, []byte("\nother: 1\n"), 0o644); err != nil {
			return ecosystem.Update{}, err
		}
	}
	return a.catalogAdapter.UpdateVersion(ctx, pending, p, i, version)
}

// A package whose save fails in one transaction is left out of the next
// ones, whose other packages are written without its edits.
func TestBatchLeavesAFailedPackageOutOfLaterFiles(t *testing.T) {
	dir := t.TempDir()
	one, two := filepath.Join(dir, "one"), filepath.Join(dir, "two")
	mustWriteFile(t, one, "\na: 1.0.0\n")
	mustWriteFile(t, two, "\na: 1.0.0\nb: 1.0.0\n")
	adapter := staleAdapter{stale: one}
	p, q := catalogProject(one, "p.gradle", adapter, "a"), catalogProject(two, "q.gradle", adapter, "a", "b")
	msg := writeShownBatch(t.Context(), []shownItem{
		{up: ecoUpdate{edited: []ecoRef{{p, 0}, {q, 0}}, versions: []string{"2.0.0", "2.0.0"}}},
		{up: ecoUpdate{edited: []ecoRef{{q, 1}}, versions: []string{"6.6.6"}}},
	}, []*ecoProject{p, q})
	if len(msg.failed) != 1 || !strings.Contains(msg.failed[0], "save failed") || len(msg.refused) != 0 {
		t.Errorf("failed %v, refused %v", msg.failed, msg.refused)
	}
	if got := readFile(t, two); got != "\na: 1.0.0\nb: 6.6.6\n" {
		t.Errorf("two:\n%s", got)
	}
}

// A Go update planned after one that adds a requirement reports what it
// raises itself, not what the first did.
func TestUpdateReportsOnlyItsOwnRaises(t *testing.T) {
	isolateEcosystemHome(t)
	const head = "\n\ngo 1.22\n"
	serveGoModules(t, map[string]string{
		"a@v1.0.0": "module example.com/a" + head,
		"a@v1.1.0": "module example.com/a" + head + "\nrequire example.com/x v1.0.0\n",
		"c@v1.0.0": "module example.com/c" + head,
		"c@v1.1.0": "module example.com/c" + head + "\nrequire example.com/s v1.1.0\n",
		"s@v1.0.0": "module example.com/s" + head,
		"s@v1.1.0": "module example.com/s" + head,
		"x@v1.0.0": "module example.com/x" + head,
	}, map[string]string{"a": "v1.1.0", "c": "v1.1.0", "s": "v1.1.0", "x": "v1.0.0"})
	root := t.TempDir()
	mustWriteFile(t, filepath.Join(root, "go.mod"), "module example.com/app\n\ngo 1.22\n\nrequire (\n\texample.com/a v1.0.0\n\texample.com/c v1.0.0\n)\n\nrequire example.com/s v1.0.0 // indirect\n")
	mustWriteFile(t, filepath.Join(root, "main.go"), "package main\n\nimport (\n\t_ \"example.com/a\"\n\t_ \"example.com/c\"\n)\n\nfunc main() {}\n")
	g := newGoldenApp(t, root, 140, 40)
	p := g.m.eco.projects[0]
	files := &filePlan{}
	for _, tc := range []struct{ name, raises string }{
		{"example.com/a", "adds example.com/x v1.0.0"},
		{"example.com/c", "raises example.com/s to v1.1.0"},
	} {
		up := ecoUpdate{deferLocks: true}
		for i, d := range p.project.Dependencies {
			if d.Name == tc.name {
				up.edited, up.versions = []ecoRef{{p, i}}, []string{"v1.1.0"}
			}
		}
		if err := up.makeChanges(t.Context(), files); err != nil {
			t.Fatal(err)
		}
		if got := raisesNote(p.adapter, up.changes, tc.name); got != tc.raises {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.raises)
		}
	}
	if len(files.pending) != 1 || !strings.Contains(string(files.pending[0].After), "example.com/x v1.0.0") || !strings.Contains(string(files.pending[0].After), "example.com/s v1.1.0") {
		t.Errorf("pending %+v", files.pending)
	}
}
