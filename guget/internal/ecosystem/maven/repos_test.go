package maven

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
)

func TestPickLatestKeepsFlavour(t *testing.T) {
	guava := []string{"33.3.0-android", "33.3.0-jre", "33.4.0-android", "33.4.0-jre", "34.0.0-rc1-jre"}
	mssql := []string{"12.6.1.jre11", "12.6.1.jre8", "12.8.1.jre11", "12.8.1.jre8", "12.10.0.jre11"}
	tests := []struct {
		versions []string
		current  string
		want     string
	}{
		{guava, "33.3.0-android", "33.4.0-android"},
		{guava, "33.3.0-jre", "33.4.0-jre"},
		{mssql, "12.6.1.jre8", "12.8.1.jre8"},
		{mssql, "12.6.1.jre11", "12.10.0.jre11"},
		// No candidate has the current flavour: every version counts.
		{[]string{"1.0-android", "2.0", "2.1"}, "1.0-desktop", "2.1"},
		// Release markers and prereleases are not flavours.
		{[]string{"5.6.15.Final", "6.4.4.Final", "6.5.0.CR1"}, "5.6.15.Final", "6.4.4.Final"},
		{[]string{"1.0", "1.1", "2.0-beta1"}, "1.0", "1.1"},
		// From a prerelease, a newer stable release beats newer prereleases.
		{[]string{"1.1.0-rc01", "1.2.0", "1.3.0", "1.4.0-alpha03"}, "1.1.0-rc01", "1.3.0"},
		// With no newer stable release, the newest prerelease.
		{[]string{"1.0.0", "1.1.0-rc01", "1.1.0-rc02", "1.2.0-alpha01"}, "1.1.0-rc01", "1.2.0-alpha01"},
		{[]string{"1.0-alpha1", "1.0-beta2"}, "", "1.0-beta2"},
		// Flavour still applies to prereleases.
		{[]string{"33.0.0-rc1-android", "33.0.0-rc2-jre", "33.0.0-rc2-android"}, "33.0.0-rc1-android", "33.0.0-rc2-android"},
	}
	for _, tt := range tests {
		if got := pickLatest(tt.versions, tt.current); got != tt.want {
			t.Errorf("pickLatest(%v, %q) = %q, want %q", tt.versions, tt.current, got, tt.want)
		}
	}
}

func TestMatchMirror(t *testing.T) {
	tests := []struct {
		mirrorOf string
		id, url  string
		want     bool
	}{
		{"*", "acme", "https://repo.acme.example/m2/", true},
		{"central", "central", "https://repo1.maven.org/maven2/", true},
		{"central", "acme", "https://repo.acme.example/m2/", false},
		{"acme,google", "google", "https://maven.google.com/", true},
		{"acme,google", "central", "https://repo1.maven.org/maven2/", false},
		{"*,!acme", "acme", "https://repo.acme.example/m2/", false},
		{"*,!acme", "central", "https://repo1.maven.org/maven2/", true},
		{"external:*", "local", "http://localhost:8081/repo/", false},
		{"external:*", "files", "file:///srv/repo/", false},
		{"external:*", "acme", "https://repo.acme.example/m2/", true},
		{"external:http:*", "acme", "https://repo.acme.example/m2/", false},
		{"external:http:*", "acme", "http://repo.acme.example/m2/", true},
	}
	for _, tt := range tests {
		got := matchMirror([]mirror{{id: "m", url: "https://mirror.example/", mirrorOf: tt.mirrorOf}}, tt.id, tt.url) != nil
		if got != tt.want {
			t.Errorf("mirrorOf %q for %s (%s) = %v, want %v", tt.mirrorOf, tt.id, tt.url, got, tt.want)
		}
	}
	// A mirror naming the repository wins over a pattern listed before it.
	mirrors := []mirror{{id: "all", url: "https://all.example/", mirrorOf: "*"}, {id: "c", url: "https://c.example/", mirrorOf: "central"}}
	if m := matchMirror(mirrors, "central", "https://repo1.maven.org/maven2/"); m == nil || m.id != "c" {
		t.Errorf("central mirror = %+v, want c", m)
	}
}

// acmePOM uses a private repository and inherits from Spring Boot's parent.
func acmePOM(srvURL string) string {
	return `<project>
  <parent><groupId>org.springframework.boot</groupId><artifactId>spring-boot-starter-parent</artifactId><version>3.2.2</version></parent>
  <groupId>com.acme</groupId><artifactId>shop</artifactId><version>1</version>
  <repositories><repository><id>acme</id><url>` + srvURL + `/custom</url></repository></repositories>
  <dependencies>
    <dependency><groupId>com.acme</groupId><artifactId>billing</artifactId><version>2.0</version></dependency>
    <dependency><groupId>com.fasterxml.jackson.core</groupId><artifactId>jackson-databind</artifactId></dependency>
    <dependency><groupId>com.example</groupId><artifactId>shared</artifactId><version>1.0</version></dependency>
  </dependencies>
</project>`
}

func acmeRepos(t *testing.T) *fakeRepos {
	return &fakeRepos{t: t, hits: map[string]int{}, statuses: map[string][]int{}, versions: map[string][]string{
		"custom/com/acme/billing":                                     {"2.0", "2.1"},
		"central/org/springframework/boot/spring-boot-starter-parent": {"3.2.2", "3.3.0"},
		"central/com/example/shared":                                  {"1.0", "1.2"},
		"mirror/org/springframework/boot/spring-boot-starter-parent":  {"3.2.2", "3.3.0"},
		"mirror/com/example/shared":                                   {"1.0", "1.2"},
		"central/g/a":                                                 {"1.0", "1.1"},
	}}
}

func TestAssessTriesDeclaredRepositoriesFirst(t *testing.T) {
	repos := acmeRepos(t)
	a, srv := newTestAdapter(t, repos)
	root := writeTree(t, map[string]string{"pom.xml": acmePOM(srv.URL)})
	projects := loadTree(t, a, root)
	shop := findProject(t, projects, "shop")
	out := ecosystem.AssessAll(context.Background(), a, projects)[0]

	billing := out[depIndex(t, shop, "com.acme:billing")]
	if billing.Latest != "2.1" || billing.Source != srv.URL+"/custom/" || billing.AdvisoryErr != "not checked: found only in "+repoLabel(srv.URL) {
		t.Errorf("billing = %+v", billing)
	}
	if n := repos.hitCount("central/com/acme/billing"); n != 0 {
		t.Errorf("private artifact requested from Central %d times", n)
	}
	managed := out[depIndex(t, shop, "com.fasterxml.jackson.core:jackson-databind")]
	if managed.AdvisoryErr != "not checked: version managed by spring-boot-starter-parent" || managed.Latest != "" || managed.Err != "" {
		t.Errorf("managed = %+v", managed)
	}
	// A public artifact the private repository does not have is asked of
	// Central next, and checked against OSV.
	shared := out[depIndex(t, shop, "com.example:shared")]
	if shared.Latest != "1.2" || shared.Source != "" || shared.AdvisoryErr != "" {
		t.Errorf("shared = %+v", shared)
	}
	if repos.hitCount("custom/com/example/shared") != 1 || repos.hitCount("central/com/example/shared") != 1 {
		t.Errorf("shared requested custom %d, central %d times", repos.hitCount("custom/com/example/shared"), repos.hitCount("central/com/example/shared"))
	}
	repos.mu.Lock()
	defer repos.mu.Unlock()
	if slices.Contains(repos.osvNames, "com.acme:billing") || !slices.Contains(repos.osvNames, "com.example:shared") {
		t.Errorf("sent to OSV: %v", repos.osvNames)
	}
}

func TestAssessUsesMavenMirrors(t *testing.T) {
	repos := acmeRepos(t)
	a, srv := newTestAdapterWith(t, repos, func(srvURL string) string {
		return `<settings><mirrors><mirror><id>corp</id><mirrorOf>*,!acme</mirrorOf><url>` + srvURL + `/mirror</url></mirror></mirrors></settings>`
	})
	root := writeTree(t, map[string]string{
		"m/pom.xml":       acmePOM(srv.URL),
		"gr/build.gradle": "repositories { mavenCentral() }\ndependencies { implementation 'g:a:1.0' }",
	})
	projects := loadTree(t, a, root)
	out := ecosystem.AssessAll(context.Background(), a, projects)

	for i, p := range projects {
		if p.Name != "shop" {
			continue
		}
		billing := out[i][depIndex(t, p, "com.acme:billing")]
		if billing.Latest != "2.1" || billing.Source != srv.URL+"/custom/" {
			t.Errorf("billing (excluded from the mirror) = %+v", billing)
		}
		// The mirror replaces Central; being nobody's public registry, what
		// it serves is not sent to OSV.
		shared := out[i][depIndex(t, p, "com.example:shared")]
		if shared.Latest != "1.2" || shared.Source != srv.URL+"/mirror/" || shared.AdvisoryErr != "not checked: found only in "+repoLabel(srv.URL) {
			t.Errorf("shared = %+v", shared)
		}
	}
	for _, key := range []string{"central/com/acme/billing", "central/com/example/shared", "central/org/springframework/boot/spring-boot-starter-parent"} {
		if n := repos.hitCount(key); n != 0 {
			t.Errorf("%s requested %d times despite the mirror", key, n)
		}
	}
	// Gradle does not read settings.xml.
	if n := repos.hitCount("central/g/a"); n != 1 {
		t.Errorf("Gradle artifact requested from Central %d times, want 1", n)
	}
}

func TestReposForGradleOrder(t *testing.T) {
	settings := filepath.Join(t.TempDir(), "settings.xml")
	if err := os.WriteFile(settings, []byte(`<settings><mirrors><mirror><id>all</id><mirrorOf>*</mirrorOf><url>https://mirror.example/</url></mirror></mirrors></settings>`), 0o644); err != nil {
		t.Fatal(err)
	}
	a := New(Options{Central: "https://central.test/", PluginPortal: "https://portal.test/", MavenSettings: settings})
	root := writeTree(t, map[string]string{
		"settings.gradle": "pluginManagement { repositories { maven { url 'https://plugins.example.com/m2' }\n gradlePluginPortal() } }\ninclude ':app'\n",
		"build.gradle":    "allprojects { repositories { mavenCentral()\n maven { url 'https://nexus.example.com/repo' } } }\n",
		"app/build.gradle": "plugins { id 'org.example.tool' version '1.0' }\n" +
			"dependencies { implementation 'com.acme:billing:2.0' }\n",
	})
	app := findProject(t, loadTree(t, a, root), "app")

	// Declared order, as Gradle searches: Central first because the build
	// lists it first. The settings.xml mirror does not apply to Gradle.
	lib := findDep(t, app, "com.acme:billing", "implementation")
	if got, want := a.reposFor(lib, app, false), []string{"https://central.test/", "https://nexus.example.com/repo/"}; !slices.Equal(got, want) {
		t.Errorf("library repositories = %v, want %v", got, want)
	}
	plugin := findDep(t, app, "org.example.tool", "plugin")
	if got, want := a.reposFor(plugin, app, true), []string{"https://plugins.example.com/m2/", "https://portal.test/"}; !slices.Equal(got, want) {
		t.Errorf("plugin repositories = %v, want %v", got, want)
	}
}

func TestReposForMavenCentralMirror(t *testing.T) {
	settings := filepath.Join(t.TempDir(), "settings.xml")
	if err := os.WriteFile(settings, []byte(`<settings><mirrors><mirror><id>c</id><mirrorOf>central</mirrorOf><url>https://user:pw@mirror.example/central</url></mirror></mirrors></settings>`), 0o644); err != nil {
		t.Fatal(err)
	}
	a := New(Options{Central: "https://central.test/", MavenSettings: settings})
	root := writeTree(t, map[string]string{"pom.xml": acmePOM("https://repo.acme.example")})
	shop := findProject(t, loadTree(t, a, root), "shop")
	got := a.reposFor(findDep(t, shop, "com.acme:billing", "compile"), shop, false)
	if want := []string{"https://repo.acme.example/custom/", "https://mirror.example/central/"}; !slices.Equal(got, want) {
		t.Errorf("repositories = %v, want %v (the mirror replaces Central, without credentials)", got, want)
	}
}

// Gradle asks only the repositories a build declares: never Central or
// Google on its own, so a private artifact's name stays in the build's own
// repositories. Plugins come from the Plugin Portal only when
// pluginManagement declares no repository.
func TestAssessGradleAsksOnlyDeclaredRepositories(t *testing.T) {
	repos := acmeRepos(t)
	repos.versions["portal/org/example/tool/org.example.tool.gradle.plugin"] = []string{"1.0", "1.1"}
	repos.versions["custom/org/example/tool/org.example.tool.gradle.plugin"] = []string{"1.0", "1.2"}
	a, srv := newTestAdapter(t, repos)
	root := writeTree(t, map[string]string{
		"nexus/build.gradle": "plugins { id 'org.example.tool' version '1.0' }\n" +
			"repositories { maven { url '" + srv.URL + "/custom' } }\n" +
			"dependencies {\n implementation 'com.acme:billing:2.0'\n implementation 'com.example:shared:1.0'\n implementation 'androidx.core:core:1.12.0'\n}",
		"none/build.gradle":  "dependencies { implementation 'com.acme:ledger:1.0' }",
		"pm/settings.gradle": "pluginManagement { repositories { maven { url '" + srv.URL + "/custom' } } }\n",
		"pm/build.gradle":    "plugins { id 'org.example.tool' version '1.0' }\n",
	})
	projects := loadTree(t, a, root)
	out := ecosystem.AssessAll(context.Background(), a, projects)
	result := func(project, name string) ecosystem.Assessment {
		for i, p := range projects {
			if p.Name == project {
				return out[i][depIndex(t, p, name)]
			}
		}
		t.Fatalf("no project %s", project)
		return ecosystem.Assessment{}
	}

	if r := result("nexus", "com.acme:billing"); r.Latest != "2.1" || r.Err != "" {
		t.Errorf("billing = %+v", r)
	}
	// Public artifacts the build's repository lacks are reported missing,
	// not looked up elsewhere.
	for _, name := range []string{"com.example:shared", "androidx.core:core"} {
		if r := result("nexus", name); r.Latest != "" || !strings.Contains(r.Err, "not found in "+repoLabel(srv.URL)) || r.AdvisoryErr == "" || ecosystem.Deliberate(r.AdvisoryErr) {
			t.Errorf("%s = %+v", name, r)
		}
	}
	// Plugins without pluginManagement repositories come from the Portal.
	if r := result("nexus", "org.example.tool"); r.Latest != "1.1" {
		t.Errorf("plugin = %+v", r)
	}
	if r := result("pm", "org.example.tool"); r.Latest != "1.2" {
		t.Errorf("plugin with pluginManagement = %+v", r)
	}
	// A module with no repositories in view is not checked, not failed.
	if r := result("none", "com.acme:ledger"); r.Err != "" || r.Latest != "" || r.AdvisoryErr != ecosystem.NotChecked+"this build declares no repositories" {
		t.Errorf("ledger = %+v", r)
	}
	for _, key := range []string{"central/com/acme/billing", "central/com/example/shared", "google/androidx/core/core", "central/com/acme/ledger", "google/com/acme/ledger"} {
		if n := repos.hitCount(key); n != 0 {
			t.Errorf("%s requested %d times; the build does not use that repository", key, n)
		}
	}
	if n := repos.hitCount("portal/org/example/tool/org.example.tool.gradle.plugin"); n != 1 {
		t.Errorf("Portal asked %d times for the plugin, want once (only the build without pluginManagement)", n)
	}
	// Without a repository known, nothing is linked to a public page.
	none := findProject(t, projects, "none")
	if got := a.PackageURL(none.Dependencies[0]); got != "" {
		t.Errorf("PackageURL(ledger) = %q", got)
	}
}

// Maven asks the declared repositories, then Central from the super POM,
// and not Google unless the POM declares it.
func TestAssessMavenImplicitCentral(t *testing.T) {
	repos := acmeRepos(t)
	repos.versions["google/androidx/core/core"] = []string{"1.12.0", "1.13.0"}
	a, srv := newTestAdapter(t, repos)
	projects := loadTree(t, a, writeTree(t, map[string]string{"pom.xml": `<project><groupId>g</groupId><artifactId>x</artifactId><version>1</version>
  <dependencies>
    <dependency><groupId>com.example</groupId><artifactId>shared</artifactId><version>1.0</version></dependency>
    <dependency><groupId>androidx.core</groupId><artifactId>core</artifactId><version>1.12.0</version></dependency>
  </dependencies></project>`}))
	out := ecosystem.AssessAll(context.Background(), a, projects)[0]
	x := projects[0]
	if r := out[depIndex(t, x, "com.example:shared")]; r.Latest != "1.2" || r.Err != "" {
		t.Errorf("shared = %+v", r)
	}
	if r := out[depIndex(t, x, "androidx.core:core")]; !strings.Contains(r.Err, "not found in "+repoLabel(srv.URL)) {
		t.Errorf("androidx core = %+v", r)
	}
	if n := repos.hitCount("google/androidx/core/core"); n != 0 {
		t.Errorf("Google asked %d times; the POM does not declare it", n)
	}
}
