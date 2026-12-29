package gomod

import (
	"context"
	"path/filepath"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/edit"
)

// Fixes: Go has no lockfile to move a module in. Minimal version selection
// takes the highest version any go.mod requires, so a require in the
// project's own go.mod raises a module wherever it is in the graph: that
// is Go's override, the edit go get module@version makes.
func (a *Adapter) Fixes() []ecosystem.FixKind {
	return []ecosystem.FixKind{ecosystem.FixBumpParent, ecosystem.FixOverride}
}

// OverrideBelow: Go selects the highest version any go.mod requires.
func (a *Adapter) OverrideBelow(ecosystem.Project) ecosystem.LowOverride {
	return ecosystem.LowOverrideIgnored
}

var _ ecosystem.HighestTaker = (*Adapter)(nil)

// IsOverride is false: a requirement below what another module needs makes go
// refuse the go.mod, so it is no silent no-op.
func (a *Adapter) IsOverride(ecosystem.Project, int) bool { return false }

// Takes reports whether other is project: a go.mod's requirements are its own.
func (a *Adapter) Takes(project ecosystem.Project, _ int, other ecosystem.Project) bool {
	return other.Manifest == project.Manifest
}

// BelowNeed: go build stops with "updates to go.mod needed", and go mod tidy
// raises the requirement. The version of a replace is the one used.
func (a *Adapter) BelowNeed(project ecosystem.Project, dep int, kind, needed string) string {
	if filepath.Base(project.Manifest) != "go.mod" || dep >= 0 && kind == KindReplace {
		return ""
	}
	return "go refuses go.mod until a restore raises it to " + needed
}

// LockMove refuses: go.sum only checks module contents; the go.mod
// requirements choose the versions.
func (a *Adapter) LockMove(ecosystem.Project, string, string) ([]ecosystem.Command, error) {
	return nil, ecosystem.UnsupportedFix("Go has no lockfile that chooses versions (go.sum only checks them); raise the module with a require in go.mod")
}

// Override requires name at version in the project's go.mod, as go get
// name@version does: it rewrites the module's require line when the
// go.mod has one, // indirect or not, and adds a // indirect one
// otherwise, among the indirect requirements. Either way it writes what
// go get raises and adds with it. A requirement pending already sets to
// version or higher stays.
func (a *Adapter) Override(ctx context.Context, pending []edit.Change, project ecosystem.Project, name, version string) ([]edit.Change, error) {
	for i, d := range project.Dependencies {
		if d.Name == name && d.VersionOwner == project.Manifest && d.Edit.Supported {
			u, err := a.UpdateVersion(ctx, pending, project, i, version)
			return u.Changes, err
		}
	}
	return a.addRequirement(ctx, pending, project, name, version, true)
}
