package main

import (
	"strings"
	"testing"

	ui "github.com/nulifyer/guget/internal/ui"
	text "github.com/nulifyer/guget/internal/ui/text"
)

// Ctrl+U's question, its summary, and update's warnings count the same
// declarations as pinned, also one of a package that moves in another section.
// The summary repeats all the question said it skips.
func TestSkippedCountsAgree(t *testing.T) {
	tc := bulkCase{
		feeds: oneFeed(packageA),
		files: map[string]string{
			"app/app.csproj": netProject("A", "[1.0.0]"),
			"web/package.json": packageJSON("web", `"dependencies":{"semver":"~7.3.0","host":"^1.0.0","plugin":"~1.0.0"},`+
				`"devDependencies":{"react":"^17.0.0"},"peerDependencies":{"react":"^17.0.0"}`)},
		npm: peerDocs{"react": {{"17.0.0", ""}, {"19.0.0", ""}}, "semver": {{"7.3.0", ""}, {"7.8.6", ""}},
			"host": {{"1.0.0", ""}, {"2.0.0", ""}}, "plugin": {{"1.0.0", `"host":"^1.0.0"`}, {"2.0.0", `"host":"^2.0.0"`}}},
	}
	tc.serve(t)
	g := newGoldenApp(t, tc.write(t), 160, 40)
	g.selectProject("All Projects")
	g.m.focus = focusPackages
	g.run(afterSettle(g.m, g.m.HandleEvent(ctrl('u'))))
	g.settle()
	if !g.m.confirmShown.active {
		t.Fatalf("ctrl+u did not ask: %q", g.m.ctx.StatusLine)
	}
	const skipped = "4 pinned, 1 needs another package first"
	if frame := text.Strip(g.m.confirmShown.Render()); !strings.Contains(frame, "Skipped: "+skipped) {
		t.Errorf("the question lacks %q:\n%s", skipped, frame)
	}
	g.handle(ui.KeyPress(ui.Key{Code: 'y'}))
	g.pumpUntil("the run", hangLimit, func() bool { return g.m.shown == nil })
	if status := g.m.ctx.StatusLine; !strings.Contains(status, "skipped "+skipped) {
		t.Errorf("the summary lacks %q: %q", skipped, status)
	}
	_, stdout, stderr := runHermetic(t, "update", "--dry-run", "--project", tc.write(t), "--format", "json")
	for _, want := range []string{"1 outdated exact pin(s)", "3 outdated pinned range(s)"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("update lacks %q:\n%s", want, stderr)
		}
	}
	// Those four, and plugin or host, which waits for the other. A and semver
	// move nowhere, and count all the same.
	if doc := decodePlan(t, stdout); doc.Skipped != 5 {
		t.Errorf("skipped %d, want 5:\n%s", doc.Skipped, stderr)
	}
}

// The parts come in one order, and total adds up every one.
func TestSkippedText(t *testing.T) {
	c := skippedCounts{pinned: 1, readOnly: 2, unanswered: 3, waiting: 4, lacking: 1, limited: 5, shared: 6, loading: 7}
	const want = "1 pinned, 2 read-only, 3 not fully checked, 4 need another package first, 1 needs a dependency no source has, 5 capped by another package, " +
		"6 sharing a version with no newer one in common, 7 still loading"
	if got := c.skippedText(); got != want || c.total() != 29 {
		t.Errorf("%q, total %d", got, c.total())
	}
}
