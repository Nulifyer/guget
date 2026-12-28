package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/npm"
	"github.com/nulifyer/guget/internal/edit"
	ui "github.com/nulifyer/guget/internal/ui"
)

// catalogAdapter writes a shared catalog entry, as Gradle's version catalog
// does for every module that uses it.
type catalogAdapter struct {
	versioningAdapter
}

func (catalogAdapter) UpdateVersion(_ context.Context, pending []edit.Change, p ecosystem.Project, i int, version string) (ecosystem.Update, error) {
	dep := p.Dependencies[i]
	before, err := edit.ReadBefore(pending, dep.VersionOwner)
	if err != nil {
		return ecosystem.Update{}, err
	}
	data, err := edit.ReadAfter(pending, dep.VersionOwner)
	if err != nil {
		return ecosystem.Update{}, err
	}
	_, line, _ := strings.Cut(string(data), "\n"+dep.VersionRef+": ")
	now, _, _ := strings.Cut(line, "\n")
	takes, err := ecosystem.PendingTakes(dep.VersionOwner, dep.VersionRef, dep.Spec, now, version)
	if err != nil {
		return ecosystem.Update{}, err
	}
	after := string(data)
	if takes {
		after = strings.Replace(after, "\n"+dep.VersionRef+": "+dep.Spec, "\n"+dep.VersionRef+": "+version, 1)
	}
	change, err := edit.NewChange(dep.VersionOwner, before, []byte(after))
	return ecosystem.Update{Changes: []edit.Change{change}}, err
}

func TestSharedCatalogEditIsPendingForEveryModule(t *testing.T) {
	m, _, _ := newActionTestApp(t, "")
	catalog := filepath.Join(t.TempDir(), "libs.versions.toml")
	mustWriteFile(t, catalog, "\na: 1.0.0\n")
	adapter := catalogAdapter{versioningAdapter{v: npm.ExactVersioning{}, info: ecosystem.Info{UpdatePastSpec: true}}}
	module := func(name string) *ecoProject {
		dep := ecosystem.Dependency{Name: "g:a", Spec: "1.0.0", EffectiveSpec: "1.0.0", Resolved: "1.0.0", Source: "https://repo1.maven.org/maven2/",
			VersionOwner: catalog, Via: ecosystem.ViaCatalog, VersionRef: "a", Edit: ecosystem.EditSupport{Supported: true}}
		return &ecoProject{adapter: adapter, project: ecosystem.Project{Ecosystem: ecosystem.Maven, Name: name,
			Manifest: filepath.Join(filepath.Dir(catalog), name, "build.gradle.kts"), Dependencies: []ecosystem.Dependency{dep}},
			assessments: []ecosystem.Assessment{{Versions: published(npm.ExactVersioning{}, "2.0.0", "1.0.0")}}}
	}
	app, lib := module("app"), module("lib")
	m.eco.projects = []*ecoProject{app, lib}
	m.refreshProjectItems()
	m.selectProjectByKey(ecoProjectKey(app))
	m.rebuildPackageRows()
	m.focus = focusPackages
	m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u'}))
	if pins := m.confirmUpdate.pins; len(pins) != 1 || pins[0].needed != "g:a" || pins[0].project != "lib" {
		t.Errorf("asked about %+v, want lib's g:a", pins)
	}
	m.HandleEvent(ui.KeyPress(ui.Key{Code: 'y', Text: "y"}))
	for _, p := range []*ecoProject{app, lib} {
		if got := m.eco.edited.indexes(p); len(got) != 1 {
			t.Errorf("%s pending = %v, want the shared entry", p.project.Name, got)
		}
	}
}

// Two entries of one shared file move in one press.
func TestTwoCatalogEntriesInOneFileUpdateTogether(t *testing.T) {
	m, _, _ := newActionTestApp(t, "")
	catalog := filepath.Join(t.TempDir(), "pnpm-workspace.yaml")
	mustWriteFile(t, catalog, "\nreact: 1.0.0\nlegacy/react: 1.0.0\n")
	adapter := catalogAdapter{versioningAdapter{v: npm.ExactVersioning{}, info: ecosystem.Info{UpdatePastSpec: true}}}
	module := func(name, entry string) *ecoProject {
		dep := ecosystem.Dependency{Name: "react", Spec: "1.0.0", EffectiveSpec: "1.0.0", Resolved: "1.0.0", Source: "https://registry.npmjs.org/",
			VersionOwner: catalog, Via: ecosystem.ViaCatalog, VersionRef: entry, Edit: ecosystem.EditSupport{Supported: true}}
		return &ecoProject{adapter: adapter, project: ecosystem.Project{Ecosystem: ecosystem.NPM, Name: name,
			Manifest: filepath.Join(filepath.Dir(catalog), name, "package.json"), Dependencies: []ecosystem.Dependency{dep}},
			assessments: []ecosystem.Assessment{{Versions: published(npm.ExactVersioning{}, "2.0.0", "1.0.0")}}}
	}
	app, legacy := module("app", "react"), module("legacy", "legacy/react")
	m.eco.projects = []*ecoProject{app, legacy}
	m.refreshProjectItems()
	m.selectProjectByKey(ecoProjectKey(app))
	m.rebuildPackageRows()
	m.focus = focusPackages
	effect := m.HandleEvent(ui.KeyPress(ui.Key{Code: 'U'}))
	if effect == nil {
		t.Fatalf("U wrote nothing: %q", m.ctx.StatusLine)
	}
	result, ok := effect().(writeResultMsg)
	if !ok || result.err != nil || result.written != 1 {
		t.Fatalf("result = %+v", result)
	}
	if strings.Contains(result.summary, "again") {
		t.Errorf("summary = %q", result.summary)
	}
	if got, err := os.ReadFile(catalog); err != nil || string(got) != "\nreact: 2.0.0\nlegacy/react: 2.0.0\n" {
		t.Errorf("catalog %q, %v", got, err)
	}
}

// An update that sets one entry to two versions is refused whole, and
// leaves the edits planned before it as they were.
func TestUpdateRefusesConflictingEdits(t *testing.T) {
	file := filepath.Join(t.TempDir(), "versions")
	mustWriteFile(t, file, "\nother: 1.0.0\nshared: 1.0.0\n")
	p := catalogProject(file, "build.gradle", catalogAdapter{}, "vue=other", "react=shared", "react=shared")
	files := &filePlan{}
	first := ecoUpdate{edited: []ecoRef{{p, 0}}, versions: []string{"1.2.0"}}
	if err := first.makeChanges(t.Context(), files); err != nil {
		t.Fatal(err)
	}
	up := ecoUpdate{edited: []ecoRef{{p, 1}, {p, 2}}, versions: []string{"1.6.0", "1.0.5"}}
	err := up.makeChanges(t.Context(), files)
	var conflict *ecosystem.PendingConflictError
	if !errors.As(err, &conflict) || conflict.Pending != "1.6.0" || conflict.Wanted != "1.0.5" {
		t.Errorf("err = %v, want a *PendingConflictError", err)
	}
	if writes := first.writes(); len(writes) != 1 || string(writes[0].After) != "\nother: 1.2.0\nshared: 1.0.0\n" {
		t.Errorf("writes %+v", writes)
	}
}
