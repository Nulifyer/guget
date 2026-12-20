package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode"

	"github.com/nulifyer/guget/internal/model"
)

// Frames are recorded with the glyphs most terminals have, on every host.
func init() { legacyConsole = false }

// The legacy Windows console is Windows outside Windows Terminal and
// outside terminals that name themselves.
func TestLegacyConsoleIsWindowsOutsideNamedTerminals(t *testing.T) {
	for _, test := range []struct {
		goos   string
		env    map[string]string
		legacy bool
	}{
		{"windows", nil, true},
		{"windows", map[string]string{"WT_SESSION": "f00"}, false},
		{"windows", map[string]string{"TERM_PROGRAM": "vscode"}, false},
		{"linux", nil, false},
		{"darwin", nil, false},
	} {
		if got := isLegacyConsole(test.goos, func(key string) string { return test.env[key] }); got != test.legacy {
			t.Errorf("%s %v: legacy %v, want %v", test.goos, test.env, got, test.legacy)
		}
	}
}

// The legacy console swaps the glyphs its fonts lack, and only there.
func TestGlyphSwapsOnlyInTheLegacyConsole(t *testing.T) {
	defer func() { legacyConsole = false }()
	want := map[string]string{"◈": "◊", "↗": "→", "⇑": "»", "◦": "•", "▶": ">", "▸": ">", "◂": "<", "⏱": "°", "▲": "▲", "✓": "✓"}
	for g, legacy := range want {
		legacyConsole = false
		if got := glyph(g); got != g {
			t.Errorf("glyph(%q) = %q outside the legacy console", g, got)
		}
		legacyConsole = true
		if got := glyph(g); got != legacy {
			t.Errorf("glyph(%q) = %q in the legacy console, want %q", g, got, legacy)
		}
	}
}

// A replacement glyph means one thing: none is also a package marker, as
// "!" was both a timed-out command and an unusable installed version
// (Windows review polish 9).
func TestLegacyConsoleGlyphsAreNoPackageMarker(t *testing.T) {
	for g, legacy := range legacyConsoleGlyphs {
		for status, marker := range statusGlyphs {
			if marker.icon == legacy && marker.icon != g {
				t.Errorf("the legacy console draws %q as %q, the marker of status %v", g, legacy, status)
			}
		}
	}
}

// drawsInLegacyConsole reports whether Consolas and Lucida Console both
// draw r: ASCII, Latin-1 and the rest of Windows-1252, box drawing and
// braille, and the arrows and shapes a review on Windows 11 saw drawn in
// both, or that are in code page 437, which both fonts were made for.
func drawsInLegacyConsole(r rune) bool {
	switch {
	case r < 0x80, r >= 0xA0 && r <= 0xFF:
		return true
	case r >= 0x2500 && r <= 0x257F: // box drawing
		return true
	case r >= 0x2800 && r <= 0x28FF: // braille, the spinner
		return true
	}
	return strings.ContainsRune("…—–‹›•«»"+"←↑→↓"+"▲▼■"+"✓✗◊", r)
}

// Every glyph the TUI's source draws either draws in the legacy console
// or has a replacement there that does.
func TestEveryDrawnGlyphHasALegacyConsoleFallback(t *testing.T) {
	files, _ := filepath.Glob("*.go")
	history, _ := filepath.Glob(filepath.Join("internal", "history", "*.go"))
	spinner, _ := filepath.Glob(filepath.Join("internal", "ui", "*", "*.go"))
	graph, _ := filepath.Glob(filepath.Join("internal", "graphdraw", "*.go"))
	files = append(append(append(files, history...), spinner...), graph...)
	seen := map[rune]string{}
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range string(data) {
			if r > unicode.MaxASCII {
				seen[r] = file
			}
		}
	}
	for r, file := range seen {
		if drawsInLegacyConsole(r) {
			continue
		}
		replacement, ok := legacyConsoleGlyphs[string(r)]
		if !ok {
			t.Errorf("%q (%s) has no legacy console fallback", r, file)
			continue
		}
		for _, rr := range replacement {
			if !drawsInLegacyConsole(rr) {
				t.Errorf("%q falls back to %q, which the legacy console may not draw", r, replacement)
			}
		}
	}
}

// In the legacy console each package marker still looks like no other.
func TestLegacyConsolePackageMarkersStayDistinct(t *testing.T) {
	defer func() { legacyConsole = false }()
	legacyConsole = true
	var marks []string
	for status, mark := range statusGlyphs {
		got := glyph(mark.icon)
		if slices.Contains(marks, got) {
			t.Errorf("status %v draws %q, which another status draws", status, got)
		}
		marks = append(marks, got)
	}
	if got := glyph(statusGlyphs[model.StatusLatest].icon); got == glyph(statusGlyphs[model.StatusUpdate].icon) || got == "⇑" {
		t.Errorf("newer-major marker is %q in the legacy console", got)
	}
}
