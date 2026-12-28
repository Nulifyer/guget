package libman

import (
	"context"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/edit"
)

// Fixes is empty: a LibMan library is a set of files copied from a CDN,
// with no dependencies of its own, so nothing is transitive.
func (a *Adapter) Fixes() []ecosystem.FixKind { return nil }

// LockMove refuses: LibMan keeps no lockfile.
func (a *Adapter) LockMove(ecosystem.Project, string, string) ([]ecosystem.Command, error) {
	return nil, ecosystem.UnsupportedFix("LibMan keeps no lockfile, and its libraries have no dependencies")
}

// Override refuses: LibMan libraries have no dependencies to override.
func (a *Adapter) Override(context.Context, []edit.Change, ecosystem.Project, string, string) ([]edit.Change, error) {
	return nil, ecosystem.UnsupportedFix("LibMan libraries have no dependencies to override")
}
