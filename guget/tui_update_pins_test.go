package main

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	ui "github.com/nulifyer/guget/internal/ui"
	text "github.com/nulifyer/guget/internal/ui/text"
)

// newEcoFilesApp is the action test app (one NuGet project) plus the
// manifests in files, loaded by the real adapters and given the published
// versions in versions instead of registry data. Paths in files are
// relative to the workspace root.
func newEcoFilesApp(t *testing.T, files map[string]string, versions map[string][]string) (*App, string) {
	t.Helper()
	m, _, project := newActionTestApp(t, "")
	root := filepath.Dir(project)
	var manifests []string
	for name, content := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		mustWriteFile(t, path, content)
		if strings.HasSuffix(name, ".lock") || strings.HasSuffix(name, "-lock.json") || strings.HasSuffix(name, "-lock.yaml") || strings.HasPrefix(filepath.Base(name), ".") {
			continue // a lockfile or a tool's own file beside a manifest
		}
		manifests = append(manifests, path)
	}
	load := loadEcosystemProjects(root, newEcosystemAdapters(), manifests, nil, false)
	for _, warning := range load.warnings {
		if !strings.Contains(warning, "has no Cargo.lock") {
			t.Fatalf("load warning: %s", warning)
		}
	}
	var loaded []*ecoProject
	for i, adapter := range load.adapters {
		for _, project := range load.projects[i] {
			p := &ecoProject{adapter: adapter, project: project}
			for _, dep := range project.Dependencies {
				p.assessments = append(p.assessments, ecosystem.Assessment{Versions: markedVersions(adapter.Versioning(), versions[dep.Name]...)})
			}
			loaded = append(loaded, p)
		}
	}
	if len(loaded) != len(manifests) {
		t.Fatalf("loaded %d projects from %d manifests", len(loaded), len(manifests))
	}
	offline(loaded)
	m.eco.projects = arrangeEcoProjects(loaded)
	m.projects.cursor = 0
	m.refreshProjectItems()
	m.rebuildPackageRows()
	m.focus = focusPackages
	return m, root
}

// markedVersions is published, where a "~x" suffix marks a version the
// project's platform cannot use (a newer Rust, Node.js, or Python).
func markedVersions(v ecosystem.Versioning, specs ...string) []ecosystem.PublishedVersion {
	versions := make([]string, len(specs))
	for i, spec := range specs {
		versions[i], _, _ = strings.Cut(spec, "~")
	}
	out := published(v, versions...)
	for i, spec := range specs {
		if strings.HasSuffix(spec, "~x") {
			out[i].Compat, out[i].Reason = ecosystem.Incompatible, versions[i]+" needs a newer runtime"
		}
	}
	return out
}

// ecoProjectAt is the loaded project whose manifest is root/name.
func ecoProjectAt(t *testing.T, m *App, root, name string) *ecoProject {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(name))
	for _, p := range m.eco.projects {
		if p.project.Manifest == path {
			return p
		}
	}
	t.Fatalf("no project for %s", name)
	return nil
}

// pressUpdate selects name's row in the project with key ("" for All
// Projects), presses key, and handles the write it starts. It returns
// whether anything was written.
func pressUpdate(t *testing.T, m *App, projectKey, name string, key rune) bool {
	t.Helper()
	m.selectProjectByKey(projectKey)
	m.rebuildPackageRows()
	m.packages.cursor = rowNamed(t, m, name)
	effect := afterSettle(m, m.HandleEvent(ui.KeyPress(ui.Key{Code: key})))
	if effect == nil && m.confirmUpdate.active {
		// Inside a project an update asks before it moves an exact pin.
		effect = m.HandleEvent(ui.KeyPress(ui.Key{Code: 'y'}))
	}
	if effect == nil {
		return false
	}
	written, ok := effect().(writeResultMsg)
	if !ok || written.err != nil || written.problem != "" {
		t.Fatalf("%c wrote %+v", key, written)
	}
	m.HandleEvent(written)
	return true
}

// From All Projects, as inside the pin's own project, u and U ask
// before they move an exact pin, naming its project and the pin as its
// ecosystem writes it; Cancel writes nothing, and the moved pin stays a
// pin. A declaration Guget cannot edit, such as a Maven range, is skipped
// and counted.
func TestUpdatesFromAllProjectsAskBeforeMovingExactPins(t *testing.T) {
	cases := []struct {
		name         string
		pkg          string
		pinned, free string // manifests, relative to the root
		files        map[string]string
		versions     []string
		pin          string // the pin as written in the file
		pinSpec      string // the pin's spec, as the question shows it
		freeMoved    string // the free declaration after u
		pinMovedByU  string // the pin after u in its own project
		// readOnly: guget cannot edit the declaration at all (a Maven
		// range), so it is left alone as read-only, from every view.
		readOnly bool
	}{
		{
			name: "cargo", pkg: "serde", pinned: "a-pinned/Cargo.toml", free: "b-free/Cargo.toml",
			files: map[string]string{
				"a-pinned/Cargo.toml": "[package]\nname = \"pinned\"\nversion = \"0.1.0\"\n\n[dependencies]\nserde = \"=1.0.0\"\n",
				"b-free/Cargo.toml":   "[package]\nname = \"free\"\nversion = \"0.1.0\"\n\n[dependencies]\nserde = \"1.0.0\"\n",
			},
			versions: []string{"2.0.0", "1.5.0", "1.0.0"},
			pin:      `serde = "=1.0.0"`, pinSpec: "=1.0.0",
			freeMoved: `serde = "2.0.0"`, pinMovedByU: `serde = "=2.0.0"`,
		},
		{
			name: "python", pkg: "requests", pinned: "a-pinned/requirements.txt", free: "b-free/requirements.txt",
			files: map[string]string{
				"a-pinned/requirements.txt": "requests===1.0.0\n",
				"b-free/requirements.txt":   "requests~=1.0\n",
			},
			versions: []string{"2.0.0", "1.5.0", "1.0.0"},
			pin:      "requests===1.0.0", pinSpec: "===1.0.0",
			freeMoved: "requests~=2.0.0", pinMovedByU: "requests===2.0.0",
		},
		{
			name: "maven", pkg: "org.example:lib", pinned: "a-pinned/pom.xml", free: "b-free/pom.xml",
			files: map[string]string{
				"a-pinned/pom.xml": pomWith("pinned", "[1.0.0]"),
				"b-free/pom.xml":   pomWith("free", "1.0.0"),
			},
			versions: []string{"2.0.0", "1.5.0", "1.0.0"},
			pin:      "<version>[1.0.0]</version>", pinSpec: "[1.0.0]",
			freeMoved: "<version>2.0.0</version>", pinMovedByU: "<version>[2.0.0]</version>",
		},
		{
			name: "maven range", pkg: "org.example:lib", pinned: "a-pinned/pom.xml", free: "b-free/pom.xml",
			files: map[string]string{
				"a-pinned/pom.xml": pomWith("pinned", "[1.0.0,2.0.0)"),
				"b-free/pom.xml":   pomWith("free", "1.0.0"),
			},
			versions:  []string{"2.0.0", "1.5.0", "1.0.0"},
			pin:       "<version>[1.0.0,2.0.0)</version>",
			freeMoved: "<version>2.0.0</version>", readOnly: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, key := range []rune{'u', 'U'} {
				t.Run(string(key), bubble(func(t *testing.T) {
					m, root := newEcoFilesApp(t, tc.files, map[string][]string{tc.pkg: tc.versions})
					pinnedPath, freePath := filepath.Join(root, tc.pinned), filepath.Join(root, tc.free)
					pinnedProject := ecoProjectAt(t, m, root, tc.pinned)
					if !pinnedProject.project.Dependencies[0].Pinned && !tc.readOnly {
						t.Fatalf("%s is not loaded as a pin", tc.pin)
					}
					freeBefore := readFile(t, freePath)
					if tc.readOnly {
						// Guget cannot edit it at all: no question, the free
						// declaration moves, and the status counts it.
						if !pressUpdate(t, m, "", tc.pkg, key) {
							t.Fatalf("%c from All Projects wrote nothing: %q", key, m.ctx.StatusLine)
						}
						if got := readFile(t, pinnedPath); !strings.Contains(got, tc.pin) {
							t.Errorf("%c moved the read-only pin:\n%s", key, got)
						}
						if !strings.Contains(m.ctx.StatusLine, "1 read-only skipped") {
							t.Errorf("status = %q", m.ctx.StatusLine)
						}
						return
					}
					m.selectProjectByKey("")
					m.rebuildPackageRows()
					m.packages.cursor = rowNamed(t, m, tc.pkg)
					if effect := afterSettle(m, m.HandleEvent(ui.KeyPress(ui.Key{Code: key}))); effect != nil || !m.confirmUpdate.active {
						t.Fatalf("%c from All Projects did not ask: %q", key, m.ctx.StatusLine)
					}
					// The question names the project and the pin as its
					// ecosystem writes it.
					want := pinnedDecl{project: ecoProjectName(pinnedProject), spec: tc.pinSpec}
					if pins := m.confirmUpdate.pins; !slices.ContainsFunc(pins, func(p pinnedDecl) bool { return samePin(p, want) }) {
						t.Fatalf("%c: the question names %+v, want %+v", key, pins, want)
					}
					m.HandleEvent(ui.KeyPress(ui.Key{Code: ui.KeyEscape}))
					if readFile(t, pinnedPath) != tc.files[tc.pinned] || readFile(t, freePath) != freeBefore {
						t.Fatalf("%c: cancel wrote", key)
					}
					if !pressUpdate(t, m, "", tc.pkg, key) {
						t.Fatalf("%c from All Projects wrote nothing once confirmed: %q", key, m.ctx.StatusLine)
					}
					if got := readFile(t, pinnedPath); !strings.Contains(got, tc.pinMovedByU) {
						t.Errorf("%c moved the pin to:\n%s\nwant %s", key, got, tc.pinMovedByU)
					}
				}))
			}

			t.Run("in its own project", bubble(func(t *testing.T) {
				if tc.readOnly {
					return
				}
				m, root := newEcoFilesApp(t, map[string]string{tc.pinned: tc.files[tc.pinned]}, map[string][]string{tc.pkg: tc.versions})
				p := ecoProjectAt(t, m, root, tc.pinned)
				// pressUpdate confirms the question.
				if !pressUpdate(t, m, ecoProjectKey(p), tc.pkg, 'u') {
					t.Fatalf("u in the pin's project wrote nothing: %q", m.ctx.StatusLine)
				}
				got := readFile(t, filepath.Join(root, tc.pinned))
				if strings.Contains(got, tc.pin) || !strings.Contains(got, tc.pinMovedByU) {
					t.Errorf("u in the project wrote:\n%s\nwant %s", got, tc.pinMovedByU)
				}
			}))
		})
	}
}

func pomWith(artifact, version string) string {
	return `<project xmlns="http://maven.apache.org/POM/4.0.0">
  <modelVersion>4.0.0</modelVersion>
  <groupId>org.example</groupId>
  <artifactId>` + artifact + `</artifactId>
  <version>1.0.0</version>
  <dependencies>
    <dependency>
      <groupId>org.example</groupId>
      <artifactId>lib</artifactId>
      <version>` + version + `</version>
    </dependency>
  </dependencies>
</project>
`
}

// NuGet's exact pins ([x]) follow the same rule from All Projects with
// every update key: the key asks, naming the project and its [1.0.0], and
// once confirmed the pin moves and keeps its brackets.
func TestNuGetUpdatesFromAllProjectsAskBeforeMovingExactPins(t *testing.T) {
	for _, key := range []rune{'u', 'U'} {
		t.Run(string(key), func(t *testing.T) {
			m, messages, path := newActionTestApp(t, "")
			locked := filepath.Join(filepath.Dir(path), "Locked.csproj")
			mustWriteFile(t, locked, `<Project><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="A" Version="[1.0.0]"/></ItemGroup></Project>`)
			reloadActionApp(t, m, messages)
			m.projects.cursor = 0
			m.rebuildPackageRows()
			m.selectPackageByName("A")
			if cmd := afterSettle(m, m.handleKey(ui.KeyPress(ui.Key{Code: key}))); cmd != nil || !m.confirmUpdate.active {
				t.Fatalf("%c did not ask: %q", key, m.ctx.StatusLine)
			}
			if pins := m.confirmUpdate.pins; !slices.ContainsFunc(pins, func(p pinnedDecl) bool { return samePin(p, pinnedDecl{project: "Locked.csproj", spec: "[1.0.0]"}) }) {
				t.Fatalf("%c: the question names %+v", key, pins)
			}
			executeActionCmd(t, m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'y'})))
			finishActionReload(t, m, messages)
			if data := readFile(t, locked); strings.Contains(data, `Version="[1.0.0]"`) || !strings.Contains(data, `Version="[`) {
				t.Errorf("%c: the pin is now:\n%s", key, data)
			}
			if data := readFile(t, path); strings.Contains(data, `Include="A" Version="1.0.0"`) {
				t.Errorf("%c left the free reference alone:\n%s", key, data)
			}
		})
	}
}

// An npm exact version is not a pin: u from All Projects moves it without
// asking and keeps it exact, as the docs say.
func TestNpmExactVersionIsNotAPin(t *testing.T) {
	m, root := newEcoFilesApp(t, map[string]string{"web/package.json": `{"name":"web","dependencies":{"lodash":"4.17.20"}}`}, map[string][]string{"lodash": {"4.18.1", "4.17.21", "4.17.20"}})
	if ecoProjectAt(t, m, root, "web/package.json").project.Dependencies[0].Pinned {
		t.Fatal("an npm exact version loaded as a pin")
	}
	m.selectProjectByKey("")
	m.rebuildPackageRows()
	m.packages.cursor = rowNamed(t, m, "lodash")
	effect := afterSettle(m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u'})))
	if m.confirmUpdate.active || effect == nil {
		t.Fatalf("u asked or did nothing: %q", m.ctx.StatusLine)
	}
	m.HandleEvent(effect())
	if got := readFile(t, filepath.Join(root, "web/package.json")); !strings.Contains(got, `"lodash":"4.18.1"`) && !strings.Contains(got, `"lodash": "4.18.1"`) {
		t.Fatalf("u wrote:\n%s", got)
	}
}

// The pin question shows each pin as its ecosystem writes it, not NuGet's
// brackets.
func TestPinQuestionUsesTheEcosystemsPinSyntax(t *testing.T) {
	initTheme("auto-dark", true)
	m, root := newEcoFilesApp(t, map[string]string{"py/requirements.txt": "jinja2===3.1.2\n"}, map[string][]string{"jinja2": {"3.1.6", "3.1.2"}})
	m.ctx.Width, m.ctx.Height = 100, 30
	m.relayout()
	p := ecoProjectAt(t, m, root, "py/requirements.txt")
	m.selectProjectByKey(ecoProjectKey(p))
	m.rebuildPackageRows()
	m.packages.cursor = rowNamed(t, m, "jinja2")
	afterSettle(m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u'})))
	if !m.confirmUpdate.active {
		t.Fatalf("u did not ask: %q", m.ctx.StatusLine)
	}
	frame := text.Strip(m.confirmUpdate.Render())
	if !strings.Contains(frame, "jinja2  ===3.1.2") || strings.Contains(frame, "[3.1.2]") {
		t.Fatalf("question:\n%s", frame)
	}
}

// A pin whose package and project do not fit on one line puts the project
// on its own line, whole, rather than cutting it ("in Bookshelf.A").
func TestPinQuestionNamesALongProjectWhole(t *testing.T) {
	initTheme("auto-dark", true)
	m, _, _ := newActionTestApp(t, "")
	m.ctx.Width, m.ctx.Height = 160, 46
	m.relayout()
	m.confirmUpdate = newConfirmUpdate(m, "Swashbuckle.AspNetCore", "10.3.1", []pinnedDecl{{project: "Bookshelf.Api.csproj", spec: "[6.5.0]"}}, nil)
	frame := text.Strip(m.confirmUpdate.Render())
	if !strings.Contains(frame, "Swashbuckle.AspNetCore  [6.5.0]") || !strings.Contains(frame, "in Bookshelf.Api.csproj") {
		t.Fatalf("question:\n%s", frame)
	}
}

// samePin reports whether a question's pin is want's: the same project,
// spec and kind, whatever it moves to.
func samePin(pin, want pinnedDecl) bool {
	pin.to = want.to
	return pin == want
}

// The pin question names the version as the pins write it: "Update to
// [8.0.9] anyway?" for one, "Move these 2 pins to [8.0.9]?" when they
// move together, and each pin's own when they move apart.
func TestPinQuestionNamesTheVersionThePinsTake(t *testing.T) {
	initTheme("auto-dark", true)
	m, _, _ := newActionTestApp(t, "")
	m.ctx.Width, m.ctx.Height = 160, 46
	m.relayout()
	for _, tc := range []struct {
		pins []pinnedDecl
		want []string
	}{
		{[]pinnedDecl{{project: "S6.csproj", spec: "[6.0.0]", to: "[8.0.9]"}}, []string{"Update to [8.0.9] anyway?"}},
		{[]pinnedDecl{{project: "A.csproj", spec: "[6.0.0]", to: "[8.0.9]"}, {project: "B.csproj", spec: "[7.0.0]", to: "[8.0.9]"}}, []string{"Move these 2 pins to [8.0.9]?"}},
		{[]pinnedDecl{{project: "A.csproj", spec: "[6.0.0]", to: "[8.0.9]"}, {project: "B.csproj", spec: "[7.0.0]", to: "[9.0.5]"}}, []string{"Move these 2 pins?", "[6.0.0] → [8.0.9]", "[7.0.0] → [9.0.5]"}},
	} {
		m.confirmUpdate = newConfirmUpdate(m, "Npgsql", "linked projects share 8.0.9", tc.pins, nil)
		frame := text.Strip(m.confirmUpdate.Render())
		for _, want := range tc.want {
			if !strings.Contains(frame, want) {
				t.Errorf("question lacks %q:\n%s", want, frame)
			}
		}
		if strings.Contains(frame, "share") {
			t.Errorf("question words the summary:\n%s", frame)
		}
	}
}
