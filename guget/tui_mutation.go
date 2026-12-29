package main

import (
	"fmt"
	"strings"
	"time"

	"github.com/nulifyer/guget/internal/logging"
	ui "github.com/nulifyer/guget/internal/ui"
	style "github.com/nulifyer/guget/internal/ui/style"
)

// packageSelection describes the view in which an action began. A completion
// must not move the cursor if the user has since navigated or changed sorting.
type packageSelection struct {
	projectPath string
	name        string
	cursor      int
	sortMode    packageSortMode
	sortDir     bool
}

type reloadSelection struct {
	origin  packageSelection
	keepRow bool
	name    string
}

// refusalStatus logs a refused action in full and shows it on the status
// row, pointing at the log panel when the row cannot hold the reason.
func (m *App) refusalStatus(action, problem string) ui.Effect {
	if !m.shownLog(logging.LevelWarn, action+": "+problem) {
		logging.Warn("%s: %s", action, problem)
	}
	text := "▲ " + action + ": " + problem
	if style.Width(text) > m.layoutWidth()-6 {
		text = "▲ " + action + " (l for logs): " + problem
		// A narrow row keeps the way forward over the reason, which the
		// log and the detail panel have in full; fitStatus cuts what
		// comes before it.
		if i := strings.LastIndex(problem, "; "); i > 0 && strings.HasPrefix(problem, "read-only") {
			text = "▲ " + action + ": read-only; " + problem[i+2:]
		}
	}
	return m.setStatus(text, true)
}

func (m *App) packageSelection() packageSelection {
	selection := packageSelection{cursor: m.packages.cursor, sortMode: m.packages.sortMode, sortDir: m.packages.sortDir}
	selection.projectPath = m.selectedItemKey()
	if m.packages.cursor >= 0 && m.packages.cursor < len(m.packages.rows) {
		selection.name = m.packages.rows[m.packages.cursor].name
	}
	return selection
}

func (m *App) rowReloadSelection() *reloadSelection {
	return &reloadSelection{origin: m.packageSelection(), keepRow: true}
}

// changeReloadSelection is where the cursor goes after a change of name
// saves and reloads. A change pressed on the row under the cursor keeps
// that row, so the next package comes under it and a held u walks the
// list. A change that runs later, from the queue or Ctrl+U, while the
// cursor is on another package keeps the cursor on that package however
// the list re-sorts.
func (m *App) changeReloadSelection(name string) *reloadSelection {
	selection := m.packageSelection()
	if selection.name == "" || strings.EqualFold(selection.name, name) {
		return &reloadSelection{origin: selection, keepRow: true}
	}
	return &reloadSelection{origin: selection, name: selection.name}
}

// asyncReloadSelection is where the cursor goes when a lockfile command
// ends and its reload re-sorts the list, a second or more after the key
// that started it: on the package it is on, so the next key acts on the
// package the user is looking at. Only a held u, still on the
// package being updated, keeps its row and walks on to the next package.
func (m *App) asyncReloadSelection() *reloadSelection {
	selection := m.packageSelection()
	if m.heldUpdate && m.packages.cursor >= 0 && m.packages.cursor < len(m.packages.rows) && m.isUpdating(m.packages.rows[m.packages.cursor]) {
		return &reloadSelection{origin: selection, keepRow: true}
	}
	return &reloadSelection{origin: selection, name: selection.name}
}

// savingNoticeDelay is how long a save runs before the footer says so. A
// shorter save shows only its result, so the status row does not alternate
// between "saving..." and the result when updates follow one another.
const savingNoticeDelay = 80 * time.Millisecond

func (m *App) timeNow() time.Time {
	if m.clock != nil {
		return m.clock()
	}
	return time.Now()
}

// canMutate reports whether a package change may start: none is saving,
// and the projects on screen are those on disk, scanned and loaded.
func (m *App) canMutate() bool {
	return !m.ctx.Saving && !m.ctx.Reloading && !m.eco.loading && !m.workspaceStale
}

func mutationSummary(verb, packageID, version string, written, skipped int) string {
	if written == 0 {
		if skipped > 0 {
			return fmt.Sprintf("%s unchanged (%d pinned skipped)", packageID, skipped)
		}
		return packageID + " unchanged"
	}
	var summary string
	switch verb {
	case "update":
		summary = "Updated " + packageID + toWritten(version)
	case "add":
		summary = fmt.Sprintf("Added %s %s", packageID, version)
	case "move":
		summary = "Moved " + packageID + toWritten(version)
	case "remove":
		summary = "Removed " + packageID
	}
	files := "files"
	if written == 1 {
		files = "file"
	}
	summary = fmt.Sprintf("✓ %s (%d %s", summary, written, files)
	if skipped > 0 {
		summary += fmt.Sprintf(", %d pinned skipped", skipped)
	}
	return summary + ")"
}
