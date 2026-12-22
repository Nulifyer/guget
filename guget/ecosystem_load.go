package main

import (
	"path/filepath"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/timing"
)

// ecosystemLoad is what the adapters found in a workspace. projects[i] came
// from adapters[i].
type ecosystemLoad struct {
	adapters []ecosystem.Adapter
	projects [][]ecosystem.Project
	warnings []string
}

// loadEcosystemProjects runs every adapter over the files a workspace walk
// found: other ecosystems' manifests, plus the .NET project files LibMan
// looks beside for wwwroot/lib. The TUI, detect, and deps all load through
// here, so they always agree on what a workspace contains.
//
// Client libraries copied into wwwroot/lib with no libman.json are part of
// almost every ASP.NET project. They show only when the workspace already
// has another ecosystem's projects (or keepVendored asks for them), so a
// workspace with only .NET projects stays a NuGet workspace.
func loadEcosystemProjects(root string, adapters []ecosystem.Adapter, ecosystemFiles, projectFiles []string, keepVendored bool) ecosystemLoad {
	return loadEcosystemProjectsWith(loadAdapter, root, adapters, ecosystemFiles, projectFiles, keepVendored)
}

// adapterLoader loads files with adapter, as loadAdapter does.
type adapterLoader func(adapter ecosystem.Adapter, root string, files []string) ([]ecosystem.Project, []string)

// loadEcosystemProjectsWith is loadEcosystemProjects, each adapter's files
// loaded with load.
func loadEcosystemProjectsWith(loadFiles adapterLoader, root string, adapters []ecosystem.Adapter, ecosystemFiles, projectFiles []string, keepVendored bool) ecosystemLoad {
	files := append(append([]string{}, ecosystemFiles...), projectFiles...)
	load := ecosystemLoad{adapters: adapters, projects: make([][]ecosystem.Project, len(adapters))}
	for i, adapter := range adapters {
		var wanted []string
		for _, file := range files {
			if adapter.Wants(filepath.Base(file)) {
				wanted = append(wanted, file)
			}
		}
		if len(wanted) == 0 {
			continue
		}
		projects, warnings := loadFiles(adapter, root, wanted)
		load.projects[i] = projects
		load.warnings = append(load.warnings, warnings...)
	}
	if keepVendored {
		return load
	}
	for _, projects := range load.projects {
		for _, p := range projects {
			if !vendoredOnly(p) {
				return load
			}
		}
	}
	for i, projects := range load.projects {
		kept := projects[:0]
		for _, p := range projects {
			if !vendoredOnly(p) {
				kept = append(kept, p)
			}
		}
		load.projects[i] = kept
	}
	return load
}

// vendoredOnly reports a project made only of libraries copied into a web
// project, with no manifest of its own.
func vendoredOnly(p ecosystem.Project) bool {
	return p.Ecosystem == ecosystem.LibMan && p.Tool == "none"
}

// loadAdapter is adapter.Load, timed.
func loadAdapter(adapter ecosystem.Adapter, root string, files []string) ([]ecosystem.Project, []string) {
	sp := timing.Begin(timing.Ecosystem, "load", string(adapter.ID()))
	defer sp.End()
	sp.Int("files", int64(len(files)))
	return adapter.Load(root, files)
}
