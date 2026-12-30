package main

import (
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/model"
	ui "github.com/nulifyer/guget/internal/ui"
	"github.com/nulifyer/guget/internal/ui/spinner"
	"github.com/nulifyer/guget/internal/ui/text"
)

var (
	uKey   = ui.KeyPress(ui.Key{Code: 'u', Text: "u"})
	escKey = ui.KeyPress(ui.Key{Code: ui.KeyEscape})
)

// holdSettles keeps the settles of keys waiting until release, as a slow one
// does those after it.
func (g *goldenApp) holdSettles() (release func()) {
	if g.m.settles.turn == nil {
		g.m.settles.turn = make(chan struct{}, 1)
	}
	turn := g.m.settles.turn
	turn <- struct{}{}
	return func() { <-turn }
}

// slowCase is host in web, which u writes 1.5.0 of: plugin allows no 2.0.0.
func slowCase(t *testing.T, file string) *goldenApp {
	tc := bulkCase{files: hostInWeb, npm: hostCapped, file: file}
	tc.serve(t)
	g := tc.opened(t)
	g.selectPackage("host")
	return g
}

func (g *goldenApp) manifest() string {
	return readFile(g.t, filepath.Join(g.root, "web", "package.json"))
}

// blockerCounter counts the questions a settle asks the adapter.
type blockerCounter struct {
	ecosystem.Adapter
	peers ecosystem.PeerBlockers
	asked atomic.Int64
}

func (c *blockerCounter) BlockersArePeers() {}
func (c *blockerCounter) Blockers(p ecosystem.Project, dep int, to ecosystem.PublishedVersion) []ecosystem.Blocker {
	c.asked.Add(1)
	return c.peers.Blockers(p, dep, to)
}

// While what u, Ctrl+U or a picked version writes is settled, the event loop
// goes on: it handles keys, the spinner turns, and the status row says so.
func TestASlowSettleBlocksNoKey(t *testing.T) {
	for _, tc := range []struct {
		name, waits, stopped string
		press                func(m *App) ui.Effect
	}{
		{"u", "checking versions for host...", "u host", func(m *App) ui.Effect { return m.HandleEvent(uKey) }},
		{"ctrl+u", "checking versions for ctrl+u...", "ctrl+u", func(m *App) ui.Effect { return m.HandleEvent(ctrl('u')) }},
		{"v", "checking versions for host...", "v host", func(m *App) ui.Effect { return m.applyEcoVersion(selectedRow(m), "1.5.0", scopeSelected) }},
	} {
		t.Run(tc.name, bubble(func(t *testing.T) {
			g := slowCase(t, "web/package.json")
			adapter := g.m.eco.projects[0].adapter
			counter := &blockerCounter{Adapter: adapter, peers: adapter.(ecosystem.PeerBlockers)}
			for _, p := range g.m.eco.projects {
				p.adapter = counter
			}
			before, release := g.manifest(), g.holdSettles()
			effect := tc.press(g.m)
			if n := counter.asked.Load(); n != 0 || effect == nil || !g.m.settles.waiting {
				t.Fatalf("the press settled: %d questions, waiting %v", n, g.m.settles.waiting)
			}
			g.run(effect)
			synctest.Wait()
			if row := g.statusRow(); strings.Contains(row, "checking") {
				t.Errorf("a settle just begun says %q", row)
			}
			time.Sleep(savingNoticeDelay)
			row := g.statusRow()
			g.m.HandleEvent(spinner.TickMsg{})
			if next := g.statusRow(); !strings.Contains(row, tc.waits) || next == row || !strings.Contains(next, tc.waits) {
				t.Errorf("the status row says %q, then %q", row, next)
			}
			g.m.HandleEvent(ui.KeyPress(ui.Key{Code: '?', Text: "?"}))
			if !g.m.help.active || !g.m.settles.waiting {
				t.Error("? was not handled during the settle")
			}
			g.m.HandleEvent(escKey) // the help's
			g.m.HandleEvent(ui.KeyPress(ui.Key{Code: ui.KeyDown}))
			if name := selectedRow(g.m).name; name == "host" || !g.m.settles.waiting {
				t.Errorf("down went to %s, waiting %v", name, g.m.settles.waiting)
			}
			release()
			g.settle()
			if tc.name == "ctrl+u" {
				if !g.m.confirmShown.active {
					t.Fatalf("no question: %q", g.m.ctx.StatusLine)
				}
				g.press("y")
			} else if counter.asked.Load() == 0 && tc.name == "u" {
				t.Error("nothing was settled")
			}
			if got := g.manifest(); got != strings.Replace(before, `"host":"^1.0.0"`, `"host":"^1.5.0"`, 1) {
				t.Errorf("wrote %s\nstatus %q", got, g.m.ctx.StatusLine)
			}
			if tc.name == "u" && !strings.Contains(g.logged(), "u  update host") && !strings.Contains(g.logged(), "Updating host to 1.5.0") {
				t.Errorf("the log has no update:\n%s", g.logged())
			}
		}))
		// Esc stops it: nothing is asked or written, also once it ends.
		t.Run(tc.name+" stopped", bubble(func(t *testing.T) {
			g := slowCase(t, "web/package.json")
			before, release := g.manifest(), g.holdSettles()
			g.run(tc.press(g.m))
			g.m.HandleEvent(escKey)
			if want := "■ Stopped " + tc.stopped; g.m.ctx.StatusLine != want || g.m.actionBusy() || len(g.m.actionQueue) != 0 {
				t.Errorf("status %q, want %q; busy %v, %d queued", g.m.ctx.StatusLine, want, g.m.actionBusy(), len(g.m.actionQueue))
			}
			release()
			g.settle()
			if got := g.manifest(); got != before || g.m.confirmShown.active || !strings.HasPrefix(g.m.ctx.StatusLine, "■ Stopped") {
				t.Errorf("after esc: question %v, status %q, wrote %s", g.m.confirmShown.active, g.m.ctx.StatusLine, got)
			}
			if !strings.Contains(g.logged(), "Dropped 1 queued action at your request") {
				t.Errorf("the log says\n%s", g.logged())
			}
			g.press("u")
			if got := g.manifest(); tc.name == "u" && !strings.Contains(got, `"host":"^1.5.0"`) {
				t.Errorf("the next u wrote %s", got)
			}
		}))
	}
}

// An answer that comes after esc is dropped, also when it was on its way to
// the loop already.
func TestAnAnswerAfterEscIsDropped(t *testing.T) {
	bubble(func(t *testing.T) {
		g := slowCase(t, "web/package.json")
		before := g.manifest()
		answer := g.m.HandleEvent(uKey)()
		g.m.HandleEvent(escKey)
		g.handle(answer)
		g.settle()
		if got := g.manifest(); got != before || !strings.HasPrefix(g.m.ctx.StatusLine, "■ Stopped") {
			t.Errorf("status %q, wrote %s", g.m.ctx.StatusLine, got)
		}
	})(t)
}

// A second press during a settle starts no other: u writes once, Ctrl+U asks
// once.
func TestASecondPressSettlesOnce(t *testing.T) {
	bubble(func(t *testing.T) {
		g := slowCase(t, "web/package.json")
		release := g.holdSettles()
		for _, key := range []ui.KeyEvent{uKey, ctrl('u')} {
			first := g.m.HandleEvent(key)
			if second := g.m.HandleEvent(key); second != nil || len(g.m.actionQueue) != 1 || len(g.m.queuedNames()) != 0 {
				t.Errorf("a second %s: effect %v, %d queued", key, second != nil, len(g.m.actionQueue))
			}
			if first == nil {
				t.Fatalf("%s settles nothing", key)
			}
			g.m.HandleEvent(escKey)
		}
		effect := g.m.HandleEvent(uKey)
		g.m.HandleEvent(uKey)
		g.run(effect)
		release()
		g.settle()
		if n := strings.Count(g.logged(), "Saved: Updated host to 1.5.0"); n != 1 {
			t.Errorf("%d updates:\n%s", n, g.logged())
		}
	})(t)
}

// A reload during a settle drops what it found: u is settled again from the
// projects as they are now.
func TestAReloadDuringASettleDropsItsAnswer(t *testing.T) {
	for _, held := range []bool{true, false} { // the answer comes after the reload, or before its end
		bubble(func(t *testing.T) {
			g := slowCase(t, "web/package.json")
			release := func() {}
			if held {
				release = g.holdSettles()
			}
			g.run(g.m.HandleEvent(uKey))
			mustWriteFile(t, filepath.Join(g.root, "web", "package.json"), packageJSON("web", `"devDependencies":{"host":"^1.0.0"}`))
			g.handle(reloadRequestedMsg{reason: "disk changes detected"})
			if held {
				g.pumpUntil("the reload", hangLimit, func() bool { return !g.m.ctx.Reloading && !g.m.eco.loading })
				if !g.m.settles.waiting {
					t.Fatal("the settle did not outlast the reload")
				}
				release()
			}
			g.settle()
			if got := g.manifest(); !strings.Contains(got, `"host":"^2.0.0"`) {
				t.Errorf("held %v: u wrote %s\nstatus %q", held, got, g.m.ctx.StatusLine)
			}
		})(t)
	}
}

// What is pressed in a view is settled for it, whatever is selected by the
// time the answer comes; Ctrl+U, whose question describes the list, is dropped.
func TestASettleKeepsTheViewItWasPressedIn(t *testing.T) {
	files := map[string]string{
		"a/package.json": packageJSON("a", `"dependencies":{"host":"^1.0.0"}`),
		"b/package.json": packageJSON("b", `"dependencies":{"host":"^1.0.0"}`),
	}
	bubble(func(t *testing.T) {
		tc := bulkCase{files: files, npm: hostCapped}
		tc.serve(t)
		g := tc.opened(t)
		g.selectPackage("host")
		release := g.holdSettles()
		g.run(g.m.HandleEvent(uKey))
		selectProjectFile(t, g.m, filepath.Join(g.root, "a", "package.json"))
		release()
		g.settle()
		for name := range files {
			if got := readFile(t, filepath.Join(g.root, name)); !strings.Contains(got, `"host":"^2.0.0"`) {
				t.Errorf("%s: %s", name, got)
			}
		}
		g.selectProject("All Projects")
		release = g.holdSettles()
		g.run(g.m.HandleEvent(ctrl('u')))
		selectProjectFile(t, g.m, filepath.Join(g.root, "a", "package.json"))
		release()
		g.settle()
		if g.m.confirmShown.active || !strings.Contains(g.m.ctx.StatusLine, "ctrl+u dropped: the list changed") {
			t.Errorf("question %v, status %q", g.m.confirmShown.active, g.m.ctx.StatusLine)
		}
	})(t)
}

// A settle that a background read overlaps settles again until what its
// result needs was all read before it.
func TestASettleThatAReadOverlapsSettlesAgain(t *testing.T) {
	var reads readCount
	reads.begin()
	n := 0
	settle := func() (int, []ecoUpdate) {
		n++
		up := ecoUpdate{edited: []ecoRef{{&ecoProject{}, 0}}, versions: []string{"1.0.0"}}
		if n > 1 {
			up = ecoUpdate{versions: []string{"2.0.0"}}
		}
		return n, []ecoUpdate{up}
	}
	if got, unread := settleRead(&reads, settle); got != 3 || unread != nil {
		t.Errorf("settled %d times, unread %v; want 3: the second chose other versions", got, unread)
	}
	reads.end()
	if got, _ := settleRead(&reads, settle); got != 4 {
		t.Errorf("without a read it settled %d times", got-3)
	}
}

// An answer names the app's projects, never the copies it was settled on.
func TestAnAnswerIsOfTheAppsProjects(t *testing.T) {
	copied, own := &ecoProject{}, &ecoProject{}
	copied.project.Dependencies = append(copied.project.Dependencies, ecosystem.Dependency{})
	var up ecoUpdate
	// Those makeChanges fills, which runs after a settle.
	later := map[string]bool{"sharers": true, "changeRefs": true, "moved": true, "lockRefs": true, "lockLeftDependents": true}
	typ, refs, projects := reflect.TypeOf(up), reflect.TypeOf([]ecoRef(nil)), reflect.TypeOf([]*ecoProject(nil))
	moves := reflect.TypeOf(up.settled)
	set := func(field string, v any) {
		f := reflect.ValueOf(&up).Elem().FieldByName(field)
		reflect.NewAt(f.Type(), f.Addr().UnsafePointer()).Elem().Set(reflect.ValueOf(v))
	}
	for i := range typ.NumField() {
		switch f := typ.Field(i); f.Type {
		case refs:
			set(f.Name, []ecoRef{{copied, 0}})
		case projects:
			set(f.Name, []*ecoProject{copied})
		case moves:
			set(f.Name, map[ecoRef]model.SettledMove{{copied, 0}: {To: "2.0.0"}})
		default:
			if strings.Contains(f.Type.String(), "eco") && f.Type != reflect.TypeOf(up.moves) { // moves are makeChanges'
				t.Errorf("%s may hold a copy: map it in among, and add it here", f.Name)
			}
		}
	}
	up = up.among(map[*ecoProject]*ecoProject{copied: own})
	for i := range typ.NumField() {
		f, v := typ.Field(i), reflect.ValueOf(&up).Elem().Field(i)
		if later[f.Name] {
			continue
		}
		at := reflect.NewAt(f.Type, v.Addr().UnsafePointer()).Elem().Interface()
		if refs, ok := at.([]ecoRef); ok && refs[0].project != own {
			t.Errorf("%s keeps the copy", f.Name)
		}
		if projects, ok := at.([]*ecoProject); ok && projects[0] != own {
			t.Errorf("%s keeps the copy", f.Name)
		}
	}
	if up.settled[ecoRef{own, 0}].To != "2.0.0" || len(up.settled) != 1 {
		t.Errorf("settled is %v", up.settled)
	}
}

// A row that only another project keeps from a newer version is settled off the
// event loop with the others. Until then the panel leaves the reason out.
func TestAKeptRowIsSettledOffTheLoop(t *testing.T) {
	bubble(func(t *testing.T) {
		files := map[string]string{"Cargo.toml": "[workspace]\nmembers = [\"one\", \"two\"]\n\n[workspace.dependencies]\na = \"1.0.0\"\n",
			"one/Cargo.toml": crate("one", "a = { workspace = true }"), "two/Cargo.toml": crate("two", "a = { workspace = true }")}
		tc := bulkCase{files: files, answers: map[string]ecosystem.Assessment{"a": listing("2.0.0", "1.0.0"), "two a": listing("1.0.0")}}
		tc.serve(t)
		g := tc.opened(t)
		g.selectPackage("a")
		shows := func() (icon string, reason bool) {
			g.m.refreshDetail()
			return selectedRow(g.m).statusIcon(), strings.Contains(text.Strip(g.m.detail.vp.View()), "stays in one, not 2.0.0")
		}
		if icon, reason := shows(); icon != "⇑" || !reason {
			t.Errorf("settled, it shows %s, the reason %v", icon, reason)
		}
		g.m.refreshRowsKeepingSelection()
		if icon, reason := shows(); icon != "✓" || reason || g.m.detailUpdates != nil {
			t.Errorf("before that, it shows %s, the reason %v; settled on the loop: %v", icon, reason, g.m.detailUpdates != nil)
		}
		g.handle(ui.ResizeEvent{Width: 200, Height: 40})
		g.settle()
		if icon, reason := shows(); icon != "⇑" || !reason {
			t.Errorf("settled again, it shows %s, the reason %v", icon, reason)
		}
		known := g.m.packages.settled.known[settledKey{selectedRow(g.m).eco.refs[0], true}]
		for picked, up := range g.m.detailUpdates {
			if picked != "2.0.0" || len(up.edited) == 0 || &up.edited[0] != &known.picked.edited[0] {
				t.Errorf("the panel settled %q on the loop", picked)
			}
		}
	})(t)
}
