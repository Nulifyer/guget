package gomod

import (
	"context"
	"path/filepath"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/edit"
	"github.com/nulifyer/guget/internal/logging"
)

var _ ecosystem.AheadReader = (*Adapter)(nil)

// drySteps are updates planned one on top of another without loading the
// packages of the modules (goGetEdit). zips counts those that would have.
type drySteps struct {
	zips int
	l    *graphLoader
}

// share has r read each go.mod of the graph once for all the steps: no
// requirement of a module depends on the main one's (newGraphRun refuses
// replace and exclude directives).
func (d *drySteps) share(r *tidyRun) {
	if d.l == nil {
		d.l = r.l
	}
	r.l = d.l
}

// ReadAhead reads side by side the module zips that the UpdateVersion of
// each move would read one after another (rootImports).
//
// Whether a step reads its module's zip depends on what the steps before it
// added to go.mod, which only their zips say. So it reads none on a guess,
// only those the go.sum write after the steps reads anyway: the modules of
// the packages of "all", at the versions the steps leave. In a tidy go.mod
// that is every module. Without a go.sum to write it reads none.
func (a *Adapter) ReadAhead(ctx context.Context, project ecosystem.Project, deps []int, versions []string) {
	if err := a.readAhead(ctx, project, deps, versions); err != nil {
		logging.Debug("%s: reading module zips ahead stopped: %v", project.Manifest, err)
	}
}

func (a *Adapter) readAhead(ctx context.Context, project ecosystem.Project, deps []int, versions []string) error {
	dir := filepath.Dir(project.Manifest)
	if filepath.Base(project.Manifest) != "go.mod" || !fileExists(filepath.Join(dir, "go.sum")) {
		return nil
	}
	// The steps without their zips: go.mod as they leave it, but for the
	// requirements only the zips add, and how many read one.
	var pending []edit.Change
	dry := &drySteps{}
	for i, dep := range deps {
		change, err := a.editVersion(ctx, pending, project, dep, versions[i], dry)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err == nil { // else the step is refused too
			pending = []edit.Change{change}
		}
	}
	if dry.zips < 2 || len(pending) == 0 {
		return nil // the go.sum write reads the others side by side
	}
	r, err := a.newTidyRun(ctx, dir, pending[0].After)
	if err != nil {
		return err
	}
	dry.share(r)
	if r.g, err = r.graph(ctx, r.roots); err != nil {
		return err
	}
	if err := r.checkGraph(ctx); err != nil {
		return err // the go.sum write stops here too
	}
	r.src.ahead = ctx
	return r.loadPackages(ctx)
}
