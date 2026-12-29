package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ui"
	text "github.com/nulifyer/guget/internal/ui/text"
)

// markingManager is a fakeManager that marks every version older than 19 as
// vulnerable, or with problem set, says why it did not look.
type markingManager struct {
	*fakeManager
	problem string
	asked   []ecosystem.Dependency
}

func (f *markingManager) MarkVersions(_ context.Context, _ ecosystem.Project, dep ecosystem.Dependency, info ecosystem.PackageInfo) ecosystem.PackageInfo {
	f.asked = append(f.asked, dep)
	if f.problem != "" {
		info.AdvisoryErr = f.problem
		return info
	}
	found := make([][]ecosystem.Advisory, len(info.Versions))
	for i, v := range info.Versions {
		if !strings.HasPrefix(v.Version, "19.") {
			found[i] = []ecosystem.Advisory{{ID: "GHSA-1", Severity: "high"}}
		}
	}
	info.Versions = ecosystem.WithAdvisories(info.Versions, found)
	return info
}

func newMarkingApp(t *testing.T) (*App, *markingManager) {
	t.Helper()
	m, _, fake := newManagedEcosystemApp(t)
	marker := &markingManager{fakeManager: fake}
	for _, p := range m.eco.projects {
		if p.project.Ecosystem == ecosystem.NPM {
			p.adapter = marker
		}
	}
	m.rebuildPackageRows()
	selectEcoProject(t, m, ecosystem.NPM)
	m.selectPackageByName("react")
	return m, marker
}

// The picker opens before the advisories are in, keeps its cursor when they
// come, and asks once however often it opens.
func TestPickerMarksVulnerableVersionsOnceItIsOpen(t *testing.T) {
	m, marker := newMarkingApp(t)
	picker := func() string { return text.Strip(m.ecoPicker.Render()) }
	marks := m.HandleEvent(press(m, 'v')())
	if len(marker.asked) != 0 {
		t.Fatalf("asked %v before the picker opened", marker.asked)
	}
	if frame := picker(); !m.ecoPicker.active || marks == nil || !strings.Contains(frame, "checking vulnerabilities") || strings.Contains(frame, "▲") {
		t.Fatalf("picker while it asks:\n%s", frame)
	}
	press(m, 'G')
	m.HandleEvent(marks())
	frame := picker()
	if !strings.Contains(frame, "18.3.1 ▲") || !strings.Contains(frame, "▲ vuln") || strings.Contains(frame, "19.0.0 ▲") || strings.Contains(frame, "checking") {
		t.Errorf("picker with marks:\n%s", frame)
	}
	if m.ecoPicker.cursor != 3 {
		t.Errorf("the cursor moved to %d", m.ecoPicker.cursor)
	}
	if len(marker.asked) != 1 || marker.asked[0].Name != "react" {
		t.Errorf("asked %+v", marker.asked)
	}
	press(m, ui.KeyEscape)
	follow(t, m, press(m, 'v'))
	if frame := picker(); len(marker.asked) != 1 || !strings.Contains(frame, "18.3.1 ▲") {
		t.Errorf("asked %d times; second picker:\n%s", len(marker.asked), frame)
	}
}

// Without an answer the picker says so and is usable, and the next one asks
// again; a package that is not asked about on purpose stays that way.
func TestPickerSaysWhenVulnerabilitiesAreNotChecked(t *testing.T) {
	for _, tt := range []struct {
		problem, why string
		asked        int
	}{
		{"api.osv.dev: no response for 20s", "api.osv.dev", 2},
		{ecosystem.NotChecked + "npm.corp has no advisory endpoint", "npm.corp", 1},
	} {
		m, marker := newMarkingApp(t)
		marker.problem = tt.problem
		for range 2 {
			follow(t, m, press(m, 'v'))
			frame := text.Strip(m.ecoPicker.Render())
			if !strings.Contains(frame, "? vulnerabilities not checked  "+tt.why) || strings.Contains(frame, "▲") || !strings.Contains(frame, "18.3.1") {
				t.Errorf("%s:\n%s", tt.problem, frame)
			}
			press(m, ui.KeyEscape)
		}
		if len(marker.asked) != tt.asked {
			t.Errorf("%s: asked %d times, want %d", tt.problem, len(marker.asked), tt.asked)
		}
	}
}

// An answer for a picker that is closed changes nothing but the cache.
func TestPickerClosedBeforeItsMarksCome(t *testing.T) {
	m, _ := newMarkingApp(t)
	marks := m.HandleEvent(press(m, 'v')())
	press(m, ui.KeyEscape)
	m.HandleEvent(marks())
	if m.ecoPicker.active {
		t.Error("the picker is open again")
	}
}

func TestNPMVersionPickerGolden(t *testing.T) {
	root := filepath.Join(t.TempDir(), "golden-picker")
	isolateEcosystemHome(t)
	registry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/-/npm/v1/security/advisories/bulk" {
			io.WriteString(w, `{"semver":[{"title":"ReDoS in semver","url":"https://github.com/advisories/GHSA-gold-en00-semv","severity":"high","vulnerable_versions":">=7.0.0 <7.5.2"}]}`)
			return
		}
		io.WriteString(w, `{"name":"semver","dist-tags":{"latest":"8.0.0"},"versions":{"6.3.1":{"engines":{"node":">=6"}},"7.3.8":{"engines":{"node":">=10"}},
			"7.4.0":{"engines":{"node":">=10"},"deprecated":"broken"},"7.5.2":{"engines":{"node":">=10"}},"7.6.0":{},"8.0.0-rc.1":{"engines":{"node":">=22"}},"8.0.0":{"engines":{"node":">=22"}}}}`)
	}))
	t.Cleanup(registry.Close)
	t.Setenv("npm_config_registry", registry.URL+"/")
	mustWriteFile(t, filepath.Join(root, "package.json"), `{"name":"golden-picker","engines":{"node":">=18"},"dependencies":{"semver":"^7.3.8"}}`)
	mustWriteFile(t, filepath.Join(root, "package-lock.json"), fmt.Sprintf(`{"name":"golden-picker","lockfileVersion":3,"packages":{"":{"dependencies":{"semver":"^7.3.8"}},
		"node_modules/semver":{"version":"7.3.8","resolved":"%s/semver/-/semver-7.3.8.tgz"}}}`, registry.URL))
	g := newGoldenApp(t, root, 140, 40)
	g.selectProject("golden-picker")
	g.selectPackage("semver")
	g.press("v", "g")
	assertGolden(t, "ecosystem-baseline-frames/npm-version-picker-140x40.ans", g.frame(), stripFrame)
}
