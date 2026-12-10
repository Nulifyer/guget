package main

import (
	"path/filepath"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/nuget"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
)

// nugetLockfilesBehind lists the .NET projects whose packages.lock.json a
// write of packageID leaves behind: each project with a lock file that
// takes the package's version from a file the plan's rows write, its own
// project file or a shared Directory.Packages.props. The lock file keeps
// the old version until a restore, as other ecosystems' lockfiles do;
// --restore brings it along (in locked mode too, as the restore plan
// says).
func nugetLockfilesBehind(workspace string, projects []*msbuild.ParsedProject, rows []nuget.PlanRow, packageID string) []lockfileBehindRow {
	written := map[string]bool{}
	for _, row := range rows {
		if row.Path == "" || row.Operation == nuget.PinnedSkipOperation || row.Operation == nuget.UnchangedOperation {
			continue
		}
		written[nuget.OwnerKey(filepath.Clean(row.Path))] = true
	}
	out := []lockfileBehindRow{}
	if len(written) == 0 {
		return out
	}
	for _, p := range projects {
		lock := p.LockFile
		if !lock.Exists || lock.Path == "" {
			continue
		}
		if !written[nuget.OwnerKey(filepath.Clean(p.FilePath))] && !written[nuget.PackageOwner(p, packageID)] {
			continue
		}
		out = append(out, lockfileBehindRow{
			Ecosystem: string(ecosystem.NuGet), Project: p.FileName, ProjectPath: p.FilePath, Lockfile: lock.Path,
			Edited: true, PendingMoves: []pendingMoveRow{}, Restore: "guget restore --file " + relOrAbs(workspace, p.FilePath),
			what: relOrAbs(workspace, lock.Path),
		})
	}
	return out
}
