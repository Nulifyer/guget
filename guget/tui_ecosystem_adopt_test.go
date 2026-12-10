package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/edit"
	ui "github.com/nulifyer/guget/internal/ui"
	text "github.com/nulifyer/guget/internal/ui/text"
)

// fakeAdopter is LibMan's adapter whose Adopt, which would ask the CDNs,
// plans a fixed edit of libman.json instead, and counts its calls.
type fakeAdopter struct {
	ecosystem.Adapter
	real     ecosystem.Adopter
	adopts   atomic.Int32
	versions []string
	fail     error
}

func (f *fakeAdopter) AdoptOffer(project ecosystem.Project, dep int) (ecosystem.AdoptOffer, bool) {
	return f.real.AdoptOffer(project, dep)
}

func (f *fakeAdopter) Adopt(_ context.Context, project ecosystem.Project, dep int, version string) (ecosystem.Adoption, error) {
	f.adopts.Add(1)
	f.versions = append(f.versions, version)
	if f.fail != nil {
		return ecosystem.Adoption{}, f.fail
	}
	path := filepath.Join(filepath.Dir(project.Manifest), "libman.json")
	before, _ := os.ReadFile(path)
	after := strings.Replace(string(before), `"destination":"wwwroot/lib/jquery"}`, `"destination":"wwwroot/lib/jquery"},{"provider":"jsdelivr","library":"bootstrap@5.3.3","destination":"wwwroot/lib/bootstrap","files":["dist/js/bootstrap.js"]}`, 1)
	change, err := edit.NewChange(path, before, []byte(after))
	return ecosystem.Adoption{Name: "bootstrap", Version: "5.3.3", Source: "jsdelivr", Changes: []edit.Change{change},
		Question: "Add bootstrap 5.3.3 to libman.json from jsdelivr? The files stay as they are.",
		Done:     "Added bootstrap 5.3.3 to libman.json from jsdelivr; the files stayed as they were",
		Notes:    []string{"dist/js/bootstrap.js differs only in line endings"}}, err
}

func withFakeAdopter(m *App) *fakeAdopter {
	fake := &fakeAdopter{}
	for _, p := range m.eco.projects {
		if p.project.Ecosystem == ecosystem.LibMan {
			fake.Adapter = p.adapter
			inner := p.adapter
			if o, ok := inner.(offlineAdapter); ok {
				inner = o.Adapter
			}
			fake.real = inner.(ecosystem.Adopter)
			p.adapter = fake
		}
	}
	return fake
}

// u on a copied library explains itself in the detail first, checks the
// files off the event loop, and asks with Cancel focused before it writes
// anything; Ctrl+U and U never adopt.
func TestUAdoptsACopiedLibraryAfterAQuestion(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	m, root := newMixedEcosystemApp(t)
	m.ctx.Width, m.ctx.Height = 160, 48
	fake := withFakeAdopter(m)
	m.packages.cursor = rowNamed(t, m, "bootstrap")
	m.refreshDetail()
	if detail := text.Strip(m.detail.vp.View()); !strings.Contains(detail, "Adding it to the manifest") || !strings.Contains(detail, "u adds bootstrap 5.3.3 to libman.json") {
		t.Fatalf("detail:\n%s", detail)
	}

	// U and Ctrl+U adopt nothing.
	follow(t, m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'U'})))
	if fake.adopts.Load() != 0 {
		t.Fatal("U adopted")
	}
	m.packages.cursor = rowNamed(t, m, "bootstrap")
	follow(t, m, m.pressUpdateShown(false))
	if m.confirmShown.active {
		m.confirmShown.closeOverlay()
	}
	if fake.adopts.Load() != 0 {
		t.Fatal("Ctrl+U adopted")
	}

	m.packages.cursor = rowNamed(t, m, "bootstrap")
	effect := press(m, 'u')
	if effect == nil || fake.adopts.Load() != 0 || !strings.Contains(m.ctx.StatusLine, "Checking bootstrap 5.3.3") {
		t.Fatalf("u planned on the event loop: %d adopts, status %q", fake.adopts.Load(), m.ctx.StatusLine)
	}
	if again := press(m, 'u'); again != nil || !strings.Contains(m.ctx.StatusLine, "Still checking bootstrap") {
		t.Fatalf("second u: %q", m.ctx.StatusLine)
	}
	m.HandleEvent(effect())
	if !m.confirmUpdate.active || m.confirmUpdate.focus != 0 {
		t.Fatalf("no question, or Add focused: %+v", m.confirmUpdate.active)
	}
	frame := text.Strip(m.Render().Content)
	if !strings.Contains(frame, "Add bootstrap 5.3.3 to libman.json from") || !strings.Contains(frame, "jsdelivr? The files stay as they are.") || !strings.Contains(frame, "▸ Cancel ◂  [ Add ]") {
		t.Fatalf("question:\n%s", frame)
	}
	libman := filepath.Join(root, "Web", "libman.json")
	before, _ := os.ReadFile(libman)
	// Enter on Cancel writes nothing.
	m.HandleEvent(ui.KeyPress(ui.Key{Code: ui.KeyEnter}))
	if after, _ := os.ReadFile(libman); string(after) != string(before) || m.confirmUpdate.active {
		t.Fatal("Cancel wrote libman.json")
	}

	m.HandleEvent(press(m, 'u')())
	write, ok := follow(t, m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'y'})))
	if !ok || write.err != nil || write.written != 1 {
		t.Fatalf("write %+v", write)
	}
	m.HandleEvent(write)
	if !strings.HasPrefix(m.ctx.StatusLine, "✓ Added bootstrap 5.3.3 to libman.json from jsdelivr") || !strings.Contains(m.ctx.StatusLine, "line endings") {
		t.Fatalf("status %q", m.ctx.StatusLine)
	}
	if after, _ := os.ReadFile(libman); !strings.Contains(string(after), "bootstrap@5.3.3") {
		t.Fatalf("libman.json:\n%s", after)
	}
}

// A refusal arrives as a status; v adopts at the version it picks.
func TestAdoptRefusalAndVersionPick(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	m, _ := newMixedEcosystemApp(t)
	m.ctx.Width, m.ctx.Height = 160, 48
	fake := withFakeAdopter(m)
	fake.fail = errorString("wwwroot/lib/bootstrap differs from bootstrap 5.3.3 on jsdelivr in dist/js/bootstrap.js; adding it would let a restore overwrite those edits")
	m.packages.cursor = rowNamed(t, m, "bootstrap")
	m.HandleEvent(press(m, 'u')())
	if m.confirmUpdate.active || !strings.Contains(m.ctx.StatusLine, "Not added") || !strings.Contains(m.ctx.StatusLine, "dist/js/bootstrap.js") {
		t.Fatalf("status %q", m.ctx.StatusLine)
	}
	if problem := m.selectedRowRefusal("Choosing a version"); problem != "" {
		t.Fatalf("v refused: %s", problem)
	}
	fake.fail = nil
	row := m.packages.rows[m.packages.cursor]
	m.HandleEvent(m.applyEcoVersion(row, "5.3.2", scopeSelected)())
	if got := fake.versions[len(fake.versions)-1]; got != "5.3.2" || !m.confirmUpdate.active {
		t.Fatalf("v adopted at %q, question %v", got, m.confirmUpdate.active)
	}
}

type errorString string

func (e errorString) Error() string { return string(e) }
