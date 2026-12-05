package maven

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/osv"
	"github.com/nulifyer/guget/internal/updates"
)

var (
	guavaVersions = []string{"33.3.0-android", "33.3.0-jre", "33.4.0-android", "33.4.0-jre", "34.0.0-rc1-jre"}
	mssqlVersions = []string{"12.6.1.jre11", "12.6.1.jre8", "12.8.1.jre11", "12.8.1.jre8", "12.10.0.jre11"}
)

func TestFlavour(t *testing.T) {
	for v, want := range map[string]string{
		"33.3.0-android":     "android",
		"33.3.0-jre":         "jre",
		"12.6.1.jre11":       "jre11",
		"33.0.0-rc1-android": "android",
		"1.0":                "",
		"5.6.15.Final":       "",
		"2.0.0.RELEASE":      "",
		"1.0.GA":             "",
		"5.3.SP1":            "",
		"6.5.0.CR1":          "",
		"2.0-beta1":          "",
		"1.0-SNAPSHOT":       "",
		"1.0-":               "",
	} {
		if got := flavour(v); got != want {
			t.Errorf("flavour(%q) = %q, want %q", v, got, want)
		}
	}
}

// TestUpdatesKeepFlavour checks that u (compatible-stable) and a (stable)
// both stay on the flavour in use, through the shared choice.
func TestUpdatesKeepFlavour(t *testing.T) {
	tests := []struct {
		versions []string
		current  string
		want     string
	}{
		{guavaVersions, "33.3.0-android", "33.4.0-android"},
		{guavaVersions, "33.3.0-jre", "33.4.0-jre"},
		{mssqlVersions, "12.6.1.jre8", "12.8.1.jre8"},
		{mssqlVersions, "12.6.1.jre11", "12.10.0.jre11"},
		// No version has the current flavour: every version counts.
		{[]string{"1.0-android", "2.0", "2.1"}, "1.0-desktop", "2.1"},
		// Release markers and prereleases are not flavours.
		{[]string{"5.6.15.Final", "6.4.4.Final", "6.5.0.CR1"}, "5.6.15.Final", "6.4.4.Final"},
		{[]string{"1.0", "1.1", "2.0-beta1"}, "1.0", "1.1"},
		// From a prerelease, a newer stable release beats newer prereleases.
		{[]string{"1.1.0-rc01", "1.2.0", "1.3.0", "1.4.0-alpha03"}, "1.1.0-rc01", "1.3.0"},
		// With no newer stable release, the newest prerelease.
		{[]string{"1.0.0", "1.1.0-rc01", "1.1.0-rc02", "1.2.0-alpha01"}, "1.1.0-rc01", "1.2.0-alpha01"},
		// Flavour still applies to prereleases.
		{[]string{"33.0.0-rc1-android", "33.0.0-rc2-jre", "33.0.0-rc2-android"}, "33.0.0-rc1-android", "33.0.0-rc2-android"},
	}
	for _, tt := range tests {
		in := updates.Input{
			V:        Versioning{},
			Versions: keepFlavour(publishedVersions(tt.versions), flavour(tt.current)),
			Floors:   []updates.Floor{{Version: tt.current, Spec: tt.current}},
			PastSpec: true,
		}
		u := updates.Choose(in, updates.CompatibleStable)
		a := updates.Choose(in, updates.Stable)
		if u.Update != tt.want || a.LatestUpdate != tt.want {
			t.Errorf("%v from %s: u %q, a %q, want %q", tt.versions, tt.current, u.Update, a.LatestUpdate, tt.want)
		}
	}
}

func TestKeepFlavourSaysWhy(t *testing.T) {
	list := publishedVersions(guavaVersions)
	got := keepFlavour(list, "android")
	for _, pv := range got {
		other := flavour(pv.Version) != "android"
		if pv.Unlisted != other || (pv.Reason != "") != other {
			t.Errorf("%s: Unlisted %v Reason %q", pv.Version, pv.Unlisted, pv.Reason)
		}
	}
	if pv := got[1]; pv.Version != "33.4.0-jre" || pv.Reason != "33.4.0-jre is not the android build this project uses." {
		t.Errorf("reason = %+v", pv)
	}
	// The shared list is left as it was.
	for _, pv := range list {
		if pv.Unlisted || pv.Reason != "" {
			t.Errorf("shared list changed: %+v", pv)
		}
	}
	// No version has the flavour, or there is none: the list itself.
	if got := keepFlavour(list, "desktop"); &got[0] != &list[0] {
		t.Error("a flavour no version has copied the list")
	}
	if got := keepFlavour(list, ""); &got[0] != &list[0] {
		t.Error("no flavour copied the list")
	}
}

// TestAssessKeepsFlavour checks the rule end to end: two projects on
// different Guava builds and one on mssql-jdbc's jre8 build each get a
// list that keeps them on their build, and the CLI's --latest
// (updates.Choose under stable) follows it.
func TestAssessKeepsFlavour(t *testing.T) {
	repos := &fakeRepos{t: t, hits: map[string]int{}, statuses: map[string][]int{}, versions: map[string][]string{
		"central/com/google/guava/guava":             guavaVersions,
		"central/com/microsoft/sqlserver/mssql-jdbc": mssqlVersions,
	}}
	srv := httptest.NewServer(repos)
	defer srv.Close()
	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	}))
	defer down.Close()
	a := New(Options{HTTP: srv.Client(), Central: srv.URL + "/central/", OSV: osv.New(osv.Options{HTTP: down.Client(), API: down.URL})})
	projects := loadTree(t, a, writeTree(t, map[string]string{
		"settings.gradle":      "include 'android', 'server'",
		"android/build.gradle": "repositories { mavenCentral() }\ndependencies { implementation 'com.google.guava:guava:33.3.0-android' }",
		"server/build.gradle":  "repositories { mavenCentral() }\ndependencies {\n    implementation 'com.google.guava:guava:33.3.0-jre'\n    implementation 'com.microsoft.sqlserver:mssql-jdbc:12.6.1.jre8'\n}",
	}))
	out := ecosystem.AssessAll(context.Background(), a, projects)
	want := map[string]string{"android:com.google.guava:guava": "33.4.0-android", "server:com.google.guava:guava": "33.4.0-jre", "server:com.microsoft.sqlserver:mssql-jdbc": "12.8.1.jre8"}
	seen := 0
	for i, p := range projects {
		for j, dep := range p.Dependencies {
			w, ok := want[p.Name+":"+dep.Name]
			if !ok {
				continue
			}
			seen++
			r := out[i][j]
			if got := offeredLatest(dep, r); r.Err != "" || got != w {
				t.Errorf("%s %s: a = %q (%s), want %q", p.Name, dep.Name, got, r.Err, w)
			}
			u := updates.Choose(updates.Input{
				V: Versioning{}, Versions: r.Versions, PastSpec: true,
				Floors: []updates.Floor{{Version: dep.Resolved, Spec: dep.EffectiveSpec, Pinned: dep.Pinned}},
			}, updates.CompatibleStable)
			if u.Update != w {
				t.Errorf("%s %s: u = %q, want %q", p.Name, dep.Name, u.Update, w)
			}
		}
	}
	if seen != len(want) {
		t.Fatalf("found %d of %d dependencies in %v", seen, len(want), projects)
	}
}
