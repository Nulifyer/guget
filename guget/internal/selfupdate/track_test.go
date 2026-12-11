package selfupdate

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
)

func TestCompareVersions(t *testing.T) {
	// Each is lower than the next, by semantic version precedence.
	ordered := []string{
		"1.0.0-alpha", "1.0.0-alpha.1", "1.0.0-alpha.beta", "1.0.0-beta",
		"1.0.0-beta.2", "1.0.0-beta.11", "1.0.0-rc.1", "1.0.0", "1.0.1",
		"1.12.0", "2.0.0-rc.2", "2.0.0-rc.10", "v2.0.0",
	}
	for i := range ordered {
		for j := range ordered {
			c, ok := compareVersions(ordered[i], ordered[j])
			want := 0
			if i < j {
				want = -1
			} else if i > j {
				want = 1
			}
			if !ok || c != want {
				t.Errorf("compare(%s, %s) = %d, %v; want %d", ordered[i], ordered[j], c, ok, want)
			}
		}
	}
	if c, ok := compareVersions("1.0.0+build.1", "1.0.0+build.2"); !ok || c != 0 {
		t.Errorf("build metadata counted: %d, %v", c, ok)
	}
	if _, ok := compareVersions("1.0", "1.0.0"); ok {
		t.Error("compared an invalid version")
	}
}

// releasesFixture serves the latest stable release and the release list.
// The list is in the order GitHub gives it, newest created first: a
// backport created after an RC does not outrank it.
func releasesFixture(t *testing.T, current string) (*Updater, *int) {
	t.Helper()
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		switch r.URL.Path {
		case "/latest":
			io.WriteString(w, `{"tag_name":"v1.12.1"}`)
		case "/releases":
			io.WriteString(w, `[
				{"tag_name":"v3.0.0-alpha.1","draft":true,"prerelease":true},
				{"tag_name":"v1.12.1"},
				{"tag_name":"v2.0.0-rc.10","prerelease":true},
				{"tag_name":"not-a-version","prerelease":true},
				{"tag_name":"v2.0.0-rc.9","prerelease":true},
				{"tag_name":"v1.12.0"}
			]`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	u := New(current, server.Client())
	u.releaseURL = server.URL + "/latest"
	u.releasesURL = server.URL + "/releases"
	return u, &requests
}

// A stable build follows stable releases unless asked for pre-releases. A
// pre-release build follows pre-releases until it reaches a stable release.
func TestNewestFollowsTheBuildsTrack(t *testing.T) {
	for _, c := range []struct {
		current    string
		prerelease bool
		want       string
		available  bool
	}{
		{"1.12.0", false, "1.12.1", true},
		{"1.12.0", true, "2.0.0-rc.10", true},
		{"2.0.0-rc.9", false, "2.0.0-rc.10", true},
		{"2.0.0-rc.10", false, "2.0.0-rc.10", false},
		// An RC never moves down to an older stable release.
		{"2.0.0-rc.11", false, "2.0.0-rc.10", false},
		{"2.0.0", false, "1.12.1", false},
	} {
		u, _ := releasesFixture(t, c.current)
		r, err := u.Newest(context.Background(), c.prerelease)
		if err != nil || r.Version != c.want || r.Available != c.available {
			t.Errorf("%s prerelease=%v: %+v, %v; want %s available=%v", c.current, c.prerelease, r, err, c.want, c.available)
		}
		if r.Prerelease != (r.Version != "1.12.1") {
			t.Errorf("%s: Prerelease = %v for %s", c.current, r.Prerelease, r.Version)
		}
	}
}

func TestLatestPrereleaseRefusesAListWithoutAVersion(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `[{"tag_name":"v2.0.0","draft":true},{"tag_name":"nightly"}]`)
	}))
	t.Cleanup(server.Close)
	u := New("1.0.0", server.Client())
	u.releasesURL = server.URL
	if r, err := u.LatestPrerelease(context.Background()); err == nil {
		t.Fatalf("accepted %+v", r)
	}
}

// The TUI's notice follows the build's track too: a pre-release build hears
// of a newer pre-release, a stable build does not.
func TestNoticeFollowsTheBuildsTrack(t *testing.T) {
	for current, want := range map[string]string{"2.0.0-rc.9": "2.0.0-rc.10", "1.12.0": "1.12.1", "1.12.1": ""} {
		u, _ := releasesFixture(t, current)
		if got := u.Notice(context.Background(), filepath.Join(t.TempDir(), "update.json")); got != want {
			t.Errorf("%s: notice %q, want %q", current, got, want)
		}
	}
}
