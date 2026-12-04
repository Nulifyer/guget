package nuget

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"

	"github.com/nulifyer/guget/internal/ecosystem"
	nugetconfig "github.com/nulifyer/guget/internal/ecosystem/nuget/config"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/feed"
)

var _ ecosystem.NotesSource = (*Adapter)(nil)

// NotesLabel: NuGet's own notes are the <releaseNotes> of a version's
// .nuspec.
func (a *Adapter) NotesLabel() string { return nuspecLabel }

const nuspecLabel = "NuSpec"

// VersionNotes reads the .nuspec of name at version from the sources the
// project's package source mapping allows for name, in configuration
// order. A name mapped to a private source is never asked about at
// nuget.org. When the NuGet configuration cannot be read, nothing is
// fetched.
func (a *Adapter) VersionNotes(ctx context.Context, project ecosystem.Project, name, version string) (ecosystem.ReleaseNotes, error) {
	s, err := a.scopeOf(project)
	if err != nil {
		return ecosystem.ReleaseNotes{}, err
	}
	eligible := nugetconfig.EligibleServices(s.sources.Mapping, s.services, s.index, name)
	if len(eligible) == 0 {
		return ecosystem.ReleaseNotes{}, fmt.Errorf("no NuGet source %s uses may supply %s", filepath.Base(project.Manifest), name)
	}
	return FeedNotes(eligible).VersionNotes(ctx, project, name, version)
}

// FeedNotes is a NotesSource over services the caller has already chosen
// for each package: the TUI passes the one source that answered for the
// package. It reads each service in order until one has the version's
// .nuspec. It ignores the project, so the caller is responsible for the
// privacy rule: services must be ones allowed to hear the name.
func FeedNotes(services []*feed.NugetService) ecosystem.NotesSource {
	return feedNotes(services)
}

type feedNotes []*feed.NugetService

func (feedNotes) NotesLabel() string { return nuspecLabel }

// VersionNotes is the first .nuspec found. A version no service has, or
// one whose .nuspec has no <releaseNotes>, has empty notes; a failed or
// timed-out request is an error only when no service had the .nuspec.
func (services feedNotes) VersionNotes(ctx context.Context, _ ecosystem.Project, name, version string) (ecosystem.ReleaseNotes, error) {
	var errs []error
	for _, service := range services {
		body, err := service.FetchNuspecErrContext(ctx, name, version)
		if err != nil {
			if ctx.Err() != nil {
				return ecosystem.ReleaseNotes{}, ctx.Err()
			}
			errs = append(errs, fmt.Errorf("%s: %w", service.SourceName(), err))
			continue
		}
		if body == "" {
			continue
		}
		return ecosystem.ReleaseNotes{
			Text:       feed.ExtractNuspecReleaseNotes(body),
			Repository: feed.ExtractNuspecRepoURL(body),
		}, nil
	}
	return ecosystem.ReleaseNotes{}, errors.Join(errs...)
}
