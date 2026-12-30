package main

import (
	"path/filepath"
	"strings"
	"testing"

	ui "github.com/nulifyer/guget/internal/ui"
)

// A refusal on a read-only row says the way forward, and d still removes a
// git, path, or URL dependency or a range: deleting the line needs no
// version.
func TestReadOnlyRowsSayTheWayForwardAndCanBeRemoved(t *testing.T) {
	cases := []struct {
		name, manifest, content, pkg, gone string
	}{
		{"npm git", "src/client/package.json", `{"name":"client","version":"1.0.0","dependencies":{"left-pad":"github:stevemao/left-pad","lodash":"4.17.0"}}` + "\n", "left-pad", `"left-pad"`},
		{"npm range", "src/client/package.json", `{"name":"client","version":"1.0.0","dependencies":{"lodash":">=4.17.0 || ^3.0.0","left-pad":"1.0.0"}}` + "\n", "lodash", `"lodash"`},
		{"cargo git", "app/Cargo.toml", "[package]\nname = \"app\"\nversion = \"0.1.0\"\n\n[dependencies]\nregex = { git = \"https://example.invalid/regex\" }\nserde = \"1.0.0\"\n", "regex", "regex"},
		{"python url", "svc/requirements.txt", "requests @ https://example.invalid/requests-2.0.0.tar.gz\nflask==3.0.0\n", "requests", "requests"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m, root := newEcoFilesApp(t, map[string]string{tc.manifest: tc.content}, nil)
			m.send = nil
			path := filepath.Join(root, filepath.FromSlash(tc.manifest))
			m.packages.cursor = rowNamed(t, m, tc.pkg)
			afterSettle(m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u', Text: "u"})))
			want := "; edit " + tc.manifest + " to change it"
			if !strings.Contains(m.ctx.StatusLine, "read-only") || !strings.HasSuffix(m.ctx.StatusLine, want) {
				t.Fatalf("u: status %q lacks %q", m.ctx.StatusLine, want)
			}
			// At 80 columns the way forward stays; the reason goes to
			// the log.
			m.HandleEvent(ui.ResizeEvent{Width: 80, Height: 24})
			m.packages.cursor = rowNamed(t, m, tc.pkg)
			afterSettle(m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u', Text: "u"})))
			if !strings.HasPrefix(m.ctx.StatusLine, "▲ Not updated: read-only") || !strings.HasSuffix(m.ctx.StatusLine, want) {
				t.Fatalf("u at 80 columns: status %q lacks %q", m.ctx.StatusLine, want)
			}
			m.HandleEvent(ui.ResizeEvent{Width: 140, Height: 40})

			// d plans with the adapter's own RemoveDependency, which reads
			// and edits the manifest only. Effects other than the remove's
			// own are not run, so nothing asks a registry.
			for _, p := range m.eco.projects {
				if a, ok := p.adapter.(offlineAdapter); ok {
					p.adapter = a.Adapter
				}
			}
			m.packages.cursor = rowNamed(t, m, tc.pkg)
			m.HandleEvent(ui.KeyPress(ui.Key{Code: 'd', Text: "d"}))
			if !m.confirmRemove.active {
				t.Fatalf("d was refused: %q", m.ctx.StatusLine)
			}
			effect := m.HandleEvent(ui.KeyPress(ui.Key{Code: 'y', Text: "y"}))
			if effect == nil {
				t.Fatalf("y started nothing: %q", m.ctx.StatusLine)
			}
			written, ok := effect().(writeResultMsg)
			if !ok || written.err != nil || written.problem != "" {
				t.Fatalf("remove wrote %+v", written)
			}
			m.HandleEvent(written)
			if got := readFile(t, path); strings.Contains(got, tc.gone) {
				t.Fatalf("%s is still declared:\n%s", tc.pkg, got)
			}
		})
	}
}
