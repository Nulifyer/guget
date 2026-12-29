package main

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/feed"
	"github.com/nulifyer/guget/internal/model"
)

// defaultMetadataTimeout bounds the package metadata fetch of list and update
// when --timeout is not given, as search's default does. Workspace scanning
// and MSBuild evaluation are not bounded by it.
var defaultMetadataTimeout = 30 * time.Second

// cliUpdateTarget returns the update-target policy for an invocation: a
// selector flag of add or update (--latest-compatible means compatible-stable),
// then --update-target, then the user setting.
func cliUpdateTarget(args cliArgs) UpdateTarget {
	if args.bools["latest-compatible"] {
		return UpdateTargetCompatibleStable
	}
	if raw := args.value("update-target", ""); raw != "" {
		return updateTargetOrDefault(raw)
	}
	return updateTargetOrDefault(effectiveSettings().UpdateTarget)
}

// metadataContext bounds the metadata phase with the default timeout unless
// the user gave --timeout, which already bounds the whole command, or
// --interactive, whose sign-in may take longer.
//
// The context carries a feed.Run, so each NuGet source's service index is
// read once in the command, a failure included, and metadataTimeout can
// name the sources still waited for.
func metadataContext(ctx context.Context, inv *cliInvocation) (context.Context, context.CancelFunc) {
	ctx, _ = feed.WithRun(ctx)
	if inv.args.value("timeout", "") != "" || feed.InteractiveCredentials() {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, defaultMetadataTimeout)
}

// metadataTimeout fails the command for a default-timeout expiry of the
// metadata phase, naming the sources it was still waiting for: the NuGet
// sources the phase's run saw cut off, then waiting, given by the caller,
// such as other ecosystems' registries. With none, the time went to working
// out the versions, or to a source it cannot name.
func metadataTimeout(inv *cliInvocation, phase context.Context, waiting ...string) ExitCode {
	var names []string
	if run := feed.RunOf(phase); run != nil {
		names = run.Waiting()
	}
	for _, name := range waiting {
		if name != "" && !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	message := "timed out after " + defaultMetadataTimeout.String()
	if len(names) > 0 {
		message += " fetching package metadata; still waiting for " + strings.Join(names, ", ")
	}
	return inv.fail(ExitTimeout, "%s; pass --timeout to allow longer", message)
}

// ecoWaiting names the registries whose lookups for projects' packages
// the metadata phase's end cut off: by configured name or host.
func ecoWaiting(projects []*ecoProject) []string {
	var names []string
	for _, p := range projects {
		for i, dep := range p.project.Dependencies {
			if i >= len(p.assessments) || !model.FromRegistry(dep) {
				continue
			}
			a := p.assessments[i]
			lower := strings.ToLower(a.Err)
			if !strings.Contains(lower, "canceled") && !strings.Contains(lower, "cancelled") && !strings.Contains(lower, "deadline exceeded") {
				continue
			}
			// A NuGet source by its NuGet.Config key; another registry
			// by its host, as an npm scope would not say where.
			name := registryHostOf(a.Source)
			if name == "" {
				name = registryHostOf(dep.Source)
			}
			if p.project.Ecosystem == ecosystem.NuGet || name == "" {
				name = cmp.Or(a.SourceName, dep.SourceName, name)
			}
			if name != "" && !slices.Contains(names, name) {
				names = append(names, name)
			}
		}
	}
	return names
}

// registryHosts are the hosts of registries, for a timeout message.
func registryHosts(registries []ecosystem.Registry) []string {
	var hosts []string
	for _, r := range registries {
		if host := cmp.Or(registryHostOf(r.URL), r.Name); host != "" && !slices.Contains(hosts, host) {
			hosts = append(hosts, host)
		}
	}
	return hosts
}

// metadataTimedOut reports a default-timeout expiry of the metadata phase.
func metadataTimedOut(parent, phase context.Context) bool {
	return parent.Err() == nil && errors.Is(phase.Err(), context.DeadlineExceeded)
}
