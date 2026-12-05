package main

import "github.com/nulifyer/guget/internal/ecosystem"

// offlineAdapter is a real adapter without its PackageManager methods, so a
// test app that loads real manifests never asks a registry: the detail
// panel's background fetch and v, t, n, and / refuse instead. Lockfile
// commands stay, for the r and R tests.
type offlineAdapter struct{ ecosystem.Adapter }

func (a offlineAdapter) Restore(req ecosystem.RestoreRequest) []ecosystem.RestoreStep {
	if restorer, ok := a.Adapter.(ecosystem.Restorer); ok {
		return restorer.Restore(req)
	}
	return nil
}

// MovesLockfileOnly answers as the real adapter's UpdateVersion plans.
func (a offlineAdapter) MovesLockfileOnly(project ecosystem.Project, dep int, version string) bool {
	mover, ok := a.Adapter.(ecosystem.LockfileMover)
	return ok && mover.MovesLockfileOnly(project, dep, version)
}

// offline wraps each project's adapter in an offlineAdapter.
func offline(projects []*ecoProject) {
	for _, p := range projects {
		if _, wrapped := p.adapter.(offlineAdapter); !wrapped {
			p.adapter = offlineAdapter{p.adapter}
		}
	}
}
