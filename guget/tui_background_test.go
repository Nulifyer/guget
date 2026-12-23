package main

import (
	"testing"

	"github.com/nulifyer/guget/internal/ui"
)

// The terminal answers after the first frames: what is on screen, open views
// included, then has the colors of the theme for its background.
func TestTerminalBackgroundPicksTheAutoTheme(t *testing.T) {
	t.Cleanup(func() { initTheme("auto-dark", false) })
	t.Setenv("COLORFGBG", "")
	for _, view := range []string{"", "?", "l"} {
		initTheme("auto", false)
		m := newComponentVisualApp(t)
		m.HandleEvent(ui.ResizeEvent{Width: 140, Height: 40})
		if view != "" {
			m.HandleEvent(ui.KeyPress(ui.Key{Code: []rune(view)[0]}))
		}
		frame := func() string { return m.Render().Content }
		dark := frame()
		m.HandleEvent(ui.BackgroundEvent{Dark: true})
		if frame() != dark {
			t.Errorf("view %q: a dark background changed the frame", view)
		}
		m.HandleEvent(ui.BackgroundEvent{Dark: false})
		answered := frame()
		initTheme("auto-light", false)
		m.HandleEvent(ui.ResizeEvent{Width: 140, Height: 40})
		m.redrawContent()
		if answered == dark || answered != frame() {
			t.Errorf("view %q: the frame does not have the light theme's colors", view)
		}
	}
}
