package main

import (
	"context"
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

func (catalogAdapter) UpdateVersion(_ context.Context, p ecosystem.Project, i int, version string) (ecosystem.Update, error) {
	dep := p.Dependencies[i]
	change, err := edit.NewChange(dep.VersionOwner, []byte(dep.Spec), []byte(version))
	return ecosystem.Update{Changes: []edit.Change{change}}, err
}

func TestSharedCatalogEditIsPendingForEveryModule(t *testing.T) {
	m, _, _ := newActionTestApp(t, "")
	catalog := filepath.Join(t.TempDir(), "libs.versions.toml")
	mustWriteFile(t, catalog, "1.0.0")
	adapter := catalogAdapter{versioningAdapter{v: npm.ExactVersioning{}}}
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
	m.HandleEvent(ui.KeyPress(ui.Key{Code: 'a'}))
	for _, p := range []*ecoProject{app, lib} {
		if got := m.eco.pending.indexes(p); len(got) != 1 {
			t.Errorf("%s pending = %v, want the shared entry", p.project.Name, got)
		}
	}
}

func TestTwoCatalogEntriesInOneFileUpdateOneAtATime(t *testing.T) {
	m, _, _ := newActionTestApp(t, "")
	catalog := filepath.Join(t.TempDir(), "pnpm-workspace.yaml")
	mustWriteFile(t, catalog, "1.0.0")
	adapter := catalogAdapter{versioningAdapter{v: npm.ExactVersioning{}}}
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
	effect := m.HandleEvent(ui.KeyPress(ui.Key{Code: 'A'}))
	if effect == nil {
		t.Fatalf("A wrote nothing: %q", m.ctx.StatusLine)
	}
	result, ok := effect().(writeResultMsg)
	if !ok || result.err != nil || result.written != 1 {
		t.Fatalf("result = %+v", result)
	}
	if !strings.Contains(result.summary, "press A again for 1 more") {
		t.Errorf("summary = %q", result.summary)
	}
}
