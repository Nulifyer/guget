package main

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/cargo"
	"github.com/nulifyer/guget/internal/ecosystem/pypi"
	"github.com/nulifyer/guget/internal/ui"
	text "github.com/nulifyer/guget/internal/ui/text"
)

// u is the newest version the project can use, in every ecosystem: it
// leaves the written range and crosses majors, passing over versions the
// project's platform cannot run (npm engines.node, Python requires-python,
// Cargo rust-version), and it moves the exact versions a package manager
// writes by default without a question. Only deliberate pins ask.

// newEcoTestApp loads files (relative path to content) under a fresh
// workspace with the real adapters, gives each dependency the assessment
// named for it, and shows All Projects with the packages panel focused.
// Unlike newEcoFilesApp it takes whole assessments, and files beside the
// manifests (a constraints file) that are not projects.
func newEcoTestApp(t *testing.T, files map[string]string, assessments map[string]ecosystem.Assessment) (*App, string) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("CARGO_HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	m, _, project := newActionTestApp(t, "")
	root := filepath.Dir(project)
	var manifests []string
	for name, content := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		mustWriteFile(t, path, content)
		switch base := filepath.Base(path); {
		case base == "package.json", base == "Cargo.toml", strings.HasPrefix(base, "requirements") && strings.HasSuffix(base, ".txt"):
			manifests = append(manifests, path)
		}
	}
	slices.Sort(manifests)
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
				a, ok := assessments[dep.Name]
				if !ok {
					t.Fatalf("no assessment for %s", dep.Name)
				}
				p.assessments = append(p.assessments, a)
			}
			loaded = append(loaded, p)
		}
	}
	offline(loaded)
	m.eco.projects = arrangeEcoProjects(loaded)
	m.refreshProjectItems()
	m.selectProjectByKey("")
	m.rebuildPackageRows()
	m.focus = focusPackages
	return m, root
}

// withCompat marks versions of list with compat.
func withCompat(list []ecosystem.PublishedVersion, compat ecosystem.Compatibility, versions ...string) []ecosystem.PublishedVersion {
	for i := range list {
		if slices.Contains(versions, list[i].Version) {
			list[i].Compat = compat
			list[i].Reason = "needs a newer runtime"
		}
	}
	return list
}

// pressU presses u on the named row and runs the write it starts.
func pressU(t *testing.T, m *App, name string) {
	t.Helper()
	m.packages.cursor = rowNamed(t, m, name)
	effect := afterSettle(m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u'})))
	if effect == nil {
		t.Fatalf("u on %s wrote nothing (status %q, question %v)", name, m.ctx.StatusLine, m.confirmUpdate.active)
	}
	result, ok := effect().(writeResultMsg)
	if !ok || result.err != nil || result.written == 0 {
		t.Fatalf("u on %s: result %+v", name, result)
	}
}

// npmWorkspace is the web and api projects of the owner's example: an
// exact version npm writes by default, caret and tilde ranges, and a
// package both projects declare.
func npmWorkspace() (map[string]string, map[string]ecosystem.Assessment) {
	files := map[string]string{
		"web/package.json": `{
  "name": "web",
  "engines": { "node": ">=18" },
  "dependencies": { "react": "18.2.0", "lodash": "^4.17.0", "express": "^4.18.0", "chalk": "~4.1.0" }
}
`,
		"api/package.json": `{
  "name": "api",
  "engines": { "node": ">=18" },
  "dependencies": { "express": "^4.18.0", "lodash": "4.17.20" }
}
`,
	}
	assessments := map[string]ecosystem.Assessment{
		"react":  {Versions: npmVersions("19.3.1", "18.3.1", "18.2.0")},
		"lodash": {Versions: npmVersions("4.17.21", "4.17.20", "4.17.0")},
		// express 6 needs a newer Node.js than the projects declare.
		"express": {Versions: withCompat(npmVersions("6.0.0", "5.3.0", "4.22.3", "4.18.0"), ecosystem.Incompatible, "6.0.0")},
		"chalk":   {Versions: npmVersions("6.0.1", "5.6.0", "4.1.2", "4.1.0")},
	}
	return files, assessments
}

func TestUCrossesANpmMajorTheProjectCanRun(t *testing.T) {
	files, assessments := npmWorkspace()
	m, root := newEcoTestApp(t, files, assessments)
	pressU(t, m, "express")
	for _, project := range []string{"web", "api"} {
		data := readFile(t, filepath.Join(root, project, "package.json"))
		if !strings.Contains(data, `"express": "^5.3.0"`) {
			t.Errorf("%s/package.json:\n%s", project, data)
		}
	}
	// A tilde npm does not write by default is a hold: u stays inside it.
	m, root = newEcoTestApp(t, files, assessments)
	pressU(t, m, "chalk")
	if data := readFile(t, filepath.Join(root, "web", "package.json")); !strings.Contains(data, `"chalk": "~4.1.2"`) {
		t.Errorf("tilde keeps its hold:\n%s", data)
	}
}

func TestUMovesAnNpmExactVersionAndKeepsItExact(t *testing.T) {
	files, assessments := npmWorkspace()
	m, root := newEcoTestApp(t, files, assessments)
	pressU(t, m, "react")
	if m.confirmUpdate.active {
		t.Fatal("u asked before moving an exact npm version")
	}
	if data := readFile(t, filepath.Join(root, "web", "package.json")); !strings.Contains(data, `"react": "19.3.1"`) {
		t.Errorf("package.json:\n%s", data)
	}
}

func pythonWorkspace() (map[string]string, map[string]ecosystem.Assessment) {
	files := map[string]string{
		"svc/requirements.txt": "requests==2.28.0\nflask>=2.0\nclick~=8.0.0\nsix===1.15.0\n",
	}
	v := pypi.Versioning{}
	assessments := map[string]ecosystem.Assessment{
		"requests": {Versions: published(v, "2.34.2", "2.31.0", "2.28.0")},
		"flask":    {Versions: withCompat(published(v, "4.0.0", "3.1.0", "2.0.0"), ecosystem.Incompatible, "4.0.0")},
		"click":    {Versions: published(v, "8.3.0", "8.0.4", "8.0.0")},
		"six":      {Versions: published(v, "1.17.0", "1.15.0")},
	}
	return files, assessments
}

func TestUCrossesAPythonMajorItsPythonCanInstall(t *testing.T) {
	files, assessments := pythonWorkspace()
	m, root := newEcoTestApp(t, files, assessments)
	pressU(t, m, "flask")
	if data := readFile(t, filepath.Join(root, "svc", "requirements.txt")); !strings.Contains(data, "flask>=3.1.0\n") {
		t.Errorf("u passes over a version requires-python rules out:\n%s", data)
	}
	m, root = newEcoTestApp(t, files, assessments)
	pressU(t, m, "click")
	// ~=8.0.0 is a hold: u takes the newest 8.0.x and keeps the form.
	if data := readFile(t, filepath.Join(root, "svc", "requirements.txt")); !strings.Contains(data, "click~=8.0.4\n") {
		t.Errorf("click:\n%s", data)
	}
}

func TestPipConstraintsStillLimitU(t *testing.T) {
	files := map[string]string{
		"svc/requirements.txt": "-c constraints.txt\nrequests>=2.0\n",
		"svc/constraints.txt":  "requests<2.32\n",
	}
	v := pypi.Versioning{}
	m, root := newEcoTestApp(t, files, map[string]ecosystem.Assessment{
		"requests": {Versions: published(v, "2.34.2", "2.31.0", "2.28.0", "2.0")},
	})
	pressU(t, m, "requests")
	if data := readFile(t, filepath.Join(root, "svc", "requirements.txt")); !strings.Contains(data, "requests>=2.31.0\n") {
		t.Errorf("requirements.txt:\n%s", data)
	}
}

func TestUCrossesACargoMajorWithinRustVersion(t *testing.T) {
	files := map[string]string{
		"cli/Cargo.toml": "[package]\nname = \"cli\"\nversion = \"0.1.0\"\nedition = \"2021\"\nrust-version = \"1.70\"\n\n[dependencies]\nclap = \"3.2.0\"\n",
	}
	m, root := newEcoTestApp(t, files, map[string]ecosystem.Assessment{
		// clap 5 needs a newer Rust than 1.70.
		"clap": {Versions: withCompat(published(cargo.Versioning{}, "5.0.0", "4.5.0", "3.2.25", "3.2.0"), ecosystem.Incompatible, "5.0.0")},
	})
	pressU(t, m, "clap")
	if data := readFile(t, filepath.Join(root, "cli", "Cargo.toml")); !strings.Contains(data, `clap = "4.5.0"`) {
		t.Errorf("Cargo.toml:\n%s", data)
	}
}

// npmCLIWorkspace writes npmWorkspace's projects with a registry that
// serves the same versions, express 6 needing a newer Node.js.
func npmCLIWorkspace(t *testing.T) string {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	resetEcosystemsAfter(t)
	srv, _ := npmRegistry(t, map[string]string{
		"react":   `{"name":"react","dist-tags":{"latest":"19.3.1"},"versions":{"18.2.0":{},"18.3.1":{},"19.3.1":{}}}`,
		"lodash":  `{"name":"lodash","dist-tags":{"latest":"4.17.21"},"versions":{"4.17.0":{},"4.17.20":{},"4.17.21":{}}}`,
		"express": `{"name":"express","dist-tags":{"latest":"6.0.0"},"versions":{"4.18.0":{},"4.22.3":{},"5.3.0":{"engines":{"node":">=18"}},"6.0.0":{"engines":{"node":">=22"}}}}`,
		"chalk":   `{"name":"chalk","dist-tags":{"latest":"6.0.1"},"versions":{"4.1.0":{},"4.1.2":{},"5.6.0":{},"6.0.1":{}}}`,
	})
	files, _ := npmWorkspace()
	root := t.TempDir()
	for name, content := range files {
		mustWriteFile(t, filepath.Join(root, filepath.FromSlash(name)), content)
		mustWriteFile(t, filepath.Join(root, filepath.Dir(filepath.FromSlash(name)), ".npmrc"), "registry="+srv.URL+"/\n")
	}
	return root
}

// The CLI's update --all writes what u writes from All Projects.
func TestCLIUpdateAllMatchesU(t *testing.T) {
	root := npmCLIWorkspace(t)
	code, stdout, stderr := runHermetic(t, "update", "--all", "--project", root, "--dry-run", "--format", "json")
	if code != ExitSuccess {
		t.Fatalf("code %d: %s", code, stderr)
	}
	got := planSummary(decodePlan(t, stdout))
	for _, want := range []string{
		"package.json update version express 5.3.0",
		"package.json update version chalk 4.1.2",
		"package.json update version react 19.3.1",
		"package.json update version lodash 4.17.21",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("plan lacks %q:\n%s", want, got)
		}
	}
	// Both projects move, api's exact lodash too.
	if strings.Count(got, "update version express 5.3.0") != 2 || strings.Count(got, "update version lodash 4.17.21") != 2 ||
		strings.Contains(got, "express 6.0.0") || strings.Contains(got, "skip (pinned)") || strings.Contains(got, "unchanged") {
		t.Errorf("plan:\n%s", got)
	}
}

// Ctrl+U's question says how many of its updates cross a major version,
// now that u does.
func TestCtrlUQuestionCountsMajors(t *testing.T) {
	files, assessments := npmWorkspace()
	m, _ := newEcoTestApp(t, files, assessments)
	if effect := afterSettle(m, m.HandleEvent(ctrl('u'))); effect != nil || !m.confirmShown.active {
		t.Fatalf("ctrl+u did not ask: %q", m.ctx.StatusLine)
	}
	frame := text.Strip(m.confirmShown.Render())
	// express and react cross a major; lodash does not, nor chalk inside
	// its ~ hold.
	if !strings.Contains(frame, "Update 4 packages?") || !strings.Contains(frame, "2 of 4 are major updates") {
		t.Fatalf("question:\n%s", frame)
	}
}

// update --all prints each restore hint once for the run, not once for
// each package it updates in the same projects.
func TestCLIUpdateAllPrintsEachRestoreHintOnce(t *testing.T) {
	root := npmCLIWorkspace(t)
	code, _, stderr := runHermetic(t, "update", "--all", "--project", root, "--dry-run")
	if code != ExitSuccess {
		t.Fatalf("code %d: %s", code, stderr)
	}
	hints := 0
	for _, line := range strings.Split(stderr, "\n") {
		if !strings.Contains(line, "Guget runs no package manager") {
			continue
		}
		hints++
		if n := strings.Count(stderr, line+"\n"); n > 1 {
			t.Errorf("printed %d times: %s\nstderr:\n%s", n, line, stderr)
			break
		}
	}
	if hints == 0 {
		t.Errorf("no restore hint:\n%s", stderr)
	}
}

// list's JSON says, in fields every ecosystem fills, which platform the
// update target was judged against and why it stops below the latest:
// express 6 needs a newer Node.js, chalk's ~ range is held, and react
// and lodash are held back by nothing.
func TestListReportsWhyTheTargetIsBelowTheLatest(t *testing.T) {
	root := npmCLIWorkspace(t)
	code, stdout, stderr := runHermetic(t, "list", "--metadata", "--project", root, "--format", "json")
	if code != ExitSuccess && code != ExitPartial {
		t.Fatalf("code %d: %s", code, stderr)
	}
	var doc listDocument
	if err := json.Unmarshal([]byte(stdout), &doc); err != nil {
		t.Fatal(err)
	}
	type view struct{ target, latest, compat, limit, platform string }
	want := map[string]view{
		"express": {"5.3.0", "6.0.0", "compatible", "platform", "node >=18"},
		"chalk":   {"4.1.2", "6.0.1", "", "hold", "node >=18"},
		"react":   {"19.3.1", "19.3.1", "", "", "node >=18"},
	}
	seen := 0
	for _, row := range doc.Packages {
		w, ok := want[row.Package]
		if !ok || row.Project != "web" {
			continue
		}
		seen++
		got := view{deref(row.UpdateTarget), deref(row.LatestStable), deref(row.UpdateTargetCompatibility), deref(row.UpdateTargetLimit), deref(row.Platform)}
		if got != w {
			t.Errorf("%s: got %+v, want %+v", row.Package, got, w)
		}
	}
	if seen != len(want) {
		t.Errorf("checked %d rows, want %d:\n%s", seen, len(want), stdout)
	}
}
