package main

import (
	"github.com/nulifyer/guget/internal/set"
	spinner "github.com/nulifyer/guget/internal/ui/spinner"
)

// AppContext holds shared state that all sections can read.
// Passed by pointer so mutations are visible everywhere.
type AppContext struct {
	// Terminal dimensions
	Width  int
	Height int

	// Loading state: Loading is set during the first load, until every
	// package is assessed; PendingPackages are the names still waiting for
	// their assessment, and LoadingDone of LoadingTotal have arrived.
	Loading         bool
	LoadingDone     int
	LoadingTotal    int
	PendingPackages set.Set[string]
	Spinner         spinner.Model
	Restoring       bool
	Reloading       bool
	Saving          bool

	// Status bar
	StatusLine  string
	StatusIsErr bool

	// Log panel: its entries, whether it is shown, and whether it fills
	// the screen.
	Log      []logEntry
	ShowLogs bool
	LogFull  bool
}
