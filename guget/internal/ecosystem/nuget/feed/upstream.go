package feed

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	nugetconfig "github.com/nulifyer/guget/internal/ecosystem/nuget/config"
	nugetversion "github.com/nulifyer/guget/internal/ecosystem/nuget/version"
	"github.com/nulifyer/guget/internal/logging"
)

// An Azure DevOps feed with nuget.org as an upstream source serves what
// nuget.org publishes, but only hours later. The versions in between are
// shown as published and not served yet, never offered: restore would not
// find them.
//
// Privacy: the feed also holds private packages, whose names must not reach
// nuget.org. So the upstream is asked about a package only when the feed
// itself says it took the package from there, or the upstream's own search
// found it.

// UnservedVersion is a version a public upstream of a source has and the
// source does not.
type UnservedVersion struct {
	SemVer    nugetversion.SemVer
	Published time.Time
	// Registry names the upstream.
	Registry string
}

// unservedTimeout bounds the wait for an upstream's versions, which are
// extra: a network that blocks nuget.org must not hold up a package.
const unservedTimeout = 15 * time.Second

// adoUpstream is a public upstream source of an Azure DevOps feed.
type adoUpstream struct {
	id string // the feed's ID for it
	// service asks the upstream itself. It has no credentials: the feed's
	// are for the feed alone.
	service *NugetService

	mu sync.Mutex
	// known are the packages, by lowercase ID, the upstream is known to
	// have. listed closes once the feed's own list is in known.
	known  map[string]bool
	listed chan struct{}
	// unreachable is set when the upstream did not answer at all, so it is
	// not waited for again until a reload replaces the services.
	unreachable bool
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
	return &adoUpstream{id: source.ID, service: service, known: map[string]bool{}}, nil
}

func (u *adoUpstream) search(ctx context.Context, query string, opts SearchOptions) ([]SearchResult, error) {
	results, err := u.service.SearchOptionsContext(ctx, query, opts.Take, opts.Prerelease)
	u.mu.Lock()
	defer u.mu.Unlock()
	for _, r := range results {
		u.known[strings.ToLower(r.ID)] = true
	}
	return results, err
}

// has reports whether the upstream is known to have the package, after
// waiting for the list s, the feed, gives of what it took from there.
func (u *adoUpstream) has(ctx context.Context, s *NugetService, packageID string) bool {
	key := strings.ToLower(packageID)
	u.mu.Lock()
	if u.known[key] {
		u.mu.Unlock()
		return true
	}
	if u.listed == nil {
		u.listed = make(chan struct{})
		// The list serves every package, so the one that asks first
		// does not cancel it for the rest.
		go func() {
			defer close(u.listed)
			ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
			defer cancel()
			if err := u.list(ctx, s); err != nil {
				logging.Debug("[%s] could not list the packages from %s: %v", s.sourceName, u.service.sourceName, err)
			}
		}()
	}
	listed := u.listed
	u.mu.Unlock()
	select {
	case <-ctx.Done():
		return false
	case <-listed:
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.known[key]
}

// list reads which packages of the feed came from the upstream.
func (u *adoUpstream) list(ctx context.Context, s *NugetService) error {
	if u.id == "" {
		return errors.New("the feed gives the upstream no ID")
	}
	for skip := 0; ; {
		// "$" stays literal, as in searchADOLocalContext.
		page := fmt.Sprintf("%s?protocolType=NuGet&directUpstreamId=%s&includeUrls=false&$top=1000&$skip=%d&api-version=7.1-preview.1", s.adoSearchBase, u.id, skip)
		var resp adoPackageResponse
		if err := s.getJSONContext(ctx, page, &resp); err != nil {
			return err
		}
		if len(resp.Value) == 0 {
			return nil
		}
		skip += len(resp.Value)
		u.mu.Lock()
		for _, pkg := range resp.Value {
			for _, v := range pkg.Versions {
				// The filter asked for these; a server that ignored it
				// must not make a private package look public.
				if strings.EqualFold(v.DirectUpstreamSourceID, u.id) {
					u.known[strings.ToLower(pkg.Name)] = true
				}
			}
		}
		u.mu.Unlock()
	}
}

// unserved are the versions of packageID the upstream published after the
// newest one that is also in served, newest first. An older version served
// lacks is one the feed leaves out, not one it has yet to pick up.
func (u *adoUpstream) unserved(ctx context.Context, s *NugetService, packageID string, served []PackageVersion) []UnservedVersion {
	u.mu.Lock()
	skip := u.unreachable
	u.mu.Unlock()
	if skip || !u.has(ctx, s, packageID) {
		return nil
	}
	info, err := u.service.SearchExactContext(ctx, packageID)
	if err != nil {
		logging.Debug("[%s] versions of %s on %s unknown: %v", s.sourceName, packageID, u.service.sourceName, err)
		var status *httpStatusError
		if !errors.Is(err, ErrPackageNotFound) && !errors.Is(err, context.Canceled) && !errors.As(err, &status) {
			u.mu.Lock()
			u.unreachable = true
			u.mu.Unlock()
		}
		return nil
	}
	has := make(map[string]bool, len(served))
	for _, v := range served {
		has[v.SemVer.VersionKey()] = true
	}
	var newest time.Time
	for _, v := range info.Versions {
		if has[v.SemVer.VersionKey()] && v.Published.After(newest) {
			newest = v.Published
		}
	}
	if newest.IsZero() {
		return nil
	}
	var out []UnservedVersion
	for _, v := range info.Versions {
		if !v.Unlisted && !has[v.SemVer.VersionKey()] && v.Published.After(newest) {
			out = append(out, UnservedVersion{SemVer: v.SemVer, Published: v.Published, Registry: u.service.sourceName})
		}
	}
	return out
}

// HasUpstreams reports whether AddUnserved has an upstream to ask for some
// package. Services not asked anything yet count as having none.
func HasUpstreams(services []*NugetService) bool {
	for _, s := range services {
		if s.deferred != nil {
			s = s.deferred.ready()
		}
		if s != nil && len(s.adoUpstreams) > 0 {
			return true
		}
	}
	return false
}

// AddUnserved is byScope, packageID's metadata, with the versions added
// that a public upstream of a source in scope has and the scope's sources
// do not serve yet (PackageMetadata.Unserved). It never fails: an upstream
// that cannot be asked adds nothing.
func AddUnserved(ctx context.Context, services []*NugetService, mapping *nugetconfig.PackageSourceMapping, packageID string, byScope map[int]PackageMetadata) map[int]PackageMetadata {
	if !HasUpstreams(services) {
		return byScope
	}
	ctx, cancel := context.WithTimeout(ctx, unservedTimeout)
	defer cancel()
	asked := make(map[*PackageInfo][]UnservedVersion)
	result := make(map[int]PackageMetadata, len(byScope))
	for scope, metadata := range byScope {
		if metadata.Info != nil {
			unserved, ok := asked[metadata.Info]
			if !ok {
				for _, s := range nugetconfig.EligibleServices(mapping, services, scope, packageID) {
					s, err := s.Resolve(ctx)
					if err != nil {
						continue
					}
					for _, u := range s.adoUpstreams {
						unserved = append(unserved, u.unserved(ctx, s, packageID, metadata.Info.Versions)...)
					}
				}
				asked[metadata.Info] = unserved
			}
			metadata.Unserved = unserved
		}
		result[scope] = metadata
	}
	return result
}
