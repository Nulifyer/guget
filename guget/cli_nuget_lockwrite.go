package main

import (
	"context"

	"github.com/nulifyer/guget/internal/ecosystem/nuget"
	nugetconfig "github.com/nulifyer/guget/internal/ecosystem/nuget/config"
	"github.com/nulifyer/guget/internal/edit"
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
	adapter.Load(snapshot.ProjectDir, files)
	for _, row := range behind {
		change, _, why, err := writeLockfile(ctx, adapter, row.Lockfile, changes, nil)
		if err != nil {
			return nil, nil, nil, err
		}
		if why != "" {
			kept = append(kept, row)
			left = append(left, why)
			continue
		}
		if change.Path != "" {
			locks = append(locks, change)
		}
	}
	return locks, kept, left, nil
}
