package libman

import (
	"path/filepath"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// Restore runs each requested project's RefreshCommands. The step
// restores library files rather than updating a lockfile, so it is a Files
// step named after the project.
func (a *Adapter) Restore(req ecosystem.RestoreRequest) []ecosystem.RestoreStep {
	return ecosystem.PerProject(req, func(project ecosystem.Project, edited []int) (ecosystem.RestoreStep, bool) {
		commands, ok := a.RefreshCommands(project, edited)
		name := project.Name
		if name == "" {
			name = filepath.Base(filepath.Dir(project.Manifest))
		}
		return ecosystem.RestoreStep{Commands: commands, Label: name + "'s LibMan libraries", Manifests: []string{project.Manifest}, Files: true}, ok
	})
}

// RefreshCommands runs `libman restore` beside libman.json. LibMan keeps no
// lockfile; restoring is what puts the library files a guget edit names on
// disk, as dotnet restore follows a NuGet edit. LibMan restores every
// library, skipping those already up to date, so changed is not used. A
// project with only vendored copies has nothing to restore.
func (a *Adapter) RefreshCommands(project ecosystem.Project, _ []int) ([]ecosystem.Command, bool) {
	if project.Tool != "libman" || filepath.Base(project.Manifest) != "libman.json" {
		return nil, false
	}
	return []ecosystem.Command{{Dir: filepath.Dir(project.Manifest), Argv: []string{"libman", "restore"}}}, true
}
