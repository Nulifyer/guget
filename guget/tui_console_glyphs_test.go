package main

import "testing"

// Frames are recorded with the glyphs most terminals have, on every host.
func init() { glyphAllProjects, glyphExternalLink = consoleGlyphs("", nil) }

// The legacy Windows console's fonts lack ◈ and ↗; Windows Terminal and
// terminals that name themselves keep them.
func TestConsoleGlyphsFitTheLegacyWindowsConsole(t *testing.T) {
	for _, test := range []struct {
		goos      string
		env       map[string]string
		all, link string
	}{
		{"windows", nil, "◊", "→"},
		{"windows", map[string]string{"WT_SESSION": "f00"}, "◈", "↗"},
		{"windows", map[string]string{"TERM_PROGRAM": "vscode"}, "◈", "↗"},
		{"linux", nil, "◈", "↗"},
		{"darwin", nil, "◈", "↗"},
	} {
		all, link := consoleGlyphs(test.goos, func(key string) string { return test.env[key] })
		if all != test.all || link != test.link {
			t.Errorf("%s %v: %q %q, want %q %q", test.goos, test.env, all, link, test.all, test.link)
		}
	}
}
