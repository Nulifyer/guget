package feed

import (
	"context"
	"strings"

	nugetconfig "github.com/nulifyer/guget/internal/ecosystem/nuget/config"
)

// adoUpstream is a public upstream source of an Azure DevOps feed.
type adoUpstream struct {
	// service asks the upstream itself. It has no credentials: the feed's
	// are for the feed alone.
	service *NugetService
}

func newADOUpstream(source adoUpstreamSource, proxy nugetconfig.Proxy) (*adoUpstream, error) {
	name := source.Name
	if strings.EqualFold(strings.TrimRight(source.Location, "/"), nugetconfig.DefaultSourceURL) {
		name = "nuget.org"
	}
	service, err := NewDeferredNugetService(nugetconfig.Source{Name: name, URL: source.Location, Proxy: proxy}, nil)
	if err != nil {
		return nil, err
	}
	return &adoUpstream{service: service}, nil
}

func (u *adoUpstream) search(ctx context.Context, query string, opts SearchOptions) ([]SearchResult, error) {
	return u.service.SearchOptionsContext(ctx, query, opts.Take, opts.Prerelease)
}
