package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	ui "github.com/nulifyer/guget/internal/ui"
)

// A workspace with only .NET projects must render exactly as it did before
// guget knew other ecosystems. These frames were recorded from the last
// release's code with GUGET_GOLDEN_RECORD=1; any byte that differs is a
// change NuGet-only users would see.
//
// These changes since were made on purpose and recorded again: the footer
// keeps the height of the tallest panel's hints, so the Projects frames
// end in an empty hint row above panels one row shorter; the detail
// panel and status line point to v, "v shows the versions this project
// can use", where a's version is not usable; opening the workspace
// no longer says "✓ reloaded from disk", which only Ctrl+R says; esc
// no longer quits, so the key row ends "q quit"; the footer says u/U
// update/all and a/A stable/all, and adds ^u/^a all
// packages; help lists PgUp, PgDn, Home, End, Ctrl+U, and Ctrl+A; and help
// puts each key's answer on one line with its notes beneath, under
// headings without rules; and T shows the package graph, from All
// Projects every project's.
func TestNuGetOnlyFramesMatchRecordedRelease(t *testing.T) {
	record := os.Getenv("GUGET_GOLDEN_RECORD") != ""
	// Styles are package state; pin them so the frames do not depend on
	// which test ran first.
	initTheme("auto-dark", false)
	for _, tc := range []struct {
		name          string
		width, height int
		prepare       func(m *App)
	}{
		{"packages-140x40", 140, 40, func(*App) {}},
		{"packages-80x24", 80, 24, func(*App) {}},
		{"projects-140x40", 140, 40, func(m *App) { m.focus = focusProjects }},
		{"all-projects-140x40", 140, 40, func(m *App) {
			m.focus = focusProjects
			m.projects.cursor = 0
			m.rebuildPackageRows()
			m.refreshDetail()
		}},
		{"help-140x40", 140, 40, func(m *App) { m.HandleEvent(ui.KeyPress(ui.Key{Code: '?'})) }},
		{"key-e-140x40", 140, 40, func(m *App) {
			m.HandleEvent(ui.KeyPress(ui.Key{Code: 'e'}))
			m.HandleEvent(ui.KeyPress(ui.Key{Code: 'E'}))
		}},
		{"key-r-80x24", 80, 24, func(m *App) {
			m.ctx.Restoring = true // what r starts; the footer shows it
			m.restoringProjects = 1
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, _, path := newActionTestApp(t, "")
			root := filepath.Dir(path)
			m.ctx.Width, m.ctx.Height = tc.width, tc.height
			m.rebuildPackageRows()
			m.refreshDetail()
			tc.prepare(m)
			frame := normalizeFrame(t, m.Render().Content, root)
			golden := filepath.Join("testdata", "nuget-only-frames", tc.name+".ans")
			if record {
				if err := os.MkdirAll(filepath.Dir(golden), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(golden, []byte(frame), 0o644); err != nil {
					t.Fatal(err)
				}
				return
			}
			want, err := os.ReadFile(golden)
			if err != nil {
				t.Fatal(err)
			}
			if frame != string(want) {
				t.Errorf("NuGet-only frame changed; diff the plain text:\n--- recorded\n%s\n--- now\n%s", stripFrame(string(want)), stripFrame(frame))
			}
		})
	}
}

func stripFrame(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == 0x1b {
			// CSI ... final byte, or OSC ... ST
			if i+1 < len(s) && s[i+1] == '[' {
				j := i + 2
				for j < len(s) && (s[j] < 0x40 || s[j] > 0x7e) {
					j++
				}
				i = j
				continue
			}
			if i+1 < len(s) && s[i+1] == ']' {
				j := strings.Index(s[i:], "\x1b\\")
				if j < 0 {
					break
				}
				i += j + 1
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}
