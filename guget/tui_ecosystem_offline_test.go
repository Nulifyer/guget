package main

import "github.com/nulifyer/guget/internal/ecosystem"

// offlineAdapter is a real adapter without its PackageManager methods, so a
// test app that loads real manifests never asks a registry: the detail
// panel's background fetch and v, t, n, and / refuse instead. Lockfile
// commands stay, for the r and R tests.
type offlineAdapter struct{ ecosystem.Adapter }

func (a offlineAdapter) RefreshCommands(project ecosystem.Project, changed []int) ([]ecosystem.Command, bool) {
	if refresher, ok := a.Adapter.(ecosystem.LockfileRefresher); ok {
		return refresher.RefreshCommands(project, changed)
	}
	return nil, false
}

// offline wraps each project's adapter in an offlineAdapter.
func offline(projects []*ecoProject) {
	for _, p := range projects {
		if _, wrapped := p.adapter.(offlineAdapter); !wrapped {
			p.adapter = offlineAdapter{p.adapter}
		}
	}
}
