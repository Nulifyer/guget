package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	ui "github.com/nulifyer/guget/internal/ui"
)

// needsHeld is loaded, whether or not the needs of the rows are still read.
func needsHeld(m *App) bool {
	needs := m.packages.needs.cancel
	m.packages.needs.cancel = nil
	defer func() { m.packages.needs.cancel = needs }()
	return loaded(m)
}

// needsApp is an app on files, with its first project's packages in focus.
// Each registration request of a package goes through gate, which may be nil.
func needsApp(t *testing.T, files map[string]string, packages []goldenFeedPackage, settled func(*App) bool, gate func(string, *http.Request)) (*goldenApp, *goldenFeed) {
	t.Helper()
	isolateNuGetUser(t)
	feed := newGoldenFeed(t, packages, false)
	feed.gate = gate
	root := t.TempDir()
	for name, content := range files {
		mustWriteFile(t, filepath.Join(root, filepath.FromSlash(name)), content)
	}
	mustWriteFile(t, filepath.Join(root, "NuGet.Config"), `<configuration><packageSources><clear/><add key="local" value="`+feed.indexURL()+`"/></packageSources></configuration>`)
	g := newGoldenAppWith(t, root, 200, 40, settled, BuiltFlags{NoUpdateCheck: true, NoMouse: true})
	captureAppLog(t, g)
	g.m.focus = focusPackages
	return g, feed
}

// holdFirst is a gate that holds the first request of id until release.
func holdFirst(id string) (gate func(string, *http.Request), release func()) {
	held, first := make(chan struct{}), atomic.Bool{}
	return func(asked string, r *http.Request) {
		if strings.EqualFold(asked, id) && first.CompareAndSwap(false, true) {
			select {
			case <-held:
			case <-r.Context().Done():
			}
		}
	}, sync.OnceFunc(func() { close(held) })
}

// aNeedsNewerC is A, whose 11.0.0 needs C 11.0.0 through B, which nothing
// declares. C has no net8.0 build past 10.0.0.
var aNeedsNewerC = map[string]string{"app/app.csproj": droppedProject("net8.0", []string{"A", "C"})}

// A row shows the newest version until the background read has what it needs.
// It then shows the version u writes, as the detail panel, Ctrl+U and list do.
func TestARowReadsItsNeedsInTheBackground(t *testing.T) {
	for _, view := range []string{"app/app.csproj", ""} {
		t.Run("view "+view, bubble(func(t *testing.T) {
			feed := []goldenFeedPackage{needsB, needsC, droppedC}
			gate, release := holdFirst("B")
			g, served := needsApp(t, aNeedsNewerC, feed, needsHeld, gate)
			if view != "" {
				selectProjectFile(t, g.m, filepath.Join(g.root, filepath.FromSlash(view)))
			}
			g.selectPackage("A")
			if got := selectedRow(g.m).eco.Update; got != "11.0.0" || g.m.packages.needs.cancel == nil {
				t.Fatalf("before the read the row shows %q, reading %v", got, g.m.packages.needs.cancel != nil)
			}
			release()
			g.settledWhen = nil
			g.settle()
			e := selectedRow(g.m).eco
			if e.Update != "10.0.0" || !strings.Contains(g.line("A"), "10.0.0 (11.0.0)") {
				t.Errorf("after it the row shows %q: %q", e.Update, g.line("A"))
			}
			if detail := g.detailText("A"); !strings.Contains(detail, "u 10.0.0") || !strings.Contains(detail, "also updates C 9.0.0 → 10.0.0") || strings.Contains(detail, "not checked") {
				t.Errorf("the detail is %s", detail)
			}
			if plan := g.m.planShownUpdate(); len(plan.settled.Reads) == 0 || len(plan.rows) != 2 {
				t.Errorf("Ctrl+U would update %d packages", len(plan.rows))
			}
			for _, row := range listedAs(t, g.root, "list", "--metadata") {
				if row.Package == "A" && deref(row.UpdateTarget) != e.Update {
					t.Errorf("list has %s, the row %s", deref(row.UpdateTarget), e.Update)
				}
			}
			reads := served.registrationReadsOf("B")
			g.run(afterSettle(g.m, g.m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u', Text: "u"}))))
			if g.m.readingUpdate {
				t.Error("u reads again")
			}
			g.handle(ui.KeyPress(ui.Key{Code: 'y', Text: "y"}))
			g.settle()
			if got := writtenVersions(t, g.root, aNeedsNewerC); got != "app: A 10.0.0, C 10.0.0" {
				t.Errorf("u wrote %s", got)
			}
			if again := served.registrationReadsOf("B"); again != reads {
				t.Errorf("B was read %d more times", again-reads)
			}
		}))
	}
}

// chains are n packages T0, T1, ... that each need N0, N1, ..., which nothing
// declares, and a project with them all.
func chains(n int) (files map[string]string, packages []goldenFeedPackage) {
	var refs []string
	for i := range n {
		top, need := fmt.Sprintf("T%d", i), fmt.Sprintf("N%d", i)
		packages = append(packages, feedLine(top, need), feedLine(need))
		refs = append(refs, top)
	}
	return map[string]string{"app/app.csproj": droppedProject("net8.0", refs)}, packages
}

// The background read leaves two thirds of a source's requests to the user:
// while the feed answers none of its own, u reads and writes.
func TestTheUsersReadIsNotBehindTheBackgroundOnes(t *testing.T) {
	bubble(func(t *testing.T) {
		const share = 8
		files, packages := chains(40)
		held, release := atomic.Int64{}, make(chan struct{})
		defer close(release)
		g, feed := needsApp(t, files, packages, needsHeld, func(id string, r *http.Request) {
			// The background can have no more than share in flight, so any
			// request past them is the user's.
			if strings.HasPrefix(id, "n") && held.Add(1) <= share {
				select {
				case <-release:
				case <-r.Context().Done():
				}
			}
		})
		if got := held.Load(); got != share {
			t.Fatalf("%d background requests in flight, want %d", got, share)
		}
		g.selectPackage("T39")
		g.press("u")
		if got := writtenVersions(t, g.root, files); !strings.Contains(got, "T39 11.0.0") {
			t.Errorf("u waits: the file has %s; %q", got, g.m.ctx.StatusLine)
		}
		if feed.registrationReadsOf("N39") == 0 {
			t.Error("u read nothing")
		}
	})(t)
}

// A load of the workspace ends the background read of the one before.
func TestAReloadStopsTheBackgroundRead(t *testing.T) {
	bubble(func(t *testing.T) {
		files, packages := chains(20)
		var held, stopped atomic.Int64
		var open atomic.Bool
		g, feed := needsApp(t, files, packages, needsHeld, func(id string, r *http.Request) {
			if strings.HasPrefix(id, "n") && !open.Load() {
				held.Add(1)
				<-r.Context().Done()
				stopped.Add(1)
			}
		})
		if held.Load() == 0 || stopped.Load() != 0 {
			t.Fatalf("%d held, %d stopped", held.Load(), stopped.Load())
		}
		first := held.Load()
		open.Store(true)
		g.settledWhen = nil
		g.m.requestReload(reloadRequestedMsg{reason: manualReloadReason})
		g.settle()
		synctest.Wait()
		if stopped.Load() != first {
			t.Errorf("%d of %d requests were stopped", stopped.Load(), first)
		}
		for i := range 20 {
			// Those of the first read, stopped, and the one after the load.
			if id := fmt.Sprintf("N%d", i); feed.registrationReadsOf(id) == 0 || feed.registrationReadsOf(id) > 2 {
				t.Errorf("%s was read %d times", id, feed.registrationReadsOf(id))
			}
		}
	})(t)
}

// The background read waits for the adapter to have every answer. A list can
// show the versions before that: a reload's carried over from the load before,
// a first load's while their advisories are read.
func TestTheBackgroundReadWaitsForTheAnswers(t *testing.T) {
	settled := func(m *App) bool {
		return !m.ctx.Reloading && !m.eco.loading && m.packages.settled.known != nil && m.packages.settled.cancel == nil && m.packages.needs.cancel == nil
	}
	for _, reload := range []bool{true, false} {
		t.Run(fmt.Sprintf("reload %v", reload), bubble(func(t *testing.T) {
			var holding atomic.Bool
			holding.Store(!reload)
			release := make(chan struct{})
			hold := func(r *http.Request) {
				if holding.Load() {
					select {
					case <-release:
					case <-r.Context().Done():
					}
				}
			}
			var audit *httptest.Server
			audit = serveHTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/index.json":
					fmt.Fprintf(w, `{"version":"3.0.0","resources":[{"@id":"%s/pages.json","@type":"VulnerabilityInfo/6.7.0"}]}`, audit.URL)
				default:
					hold(r)
					fmt.Fprint(w, `[]`)
				}
			}))
			t.Cleanup(audit.Close)
			files := map[string]string{"app/app.csproj": aNeedsNewerC["app/app.csproj"]}
			first := settled
			if reload {
				first = nil
			} else {
				files["app/NuGet.Config"] = `<configuration><auditSources><add key="audit" value="` + audit.URL + `/index.json"/></auditSources></configuration>`
			}
			g, feed := needsApp(t, files, []goldenFeedPackage{needsB, needsC, droppedC}, first, func(id string, r *http.Request) {
				if reload {
					hold(r)
				}
			})
			if reload {
				holding.Store(true)
				g.settledWhen = settled
				g.m.requestReload(reloadRequestedMsg{reason: manualReloadReason})
				g.settle()
			}
			if got := g.m.packages.needs.checked; len(got) != 0 {
				t.Errorf("%d rows were checked before the answers came", len(got))
			}
			before := feed.registrationReadsOf("B")
			close(release)
			g.settledWhen = nil
			g.settle()
			g.selectPackage("A")
			if got := selectedRow(g.m).eco.Update; got != "10.0.0" || feed.registrationReadsOf("B") != before+1 {
				t.Errorf("the row shows %q after %d reads of B, want 10.0.0 after 1", got, feed.registrationReadsOf("B")-before)
			}
		}))
	}
}

// A row whose needs a source did not give keeps its target, and the detail
// panel says so. They are asked for once, until u asks itself.
func TestARowSaysItsNeedsWereNotChecked(t *testing.T) {
	bubble(func(t *testing.T) {
		broken := needsC
		broken.fail = "broken"
		files := map[string]string{"app/app.csproj": aNeedsNewerC["app/app.csproj"], "lib/lib.csproj": aNeedsNewerC["app/app.csproj"]}
		g, feed := needsApp(t, files, []goldenFeedPackage{needsB, feedLine("D", "B"), broken, droppedC}, nil, nil)
		for _, view := range []string{"app/app.csproj", "lib/lib.csproj"} {
			selectProjectFile(t, g.m, filepath.Join(g.root, filepath.FromSlash(view)))
			g.m.refreshRowsKeepingSelection()
			g.handle(ui.ResizeEvent{Width: 200, Height: 40})
			g.settle()
			detail := g.detailText("A")
			if got := selectedRow(g.m).eco.Update; got != "11.0.0" || !strings.Contains(detail, "? needs not checked: B") {
				t.Errorf("%s: the row shows %q, the detail %s", view, got, detail)
			}
			if strings.Contains(g.detailText("C"), "not checked") {
				t.Errorf("%s: C is marked too", view)
			}
		}
		if n := feed.registrationReadsOf("B"); n != 1 {
			t.Errorf("B was asked for %d times", n)
		}
		g.selectPackage("A")
		g.press("u")
		if n := feed.registrationReadsOf("B"); n < 2 || !strings.Contains(g.m.ctx.StatusLine+g.m.lastWriteNotice, "needs not checked: B") {
			t.Errorf("u: B asked for %d times, status %q", n, g.m.ctx.StatusLine)
		}
	})(t)
}

// Logs what the background read costs in a workspace of 300 projects of 41
// packages whose new versions each need a package nothing declares (go test
// -v), and how long drawing takes while it runs and after.
func TestRowNeedsTimes(t *testing.T) {
	if testing.Short() {
		t.Skip("loads 300 projects")
	}
	files, packages := chains(41)
	projects, body := timedProjects(), files["app/app.csproj"]
	files = map[string]string{}
	for i := range projects {
		files[fmt.Sprintf("p%d/p%d.csproj", i, i)] = body
	}
	var reads atomic.Int64
	start := time.Now()
	ready := false // the rows are settled for the first time, and the read begins
	g, _ := needsApp(t, files, packages, func(m *App) bool { ready = ready || m.packages.settled.known != nil && needsHeld(m); return ready },
		func(id string, _ *http.Request) {
			if strings.HasPrefix(id, "n") {
				reads.Add(1)
			}
		})
	settled := time.Since(start)
	took := func(do func()) time.Duration {
		start := time.Now()
		do()
		return time.Since(start).Round(10 * time.Microsecond)
	}
	var draws, events []time.Duration
	start = time.Now()
	for g.m.packages.needs.cancel != nil {
		select {
		case e := <-g.events:
			events = append(events, took(func() { g.handle(e) }))
		case <-time.After(10 * time.Millisecond):
			draws = append(draws, took(func() { g.m.Render() }))
		}
	}
	pass := time.Since(start)
	if len(draws) == 0 || reads.Load() != 41 {
		t.Fatalf("%d draws, %d requests", len(draws), reads.Load())
	}
	slices.Sort(draws)
	slices.Sort(events)
	t.Logf("%d projects: rows settled after %v; background read %v, %d requests; meanwhile a draw takes %v (longest %v), the longest event %v; a draw after it %v",
		projects, settled.Round(time.Millisecond), pass.Round(time.Millisecond), reads.Load(), draws[len(draws)/2], draws[len(draws)-1], events[len(events)-1], took(func() { g.m.Render() }))
}
