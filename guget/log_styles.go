package main

import (
	"image/color"

	"github.com/nulifyer/guget/internal/logging"
	style "github.com/nulifyer/guget/internal/ui/style"
)

// Log-level colors default to the auto-dark palette until the theme is
// applied; rebuildLogStyles then replaces them.
func init() {
	setLogStyles(style.Color("#8b949e"), style.Color("#56d7c2"), style.Color("#3fb950"), style.Color("#d29922"), style.Color("#f85149"))
}

// rebuildLogStyles gives the logger the current theme's colors.
// Called by rebuildStyles() in tui_themes.go.
func rebuildLogStyles() {
	setLogStyles(colorSubtle, colorCyan, colorGreen, colorYellow, colorRed)
}

func setLogStyles(trace, debug, info, warn, failure color.Color) {
	logging.SetStyles(logging.Styles{
		Trace: style.NewStyle().Foreground(trace).Render,
		Debug: style.NewStyle().Foreground(debug).Render,
		Info:  style.NewStyle().Foreground(info).Render,
		Warn:  style.NewStyle().Foreground(warn).Render,
		Error: style.NewStyle().Foreground(failure).Render,
		Fatal: style.NewStyle().Foreground(failure).Render,
	})
}
