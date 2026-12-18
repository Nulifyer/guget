package main

import (
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	text "github.com/nulifyer/guget/internal/ui/text"
)

// Where the registry says which versions fit, a version that declares
// nothing is not marked as declared support: ✓ for a declared fit, ? for
// unknown, ✗ for a misfit.
func TestPickerMarksUnknownCompatibilityApart(t *testing.T) {
	initTheme("auto-dark", false)
	m, _, _ := newActionTestApp(t, "")
	m.selectPackageByName("A")
	info := ecosystem.PackageInfo{Name: "A", Versions: []ecosystem.PublishedVersion{
		{Version: "1.2.0"},
		{Version: "1.1.0", Compat: ecosystem.Incompatible},
		{Version: "1.0.0", Compat: ecosystem.Compatible},
	}}
	render := func(cursor int) string {
		m.ecoPicker = newEcoVersionPicker(m, info, m.selectedEco())
		m.ecoPicker.row = selectedRow(m)
		m.ecoPicker.cursor = cursor
		return text.Strip(m.ecoPicker.Render())
	}
	// selected is the picker's selected line, from the version on.
	selected := func(frame string) string {
		for _, line := range strings.Split(frame, "\n") {
			if _, after, ok := strings.Cut(line, "▶ "); ok {
				return strings.TrimSpace(strings.TrimRight(after, "│ "))
			}
		}
		return ""
	}
	for cursor, want := range map[int]string{0: "1.2.0 ?", 1: "1.1.0 ✗", 2: "1.0.0 current ✓"} {
		if got := selected(render(cursor)); got != want {
			t.Errorf("cursor on %d: selected line %q, want %q", cursor, got, want)
		}
	}
}
