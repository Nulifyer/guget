package main

import (
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	ui "github.com/nulifyer/guget/internal/ui"
	text "github.com/nulifyer/guget/internal/ui/text"
)

// Help lists each main key once, whatever ecosystems the workspace has,
// and describes r and R as what they run.
func TestHelpHasOneEntryPerKey(t *testing.T) {
	for _, others := range []bool{false, true} {
		seen := map[string]string{}
		for _, section := range mainKeyHelpSections(others, UpdateTargetCompatibleStable) {
			for _, row := range section.rows {
				for _, key := range strings.Split(row[0], " / ") {
					if prev, ok := seen[key]; ok {
						t.Errorf("others=%v: %q listed in %q and %q", others, key, prev, section.title)
					}
					seen[key] = section.title
				}
			}
		}
		for _, key := range []string{"r", "R", "u", "U", "a", "A", "esc", "q", "pgup"} {
			if _, ok := seen[key]; !ok {
				t.Errorf("others=%v: help lacks %q", others, key)
			}
		}
		if _, ok := seen["e"]; ok != others {
			t.Errorf("others=%v: e listed %v", others, ok)
		}
	}
	m, _ := newEcoFilesApp(t, map[string]string{"web/package.json": `{"name":"web","dependencies":{"left-pad":"^1.0.0"}}`}, nil)
	m.ctx.Width, m.ctx.Height = 140, 40
	m.HandleEvent(ui.KeyPress(ui.Key{Code: '?'}))
	content := strings.Join(strings.Fields(text.Strip(m.help.vp.GetContent())), " ")
	if strings.Contains(content, "Other ecosystems") || strings.Count(content, " R restore every project ") != 1 {
		t.Fatalf("help repeats keys:\n%s", content)
	}
	if !strings.Contains(content, "libman restore") || !strings.Contains(content, "Tags") {
		t.Fatalf("help lacks the ecosystem wording or the tags:\n%s", content)
	}
	// ⇑ is explained for npm too, not in NuGet terms only (Windows review
	// polish 2).
	if !strings.Contains(content, "one the project's platform cannot use (a target framework, engines.node, rust-version, requires-python)") {
		t.Fatalf("help explains ⇑ in NuGet terms only:\n%s", content)
	}
}

// r and R restore in every ecosystem (dotnet restore, npm install), so
// their label is the same whatever is selected.
func TestRestoreKeysLabelSaysWhatRuns(t *testing.T) {
	m, root := newEcoFilesApp(t, map[string]string{"web/package.json": `{"name":"web","dependencies":{"left-pad":"^1.0.0"}}`}, nil)
	npm := ecoProjectAt(t, m, root, "web/package.json")
	npm.project.Lockfile = root + "/web/package-lock.json"
	dotnet := &ecoProject{project: ecosystem.Project{Ecosystem: ecosystem.NuGet, Manifest: root + "/api/Api.csproj"}}
	m.eco.projects = append(m.eco.projects, dotnet)
	m.projects.items = append(m.projects.items, projectItem{name: "Api.csproj", eco: dotnet})
	for _, item := range []*ecoProject{nil, npm, dotnet} {
		m.selectProjectByKey("")
		if item != nil {
			m.selectProjectByKey(ecoProjectKey(item))
		}
		if got := m.ecoRefreshKeys(); got.v != "restore/all" {
			t.Errorf("selected %v: r/R = %q, want restore/all", item != nil, got.v)
		}
	}
}

// PgUp, PgDn, Home, End, g, and G move in the package list.
func TestPageKeysMoveInThePackageList(t *testing.T) {
	deps := []string{}
	for _, name := range []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j", "k", "l", "m", "n", "o", "p", "q", "r", "s", "t", "u", "v", "w", "x", "y", "z"} {
		deps = append(deps, `"pkg-`+name+`":"^1.0.0"`)
	}
	m, root := newEcoFilesApp(t, map[string]string{"web/package.json": `{"name":"web","dependencies":{` + strings.Join(deps, ",") + `}}`}, nil)
	m.ctx.Width, m.ctx.Height = 120, 24
	m.relayout()
	m.selectProjectByKey(ecoProjectKey(ecoProjectAt(t, m, root, "web/package.json")))
	m.rebuildPackageRows()
	m.focus = focusPackages
	press := func(key ui.Key) int {
		m.HandleEvent(ui.KeyPress(key))
		return m.packages.cursor
	}
	last := len(m.packages.rows) - 1
	if got := press(ui.Key{Code: ui.KeyEnd}); got != last {
		t.Fatalf("end: cursor %d, want %d", got, last)
	}
	if got := press(ui.Key{Code: ui.KeyHome}); got != 0 {
		t.Fatalf("home: cursor %d", got)
	}
	if got := press(ui.Key{Code: 'G'}); got != last {
		t.Fatalf("G: cursor %d", got)
	}
	if got := press(ui.Key{Code: 'g'}); got != 0 {
		t.Fatalf("g: cursor %d", got)
	}
	page := m.packageListHeight()
	if got := press(ui.Key{Code: ui.KeyPgDown}); got != page {
		t.Fatalf("pgdn: cursor %d, want %d", got, page)
	}
	if got := press(ui.Key{Code: ui.KeyPgUp}); got != 0 {
		t.Fatalf("pgup: cursor %d", got)
	}
}
