package maven

import (
	"context"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/osv/osvtest"
)

func TestMarkVersions(t *testing.T) {
	const name = "com.example:lib"
	repo := &javaRepo{t: t, hits: map[string]int{}, artifacts: map[string][][2]any{name: versionsNeeding("1.0", 8, "1.1", 11, "2.0", 17)}}
	srv := httptest.NewServer(repo)
	t.Cleanup(srv.Close)
	builds := map[string]string{
		"pom.xml": `<project><groupId>g</groupId><artifactId>app</artifactId><version>1</version>
  <properties><maven.compiler.release>11</maven.compiler.release></properties>
  <dependencies><dependency><groupId>com.example</groupId><artifactId>lib</artifactId><version>1.0</version></dependency></dependencies>
</project>`,
		"build.gradle": "plugins { id 'java' }\njava { toolchain { languageVersion = JavaLanguageVersion.of(11) } }\nrepositories { mavenCentral() }\ndependencies { implementation 'com.example:lib:1.0' }\n",
	}
	// The repository is Maven Central, or with private, one the build names.
	mark := func(t *testing.T, fake *osvtest.Fake, file string, private, declared bool) ecosystem.PackageInfo {
		t.Helper()
		dir := t.TempDir()
		settings := filepath.Join(dir, "settings.xml")
		build := builds[file]
		opts := Options{HTTP: srv.Client(), Central: srv.URL + "/central/", Google: srv.URL + "/google/", PluginPortal: srv.URL + "/portal/", OSV: fake.Client, MavenSettings: settings}
		if private {
			opts.Central = srv.URL + "/public/"
			build = strings.Replace(build, "mavenCentral()", "maven { url '"+srv.URL+"/central' }", 1)
			build = strings.Replace(build, "  <dependencies>", "  <repositories><repository><id>corp</id><url>"+srv.URL+"/central</url></repository></repositories>\n  <dependencies>", 1)
		}
		a := New(opts)
		projects := loadTree(t, a, writeTree(t, map[string]string{file: build}))
		info, err := a.Package(context.Background(), projects[0], name)
		if err != nil {
			t.Fatal(err)
		}
		dep := projects[0].Dependencies[depIndex(t, projects[0], name)]
		if !declared {
			dep = ecosystem.Dependency{Name: name, Source: info.Source}
		}
		return a.MarkVersions(context.Background(), projects[0], dep, info)
	}
	record := osvtest.Record("GHSA-1", "Maven", name, "0", "1.1")
	for file := range builds {
		for _, declared := range []bool{true, false} {
			fake := osvtest.New(t, record)
			info := mark(t, fake, file, false, declared)
			want := "2.0✗ 1.1✓ 1.0▲✓"
			if declared {
				want = "2.0✗ 1.1✓ 1.0▲" // only versions newer than the one in use are read
			}
			if got := osvtest.Marks(info.Versions); got != want || info.AdvisoryErr != "" {
				t.Errorf("%s, declared %v: marked %q (%s), want %q", file, declared, got, info.AdvisoryErr, want)
			}
			if got := osvtest.Reason(info.Versions, "2.0"); !strings.HasPrefix(got, "2.0 needs Java 17, but ") {
				t.Errorf("reason %q", got)
			}
			if got := fake.Asked(); !slices.Equal(got, []string{"Maven:" + name}) {
				t.Errorf("OSV was asked %q", got)
			}

			fake = osvtest.New(t, record)
			info = mark(t, fake, file, true, declared)
			if got := fake.Asked(); len(got) != 0 || !ecosystem.Deliberate(info.AdvisoryErr) || strings.Contains(osvtest.Marks(info.Versions), "▲") {
				t.Errorf("%s, declared %v, private: OSV was asked %q; %q, %s", file, declared, got, info.AdvisoryErr, osvtest.Marks(info.Versions))
			}
		}
		info := mark(t, osvtest.Down(t), file, false, true)
		if got := osvtest.Marks(info.Versions); info.AdvisoryErr == "" || ecosystem.Deliberate(info.AdvisoryErr) || got != "2.0✗ 1.1✓ 1.0" {
			t.Errorf("OSV down: %q, %s", info.AdvisoryErr, got)
		}
	}
}
