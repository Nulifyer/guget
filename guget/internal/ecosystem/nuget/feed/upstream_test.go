package feed

import (
	"context"
	"slices"
	"strings"
	"testing"
)

// unservedOf asks the feed for id, then its upstream for what it lacks.
func unservedOf(t *testing.T, s *NugetService, id string) []string {
	t.Helper()
	services := []*NugetService{s}
	byScope := FetchScopedPackageMetadata(context.Background(), services, nil, id, []int{0})
	if byScope[0].Info == nil {
		t.Fatalf("no metadata for %s: %v", id, byScope[0].Err)
	}
	var out []string
	for _, v := range AddUnserved(context.Background(), services, nil, id, byScope)[0].Unserved {
		out = append(out, v.SemVer.String()+" "+v.Registry)
	}
	return out
}

// Versions nuget.org published after the newest one the feed serves are
// reported, whatever major they belong to. Ones the feed left out before
// that, and unlisted ones, are not.
func TestUnservedVersionsAreTheOnesPublishedSince(t *testing.T) {
	f := &azureFeed{
		versions: map[string][]string{"widget.linq": {"1.0.0", "2.0.0-rc.6"}},
		origins:  map[string]string{"Widget.Linq": "gallery-id"},
		public:   map[string][]string{"widget.linq": {"1.0.0", "1.0.1", "2.0.0-rc.6", "2.0.0-rc.7", "!2.0.0-rc.8", "1.0.2"}},
	}
	s := f.service(t)
	if got, want := unservedOf(t, s, "Widget.Linq"), []string{"2.0.0-rc.7 nuget.org", "1.0.2 nuget.org"}; !slices.Equal(got, want) {
		t.Errorf("unserved %q, want %q", got, want)
	}
	for _, r := range f.asked("api.nuget.org") {
		if r.Header.Get("Authorization") != "" {
			t.Errorf("%s got the feed's credentials", r.URL)
		}
	}
}

// nuget.org never hears of a package the feed does not say came from it.
func TestUnservedVersionsKeepPrivateNames(t *testing.T) {
	f := &azureFeed{
		versions: map[string][]string{"acme.secret": {"1.0.0"}, "acme.other": {"1.0.0"}, "acme.unknown": {"1.0.0"}},
		origins:  map[string]string{"Acme.Secret": "", "Acme.Other": "another-feed"},
		public:   map[string][]string{"acme.secret": {"1.0.0", "9.0.0"}},
	}
	s := f.service(t)
	for _, id := range []string{"Acme.Secret", "Acme.Other", "Acme.Unknown"} {
		if got := unservedOf(t, s, id); len(got) != 0 {
			t.Errorf("%s: unserved %q", id, got)
		}
	}
	for _, r := range f.asked("api.nuget.org") {
		if strings.Contains(strings.ToLower(r.URL.String()), "acme") {
			t.Errorf("nuget.org was asked %s", r.URL)
		}
	}
}

// A package nuget.org's own search found is known to be there before the
// feed holds it.
func TestUnservedVersionsOfASearchResult(t *testing.T) {
	f := &azureFeed{
		upstream: []string{"Widget.Json 3.0.0"},
		versions: map[string][]string{"widget.json": {"2.9.0"}},
		public:   map[string][]string{"widget.json": {"2.9.0", "3.0.0"}},
	}
	s := f.service(t)
	if got := unservedOf(t, s, "Widget.Json"); len(got) != 0 {
		t.Errorf("before the search: %q", got)
	}
	if _, err := s.Search("json", 10); err != nil {
		t.Fatal(err)
	}
	if got, want := unservedOf(t, s, "Widget.Json"), []string{"3.0.0 nuget.org"}; !slices.Equal(got, want) {
		t.Errorf("after the search: %q, want %q", got, want)
	}
}

// An upstream that cannot be reached adds nothing and fails nothing.
func TestUnservedVersionsWithoutTheUpstream(t *testing.T) {
	f := &azureFeed{
		versions:     map[string][]string{"widget.json": {"2.9.0"}},
		origins:      map[string]string{"Widget.Json": "gallery-id"},
		upstreamDown: true,
	}
	if got := unservedOf(t, f.service(t), "Widget.Json"); len(got) != 0 {
		t.Errorf("unserved %q", got)
	}
}
