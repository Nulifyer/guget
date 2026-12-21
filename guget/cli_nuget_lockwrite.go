package main

import (
	"context"
	"path/filepath"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem/nuget"
	nugetconfig "github.com/nulifyer/guget/internal/ecosystem/nuget/config"
	"github.com/nulifyer/guget/internal/edit"
	"github.com/nulifyer/guget/internal/parallel"
)

// writeNuGetLockfiles writes each lock file of behind as restore would
// after changes, where guget writes it itself (nuget.Adapter.WriteLock).
// kept are the rows left behind, and left says why each was left to
// restore. Only an ended ctx is an error.
func writeNuGetLockfiles(ctx context.Context, snapshot *workspaceSnapshot, changes []edit.Change, behind []lockfileBehindRow) (locks []edit.Change, kept []lockfileBehindRow, left []string, err error) {
	kept = []lockfileBehindRow{}
	if len(behind) == 0 {
		return nil, kept, nil, nil
	}
	adapter := nuget.New(nuget.Options{})
	adapter.UseParsed(&nugetconfig.Workspace{Sources: snapshot.Sources, Mapping: snapshot.SourceMapping}, snapshot.ParsedProjects...)
	files := make([]string, 0, len(snapshot.ParsedProjects))
	for _, p := range snapshot.ParsedProjects {
		files = append(files, p.FilePath)
	}
	loadAdapter(adapter, snapshot.ProjectDir, files)
	// Each lock file is worked out from the same changes, at the same
	// time, and taken in order.
	type lockWrite struct {
		change edit.Change
		why    string
		err    error
	}
	writes := make([]lockWrite, len(behind))
	parallel.For(len(behind), func(i int) {
		writes[i].change, _, writes[i].why, writes[i].err = writeLockfile(ctx, adapter, behind[i].Lockfile, changes, nil)
	})
	for i, row := range behind {
		change, why, err := writes[i].change, writes[i].why, writes[i].err
		if err != nil {
			return nil, nil, nil, err
		}
		if why != "" {
			// Every project's lock file is a packages.lock.json: name it by
			// its path.
			kept = append(kept, row)
			left = append(left, row.what+strings.TrimPrefix(why, filepath.Base(row.Lockfile)))
			continue
		}
		if change.Path != "" {
			locks = append(locks, change)
		}
	}
	return locks, kept, left, nil
}
