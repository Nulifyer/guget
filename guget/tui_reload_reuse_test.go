package main

import (
	"context"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
	ui "github.com/nulifyer/guget/internal/ui"
)

// gatedAdapter is npm's adapter whose lookups the test answers: each
// Assess call is counted and waits for release.
type gatedAdapter struct {
	ecosystem.Adapter
	calls   atomic.Int32
	release chan struct{}
}

func (c *gatedAdapter) Assess(ctx context.Context, projects []ecosystem.Project, emit func(project, dep int, a ecosystem.Assessment)) {
	c.calls.Add(1)
	select {
	case <-c.release:
	case <-ctx.Done():
		return
	}
	for i, p := range projects {
		for j := range p.Dependencies {
			emit(i, j, ecosystem.Assessment{Versions: npmVersions("2.0.0", "1.0.0")})
		}
	}
}

// A reload that finds a project as it was keeps its package data, or its
// lookups still running, instead of asking the registry again: Esc on a
// lockfile command and a reload after it cost no new lookups. A changed
// manifest and ctrl+r ask again.
func TestReloadKeepsPackageDataOfUnchangedProjects(t *testing.T) {
	m, messages, project := newActionTestApp(t, "")
	root := filepath.Dir(project)
	manifest := filepath.Join(root, "web", "package.json")
	mustWriteFile(t, manifest, `{"name":"web","dependencies":{"left-pad":"^1.0.0"}}`)
	// A file written just before a load never matches (assessSignature).
	old := time.Now().Add(-time.Minute)
	if err := os.Chtimes(manifest, old, old); err != nil {
		t.Fatal(err)
	}
	counter := &gatedAdapter{release: make(chan struct{})}
	for i, adapter := range m.eco.adapters {
		if adapter.ID() == ecosystem.NPM {
			counter.Adapter = adapter
			m.eco.adapters[i] = counter
		}
	}
	if counter.Adapter == nil {
		t.Fatal("no npm adapter")
	}
	pump := func(what string, done func() bool) {
		t.Helper()
		deadline := time.After(10 * time.Second)
		for !done() {
			select {
			case e := <-messages:
				m.HandleEvent(e)
			case <-time.After(10 * time.Millisecond):
			case <-deadline:
				t.Fatalf("%s did not happen; npm lookups %d", what, counter.calls.Load())
			}
		}
	}
	reload := func(reason string) {
		t.Helper()
		m.HandleEvent(reloadRequestedMsg{reason: reason})
		pump(reason+" reload", func() bool { return !m.ctx.Reloading && !m.eco.loading && m.npmProject() != nil })
	}
	leftPad := func() *ecoProject { return m.npmProject() }
	loaded := func() bool {
		p := leftPad()
		return p != nil && len(p.assessments) == 1 && p.stale == nil && len(p.assessments[0].Versions) == 2
	}

	reload("disk changes detected")
	pump("the first lookup", func() bool { return counter.calls.Load() == 1 })

	// Esc stopped a lockfile command while the lookup ran: the lookup goes
	// on, and so do the footer's count and time.
	done, total, started := m.ctx.LoadingDone, m.ctx.LoadingTotal, m.eco.loadStarted
	reload("lockfile command stopped")
	if loaded() {
		t.Fatal("assessed before the registry answered")
	}
	if m.ctx.LoadingDone != done || m.ctx.LoadingTotal != total || !m.eco.loadStarted.Equal(started) {
		t.Fatalf("loading %d/%d since %v after the reload; was %d/%d since %v", m.ctx.LoadingDone, m.ctx.LoadingTotal, m.eco.loadStarted, done, total, started)
	}
	close(counter.release)
	pump("the kept lookup's answer", loaded)
	if n := counter.calls.Load(); n != 1 {
		t.Fatalf("%d lookups; the reload restarted the running one", n)
	}

	// A lockfile update that changed nothing of the project.
	reload("lockfiles updated")
	time.Sleep(50 * time.Millisecond)
	if n := counter.calls.Load(); n != 1 || !loaded() {
		t.Fatalf("%d lookups, loaded %v after a reload of an unchanged project", n, loaded())
	}
	if m.ctx.LoadingTotal != 0 {
		t.Fatalf("the unchanged project counts %d packages to load", m.ctx.LoadingTotal)
	}

	// A changed manifest is assessed again.
	if err := os.WriteFile(manifest, []byte(`{"name":"web","dependencies":{"left-pad":"^1.1.0"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	reload("disk changes detected")
	pump("the changed manifest's lookup", func() bool { return counter.calls.Load() == 2 && loaded() })

	// ctrl+r asks again.
	m.HandleEvent(ui.KeyPress(ui.Key{Code: 'r', Mod: ui.ModCtrl}))
	pump("ctrl+r's lookup", func() bool { return counter.calls.Load() == 3 && loaded() })
}

// npmProject is the loaded npm project, or nil.
func (m *App) npmProject() *ecoProject {
	for _, p := range m.eco.projects {
		if p.project.Ecosystem == ecosystem.NPM {
			return p
		}
	}
	return nil
}

// The footer counts a package with its first project's answer, as its row
// in All Projects fills then, and ends the load with the last answer.
func TestLoadCountFollowsTheFirstAnswer(t *testing.T) {
	dep := func(name string) ecosystem.Dependency {
		return ecosystem.Dependency{Name: name, Source: "https://registry"}
	}
	one := &ecoProject{project: ecosystem.Project{Manifest: "one", Dependencies: []ecosystem.Dependency{dep("X"), dep("Y")}}}
	two := &ecoProject{project: ecosystem.Project{Manifest: "two", Dependencies: []ecosystem.Dependency{dep("X")}}}
	m := &App{ctx: &AppContext{}}
	m.resetPending([]*ecoProject{one, two}, true, false)
	if m.ctx.LoadingDone != 0 || m.ctx.LoadingTotal != 2 {
		t.Fatalf("start %d/%d", m.ctx.LoadingDone, m.ctx.LoadingTotal)
	}
	m.arrived(one, 0)
	if m.ctx.LoadingDone != 1 || m.eco.loadEnded {
		t.Fatalf("after X's first answer %d/%d, ended %v", m.ctx.LoadingDone, m.ctx.LoadingTotal, m.eco.loadEnded)
	}
	m.arrived(one, 1)
	if m.ctx.LoadingDone != 1 || m.eco.loadEnded || !m.ctx.Loading {
		t.Fatalf("every package answered once, one answer still out: %d/%d, ended %v", m.ctx.LoadingDone, m.ctx.LoadingTotal, m.eco.loadEnded)
	}
	m.arrived(two, 0)
	if m.ctx.LoadingDone != 2 || !m.eco.loadEnded || m.ctx.Loading {
		t.Fatalf("after the last answer %d/%d, ended %v", m.ctx.LoadingDone, m.ctx.LoadingTotal, m.eco.loadEnded)
	}
}
