package libman

import (
	"path/filepath"

	"github.com/nulifyer/guget/internal/ecosystem"
)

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
