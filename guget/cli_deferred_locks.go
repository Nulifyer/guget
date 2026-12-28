package main

import (
	"context"
	"fmt"
	"os"
	"slices"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/edit"
	"github.com/nulifyer/guget/internal/timing"
)

// deferredLocks is what the nested NuGet updates of an update without
// PACKAGE leave for the run to write its lock files from at the end: the
// file changes each planned. A nested update's part counts only once it
// succeeded (commit).
type deferredLocks struct {
	step, done deferredStep
}

type deferredStep struct {
	changes []edit.Change
	// packages name the update of each change.
	packages []string
}

func (d *deferredLocks) planned(changes []edit.Change) {
	d.step.changes = append(d.step.changes, changes...)
}

// commit keeps the running nested update's part, of package, when it
// succeeded, and drops it otherwise.
func (d *deferredLocks) commit(pkg string, ok bool) {
	step := d.step
	d.step = deferredStep{}
	if !ok {
		return
	}
	d.done.changes = append(d.done.changes, step.changes...)
	for range step.changes {
		d.done.packages = append(d.done.packages, pkg)
	}
}

// changes are the run's file changes as one set from the files as the run
// loaded them: a dry run's, which no update wrote, merged; otherwise each
// file from its content before the first update to what is on disk now.
// left are the dry run's changes that edit where an earlier one did: the
// real run plans each from the file as the one before wrote it, which no
// merge of the two knows, so the dry run plans without them.
func (d *deferredLocks) changes(dryRun bool) (_ []edit.Change, left []int) {
	if dryRun {
		return edit.Merge(d.done.changes)
	}
	var out []edit.Change
	seen := map[string]bool{}
	for _, c := range d.done.changes {
		if seen[c.Path] || c.ReadOnly {
			continue
		}
		seen[c.Path] = true
		after, err := os.ReadFile(c.Path)
		if err != nil {
			continue
		}
		if change, err := edit.NewChange(c.Path, c.Before, after); err == nil && string(c.Before) != string(after) {
			out = append(out, change)
		}
	}
	return out, nil
}

// writeDeferredLocks writes each NuGet lock file the run's updates left
// behind, once, from the workspace as the run loaded it (snapshot) with every
// change the updates made. A lock file written is no longer behind; one guget
// leaves to restore stays behind, and a warning says why. A dry run plans the
// same and writes nothing. Only an ended ctx is an error.
func (r *cliRuntime) writeDeferredLocks(ctx context.Context, doc *planDocument, d *deferredLocks, snapshot *workspaceSnapshot, dryRun bool) (_ []string, err error) {
	ctx, sp := timing.Start(ctx, timing.Phase, "lockfiles.deferred", "")
	defer sp.End()
	changes, left := d.changes(dryRun)
	if len(changes) == 0 {
		return nil, nil
	}
	var warnings []string
	for _, i := range left {
		c := d.done.changes[i]
		warning := fmt.Sprintf("dry run: lockfiles planned without %s: its edit of %s meets an earlier update's", d.done.packages[i], relOrAbs(doc.Workspace, c.Path))
		if !slices.Contains(warnings, warning) {
			warnings = append(warnings, warning)
		}
	}
	var written []edit.Change
	// A failure leaves every lockfile behind, as it was.
	behind := slices.Clone(doc.LockfilesBehind)
	defer func() {
		if err != nil {
			doc.LockfilesBehind = behind
		}
	}()
	wrote := func(lockfile string) {
		doc.LockfilesBehind = slices.DeleteFunc(doc.LockfilesBehind, func(row lockfileBehindRow) bool { return row.Lockfile == lockfile })
	}
	var nugetRows []lockfileBehindRow
	for _, row := range doc.LockfilesBehind {
		if row.Ecosystem == string(ecosystem.NuGet) && row.Lockfile != "" {
			// The nested updates' rows came through JSON, without what.
			row.what = relOrAbs(doc.Workspace, row.Lockfile)
			nugetRows = append(nugetRows, row)
		}
	}
	if len(nugetRows) > 0 && snapshot != nil {
		locks, kept, left, err := writeNuGetLockfiles(ctx, snapshot, changes, nugetRows)
		if err != nil {
			return nil, err
		}
		warnings = append(warnings, left...)
		for _, row := range nugetRows {
			if !slices.ContainsFunc(kept, func(k lockfileBehindRow) bool { return k.Lockfile == row.Lockfile }) {
				wrote(row.Lockfile)
			}
		}
		written = append(written, locks...)
	}
	if dryRun || len(written) == 0 {
		return warnings, nil
	}
	plan, err := edit.NewPlan(written...)
	if err != nil {
		return nil, fmt.Errorf("write lockfiles: %w", err)
	}
	result, err := plan.ApplyContext(ctx)
	doc.Changed = append(doc.Changed, result.Changed...)
	for _, path := range result.Changed {
		fmt.Fprintf(r.stderr, "update: changed %s\n", path)
	}
	if err != nil {
		return nil, fmt.Errorf("write lockfiles: %w", err)
	}
	return warnings, nil
}
