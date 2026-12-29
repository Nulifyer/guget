package maven

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/fetch"
	"github.com/nulifyer/guget/internal/ecosystem/osv"
)

func writeFile(t *testing.T, path, content string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestReadSettingsServers(t *testing.T) {
	t.Setenv("GUGET_TEST_TOKEN", "tok-123")
	t.Setenv("GUGET_TEST_PASS", "s3cret")
	dir := t.TempDir()
	global := writeFile(t, filepath.Join(dir, "global.xml"), `<settings>
  <servers>
    <server><id>corp</id><username>global</username><password>g</password></server>
    <server><id>only-global</id><username>og</username><password>ogp</password></server>
  </servers>
  <mirrors>
    <mirror><id>gm</id><mirrorOf>central</mirrorOf><url>https://global-mirror.test/m2</url></mirror>
    <mirror><id>shared</id><mirrorOf>*</mirrorOf><url>https://global-shared.test/</url></mirror>
  </mirrors>
</settings>`)
	user := writeFile(t, filepath.Join(dir, "user.xml"), `<settings>
  <servers>
    <server><id>corp</id><username>deploy</username><password>${env.GUGET_TEST_PASS}</password></server>
    <server>
      <id>gitlab</id>
      <configuration><httpHeaders><property><name>Private-Token</name><value>${env.GUGET_TEST_TOKEN}</value></property></httpHeaders></configuration>
    </server>
    <server>
      <id>bearer</id>
      <configuration><httpHeaders><property><name>Authorization</name><value>Bearer abc</value></property></httpHeaders></configuration>
    </server>
    <server><id>enc</id><username>u</username><password>{COQLCE6DU6GtcS5P=}</password></server>
    <server><id>unset</id><username>u</username><password>${env.GUGET_TEST_NOT_SET}</password></server>
    <server><id>no-creds</id><filePermissions>664</filePermissions></server>
  </servers>
  <mirrors>
    <mirror><id>shared</id><mirrorOf>*</mirrorOf><url>https://user-shared.test/</url></mirror>
  </mirrors>
</settings>`)
	s := readSettings(user, global, filepath.Join(dir, "none.xml"))

	if got := s.servers["corp"].cred.auth; got != fetch.BasicAuth("deploy", "s3cret") {
		t.Errorf("corp: the user's server should win and ${env.} expand; auth = %q", got)
	}
	if got := s.servers["only-global"].cred.auth; got != fetch.BasicAuth("og", "ogp") {
		t.Errorf("only-global auth = %q", got)
	}
	if c := s.servers["gitlab"].cred; c.auth != "" || c.header.Get("Private-Token") != "tok-123" {
		t.Errorf("gitlab cred = %+v, want a Private-Token header", c)
	}
	if got := s.servers["bearer"].cred.auth; got != "Bearer abc" {
		t.Errorf("an Authorization header property is the Authorization value; got %q", got)
	}
	if srv := s.servers["enc"]; srv.cred != nil || !strings.Contains(srv.problem, "server enc") || !strings.Contains(srv.problem, "settings-security.xml") {
		t.Errorf("enc = %+v, want a problem naming the server and settings-security.xml", srv)
	}
	if srv := s.servers["unset"]; srv.cred != nil || !strings.Contains(srv.problem, "GUGET_TEST_NOT_SET") {
		t.Errorf("unset = %+v, want a problem naming the variable", srv)
	}
	if _, ok := s.servers["no-creds"]; ok {
		t.Errorf("a server with no credentials is not kept")
	}
	for _, srv := range s.servers {
		if strings.Contains(srv.problem, "s3cret") || strings.Contains(srv.problem, "COQLCE") {
			t.Errorf("problem reveals a secret: %s", srv.problem)
		}
	}
	// The user's mirrors come first and replace the global one of the same
	// id; the global one for another id stays.
	if len(s.mirrors) != 2 || s.mirrors[0].url != "https://user-shared.test/" || s.mirrors[0].from != user ||
		s.mirrors[1].id != "gm" || s.mirrors[1].from != global {
		t.Errorf("mirrors = %+v", s.mirrors)
	}
}

func TestMavenArgsSettings(t *testing.T) {
	dir := t.TempDir()
	user := writeFile(t, filepath.Join(dir, "u.xml"), `<settings/>`)
	global := writeFile(t, filepath.Join(dir, "g.xml"), `<settings/>`)
	t.Setenv("MAVEN_ARGS", "-B -s "+user+" --global-settings="+global)
	a := New(Options{})
	if got := a.mavenSettingsPath(); got != user {
		t.Errorf("settings = %q, want %q", got, user)
	}
	if got := a.mavenGlobalSettingsPath(); got != global {
		t.Errorf("global settings = %q, want %q", got, global)
	}
	t.Setenv("MAVEN_ARGS", "")
	t.Setenv("MAVEN_HOME", filepath.Join(dir, "maven"))
	if got := a.mavenGlobalSettingsPath(); got != filepath.Join(dir, "maven", "conf", "settings.xml") {
		t.Errorf("global settings = %q, want MAVEN_HOME's", got)
	}
}

// authRepo serves fileRepo behind a check of each request's headers, and
// records the credentials every request carried.
type authRepo struct {
	inner  http.Handler
	accept func(*http.Request) bool
	mu     sync.Mutex
	seen   []string // "path auth=… token=…"
}

func (h *authRepo) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	h.seen = append(h.seen, r.URL.Path+" auth="+r.Header.Get("Authorization")+" token="+r.Header.Get("Private-Token"))
	h.mu.Unlock()
	if h.accept != nil && !h.accept(r) {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	h.inner.ServeHTTP(w, r)
}

func (h *authRepo) credentialed() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []string
	for _, s := range h.seen {
		if !strings.HasSuffix(s, " auth= token=") {
			out = append(out, s)
		}
	}
	return out
}

// credFixture serves Central, a repository behind basic auth, one behind a
// Private-Token header, and an outside host the private ones redirect to,
// and loads a Maven project that uses them with settings (server ids corp
// and gitlab, and one named central, which must never be used).
func credFixture(t *testing.T, settings bool) (a *Adapter, project ecosystem.Project, central, corp, gitlab, outside *authRepo, corpURL string) {
	t.Helper()
	central = &authRepo{inner: &fileRepo{files: map[string]string{
		"/com/example/lib/maven-metadata.xml": metadataXML("1.0", "1.1"),
	}}}
	outside = &authRepo{inner: &fileRepo{files: map[string]string{
		"/moved/com/corp/moved/maven-metadata.xml": metadataXML("7.0"),
	}}}
	centralSrv := httptest.NewServer(central)
	outsideSrv := httptest.NewServer(outside)
	t.Cleanup(centralSrv.Close)
	t.Cleanup(outsideSrv.Close)
	redirecting := func(files map[string]string) http.Handler {
		inner := &fileRepo{files: files}
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.Contains(r.URL.Path, "/com/corp/moved/") {
				http.Redirect(w, r, outsideSrv.URL+"/moved/com/corp/moved/maven-metadata.xml", http.StatusFound)
				return
			}
			if strings.Contains(r.URL.Path, "/com/corp/same/") {
				http.Redirect(w, r, strings.Replace(r.URL.Path, "/same/", "/secret/", 1), http.StatusFound)
				return
			}
			inner.ServeHTTP(w, r)
		})
	}
	corp = &authRepo{
		inner: redirecting(map[string]string{
			"/repo/com/corp/secret/maven-metadata.xml": metadataXML("4.0", "4.1"),
			"/repo/com/corp/secret/4.1/secret-4.1.pom": pomXML("com.corp", "secret", "4.1", "<description>Internal</description>"),
		}),
		accept: func(r *http.Request) bool {
			u, p, ok := r.BasicAuth()
			return ok && u == "deploy" && p == "s3cret"
		},
	}
	gitlab = &authRepo{
		inner: redirecting(map[string]string{
			"/api/com/corp/tool/maven-metadata.xml": metadataXML("2.0"),
		}),
		accept: func(r *http.Request) bool { return r.Header.Get("Private-Token") == "tok-123" },
	}
	corpSrv := httptest.NewServer(corp)
	gitlabSrv := httptest.NewServer(gitlab)
	t.Cleanup(corpSrv.Close)
	t.Cleanup(gitlabSrv.Close)
	corpURL = corpSrv.URL + "/repo/"

	settingsPath := filepath.Join(t.TempDir(), "settings.xml")
	if settings {
		t.Setenv("GUGET_TEST_PASS", "s3cret")
		writeFile(t, settingsPath, `<settings><servers>
  <server><id>corp</id><username>deploy</username><password>${env.GUGET_TEST_PASS}</password></server>
  <server><id>gitlab</id><configuration><httpHeaders><property><name>Private-Token</name><value>tok-123</value></property></httpHeaders></configuration></server>
  <server><id>central</id><username>leak</username><password>leak</password></server>
</servers></settings>`)
	}
	a = New(Options{HTTP: centralSrv.Client(), Central: centralSrv.URL + "/", MavenSettings: settingsPath,
		OSV: quietOSVClient(t)})
	root := writeTree(t, map[string]string{"pom.xml": `<project><groupId>g</groupId><artifactId>app</artifactId><version>1</version>
  <repositories>
    <repository><id>corp</id><url>` + corpURL + `</url></repository>
    <repository><id>gitlab</id><url>` + gitlabSrv.URL + `/api/</url></repository>
  </repositories>
  <dependencies>
    <dependency><groupId>com.example</groupId><artifactId>lib</artifactId><version>1.0</version></dependency>
    <dependency><groupId>com.corp</groupId><artifactId>secret</artifactId><version>4.0</version></dependency>
    <dependency><groupId>com.corp</groupId><artifactId>tool</artifactId><version>1.0</version></dependency>
    <dependency><groupId>com.corp</groupId><artifactId>moved</artifactId><version>1.0</version></dependency>
    <dependency><groupId>com.corp</groupId><artifactId>same</artifactId><version>1.0</version></dependency>
  </dependencies>
</project>`})
	project = loadTree(t, a, root)[0]
	return
}

// quietOSVClient answers advisory queries with none.
func quietOSVClient(t *testing.T) *osv.Client {
	t.Helper()
	srv := fakeOSV(t, &fakeRepos{t: t, hits: map[string]int{}})
	t.Cleanup(srv.Close)
	return osv.New(osv.Options{HTTP: srv.Client(), API: srv.URL})
}

func TestCredentialsGoOnlyToTheirRepository(t *testing.T) {
	a, project, central, corp, gitlab, outside, corpURL := credFixture(t, true)
	out := ecosystem.AssessAll(context.Background(), a, []ecosystem.Project{project})[0]
	latest := map[string]string{}
	for j, dep := range project.Dependencies {
		if out[j].Err != "" {
			latest[dep.Name] = "error: " + out[j].Err
			continue
		}
		latest[dep.Name] = latestFor(out[j])
	}
	for name, want := range map[string]string{
		"com.example:lib": "1.1", "com.corp:secret": "4.1", "com.corp:tool": "2.0",
		"com.corp:moved": "7.0", "com.corp:same": "4.1",
	} {
		if latest[name] != want {
			t.Errorf("%s latest = %q, want %q", name, latest[name], want)
		}
	}
	info, err := a.Package(context.Background(), project, "com.corp:secret")
	if err != nil || info.Description != "Internal" {
		t.Errorf("Package = %+v, %v; want the POM read with credentials", info, err)
	}
	if got := central.credentialed(); len(got) > 0 {
		t.Errorf("Central received credentials (a server is named central): %v", got)
	}
	if got := outside.credentialed(); len(got) > 0 {
		t.Errorf("a redirect to another host carried credentials: %v", got)
	}
	if len(corp.credentialed()) == 0 || len(gitlab.credentialed()) == 0 {
		t.Errorf("the private repositories got no credentials")
	}
	for _, s := range gitlab.credentialed() {
		if strings.Contains(s, "auth=Basic") {
			t.Errorf("gitlab received corp's credentials: %s", s)
		}
	}

	authenticated := map[string]bool{}
	for _, r := range a.Registries(project) {
		authenticated[r.URL] = r.Authenticated
	}
	if !authenticated[corpURL] || authenticated[a.central] {
		t.Errorf("Registries authenticated = %v, want corp only", authenticated)
	}
}

func TestMissingCredentialsFailRedacted(t *testing.T) {
	a, project, _, corp, _, _, _ := credFixture(t, false)
	out := ecosystem.AssessAll(context.Background(), a, []ecosystem.Project{project})[0]
	j := depIndex(t, project, "com.corp:secret")
	if !strings.Contains(out[j].Err, "401") {
		t.Errorf("Err = %q, want the 401 reported", out[j].Err)
	}
	if len(corp.credentialed()) > 0 {
		t.Errorf("credentials were sent with no settings: %v", corp.credentialed())
	}
	if _, err := a.Package(context.Background(), project, "com.corp:secret"); err == nil || errors.Is(err, ecosystem.ErrPackageNotFound) {
		t.Errorf("Package succeeded or says not found without credentials")
	}
}

func TestUnusableServerWarns(t *testing.T) {
	settingsPath := writeFile(t, filepath.Join(t.TempDir(), "settings.xml"), `<settings><servers>
  <server><id>corp</id><username>u</username><password>{COQLCE6DU6GtcS5P=}</password></server>
</servers></settings>`)
	a := New(Options{MavenSettings: settingsPath})
	root := writeTree(t, map[string]string{
		"pom.xml": `<project><groupId>g</groupId><artifactId>app</artifactId><version>1</version><modules><module>m</module></modules>
  <repositories><repository><id>corp</id><url>https://corp.test/repo/</url></repository></repositories></project>`,
		"m/pom.xml": `<project><parent><groupId>g</groupId><artifactId>app</artifactId><version>1</version></parent><artifactId>m</artifactId></project>`,
	})
	projects, warnings := a.Load(root, walk(t, a, root))
	if len(warnings) != 1 || !strings.Contains(warnings[0], "server corp") || !strings.Contains(warnings[0], "settings-security.xml") ||
		!strings.Contains(warnings[0], "https://corp.test/repo/") {
		t.Fatalf("warnings = %q, want one naming server corp", warnings)
	}
	for _, r := range a.Registries(projects[0]) {
		if r.Authenticated {
			t.Errorf("%s is marked authenticated", r.URL)
		}
	}
}

func TestMirrorServerCredentials(t *testing.T) {
	settingsPath := writeFile(t, filepath.Join(t.TempDir(), "settings.xml"), `<settings>
  <servers><server><id>nexus</id><username>u</username><password>p</password></server></servers>
  <mirrors><mirror><id>nexus</id><mirrorOf>*</mirrorOf><url>https://nexus.test/all/</url></mirror></mirrors>
</settings>`)
	a := New(Options{MavenSettings: settingsPath})
	root := writeTree(t, map[string]string{"pom.xml": `<project><groupId>g</groupId><artifactId>app</artifactId><version>1</version>
  <repositories><repository><id>corp</id><url>https://corp.test/repo/</url></repository></repositories></project>`})
	project := loadTree(t, a, root)[0]
	creds := a.credsFor(project)
	if c := creds["https://nexus.test/all/"]; c == nil || c.auth != fetch.BasicAuth("u", "p") {
		t.Errorf("the mirror's server id gives its credentials; creds = %v", creds)
	}
	if len(creds) != 1 {
		t.Errorf("creds = %v, want only the mirror", creds)
	}
}

func TestOriginBound(t *testing.T) {
	var mu sync.Mutex
	var got []string
	record := func(name string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			got = append(got, name+" auth="+r.Header.Get("Authorization")+" token="+r.Header.Get("Private-Token"))
			mu.Unlock()
		}
	}
	other := httptest.NewServer(record("other"))
	defer other.Close()
	mux := http.NewServeMux()
	mux.HandleFunc("/away", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, other.URL+"/x", http.StatusFound) })
	mux.HandleFunc("/here", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/final", http.StatusFound) })
	mux.HandleFunc("/final", record("final"))
	home := httptest.NewServer(mux)
	defer home.Close()

	client := fetch.New(fetch.Options{HTTP: originBound(home.Client())})
	cred := &credential{auth: "Basic xyz", header: http.Header{"Private-Token": {"t"}}}
	for _, path := range []string{"/away", "/here"} {
		req := fetch.Request{URL: home.URL + path}
		ctx := cred.apply(context.Background(), &req)
		if _, err := client.Do(ctx, req); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{"other auth= token=", "final auth=Basic xyz token=t"}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("requests = %q, want %q", got, want)
	}
	if _, ok := originBound(nil).(*http.Client); !ok {
		t.Errorf("originBound(nil) is not an *http.Client")
	}
}

func TestCacheKeySeparatesHeaderCredentials(t *testing.T) {
	r1 := fetch.Request{URL: "https://x.test/a", Header: http.Header{"Private-Token": {"a"}}}
	r2 := fetch.Request{URL: "https://x.test/a", Header: http.Header{"Private-Token": {"b"}}}
	if cacheKey(r1) == cacheKey(r2) {
		t.Errorf("different tokens share a cache key")
	}
	if strings.Contains(cacheKey(r1), "Private-Token") || strings.Contains(credentialID(&credential{auth: "Basic xyz"}), "xyz") {
		t.Errorf("a key reveals a credential")
	}
}

func TestGradleCredentialForms(t *testing.T) {
	const repo = "https://corp.test/repo/"
	basic := fetch.BasicAuth("u", "p")
	for _, tt := range []struct {
		name, file, script string
		env, home, props   map[string]string
		auth, token, warn  string
	}{
		{name: "kotlin literals", file: "build.gradle.kts",
			script: `repositories { maven { url = uri("` + repo + `"); credentials { username = "u"; password = "p" } } }`, auth: basic},
		{name: "groovy literals", file: "build.gradle",
			script: "repositories {\n maven {\n  url '" + repo + "'\n  credentials {\n   username 'u'\n   password 'p'\n  }\n }\n}", auth: basic},
		{name: "System.getenv", file: "build.gradle.kts", env: map[string]string{"GUGET_U": "u", "GUGET_P": "p"},
			script: `repositories { maven("` + repo + `") { credentials { username = System.getenv("GUGET_U"); password = System.getenv("GUGET_P") } } }`, auth: basic},
		{name: "providers.environmentVariable", file: "build.gradle.kts", env: map[string]string{"GUGET_U": "u", "GUGET_P": "p"},
			script: `repositories { maven("` + repo + `") { credentials { username = providers.environmentVariable("GUGET_U").get(); password = providers.environmentVariable("GUGET_P").orNull } } }`, auth: basic},
		{name: "providers.gradleProperty from the user home", file: "build.gradle.kts", home: map[string]string{"repoUser": "u", "repoPass": "p"},
			script: `repositories { maven("` + repo + `") { credentials { username = providers.gradleProperty("repoUser").get(); password = providers.gradleProperty("repoPass").get() } } }`, auth: basic},
		{name: "findProperty with elvis", file: "build.gradle.kts", props: map[string]string{"repoUser": "u"}, env: map[string]string{"GUGET_P": "p"},
			script: `repositories { maven("` + repo + `") { credentials { username = project.findProperty("repoUser") as String?; password = (findProperty("repoPass") as String?) ?: System.getenv("GUGET_P") } } }`, auth: basic},
		{name: "kotlin delegated property", file: "build.gradle.kts", props: map[string]string{"repoUser": "u", "repoPass": "p"},
			script: "val repoUser: String by project\nval repoPass: String by project\nrepositories { maven(\"" + repo + "\") { credentials { username = repoUser; password = repoPass } } }", auth: basic},
		{name: "groovy bare property and property()", file: "build.gradle", env: map[string]string{"ORG_GRADLE_PROJECT_repoUser": "u"}, props: map[string]string{"repoPass": "p"},
			script: "repositories {\n maven {\n  url = '" + repo + "'\n  credentials {\n   username = repoUser\n   password = property('repoPass')\n  }\n }\n}", auth: basic},
		{name: "PasswordCredentials by name", file: "build.gradle.kts", home: map[string]string{"corpUsername": "u", "corpPassword": "p"},
			script: `repositories { maven { name = "corp"; url = uri("` + repo + `"); credentials(PasswordCredentials::class) } }`, auth: basic},
		{name: "groovy PasswordCredentials from ORG_GRADLE_PROJECT_", file: "build.gradle",
			env:    map[string]string{"ORG_GRADLE_PROJECT_corpUsername": "u", "ORG_GRADLE_PROJECT_corpPassword": "p"},
			script: "repositories {\n maven {\n  name 'corp'\n  url '" + repo + "'\n  credentials(PasswordCredentials)\n }\n}", auth: basic},
		{name: "HttpHeaderCredentials", file: "build.gradle.kts", home: map[string]string{"gitLabToken": "tok"},
			script: `repositories { maven("` + repo + `") { credentials(HttpHeaderCredentials::class) { name = "Private-Token"; value = providers.gradleProperty("gitLabToken").get() }; authentication { create<HttpHeaderAuthentication>("header") } } }`, token: "tok"},
		{name: "unset variable warns", file: "build.gradle.kts",
			script: `repositories { maven("` + repo + `") { credentials { username = System.getenv("GUGET_NOT_SET_U"); password = "p" } } }`,
			warn:   "reads its username from environment variable GUGET_NOT_SET_U, which is not set"},
		{name: "unevaluable expression warns", file: "build.gradle.kts",
			script: `repositories { maven("` + repo + `") { credentials { username = readSecret("u"); password = "p" } } }`,
			warn:   "sets its username with an expression guget cannot evaluate"},
		{name: "PasswordCredentials missing properties warns", file: "build.gradle.kts",
			script: `repositories { maven { name = "corp"; url = uri("` + repo + `"); credentials(PasswordCredentials::class) } }`,
			warn:   "reads Gradle properties corpUsername and corpPassword, which are not both set"},
		{name: "AWS credentials are not supported", file: "build.gradle.kts",
			script: `repositories { maven("` + repo + `") { credentials(AwsCredentials::class) { accessKey = "a" } } }`,
			warn:   "uses AwsCredentials, which guget does not support"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			for k, v := range tt.env {
				t.Setenv(k, v)
			}
			home := t.TempDir()
			writeFile(t, filepath.Join(home, "gradle.properties"), propsText(tt.home))
			root := writeTree(t, map[string]string{tt.file: tt.script, "gradle.properties": propsText(tt.props)})
			a := New(Options{GradleUserHome: home})
			projects, warnings := a.Load(root, walk(t, a, root))
			if tt.warn != "" {
				if len(warnings) != 1 || !strings.Contains(warnings[0], tt.warn) || !strings.Contains(warnings[0], repo) {
					t.Fatalf("warnings = %q, want one saying %q", warnings, tt.warn)
				}
				if c := a.credsFor(projects[0])[repo]; c != nil {
					t.Errorf("a credential was kept: %+v", c)
				}
				return
			}
			if len(warnings) > 0 {
				t.Fatalf("warnings: %q", warnings)
			}
			c := a.credsFor(projects[0])[repo]
			if c == nil {
				t.Fatalf("no credential for %s", repo)
			}
			if c.auth != tt.auth || c.header.Get("Private-Token") != tt.token {
				t.Errorf("credential = %+v, want auth %q token %q", c, tt.auth, tt.token)
			}
			for _, r := range a.Registries(projects[0]) {
				if r.Authenticated != (r.URL == repo) {
					t.Errorf("Registries: %s authenticated = %v", r.URL, r.Authenticated)
				}
			}
		})
	}
}

func propsText(props map[string]string) string {
	var b strings.Builder
	for k, v := range props {
		b.WriteString(k + "=" + v + "\n")
	}
	return b.String()
}

// TestGradlePropertyPrecedence follows Gradle 9: an ORG_GRADLE_PROJECT_
// variable wins over the user home's gradle.properties, which wins over the
// project's; providers.gradleProperty and credentials(PasswordCredentials)
// read the build's gradle.properties, not a subproject's, while findProperty
// reads both.
func TestGradlePropertyPrecedence(t *testing.T) {
	const repo = "https://corp.test/repo/"
	t.Setenv("ORG_GRADLE_PROJECT_a", "env")
	home := t.TempDir()
	writeFile(t, filepath.Join(home, "gradle.properties"), "a=home\nc=home\n")
	root := writeTree(t, map[string]string{
		"settings.gradle.kts":   `include("sub")`,
		"gradle.properties":     "a=root\nb=root\nc=root\n",
		"sub/gradle.properties": "a=sub\nb=sub\nc=sub\n",
		"sub/build.gradle.kts": `repositories {
  maven("` + repo + `a/") { credentials { username = findProperty("a") as String; password = providers.gradleProperty("a").get() } }
  maven("` + repo + `b/") { credentials { username = findProperty("b") as String; password = providers.gradleProperty("b").get() } }
  maven("` + repo + `c/") { credentials { username = findProperty("c") as String; password = providers.gradleProperty("c").get() } }
}`,
	})
	a := New(Options{GradleUserHome: home})
	sub := findProject(t, loadTree(t, a, root), "sub")
	for path, want := range map[string]string{"a/": fetch.BasicAuth("env", "env"), "b/": fetch.BasicAuth("sub", "root"), "c/": fetch.BasicAuth("home", "home")} {
		if c := a.credsFor(sub)[repo+path]; c == nil || c.auth != want {
			t.Errorf("%s: credential = %+v, want %q", path, c, want)
		}
	}
}

func TestGradleCredentialsNeverForPublicRepositories(t *testing.T) {
	a := New(Options{GradleUserHome: t.TempDir()})
	root := writeTree(t, map[string]string{"build.gradle.kts": `repositories {
  mavenCentral { credentials { username = "u"; password = "p" } }
  maven("https://repo1.maven.org/maven2/") { credentials { username = "u"; password = "p" } }
}`})
	project := loadTree(t, a, root)[0]
	if creds := a.credsFor(project); len(creds) > 0 {
		t.Errorf("creds = %v, want none for Central", creds)
	}
}
