package main

import (
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	style "github.com/nulifyer/guget/internal/ui/style"
	text "github.com/nulifyer/guget/internal/ui/text"
)

func TestPickerMarksEachDeprecatedVersion(t *testing.T) {
	initTheme("auto-dark", false)
	m, _, _ := newActionTestApp(t, "")
	m.selectPackageByName("A")
	info := ecosystem.PackageInfo{Name: "A", Versions: []ecosystem.PublishedVersion{{Version: "3.0.0"}, {Version: "2.0.0"}, {Version: "1.0.0"}}}
	open := func() string {
		m.ecoPicker = newEcoVersionPicker(m, info, m.selectedEco())
		m.ecoPicker.row = selectedRow(m)
		return text.Strip(m.ecoPicker.Render())
	}
	if frame := open(); strings.Contains(frame, "~") {
		t.Fatalf("picker marks a deprecation no version has:\n%s", frame)
	}
	info.Versions[2].Deprecated = "1.0.0 is legacy"
	frame := open()
	var marked []string
	for _, line := range strings.Split(frame, "\n") {
		if strings.Contains(line, " ~") && !strings.Contains(line, "depr") {
			marked = append(marked, line)
		}
	}
	if len(marked) != 1 || !strings.Contains(marked[0], "1.0.0") || !strings.Contains(frame, "~ depr") {
		t.Fatalf("deprecated rows %q in:\n%s", marked, frame)
	}
	for _, line := range strings.Split(frame, "\n") {
		if style.Width(line) > m.ctx.Width {
			t.Fatalf("picker row exceeds the terminal: %q", line)
		}
	}
}
