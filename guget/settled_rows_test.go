package main

import (
	"cmp"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/model"
	ui "github.com/nulifyer/guget/internal/ui"
	"github.com/nulifyer/guget/internal/ui/text"
)

// opened is the app on tc's workspace, with its project or All Projects
// selected, and the packages in focus.
func (tc bulkCase) opened(t *testing.T) *goldenApp {
	t.Helper()
	root := tc.write(t)
	g := newGoldenAppWith(t, root, 200, 40, nil, BuiltFlags{NoUpdateCheck: true, NoMouse: true, UpdateTarget: tc.policy})
	captureAppLog(t, g)
	if tc.file == "" {
		g.selectProject("All Projects")
	} else {
		selectProjectFile(t, g.m, filepath.Join(root, filepath.FromSlash(tc.file)))
	}
	g.m.focus = focusPackages
	g.handle(ui.ResizeEvent{Width: 200, Height: 40}) // the selection above is no event
	g.settle()
	return g
}

// dotnetCases are nugetCases, whose feed serveNuGet serves, with u in place of
// U, and listNuGetCases.
func dotnetCases() []singleCase {
	cases := slices.Clone(nugetCases)
	for i := range cases {
		cases[i].all = false
	}
	for _, tc := range listNuGetCases {
		tc.feeds = oneFeed(listNuGetFeed...)
		cases = append(cases, tc)
	}
	return cases
}

// offered are the versions row shows that u writes: the update, or the one
// past its hold.
func offered(r *model.Row) []string {
	versions := r.RefUpdates
	if versions == nil {
		versions = []string{r.Update}
		if r.Update == "" {
			versions = []string{r.PastHold}
		}
	}
	return distinct(versions)
}

func distinct(versions []string) []string {
	versions = slices.DeleteFunc(slices.Clone(versions), func(v string) bool { return v == "" })
	slices.Sort(versions)
	return slices.Compact(versions)
}

// ends are the oldest and the newest of versions, which is what a row shows.
func ends(v ecosystem.Versioning, versions []string) string {
	if len(versions) == 0 {
		return ""
	}
	versions = slices.Clone(versions)
	slices.SortFunc(versions, func(a, b string) int { c, _ := v.Compare(a, b); return c })
	return versions[0] + " " + versions[len(versions)-1]
}

// written are the versions of the package that out's moves are to.
func (out singleOutcome) written(name string) []string {
	var versions []string
	for _, move := range out.moves {
		if _, rest, ok := strings.Cut(move, " "); ok {
			if version, ok := strings.CutPrefix(rest, name+" "); ok {
				versions = append(versions, strings.TrimLeft(version, "~=^"))
			} else if version, ok := strings.CutPrefix(move, "waits "+name+" "); ok {
				versions = append(versions, version)
			}
		}
	}
	return distinct(versions)
}

// A row offers the versions u then writes, and keeps the marker of a newer
// one when it stops below its package's own target.
func TestARowShowsTheVersionUWrites(t *testing.T) {
	for i, tc := range slices.Concat(singleCases, dotnetCases()) {
		if tc.version != "" || tc.all {
			continue // v and U: the row speaks of u
		}
		t.Run(tc.name, bubble(func(t *testing.T) {
			tc.serve(t)
			dotnet := i >= len(singleCases)
			if dotnet && tc.feeds == nil {
				tc.serveNuGet(t)
			}
			g := tc.opened(t)
			g.selectPackage(tc.pkg)
			e := selectedRow(g.m).eco
			shows, status := offered(&e.Row), e.Status()
			own := e.judged()
			if dotnet && (allReadOnly(e.refs) || tc.name == "bounded range with nothing newer inside") {
				// A read-only row, or a range Guget cannot rewrite: u says so.
				if moves := tc.pressed(t).moves; e.Update != "" || len(moves) > 0 {
					t.Errorf("shows %q, u wrote %q", e.Update, moves)
				}
				return
			}
			out := tc.pressed(t)
			writes := out.written(tc.pkg)
			if dotnet {
				writes = distinct(append(writes, out.written("V")...)) // the property of two packages
				for i, spec := range writes {
					writes[i] = nugetWritten(spec, cmp.Or(e.Update, e.PastHold))
				}
				writes = distinct(writes)
			}
			if got, want := ends(e.Versioning(), shows), ends(e.Versioning(), writes); got != want {
				t.Errorf("the row shows %q, u wrote %q", got, want)
			}
			if len(writes) == 0 && (e.Update != "" || e.Stable == "" || status != model.StatusLatest && status != model.StatusFailed) {
				t.Errorf("nothing to write: shows %q (%s), status %s", e.Update, e.Stable, status)
			}
			if own != e && len(writes) == 1 && e.Stable == "" {
				t.Errorf("u writes %s, not %s, and the row names no newer version", writes[0], own.Update)
			}
		}))
	}
}

// rowsApart counts the rows of tc's view for which u and Ctrl+U write other
// versions, among those one of them writes something for.
func (tc bulkCase) rowsApart(t *testing.T) (apart []string, rows int) {
	t.Helper()
	m := tc.opened(t).m
	var shown []packageRow
	var packages [][]ecoRef
	for _, row := range m.packages.rows {
		if row.eco != nil && !allReadOnly(row.eco.refs) {
			shown, packages = append(shown, row), append(packages, row.eco.refs)
		}
	}
	every := m.updatesEveryProject(scopeSelected)
	bulk := settleEcoPackages(m.eco.projects, packages, false, every)
	for i, row := range shown {
		own := row.eco.judged()
		single := make([]string, len(own.refs))
		if own.updates() && row.err == nil {
			if s, ok := settleRow(m.eco.projects, own.refs, keyRequest(every, own.Update == ""), own.Update == ""); ok {
				single = s.to
			}
		}
		var together []string
		for _, move := range bulk.packages[i] {
			together = append(together, move.To)
		}
		if len(distinct(single)) == 0 && len(distinct(together)) == 0 {
			continue
		}
		if rows++; !slices.Equal(single, together) {
			apart = append(apart, fmt.Sprintf("%s: u %q, Ctrl+U %q", row.name, single, together))
		}
	}
	return apart, rows
}

// Logs where u and Ctrl+U write other versions (go test -v): why a row, which
// speaks of u, is not settled with Ctrl+U's one request.
func TestRowsUAndCtrlUWriteApart(t *testing.T) {
	singles := make([]bulkCase, 0, len(singleCases))
	for _, tc := range singleCases {
		if tc.version == "" && !tc.all {
			singles = append(singles, tc.bulkCase)
		}
	}
	var dotnet []bulkCase
	for _, tc := range dotnetCases() {
		if tc.version == "" && tc.feeds != nil {
			dotnet = append(dotnet, tc.bulkCase)
		}
	}
	for _, set := range []struct {
		name  string
		cases []bulkCase
	}{{"single", singles}, {"bulk", bulkCases}, {"dotnet", dotnet}} {
		cases, apart, rows := 0, 0, 0
		for _, tc := range set.cases {
			t.Run(set.name+"/"+tc.name, bubble(func(t *testing.T) {
				tc.serve(t)
				differ, n := tc.rowsApart(t)
				if rows, apart = rows+n, apart+len(differ); len(differ) > 0 {
					cases++
					t.Log(strings.Join(differ, "\n"))
				}
			}))
		}
		t.Logf("%s: %d of %d workspaces, %d of %d rows", set.name, cases, len(set.cases), apart, rows)
		if cases == 0 {
			t.Errorf("%s: u and Ctrl+U write the same everywhere; the fixtures no longer tell them apart", set.name)
		}
	}
}

// line is the package's line in the list.
func (g *goldenApp) line(name string) string {
	g.t.Helper()
	for _, line := range strings.Split(text.Strip(g.m.packages.Draw(ui.Rect{W: 90, H: 30})), "\n") {
		if strings.Contains(line, " "+name+" ") {
			return line
		}
	}
	g.t.Fatalf("no line for %s", name)
	return ""
}

func (g *goldenApp) detailText(name string) string {
	g.selectPackage(name)
	return strings.Join(strings.Fields(text.Strip(g.m.renderDetail(selectedRow(g.m)))), " ")
}

// A package another one caps offers the version u writes, with the newer one
// still named; the detail panel and the question of Ctrl+U say the same.
func TestACappedRowOffersTheLowerVersion(t *testing.T) {
	for _, file := range []string{"", "web/package.json"} {
		tc := bulkCase{files: hostInWeb, npm: hostCapped, file: file}
		tc.serve(t)
		g := tc.opened(t)
		if line := g.line("host"); !strings.Contains(line, "⇑ host") || !strings.Contains(line, "1.5.0 (2.0.0)") {
			t.Errorf("%q: the row is %q", file, line)
		}
		detail := g.detailText("host")
		for _, want := range []string{"u 1.5.0 minor", "v 2.0.0 major", "^1.0.0 → ^1.5.0", "! stops at 1.5.0 in web, not 2.0.0: plugin ^1.0.0 allows host ^1.0.0 only (package.json)"} {
			if !strings.Contains(detail, want) {
				t.Errorf("%q: the detail lacks %q: %s", file, want, detail)
			}
		}
		plan := g.m.planShownUpdate()
		if len(plan.rows) != 1 || plan.rows[0].name != "host" || plan.majors != 0 {
			t.Errorf("%q: Ctrl+U would update %d packages, %d majors", file, len(plan.rows), plan.majors)
		}
	}
}

// A package nothing newer fits offers no update and keeps the marker; the
// detail panel gives the reason once, and u says what it said before.
func TestARowNothingFitsOffersNoUpdate(t *testing.T) {
	tc := bulkCase{files: hostInWeb, npm: peerDocs{"host": {{"1.0.0", ""}, {"2.0.0", ""}}, "plugin": hostCapped["plugin"]}, file: "web/package.json"}
	tc.serve(t)
	g := tc.opened(t)
	line := g.line("host")
	if !strings.Contains(line, "⇑ host") || !strings.Contains(line, " (2.0.0)") || strings.Contains(line, blockersTag) {
		t.Errorf("the row is %q", line)
	}
	const why = "plugin ^1.0.0 allows host ^1.0.0 only (package.json)"
	detail := g.detailText("host")
	if strings.Count(detail, "plugin") != 1 || !strings.Contains(detail, "! "+why) || !strings.Contains(detail, "v 2.0.0 major") || strings.Contains(detail, "→") || strings.Contains(detail, "up to date") {
		t.Errorf("the detail is %s", detail)
	}
	if note := g.m.moreUpdatesNote("plugin"); note != "" {
		t.Errorf("counts %q", note)
	}
	g.press("u")
	if got := g.m.ctx.StatusLine; !strings.Contains(got, why) {
		t.Errorf("u says %q", got)
	}
}

// Until what u writes is known the row shows its package's own target, and
// the Available column is as wide before as after.
func TestRowsShowTheirOwnTargetUntilSettled(t *testing.T) {
	tc := bulkCase{files: hostInWeb, npm: hostCapped, file: "web/package.json"}
	tc.serve(t)
	g := tc.opened(t)
	after := g.m.packageColumns(90)
	send := g.m.send
	var sent []ui.Event
	done := make(chan struct{})
	g.m.send = func(e ui.Event) { sent = append(sent, e); close(done) }
	g.m.refreshRowsKeepingSelection()
	if line := g.line("host"); !strings.Contains(line, "2.0.0"+blockersTag) {
		t.Errorf("before: %q", line)
	}
	before := g.m.packageColumns(90)
	g.m.settleRows()
	<-done
	g.m.send = send
	if g.handle(sent[0]); !strings.Contains(g.line("host"), "1.5.0 (2.0.0)") {
		t.Errorf("after: %q", g.line("host"))
	}
	if before.availableW > after.availableW {
		t.Errorf("the column goes from %d to %d cells", before.availableW, after.availableW)
	}
	// What a run found of rows that changed since is dropped.
	g.m.refreshRowsKeepingSelection()
	if g.m.rowsSettled(sent[0].(rowsSettledMsg)); strings.Contains(g.line("host"), "1.5.0") {
		t.Error("an old run changed the rows")
	}
}

// Sorting the list again settles nothing anew.
func TestSortingKeepsWhatWasSettled(t *testing.T) {
	tc := bulkCase{files: hostInWeb, npm: hostCapped, file: "web/package.json"}
	tc.serve(t)
	g := tc.opened(t)
	g.m.cyclePackageSort()
	if line := g.line("host"); !strings.Contains(line, "1.5.0 (2.0.0)") {
		t.Errorf("sorted: %q", line)
	}
	if g.m.settleRows(); g.m.packages.settled.cancel != nil {
		t.Error("a run started")
	}
}

// Logs what showing the versions u writes costs in a workspace of 300
// projects of 41 packages, each with an update, or each up to date with a
// central version, which others may keep it at (go test -v). On the event loop
// a rebuild gains "known", for rows settled before, or else "start" and later
// "show"; "off it" is the run itself. Under the race detector it is
// timedProjects.
func TestSettledRowTimes(t *testing.T) {
	if testing.Short() {
		t.Skip("loads 300 projects")
	}
	packages := actionTestPackages()
	for i := range 40 {
		p := packages[0]
		p.id = fmt.Sprintf("P%d", i)
		packages = append(packages, p)
	}
	projects := timedProjects()
	t.Run("updates", func(t *testing.T) {
		start := time.Now()
		m, root := manyProjectsAppWith(t, projects, packages)
		t.Logf("%d projects loaded in %v", projects, time.Since(start).Round(time.Millisecond))
		logSettledRowTimes(t, m, root)
	})
	t.Run("central versions, up to date", func(t *testing.T) {
		references, versions := "", ""
		current := slices.Clone(packages[len(packages)-41:])
		for i, p := range current {
			current[i].versions = p.versions[:2] // 3.0.0 is not for net8.0
			references += `<PackageReference Include="` + p.id + `"/>`
			versions += `<PackageVersion Include="` + p.id + `" Version="2.0.0"/>`
		}
		files := map[string]string{"Directory.Packages.props": `<Project>` + testCPMOn + `<ItemGroup>` + versions + `</ItemGroup></Project>`}
		for i := range projects {
			files[fmt.Sprintf("p%d/p%d.csproj", i, i)] = shapeProject(`<ItemGroup>` + references + `</ItemGroup>`)
		}
		m, _, root := newActionTestAppFiles(t, files, current)
		logSettledRowTimes(t, m, root)
	})
}

func logSettledRowTimes(t *testing.T, m *App, root string) {
	took := func(n int, do func()) time.Duration {
		start := time.Now()
		for range n {
			do()
		}
		return (time.Since(start) / time.Duration(n)).Round(10 * time.Microsecond)
	}
	for _, view := range []string{"one project", "all projects"} {
		if view == "one project" {
			selectProjectFile(t, m, filepath.Join(root, "p3", "p3.csproj"))
		} else {
			m.selectProjectByKey("")
		}
		m.refreshRowsKeepingSelection()
		rebuild, draw := took(5, m.rebuildPackageRows), took(50, func() { m.Render() })
		done := make(chan ui.Event, 1)
		m.send = func(e ui.Event) { done <- e }
		start := took(1, m.settleRows)
		if m.packages.settled.cancel == nil {
			t.Fatalf("%s: no row to settle", view)
		}
		var msg ui.Event
		off := took(1, func() { msg = <-done })
		show := took(1, func() { m.rowsSettled(msg.(rowsSettledMsg)) })
		found := m.packages.settled.known
		m.packages.settled.known = nil
		m.rebuildPackageRows()
		m.packages.settled.known = found
		known := took(20, func() { m.showSettled(m.packages.rows) })
		t.Logf("%s: %d rows, one on the loop %v", view, len(found), took(3, func() {
			e := m.packages.rows[m.firstSelectableRow()].eco
			updateOne(m.eco.projects, m.keyRequest(e.judged(), e.refs, scopeSelected), m.relativePath)
		}))
		t.Logf("%s: rebuild %v, known %v, start %v, show %v, off it %v; draw %v, settled %v", view,
			rebuild, known, start, show, off, draw, took(50, func() { m.Render() }))
	}
}
