package nuget

import (
	"context"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/edit"
)

// Fixes: NuGet restore takes the lowest version every requirement allows,
// so nothing moves a transitive package in packages.lock.json alone. A
// direct PackageReference wins over every transitive requirement, which
// is NuGet's documented way to raise one: under central package
// management it is a PackageVersion and a PackageReference, as add writes
// them, and a central PackageVersion alone pins it when the project turns
// on CentralPackageTransitivePinningEnabled.
func (a *Adapter) Fixes() []ecosystem.FixKind {
	return []ecosystem.FixKind{ecosystem.FixBumpParent, ecosystem.FixOverride}
}

// LockMove refuses: restore resolves the lowest applicable version, and a
// locked-mode lock file only records that resolution.
func (a *Adapter) LockMove(ecosystem.Project, string, string) ([]ecosystem.Command, error) {
	return nil, ecosystem.UnsupportedFix("NuGet restore takes the lowest version every requirement allows, so the lock file cannot hold a newer one; reference the package directly")
}

// Override references name at version directly from project, in the
// place add would write it.
func (a *Adapter) Override(ctx context.Context, project ecosystem.Project, name, version string) ([]edit.Change, error) {
	kind := ""
	if places := a.AddPlaces(project); len(places) > 0 {
		kind = places[0].Kind
	}
	return a.AddDependency(ctx, project, name, version, kind)
}
