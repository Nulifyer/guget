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

// The legend names what ~ marks in the list, in the ecosystem's words, and a
// long one takes a second line rather than going past the box.
func TestPickerLegendSaysWhatTheTildeMarks(t *testing.T) {
	initTheme("auto-dark", false)
	m, _, _ := newActionTestApp(t, "")
	m.selectPackageByName("A")
	deprecated, unlisted := ecosystem.PublishedVersion{Version: "1.0.0", Deprecated: "old"}, ecosystem.PublishedVersion{Version: "1.5.0", Unlisted: true}
	yanked := ecosystem.PublishedVersion{Version: "1.2.0", Unlisted: true, Deprecated: "yanked"}
	newest := ecosystem.PublishedVersion{Version: "2.0.0", Compat: ecosystem.Compatible}
	for _, tc := range []struct {
		id     ecosystem.ID
		marked []ecosystem.PublishedVersion
		want   string
	}{
		{ecosystem.NuGet, []ecosystem.PublishedVersion{unlisted}, "~ unlisted"},
		{ecosystem.NuGet, []ecosystem.PublishedVersion{unlisted, deprecated}, "~ depr/unlisted"},
		{ecosystem.NPM, []ecosystem.PublishedVersion{deprecated}, "~ depr"},
		{ecosystem.Go, []ecosystem.PublishedVersion{{Version: "v2.0.0+incompatible", Unlisted: true}}, "~ +incompat"},
		{ecosystem.Go, []ecosystem.PublishedVersion{{Version: "v2.0.0+incompatible", Unlisted: true}, yanked}, "~ retracted/+incompat"},
		{ecosystem.Cargo, []ecosystem.PublishedVersion{yanked}, "~ yanked"},
		{ecosystem.PyPI, []ecosystem.PublishedVersion{yanked}, "~ yanked"},
	} {
		source := *m.selectedEco()
		source.project.Ecosystem = tc.id
		picker := newEcoVersionPicker(m, ecosystem.PackageInfo{Name: "A", Versions: append([]ecosystem.PublishedVersion{newest}, tc.marked...)}, &source)
		frame := text.Strip(picker.Render())
		legend := ""
		for _, line := range strings.Split(frame, "\n") {
			if at := strings.Index(line, tc.want); at >= 0 {
				legend = strings.TrimRight(line[at:], " │")
			}
		}
		if legend != tc.want {
			t.Errorf("%s: legend %q, want %q:\n%s", tc.id, legend, tc.want, frame)
		}
	}
}
