package maven

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// fileRepo serves fixed files by path and records every path asked for.
type fileRepo struct {
	mu    sync.Mutex
	files map[string]string
	asked []string
}

func (f *fileRepo) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	path := r.URL.Path
	if r.URL.RawQuery != "" {
		path += "?" + r.URL.RawQuery
	}
	f.asked = append(f.asked, path)
	body, ok := f.files[r.URL.Path]
	f.mu.Unlock()
	if !ok {
		http.NotFound(w, r)
		return
	}
	fmt.Fprint(w, body)
}

func (f *fileRepo) askedFor(fragment string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, p := range f.asked {
		if strings.Contains(p, fragment) {
			return true
		}
	}
	return false
}

func metadataXML(versions ...string) string {
	var b strings.Builder
	b.WriteString("<metadata><versioning><versions>")
	for _, v := range versions {
		b.WriteString("<version>" + v + "</version>")
	}
	b.WriteString("</versions></versioning></metadata>")
	return b.String()
}

func pomXML(g, a, v, body string) string {
	return fmt.Sprintf("<project><groupId>%s</groupId><artifactId>%s</artifactId><version>%s</version>%s</project>", g, a, v, body)
}

// managerFixture serves a central and a private repository, and loads a
// Maven project that uses both and a Gradle project that uses only the
// private one.
func managerFixture(t *testing.T) (*Adapter, *fileRepo, string, ecosystem.Project, ecosystem.Project) {
	t.Helper()
	repo := &fileRepo{files: map[string]string{
		"/central/com/example/lib/maven-metadata.xml": metadataXML("1.0", "1.10", "1.9", "2.0-RC1"),
		"/central/com/example/lib/1.10/lib-1.10.pom":  pomXML("com.example", "lib", "1.10", `<parent><groupId>com.example</groupId><artifactId>parent</artifactId><version>3</version></parent><name>Lib</name><url>https://lib.example.com</url>`),
		"/central/com/example/parent/3/parent-3.pom":  pomXML("com.example", "parent", "3", `<licenses><license><name>MIT</name></license><license><name>Apache-2.0</name></license></licenses><developers><developer><id>jd</id><name>Jane Doe</name></developer></developers><scm><url>https://github.com/example/${project.artifactId}</url></scm>`),
		"/central/com/example/old/maven-metadata.xml": metadataXML("1.0"),
		"/central/com/example/old/1.0/old-1.0.pom":    pomXML("com.example", "old", "1.0", `<description>Old</description><distributionManagement><relocation><artifactId>lib</artifactId><message>renamed</message></relocation></distributionManagement>`),
		"/private/com/corp/secret/maven-metadata.xml": metadataXML("4.0"),
		"/private/com/corp/secret/4.0/secret-4.0.pom": pomXML("com.corp", "secret", "4.0", "<description>Internal</description>"),
		"/central/com/example/withdeps/1.0/withdeps-1.0.pom": pomXML("com.example", "withdeps", "1.0", `
<parent><groupId>com.example</groupId><artifactId>parent</artifactId><version>3</version></parent>
<properties><lib.version>1.9</lib.version></properties>
<dependencyManagement><dependencies>
  <dependency><groupId>com.example</groupId><artifactId>managed</artifactId><version>${lib.version}</version><scope>runtime</scope></dependency>
  <dependency><groupId>com.example</groupId><artifactId>bom</artifactId><version>2</version><type>pom</type><scope>import</scope></dependency>
</dependencies></dependencyManagement>
<dependencies>
  <dependency><groupId>${project.groupId}</groupId><artifactId>lib</artifactId><version>${lib.version}</version></dependency>
  <dependency><groupId>com.example</groupId><artifactId>managed</artifactId></dependency>
  <dependency><groupId>com.example</groupId><artifactId>frombom</artifactId><optional>true</optional></dependency>
  <dependency><groupId>junit</groupId><artifactId>junit</artifactId><version>[4,5)</version><scope>test</scope></dependency>
</dependencies>`),
		"/central/com/example/bom/2/bom-2.pom": pomXML("com.example", "bom", "2", `<dependencyManagement><dependencies>
  <dependency><groupId>com.example</groupId><artifactId>frombom</artifactId><version>7.1</version></dependency>
</dependencies></dependencyManagement>`),
		"/search": `{"response":{"docs":[{"id":"com.example:lib","g":"com.example","a":"lib","latestVersion":"1.10"},{"id":"org.other:lib","g":"org.other","a":"lib","latestVersion":"0.1"}]}}`,
		"/portal/org/example/tool/org.example.tool.gradle.plugin/maven-metadata.xml": metadataXML("0.9", "1.1"),
	}}
	srv := httptest.NewServer(repo)
	t.Cleanup(srv.Close)
	settings := filepath.Join(t.TempDir(), "settings.xml")
	a := New(Options{
		HTTP: srv.Client(), Central: srv.URL + "/central/", PluginPortal: srv.URL + "/portal/", Search: srv.URL + "/search",
		MavenSettings: settings,
	})
	root := writeTree(t, map[string]string{
		"m/pom.xml": `<project><groupId>g</groupId><artifactId>m</artifactId><version>1</version>
  <repositories><repository><id>corp</id><url>` + srv.URL + `/private/</url></repository></repositories>
</project>`,
		"g/build.gradle": "repositories {\n    maven {\n        url '" + srv.URL + "/private/'\n        content { includeGroup 'com.corp' }\n    }\n}\n",
	})
	projects := loadTree(t, a, root)
	return a, repo, srv.URL, findProject(t, projects, "m"), findProject(t, projects, "g")
}

func TestSearch(t *testing.T) {
	a, repo, _, maven, gradle := managerFixture(t)
	ctx := context.Background()

	got, err := a.Search(ctx, maven, "lib", 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Name != "com.example:lib" || got[0].Latest != "1.10" {
		t.Errorf("free text = %+v", got)
	}
	if !repo.askedFor("/search?q=lib&rows=1&wt=json") {
		t.Errorf("asked %v", repo.asked)
	}

	// A coordinate is looked up exactly, in the project's repositories,
	// and never sent to the search service.
	got, err = a.Search(ctx, maven, "com.corp:secret", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Name != "com.corp:secret" || got[0].Latest != "4.0" || got[0].Description != "Internal" || !strings.HasSuffix(got[0].Source, "/private/") {
		t.Errorf("exact = %+v", got)
	}
	if repo.askedFor("q=com.corp") {
		t.Error("a coordinate reached the search service")
	}
	got, err = a.Search(ctx, maven, "com.corp:missing", 10)
	if err != nil || len(got) != 0 {
		t.Errorf("missing coordinate = %+v, %v", got, err)
	}

	// So is one written with its version, and no other query with a colon
	// reaches the search service either.
	got, err = a.Search(ctx, maven, "com.corp:secret:4.0", 10)
	if err != nil || len(got) != 1 || got[0].Name != "com.corp:secret" {
		t.Errorf("with a version = %+v, %v", got, err)
	}
	for _, query := range []string{"com.corp:secret extra", "com.corp:", ":secret", "com.corp:secret:4.0 x"} {
		if got, err := a.Search(ctx, maven, query, 10); err == nil || !strings.Contains(err.Error(), "group:artifact") {
			t.Errorf("%q = %+v, %v", query, got, err)
		}
	}
	if repo.askedFor("/search?q=com") || repo.askedFor("/search?q=%3A") {
		t.Errorf("a query with a colon reached the search service: %v", repo.asked)
	}

	// A Gradle build that does not use Central cannot search it.
	if _, err := a.Search(ctx, gradle, "secret", 10); err == nil || !strings.Contains(err.Error(), "group:artifact") {
		t.Errorf("Gradle without Central = %v", err)
	}
	if _, err := a.Search(ctx, maven, "  ", 10); err == nil {
		t.Error("an empty query was accepted")
	}
}

// A Maven project whose settings.xml mirrors Central with a private
// repository has no search service, also when it declares Google's
// repository, which is public and is not Central.
func TestSearchNeedsCentralItself(t *testing.T) {
	repo := &fileRepo{files: map[string]string{"/search": `{"response":{"docs":[]}}`}}
	srv := httptest.NewServer(repo)
	t.Cleanup(srv.Close)
	settings := filepath.Join(t.TempDir(), "settings.xml")
	if err := os.WriteFile(settings, []byte(`<settings><mirrors><mirror><id>nexus</id><mirrorOf>central</mirrorOf><url>`+srv.URL+`/nexus/</url></mirror></mirrors></settings>`), 0o644); err != nil {
		t.Fatal(err)
	}
	a := New(Options{
		HTTP: srv.Client(), Central: srv.URL + "/central/", Google: srv.URL + "/google/", PluginPortal: srv.URL + "/portal/", Search: srv.URL + "/search",
		MavenSettings: settings,
	})
	root := writeTree(t, map[string]string{"m/pom.xml": `<project><groupId>g</groupId><artifactId>m</artifactId><version>1</version>
  <repositories><repository><id>google</id><url>` + srv.URL + `/google/</url></repository></repositories>
</project>`})
	project := findProject(t, loadTree(t, a, root), "m")
	if got, err := a.Search(context.Background(), project, "internal lib", 10); err == nil || !strings.Contains(err.Error(), "does not use Maven Central") {
		t.Errorf("search = %+v, %v", got, err)
	}
	if repo.askedFor("/search") {
		t.Errorf("the search service was asked: %v", repo.asked)
	}
}

func TestPackage(t *testing.T) {
	a, repo, _, maven, gradle := managerFixture(t)
	ctx := context.Background()
	info, err := a.Package(ctx, maven, "com.example:lib")
	if err != nil {
		t.Fatal(err)
	}
	var versions []string
	for _, v := range info.Versions {
		versions = append(versions, fmt.Sprintf("%s/%v", v.Version, v.Prerelease))
	}
	if want := []string{"2.0-RC1/true", "1.10/false", "1.9/false", "1.0/false"}; !slices.Equal(versions, want) {
		t.Errorf("versions = %v", versions)
	}
	// The parent's SCM URL names ${project.artifactId}, which Maven
	// interpolates with the child's model.
	want := ecosystem.PackageInfo{
		Name: "com.example:lib", Description: "Lib", Authors: []string{"Jane Doe"}, License: "MIT, Apache-2.0",
		Repository: "https://github.com/example/lib", Homepage: "https://lib.example.com", Source: info.Source,
	}
	info.Versions = nil
	if fmt.Sprint(info) != fmt.Sprint(want) {
		t.Errorf("info = %+v\nwant  %+v", info, want)
	}
	// The project's own repository is asked first, as Maven does.
	if !repo.askedFor("/private/com/example/lib/maven-metadata.xml") {
		t.Error("the declared repository was not asked first")
	}
	if got := a.PackageURL(ecosystem.Dependency{Name: "com.example:lib", Source: info.Source}); !strings.Contains(got, "central.sonatype.com") {
		t.Errorf("PackageURL after Package = %q", got)
	}

	old, err := a.Package(ctx, maven, "com.example:old")
	if err != nil {
		t.Fatal(err)
	}
	if old.Deprecated != "relocated to com.example:lib: renamed" {
		t.Errorf("relocation = %q", old.Deprecated)
	}

	secret, err := a.Package(ctx, maven, "com.corp:secret")
	if err != nil {
		t.Fatal(err)
	}
	if got := a.PackageURL(ecosystem.Dependency{Name: "com.corp:secret", Source: secret.Source}); got != "" {
		t.Errorf("a private package got a public link %q", got)
	}

	// Gradle asks only what the build declares: the private repository's
	// content filter does not accept com.example.
	if _, err := a.Package(ctx, gradle, "com.example:lib"); err == nil || !strings.Contains(err.Error(), "accepts com.example") {
		t.Errorf("Gradle package outside its repositories = %v", err)
	}
	// A plugin id is looked up through its marker artifact.
	tool, err := a.Package(ctx, gradle, "org.example.tool")
	if err != nil {
		t.Fatal(err)
	}
	if latestOf(tool.Versions) != "1.1" {
		t.Errorf("plugin versions = %+v", tool.Versions)
	}
	if _, err := a.Package(ctx, maven, "nocolon"); err == nil {
		t.Error("a Maven name without a group was accepted")
	}
	_, err = a.Package(ctx, maven, "com.example:none")
	if !errors.Is(err, errNotFound) || !strings.Contains(err.Error(), "com.example:none not found in") {
		t.Errorf("missing = %v", err)
	}
}

func TestDependencies(t *testing.T) {
	a, _, _, maven, _ := managerFixture(t)
	got, err := a.Dependencies(context.Background(), maven, "com.example:withdeps", "1.0")
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, d := range got {
		lines = append(lines, strings.Join([]string{d.Name, d.Spec, d.Kind, d.Condition}, " "))
	}
	want := []string{
		"com.example:lib 1.9 compile ",
		"com.example:managed 1.9 runtime ",
		"com.example:frombom 7.1 compile optional",
		"junit:junit [4,5) test ",
	}
	if !slices.Equal(lines, want) {
		t.Errorf("Dependencies =\n%s\nwant\n%s", strings.Join(lines, "\n"), strings.Join(want, "\n"))
	}
	if _, err := a.Dependencies(context.Background(), maven, "com.example:withdeps", "9.9"); !errors.Is(err, errNotFound) {
		t.Errorf("missing version = %v", err)
	}
}

func TestRegistries(t *testing.T) {
	a, _, url, maven, gradle := managerFixture(t)
	got := a.Registries(maven)
	want := []ecosystem.Registry{
		{Name: "central", URL: url + "/central/", Scope: "all", Public: true},
		{Name: "corp", URL: url + "/private/", Scope: "libraries", ConfiguredIn: maven.Manifest},
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("Maven registries\n%+v\nwant\n%+v", got, want)
	}
	got = a.Registries(gradle)
	want = []ecosystem.Registry{
		{Name: "gradlePluginPortal", URL: url + "/portal/", Scope: "plugins", Public: true},
		{URL: url + "/private/", Scope: "libraries (includeGroup com.corp)", ConfiguredIn: gradle.Manifest},
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("Gradle registries\n%+v\nwant\n%+v", got, want)
	}
}

func TestRegistriesMavenMirror(t *testing.T) {
	settings := filepath.Join(t.TempDir(), "settings.xml")
	if err := os.WriteFile(settings, []byte(`<settings><mirrors><mirror><id>nexus</id><mirrorOf>*</mirrorOf><url>https://nexus.corp.example/maven/</url></mirror></mirrors></settings>`), 0o644); err != nil {
		t.Fatal(err)
	}
	a := New(Options{MavenSettings: settings, HTTP: noNetwork{t}})
	root := writeTree(t, map[string]string{"pom.xml": `<project><groupId>g</groupId><artifactId>m</artifactId><version>1</version></project>`})
	project := loadTree(t, a, root)[0]
	got := a.Registries(project)
	want := []ecosystem.Registry{{Name: "nexus", URL: "https://nexus.corp.example/maven/", Scope: "all", ConfiguredIn: settings}}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("registries\n%+v\nwant\n%+v", got, want)
	}
	// The search text may name a private package: Central does not hear it.
	if _, err := a.Search(context.Background(), project, "internal lib", 10); err == nil || !strings.Contains(err.Error(), "does not use Maven Central") {
		t.Errorf("search: %v", err)
	}
}

// noNetwork fails the test for any request.
type noNetwork struct{ t *testing.T }

func (n noNetwork) Do(r *http.Request) (*http.Response, error) {
	n.t.Errorf("request to %s", r.URL)
	return nil, errors.New("no network")
}
