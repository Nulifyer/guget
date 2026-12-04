package main

import (
	"path/filepath"
	"runtime"
	"strings"

	"github.com/nulifyer/guget/internal/logging"
	ui "github.com/nulifyer/guget/internal/ui"
)

// startupSelection is the TUI started with --select. An editor opens a
// workspace member at its workspace root, so the member keeps its workspace
// context, and names the member's manifest; the first ecosystem load selects
// it. Without --select the App runs unwrapped.
type startupSelection struct {
	*App
	manifest string
	done     bool
}

func withStartupSelection(m *App, manifest string) *startupSelection {
	return &startupSelection{App: m, manifest: filepath.Clean(manifest)}
}

func (s *startupSelection) HandleEvent(msg ui.Event) ui.Effect {
	effect := s.App.HandleEvent(msg)
	// The ecosystem load follows the NuGet scan, so both kinds of project
	// are listed once it arrives.
	if loaded, ok := msg.(ecosystemsLoadedMsg); ok && !s.done && loaded.generation == s.eco.generation {
		s.done = true
		if !s.selectManifest(s.manifest) {
			logging.Warn("--select: no project in %s has the manifest %s", s.projectDir, s.manifest)
		}
	}
	return effect
}

// selectManifest selects the project whose manifest (a NuGet project file or
// another ecosystem's manifest) is path, or failing that the first project
// in the directory path names. It reports whether one was found.
func (m *App) selectManifest(path string) bool {
	index := -1
	for i, item := range m.projects.items {
		if manifest := itemManifest(item); manifest != "" && samePath(manifest, path) {
			index = i
			break
		}
	}
	if index < 0 {
		for i, item := range m.projects.items {
			if manifest := itemManifest(item); manifest != "" && samePath(filepath.Dir(manifest), path) {
				index = i
				break
			}
		}
	}
	if index < 0 {
		return false
	}
	m.selectProjectIndex(index)
	return true
}

func itemManifest(item projectItem) string {
	switch {
	case item.project != nil:
		return item.project.FilePath
	case item.eco != nil:
		return item.eco.project.Manifest
	}
	return ""
}

func samePath(a, b string) bool {
	a, b = filepath.Clean(a), filepath.Clean(b)
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		return strings.EqualFold(a, b)
	}
	return a == b
}
