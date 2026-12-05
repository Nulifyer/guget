package main

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	ui "github.com/nulifyer/guget/internal/ui"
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
				p.assessments = append(p.assessments, ecosystem.Assessment{Versions: published(adapter.Versioning(), versions[dep.Name]...)})
			}
			loaded = append(loaded, p)
		}
	}
	if len(loaded) != len(files) {
		t.Fatalf("loaded %d projects from %d manifests", len(loaded), len(files))
	}
	offline(loaded)
	m.eco.projects = arrangeEcoProjects(loaded)
	m.projects.cursor = 0
	m.refreshProjectItems()
	m.rebuildPackageRows()
	m.focus = focusPackages
	return m, root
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
	effect := m.HandleEvent(ui.KeyPress(ui.Key{Code: key}))
	if effect == nil && m.confirmUpdate.active {
		// Inside a project an update asks before it moves an exact pin.
		effect = m.HandleEvent(ui.KeyPress(ui.Key{Code: ui.KeyEnter}))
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

// From All Projects u, U, a, and A leave each ecosystem's exact pins where
// they are, move the declarations that are not pinned, and say how many
// pins they skipped and what moves them. Inside the pin's own project u
// moves the pin and keeps it a pin.
func TestBulkUpdatesFromAllProjectsSkipExactPins(t *testing.T) {
	cases := []struct {
		name         string
		pkg          string
		pinned, free string // manifests, relative to the root
		files        map[string]string
		versions     []string
		pin          string // the pin as written, kept by every bulk key
		freeMoved    string // the free declaration after u
		pinMovedByU  string // the pin after u in its own project
		// readOnly: guget cannot edit the pin at all (Maven's ranges and
		// strict versions), so it is left alone as read-only, from every
		// view.
		readOnly bool
	}{
		{
			name: "cargo", pkg: "serde", pinned: "a-pinned/Cargo.toml", free: "b-free/Cargo.toml",
			files: map[string]string{
				"a-pinned/Cargo.toml": "[package]\nname = \"pinned\"\nversion = \"0.1.0\"\n\n[dependencies]\nserde = \"=1.0.0\"\n",
				"b-free/Cargo.toml":   "[package]\nname = \"free\"\nversion = \"0.1.0\"\n\n[dependencies]\nserde = \"1.0.0\"\n",
			},
			versions:  []string{"2.0.0", "1.5.0", "1.0.0"},
			pin:       `serde = "=1.0.0"`,
			freeMoved: `serde = "1.5.0"`, pinMovedByU: `serde = "=2.0.0"`,
		},
		{
			name: "python", pkg: "requests", pinned: "a-pinned/requirements.txt", free: "b-free/requirements.txt",
			files: map[string]string{
				"a-pinned/requirements.txt": "requests==1.0.0\n",
				"b-free/requirements.txt":   "requests~=1.0\n",
			},
			versions:  []string{"2.0.0", "1.5.0", "1.0.0"},
			pin:       "requests==1.0.0",
			freeMoved: "requests~=1.5", pinMovedByU: "requests==2.0.0",
		},
		{
			name: "maven", pkg: "org.example:lib", pinned: "a-pinned/pom.xml", free: "b-free/pom.xml",
			files: map[string]string{
				"a-pinned/pom.xml": pomWith("pinned", "[1.0.0]"),
				"b-free/pom.xml":   pomWith("free", "1.0.0"),
			},
			versions:  []string{"2.0.0", "1.5.0", "1.0.0"},
			pin:       "<version>[1.0.0]</version>",
			freeMoved: "<version>2.0.0</version>", readOnly: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, key := range []rune{'u', 'U', 'a', 'A'} {
				t.Run(string(key), func(t *testing.T) {
					m, root := newEcoFilesApp(t, tc.files, map[string][]string{tc.pkg: tc.versions})
					pinnedPath, freePath := filepath.Join(root, tc.pinned), filepath.Join(root, tc.free)
					if !ecoProjectAt(t, m, root, tc.pinned).project.Dependencies[0].Pinned {
						t.Fatalf("%s is not loaded as a pin", tc.pin)
					}
					freeBefore := readFile(t, freePath)
					if !pressUpdate(t, m, "", tc.pkg, key) {
						t.Fatalf("%c from All Projects wrote nothing: %q", key, m.ctx.StatusLine)
					}
					if got := readFile(t, pinnedPath); !strings.Contains(got, tc.pin) {
						t.Errorf("%c moved the pin:\n%s", key, got)
					}
					if got := readFile(t, freePath); got == freeBefore {
						t.Errorf("%c left the free declaration alone:\n%s", key, got)
					} else if key == 'u' && !strings.Contains(got, tc.freeMoved) {
						t.Errorf("u wrote:\n%s\nwant %s", got, tc.freeMoved)
					}
					want := []string{"1 pinned skipped", "select a project to update a pin"}
					if tc.readOnly {
						want = []string{"1 read-only skipped"}
					}
					for _, part := range want {
						if !strings.Contains(m.ctx.StatusLine, part) {
							t.Errorf("status = %q, want %q in it", m.ctx.StatusLine, part)
						}
					}
				})
			}

			t.Run("only the pin is behind", func(t *testing.T) {
				m, root := newEcoFilesApp(t, map[string]string{tc.pinned: tc.files[tc.pinned]}, map[string][]string{tc.pkg: tc.versions})
				for _, key := range []rune{'u', 'A'} {
					if pressUpdate(t, m, "", tc.pkg, key) {
						t.Fatalf("%c from All Projects wrote the pin", key)
					}
					want := tc.pkg + ": 1 pinned skipped; select a project to update a pin"
					if tc.readOnly {
						want = "▲ Not updated: read-only, version range [1.0.0]"
					}
					if m.ctx.StatusLine != want {
						t.Errorf("%c: status = %q, want %q", key, m.ctx.StatusLine, want)
					}
				}
				if tc.readOnly {
					return
				}
				// U from the pin's own project still covers every project.
				p := ecoProjectAt(t, m, root, tc.pinned)
				if pressUpdate(t, m, ecoProjectKey(p), tc.pkg, 'U') {
					t.Fatal("U wrote the pin")
				}
				if !strings.Contains(m.ctx.StatusLine, "1 pinned skipped") {
					t.Errorf("U: status = %q", m.ctx.StatusLine)
				}
				if !pressUpdate(t, m, ecoProjectKey(p), tc.pkg, 'u') {
					t.Fatalf("u in the pin's project wrote nothing: %q", m.ctx.StatusLine)
				}
				got := readFile(t, filepath.Join(root, tc.pinned))
				if strings.Contains(got, tc.pin) || !strings.Contains(got, tc.pinMovedByU) {
					t.Errorf("u in the project wrote:\n%s\nwant %s", got, tc.pinMovedByU)
				}
			})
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
// every update key: the pin stays, and the status says how many were
// skipped and what moves them.
func TestNuGetBulkUpdatesFromAllProjectsSkipExactPins(t *testing.T) {
	for _, key := range []rune{'u', 'U', 'a', 'A'} {
		t.Run(string(key), func(t *testing.T) {
			m, messages, path := newActionTestApp(t, "")
			locked := filepath.Join(filepath.Dir(path), "Locked.csproj")
			mustWriteFile(t, locked, `<Project><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="A" Version="[1.0.0]"/></ItemGroup></Project>`)
			reloadActionApp(t, m, messages)
			m.projects.cursor = 0
			m.rebuildPackageRows()
			m.selectPackageByName("A")
			executeActionCmd(t, m, m.handleKey(ui.KeyPress(ui.Key{Code: key})))
			finishActionReload(t, m, messages)
			if !strings.Contains(m.ctx.StatusLine, "1 pinned skipped") {
				t.Errorf("status = %q", m.ctx.StatusLine)
			}
			if data := readFile(t, locked); !strings.Contains(data, `Version="[1.0.0]"`) {
				t.Errorf("%c moved the pin:\n%s", key, data)
			}
			if data := readFile(t, path); strings.Contains(data, `Include="A" Version="1.0.0"`) {
				t.Errorf("%c left the free reference alone:\n%s", key, data)
			}
		})
	}
	t.Run("only the pin", func(t *testing.T) {
		for _, key := range []rune{'u', 'a'} {
			m, _, _ := newActionTestApp(t, `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup><ItemGroup><PackageReference Include="A" Version="[1.0.0]"/></ItemGroup></Project>`)
			m.projects.cursor = 0
			m.rebuildPackageRows()
			if cmd := m.handleKey(ui.KeyPress(ui.Key{Code: key})); cmd != nil || m.ctx.StatusLine != "A: 1 pinned skipped; select a project to update a pin" {
				t.Errorf("%c: status = %q", key, m.ctx.StatusLine)
			}
		}
	})
}
