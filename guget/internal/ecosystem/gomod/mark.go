package gomod

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/osv"
)

var _ ecosystem.VersionMarker = (*Adapter)(nil)

// maxMarkedGoLines bounds the go.mod files MarkVersions reads beyond the
// maxCompatProbes of AssessAdd.
const maxMarkedGoLines = 32

// MarkVersions asks OSV once about a module Assess would name to it
// (uncheckedReason), and judges versions by their go lines: those AssessAdd
// probes, and the newest maxMarkedGoLines it left unread.
func (a *Adapter) MarkVersions(ctx context.Context, project ecosystem.Project, dep ecosystem.Dependency, info ecosystem.PackageInfo) ecosystem.PackageInfo {
	if len(info.Versions) == 0 {
		return info
	}
	proxy, _, err := a.lookup(ctx, project, dep.Name)
	if limit := a.modSettings([]ecosystem.Project{project})[project.Manifest].goLimit; err == nil && proxy != "" && limit != "" {
		info.Versions = a.markGoLines(ctx, project, dep.Name, proxy, limit, info)
	}
	if dep.Resolved == "" {
		dep.Resolved = info.Versions[0].Version
	}
	why := a.uncheckedReason(dep, proxy)
	if why == "" && dep.Source == "" {
		why = ecosystem.NotChecked + "workspace module"
	}
	if why != "" {
		info.AdvisoryErr = why
		return info
	}
	names := ecosystem.VersionNames(info.Versions)
	for i := range names {
		names[i] = strings.TrimPrefix(names[i], "v")
	}
	found, err := a.osv.Affecting(ctx, osv.EcosystemGo, dep.Name, names, compareOSV)
	if err != nil {
		info.AdvisoryErr = err.Error()
		return info
	}
	for i := range found {
		found[i] = goAdvisories(found[i])
	}
	info.Versions = ecosystem.WithAdvisories(info.Versions, found)
	return info
}

// markGoLines is info's versions with Compat and Reason from their go lines.
// A version whose go.mod was not read stays unmarked.
func (a *Adapter) markGoLines(ctx context.Context, project ecosystem.Project, name, proxy, limit string, info ecosystem.PackageInfo) []ecosystem.PublishedVersion {
	out := make([]ecosystem.PublishedVersion, len(info.Versions))
	copy(out, info.Versions)
	for i, judged := range a.AssessAdd(ctx, project, name, "", info) {
		out[i].Compat = judged.Compat
	}
	compat := a.goLineCompat(proxy, name, limit, nil)
	sem := make(chan struct{}, maxInfoFetches)
	var wg sync.WaitGroup
	reads := 0
	for _, pv := range out {
		if reads == maxMarkedGoLines {
			break
		}
		if compat(pv.Version) != ecosystem.CompatUnknown {
			continue
		}
		reads++
		wg.Go(func() {
			sem <- struct{}{}
			defer func() { <-sem }()
			_, _ = a.client.goLine(ctx, proxy, name, pv.Version) // kept for compat
		})
	}
	wg.Wait()
	for i := range out {
		if c := compat(out[i].Version); c != ecosystem.CompatUnknown {
			out[i].Compat = c
		}
		if out[i].Compat == ecosystem.Incompatible {
			line, _ := a.client.cachedGoLine(proxy, name, out[i].Version)
			out[i].Reason = fmt.Sprintf("%s needs Go %s, but this project's Go is %s.", out[i].Version, strings.TrimPrefix(line, "go"), strings.TrimPrefix(limit, "go"))
		}
	}
	return out
}
