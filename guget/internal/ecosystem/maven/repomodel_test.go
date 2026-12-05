package maven

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/fetch"
)

// corpRepos serves a private artifact from the corp repository and public
// ones from Central, and records who asked for what.
func corpRepos(t *testing.T) *fakeRepos {
	return &fakeRepos{t: t, hits: map[string]int{}, statuses: map[string][]int{}, versions: map[string][]string{
		"corp/com/corp/billing":        {"1.0", "1.1"},
		"corp/com/corp/tool":           {"1.0", "1.2"},
		"central/org/slf4j/slf4j-api":  {"2.0.0", "2.0.9"},
		"central/com/corp/billing":     {"1.0", "666.0"}, // a squatter on Central
		"mirror/com/corp/billing":      {"1.0", "1.1"},
		"extra/com/corp/billing":       {"1.0", "1.1"},
		"settings/com/corp/billing":    {"1.0", "1.1"},
		"corp/org/slf4j/slf4j-api":     {"2.0.0", "2.0.9"},
		"pluginsrepo/com/corp/plugins": {"1.0", "1.3"},
	}}
}

// assertPrivate checks that no public service heard of name: Central was
// not asked for it, and OSV was not sent it.
func assertPrivate(t *testing.T, repos *fakeRepos, name string) {
	t.Helper()
	group, artifact, _ := strings.Cut(name, ":")
	key := "central/" + strings.ReplaceAll(group, ".", "/") + "/" + artifact
	if n := repos.hitCount(key); n != 0 {
		t.Errorf("%s requested from Central %d times", name, n)
	}
	repos.mu.Lock()
	defer repos.mu.Unlock()
	if slices.Contains(repos.osvNames, name) {
		t.Errorf("%s sent to OSV: %v", name, repos.osvNames)
	}
}

const corpPOM = `<project><modelVersion>4.0.0</modelVersion><groupId>x</groupId><artifactId>app</artifactId><version>1</version>
  <dependencies><dependency><groupId>com.corp</groupId><artifactId>billing</artifactId><version>1.0</version></dependency></dependencies>
  <build><plugins><plugin><groupId>com.corp</groupId><artifactId>plugins</artifactId><version>1.0</version></plugin></plugins></build>
</project>`

// A repository with id central in an active settings.xml profile replaces
// Maven Central, so a private artifact is never asked of Central.
func TestSettingsProfileReplacesCentral(t *testing.T) {
	repos := corpRepos(t)
	a, srv := newTestAdapterWith(t, repos, func(u string) string {
		return `<settings>
  <profiles>
    <profile><id>artifactory</id>
      <repositories><repository><id>central</id><url>` + u + `/corp</url></repository></repositories>
      <pluginRepositories><pluginRepository><id>central</id><url>` + u + `/pluginsrepo</url></pluginRepository></pluginRepositories>
    </profile>
    <profile><id>off</id><repositories><repository><id>off</id><url>` + u + `/off</url></repository></repositories></profile>
  </profiles>
  <activeProfiles><activeProfile>artifactory</activeProfile></activeProfiles>
</settings>`
	})
	projects := loadTree(t, a, writeTree(t, map[string]string{"pom.xml": corpPOM}))
	p := projects[0]
	billing := findDep(t, p, "com.corp:billing", "compile")
	if got, want := a.reposFor(billing, p, false), []string{srv.URL + "/corp/"}; !slices.Equal(got, want) {
		t.Errorf("library repositories = %v, want %v", got, want)
	}
	plugin := findDep(t, p, "com.corp:plugins", "plugin")
	if got, want := a.reposFor(plugin, p, false), []string{srv.URL + "/pluginsrepo/"}; !slices.Equal(got, want) {
		t.Errorf("plugin repositories = %v, want %v", got, want)
	}
	out := ecosystem.AssessAll(context.Background(), a, projects)[0]
	if r := out[depIndex(t, p, "com.corp:billing")]; latestFor(r) != "1.1" || r.Err != "" {
		t.Errorf("billing = %+v", r)
	}
	assertPrivate(t, repos, "com.corp:billing")
	if n := repos.hitCount("off/com/corp/billing"); n != 0 {
		t.Errorf("an inactive profile's repository was asked %d times", n)
	}
	regs := a.Registries(p)
	if len(regs) == 0 || regs[0].Public || regs[0].URL != srv.URL+"/corp/" || !strings.HasSuffix(regs[0].ConfiguredIn, "settings.xml") {
		t.Errorf("Registries = %+v, want the profile's repository, configured in settings.xml", regs)
	}

	// -P!artifactory in MAVEN_ARGS deactivates it: Central is back.
	t.Setenv("MAVEN_ARGS", "-P!artifactory")
	a2, _ := newTestAdapterWith(t, repos, func(u string) string {
		data, _ := os.ReadFile(a.mavenSettingsPath())
		return strings.ReplaceAll(string(data), srv.URL, u)
	})
	p2 := loadTree(t, a2, writeTree(t, map[string]string{"pom.xml": corpPOM}))[0]
	if got := a2.reposFor(findDep(t, p2, "com.corp:billing", "compile"), p2, false); len(got) != 1 || !strings.HasSuffix(got[0], "/central/") {
		t.Errorf("with the profile deactivated, repositories = %v, want Central", got)
	}
}

// Profiles active by default join, a mirror still replaces the
// repositories it mirrors, and each injected profile goes in front.
func TestSettingsProfileOrderAndMirror(t *testing.T) {
	repos := corpRepos(t)
	a, srv := newTestAdapterWith(t, repos, func(u string) string {
		return `<settings>
  <mirrors><mirror><id>m</id><mirrorOf>corp</mirrorOf><url>` + u + `/mirror</url></mirror></mirrors>
  <profiles>
    <profile><id>corp</id><repositories><repository><id>corp</id><url>` + u + `/corp</url></repository></repositories></profile>
    <profile><id>extra</id><activation><activeByDefault>true</activeByDefault></activation>
      <repositories><repository><id>extra</id><url>` + u + `/extra</url></repository></repositories></profile>
  </profiles>
  <activeProfiles><activeProfile>corp</activeProfile></activeProfiles>
</settings>`
	})
	pom := `<project><groupId>x</groupId><artifactId>app</artifactId><version>1</version>
  <repositories><repository><id>own</id><url>` + srv.URL + `/own</url></repository></repositories>
  <dependencies><dependency><groupId>com.corp</groupId><artifactId>billing</artifactId><version>1.0</version></dependency></dependencies>
</project>`
	p := loadTree(t, a, writeTree(t, map[string]string{"pom.xml": pom}))[0]
	got := a.reposFor(findDep(t, p, "com.corp:billing", "compile"), p, false)
	want := []string{srv.URL + "/extra/", srv.URL + "/mirror/", srv.URL + "/own/", srv.URL + "/central/"}
	if !slices.Equal(got, want) {
		t.Errorf("repositories = %v, want %v", got, want)
	}
}

// A POM profile active by default adds its repositories before the POM's
// own, unless another of the POM's profiles is activated by id.
func TestPOMProfileRepositories(t *testing.T) {
	pom := func(extra string) string {
		return `<project><groupId>x</groupId><artifactId>app</artifactId><version>1</version>
  <repositories><repository><id>own</id><url>https://own.example/m2</url></repository></repositories>
  <dependencies><dependency><groupId>com.corp</groupId><artifactId>billing</artifactId><version>1.0</version></dependency></dependencies>
  <profiles>
    <profile><id>default</id><activation><activeByDefault>true</activeByDefault></activation>
      <repositories><repository><id>central</id><url>https://nexus.example/central</url></repository></repositories></profile>
    <profile><id>ci</id><repositories><repository><id>ci</id><url>https://ci.example/m2</url></repository></repositories></profile>
  </profiles>` + extra + `
</project>`
	}
	for _, tt := range []struct {
		name, settings string
		want           []string
	}{
		{"by default", "", []string{"https://nexus.example/central/", "https://own.example/m2/"}},
		{"another activated", `<settings><activeProfiles><activeProfile>ci</activeProfile></activeProfiles></settings>`,
			[]string{"https://ci.example/m2/", "https://own.example/m2/", "https://central.test/"}},
	} {
		settings := filepath.Join(t.TempDir(), "settings.xml")
		if tt.settings != "" {
			writeFile(t, settings, tt.settings)
		}
		a := New(Options{Central: "https://central.test/", MavenSettings: settings})
		p := loadTree(t, a, writeTree(t, map[string]string{"pom.xml": pom("")}))[0]
		if got := a.reposFor(findDep(t, p, "com.corp:billing", "compile"), p, false); !slices.Equal(got, tt.want) {
			t.Errorf("%s: repositories = %v, want %v", tt.name, got, tt.want)
		}
	}
}

// exclusiveContent sends its groups only to its repository, even when
// Central is declared first.
func TestGradleExclusiveContent(t *testing.T) {
	for name, files := range map[string]func(u string) map[string]string{
		"kotlin project": func(u string) map[string]string {
			return map[string]string{"build.gradle.kts": `repositories {
    mavenCentral()
    exclusiveContent {
        forRepository { maven { url = uri("` + u + `/corp") } }
        filter { includeGroup("com.corp") }
    }
}
dependencies {
    implementation("com.corp:billing:1.0")
    implementation("org.slf4j:slf4j-api:2.0.0")
}
`}
		},
		"groovy settings": func(u string) map[string]string {
			return map[string]string{
				"settings.gradle": `dependencyResolutionManagement {
    repositories {
        mavenCentral()
        exclusiveContent {
            forRepository {
                maven { url '` + u + `/corp' }
            }
            filter {
                includeGroupByRegex 'com\\.corp.*'
            }
        }
    }
}
include ':app'
`,
				"app/build.gradle": "dependencies {\n implementation 'com.corp:billing:1.0'\n implementation 'org.slf4j:slf4j-api:2.0.0'\n}\n",
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			repos := corpRepos(t)
			a, srv := newTestAdapter(t, repos)
			projects := loadTree(t, a, writeTree(t, files(srv.URL)))
			var p ecosystem.Project
			for _, q := range projects {
				if len(q.Dependencies) > 0 {
					p = q
				}
			}
			if got, want := a.reposFor(findDep(t, p, "com.corp:billing", "implementation"), p, false), []string{srv.URL + "/corp/"}; !slices.Equal(got, want) {
				t.Errorf("billing repositories = %v, want %v", got, want)
			}
			if got, want := a.reposFor(findDep(t, p, "org.slf4j:slf4j-api", "implementation"), p, false), []string{srv.URL + "/central/"}; !slices.Equal(got, want) {
				t.Errorf("slf4j repositories = %v, want %v", got, want)
			}
			var i int
			for k, q := range projects {
				if q.Manifest == p.Manifest {
					i = k
				}
			}
			out := ecosystem.AssessAll(context.Background(), a, projects)[i]
			if r := out[depIndex(t, p, "com.corp:billing")]; latestFor(r) != "1.1" {
				t.Errorf("billing = %+v, want 1.1 from the corp repository", r)
			}
			assertPrivate(t, repos, "com.corp:billing")
			if n := repos.hitCount("corp/org/slf4j/slf4j-api"); n != 0 {
				t.Errorf("slf4j asked of the exclusive repository %d times", n)
			}
		})
	}
}

// repositoriesMode decides between the project's repositories and the
// settings'; a project's repositories replace the settings' by default.
func TestGradleRepositoriesMode(t *testing.T) {
	settings := func(mode string) string {
		set := ""
		if mode != "" {
			set = "    repositoriesMode.set(RepositoriesMode." + mode + ")\n"
		}
		return "dependencyResolutionManagement {\n" + set + "    repositories { maven { url = uri(\"%s/settings\") } }\n}\ninclude(\":app\")\n"
	}
	for _, tt := range []struct {
		name, mode, root, app string
		want                  string // settings or central
		warn                  bool
	}{
		{"prefer settings", "PREFER_SETTINGS", "", "repositories { mavenCentral() }\n", "settings", false},
		{"fail on project repos", "FAIL_ON_PROJECT_REPOS", "", "repositories { mavenCentral() }\n", "settings", true},
		{"prefer project", "", "", "repositories { mavenCentral() }\n", "central", false},
		{"no project repos", "", "", "", "settings", false},
		// The root script's own repositories are the root project's, not
		// the app's.
		{"root top-level repos", "", "repositories { mavenCentral() }\n", "", "settings", false},
		{"root allprojects repos", "", "allprojects { repositories { mavenCentral() } }\n", "", "central", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			repos := corpRepos(t)
			a, srv := newTestAdapter(t, repos)
			files := map[string]string{
				"settings.gradle.kts":  fmt.Sprintf(settings(tt.mode), srv.URL),
				"app/build.gradle.kts": tt.app + "dependencies { implementation(\"com.corp:billing:1.0\") }\n",
			}
			if tt.root != "" {
				files["build.gradle.kts"] = tt.root
			}
			root := writeTree(t, files)
			projects, warnings := a.Load(root, walk(t, a, root))
			if tt.warn != (len(warnings) == 1 && strings.Contains(warnings[0], "FAIL_ON_PROJECT_REPOS")) {
				t.Errorf("warnings = %v", warnings)
			}
			app := findProject(t, projects, "app")
			got := a.reposFor(findDep(t, app, "com.corp:billing", "implementation"), app, false)
			if want := []string{srv.URL + "/" + tt.want + "/"}; !slices.Equal(got, want) {
				t.Errorf("repositories = %v, want %v", got, want)
			}
			ecosystem.AssessAll(context.Background(), a, projects)
			if tt.want == "settings" {
				assertPrivate(t, repos, "com.corp:billing")
			}
		})
	}
}

// A classpath dependency comes from the buildscript block's repositories
// alone.
func TestGradleBuildscriptRepositories(t *testing.T) {
	repos := corpRepos(t)
	a, srv := newTestAdapter(t, repos)
	p := loadTree(t, a, writeTree(t, map[string]string{"build.gradle": `buildscript {
    repositories { maven { url '` + srv.URL + `/corp' } }
    dependencies { classpath 'com.corp:tool:1.0' }
}
repositories { mavenCentral() }
dependencies { implementation 'org.slf4j:slf4j-api:2.0.0' }
`}))[0]
	if got, want := a.reposFor(findDep(t, p, "com.corp:tool", "classpath"), p, false), []string{srv.URL + "/corp/"}; !slices.Equal(got, want) {
		t.Errorf("classpath repositories = %v, want %v", got, want)
	}
	ecosystem.AssessAll(context.Background(), a, []ecosystem.Project{p})
	assertPrivate(t, repos, "com.corp:tool")
}

func TestGradleInitScriptsWarn(t *testing.T) {
	home := t.TempDir()
	writeFile(t, filepath.Join(home, "init.d", "repos.gradle"), "allprojects { repositories { maven { url 'https://x.example' } } }")
	writeFile(t, filepath.Join(home, "init.d", "notes.txt"), "")
	a := New(Options{GradleUserHome: home})
	root := writeTree(t, map[string]string{"build.gradle": "repositories { mavenCentral() }\n"})
	projects, warnings := a.Load(root, walk(t, a, root))
	script := filepath.Join(home, "init.d", "repos.gradle")
	if len(warnings) != 1 || !strings.Contains(warnings[0], script) || !strings.Contains(warnings[0], "repositories") {
		t.Errorf("warnings = %v, want one naming %s", warnings, script)
	}
	if !slices.Contains(projects[0].Inputs, script) {
		t.Errorf("Inputs %v lack the init script", projects[0].Inputs)
	}
	// No warning without a Gradle build.
	if _, warnings := a.Load(t.TempDir(), nil); len(warnings) != 0 {
		t.Errorf("warnings without a Gradle build = %v", warnings)
	}
}

// fakeProxy is an HTTP proxy that answers every maven-metadata.xml request
// itself, recording the absolute URLs and Proxy-Authorization it saw.
type fakeProxy struct {
	mu    sync.Mutex
	seen  []string
	auths []string
}

func (f *fakeProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.seen = append(f.seen, r.URL.String())
	f.auths = append(f.auths, r.Header.Get("Proxy-Authorization"))
	f.mu.Unlock()
	fmt.Fprint(w, `<metadata><versioning><versions><version>1.0</version><version>1.5</version></versions></versioning></metadata>`)
}

func (f *fakeProxy) urls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.seen)
}

func TestMavenSettingsProxy(t *testing.T) {
	proxy := &fakeProxy{}
	proxySrv := httptest.NewServer(proxy)
	t.Cleanup(proxySrv.Close)
	direct := &fakeProxy{}
	directSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.Path, "/org/example/") {
			http.NotFound(w, r)
			return
		}
		direct.ServeHTTP(w, r)
	}))
	t.Cleanup(directSrv.Close)
	pu, _ := url.Parse(proxySrv.URL)
	settings := writeFile(t, filepath.Join(t.TempDir(), "settings.xml"), `<settings><proxies>
  <proxy><id>off</id><active>false</active><protocol>http</protocol><host>127.0.0.9</host><port>1</port></proxy>
  <proxy><id>corp</id><protocol>http</protocol><host>`+pu.Hostname()+`</host><port>`+pu.Port()+`</port>
    <username>pu</username><password>pp</password><nonProxyHosts>127.0.0.1|*.direct.invalid</nonProxyHosts></proxy>
</proxies></settings>`)
	a := New(Options{HTTP: &http.Client{}, Central: "http://central.invalid/maven2/", MavenSettings: settings, OSV: quietOSVClient(t)})
	root := writeTree(t, map[string]string{"pom.xml": `<project><groupId>x</groupId><artifactId>app</artifactId><version>1</version>
  <repositories><repository><id>local</id><url>` + directSrv.URL + `/repo</url></repository></repositories>
  <dependencies>
    <dependency><groupId>org.example</groupId><artifactId>lib</artifactId><version>1.0</version></dependency>
  </dependencies></project>`})
	projects := loadTree(t, a, root)
	r := ecosystem.AssessAll(context.Background(), a, projects)[0][0]
	// The local repository is a non-proxy host and answers directly.
	if latestFor(r) != "1.5" || len(direct.urls()) == 0 {
		t.Fatalf("assessment = %+v, direct requests %v", r, direct.urls())
	}
	if len(proxy.urls()) != 0 {
		t.Errorf("a non-proxy host went through the proxy: %v", proxy.urls())
	}
	if _, err := a.Package(context.Background(), projects[0], "org.other:lib"); err != nil {
		t.Fatal(err)
	}
	seen := proxy.urls()
	if len(seen) == 0 || !strings.HasPrefix(seen[0], "http://central.invalid/maven2/org/other/lib/") {
		t.Fatalf("proxy saw %v, want Central's URL", seen)
	}
	if got, want := proxy.auths[0], "Basic "+base64.StdEncoding.EncodeToString([]byte("pu:pp")); got != want {
		t.Errorf("Proxy-Authorization = %q, want %q", got, want)
	}
}

func TestGradleSystemPropProxy(t *testing.T) {
	proxy := &fakeProxy{}
	proxySrv := httptest.NewServer(proxy)
	t.Cleanup(proxySrv.Close)
	pu, _ := url.Parse(proxySrv.URL)
	home := t.TempDir()
	writeFile(t, filepath.Join(home, "gradle.properties"), "systemProp.http.proxyPort="+pu.Port()+"\n")
	a := New(Options{HTTP: &http.Client{}, GradleUserHome: home, OSV: quietOSVClient(t)})
	root := writeTree(t, map[string]string{
		// The user home's proxyPort wins over the build's.
		"gradle.properties": "systemProp.http.proxyHost=" + pu.Hostname() + "\nsystemProp.http.proxyPort=1\nsystemProp.http.proxyUser=gu\nsystemProp.http.proxyPassword=gp\n",
		"build.gradle":      "repositories { maven { url 'http://repo.invalid/m2' } }\ndependencies { implementation 'org.example:lib:1.0' }\n",
	})
	projects := loadTree(t, a, root)
	if r := ecosystem.AssessAll(context.Background(), a, projects)[0][0]; latestFor(r) != "1.5" {
		t.Fatalf("assessment = %+v", r)
	}
	seen := proxy.urls()
	if len(seen) == 0 {
		t.Fatal("nothing went through the proxy")
	}
	for _, u := range seen {
		if !strings.HasPrefix(u, "http://repo.invalid/m2/org/example/lib/") {
			t.Errorf("proxy saw %s", u)
		}
	}
	if got, want := proxy.auths[0], "Basic "+base64.StdEncoding.EncodeToString([]byte("gu:gp")); got != want {
		t.Errorf("Proxy-Authorization = %q, want %q", got, want)
	}
}

func TestProxySelection(t *testing.T) {
	httpProxy, _ := url.Parse("http://p-http:8080")
	httpsProxy, _ := url.Parse("http://p-https:8443")
	maven := &proxyConfig{defs: []proxyDef{{protocol: "http", url: httpProxy, nonProxy: []string{"*.corp.example", "localhost"}}}, httpForHTTPS: true}
	java := &proxyConfig{defs: []proxyDef{{protocol: "http", url: httpProxy}}}
	both := &proxyConfig{defs: []proxyDef{{protocol: "https", url: httpsProxy}, {protocol: "http", url: httpProxy}}}
	for _, tt := range []struct {
		c    *proxyConfig
		u    string
		want *url.URL
	}{
		{maven, "https://repo1.maven.org/maven2/", httpProxy}, // Maven's http proxy serves https too
		{maven, "https://nexus.corp.example/m2/", nil},
		{maven, "http://LOCALHOST:8081/", nil},
		{java, "https://repo1.maven.org/maven2/", nil}, // Java keeps them apart
		{java, "http://repo.example/", httpProxy},
		{both, "https://repo1.maven.org/maven2/", httpsProxy},
		{nil, "https://repo1.maven.org/maven2/", nil},
	} {
		u, _ := url.Parse(tt.u)
		if got := tt.c.proxyFor(u); got != tt.want {
			t.Errorf("proxyFor(%s) = %v, want %v", tt.u, got, tt.want)
		}
	}
	if got, want := splitNonProxyHosts("a.example| *.b.example ,c"), []string{"a.example", "*.b.example", "c"}; !slices.Equal(got, want) {
		t.Errorf("splitNonProxyHosts = %q, want %q", got, want)
	}
}

// pbeEncrypt encrypts like plexus-cipher's PBECipher, with a fixed salt and
// filler so tests are repeatable.
func pbeEncrypt(t *testing.T, plain, password string) string {
	t.Helper()
	salt := []byte("saltsalt")
	sum := sha256.Sum256(append([]byte(password), salt...))
	block, err := aes.NewCipher(sum[:16])
	if err != nil {
		t.Fatal(err)
	}
	n := aes.BlockSize - len(plain)%aes.BlockSize
	data := append([]byte(plain), bytes.Repeat([]byte{byte(n)}, n)...)
	cipher.NewCBCEncrypter(block, sum[16:]).CryptBlocks(data, data)
	const filler = 3
	out := append(append(append(slices.Clone(salt), filler), data...), 1, 2, 3)
	return base64.StdEncoding.EncodeToString(out)
}

func TestPBEDecrypt(t *testing.T) {
	// plexus-cipher 2.0's DefaultPlexusCipherTest vector.
	got, err := pbeDecrypt("LFulS0pAlmMHpDtm+81oPcqctcwpco5p4Fo7640/gqDRifCahXBefG4FxgKcu17v", "testtest")
	if err != nil || got != "my testing phrase" {
		t.Errorf("pbeDecrypt = %q, %v", got, err)
	}
	if got, err := pbeDecrypt(pbeEncrypt(t, "ünïcode pässword", "m"), "m"); err != nil || got != "ünïcode pässword" {
		t.Errorf("round trip = %q, %v", got, err)
	}
	if _, err := pbeDecrypt(pbeEncrypt(t, "x", "right"), "wrong"); err == nil {
		t.Errorf("a wrong password decrypted")
	}
	for _, bad := range []string{"", "AAAA", "!!!!", base64.StdEncoding.EncodeToString(make([]byte, 9))} {
		if _, err := pbeDecrypt(bad, "p"); err == nil {
			t.Errorf("pbeDecrypt(%q) succeeded", bad)
		}
	}
}

// encryptedFixture serves a repository that requires basic auth, and
// settings whose server password is encrypted with a master password.
func encryptedFixture(t *testing.T, password string, security func(dir string) string) (*Adapter, ecosystem.Project, []string, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var auths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		auths = append(auths, r.Header.Get("Authorization"))
		mu.Unlock()
		if r.Header.Get("Authorization") != fetch.BasicAuth("deploy", "s3cret") {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if !strings.HasSuffix(r.URL.Path, "/maven-metadata.xml") {
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, `<metadata><versioning><versions><version>1.0</version><version>2.0</version></versions></versioning></metadata>`)
	}))
	t.Cleanup(srv.Close)
	dir := t.TempDir()
	settings := writeFile(t, filepath.Join(dir, "settings.xml"), `<settings><servers>
  <server><id>corp</id><username>deploy</username><password>`+password+`</password></server>
</servers></settings>`)
	a := New(Options{HTTP: srv.Client(), Central: "https://central.invalid/", MavenSettings: settings,
		MavenGlobalSettings: filepath.Join(dir, "none.xml"), MavenSettingsSecurity: security(dir), OSV: quietOSVClient(t)})
	root := writeTree(t, map[string]string{"pom.xml": `<project><groupId>x</groupId><artifactId>app</artifactId><version>1</version>
  <repositories><repository><id>corp</id><url>` + srv.URL + `/repo</url></repository></repositories>
  <dependencies><dependency><groupId>com.corp</groupId><artifactId>secret</artifactId><version>1.0</version></dependency></dependencies>
</project>`})
	projects, warnings := a.Load(root, walk(t, a, root))
	return a, projects[0], warnings, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(auths)
	}
}

func TestEncryptedServerPassword(t *testing.T) {
	master := "m@ster pass"
	security := func(dir string) string {
		return writeFile(t, filepath.Join(dir, "settings-security.xml"),
			`<settingsSecurity><master>{`+pbeEncrypt(t, master, "settings.security")+`}</master></settingsSecurity>`)
	}
	a, p, warnings, _ := encryptedFixture(t, "Rotated 2026-01 {"+pbeEncrypt(t, "s3cret", master)+"}", security)
	if len(warnings) != 0 {
		t.Errorf("warnings = %v", warnings)
	}
	if r := ecosystem.AssessAll(context.Background(), a, []ecosystem.Project{p})[0][0]; latestFor(r) != "2.0" || r.Err != "" {
		t.Errorf("assessment = %+v, want the repository answering with the decrypted password", r)
	}

	// <relocation> points to the file holding the master password.
	relocated := func(dir string) string {
		target := security(t.TempDir())
		return writeFile(t, filepath.Join(dir, "settings-security.xml"), `<settingsSecurity><relocation>`+target+`</relocation></settingsSecurity>`)
	}
	a, p, warnings, _ = encryptedFixture(t, "{"+pbeEncrypt(t, "s3cret", master)+"}", relocated)
	if r := ecosystem.AssessAll(context.Background(), a, []ecosystem.Project{p})[0][0]; len(warnings) != 0 || latestFor(r) != "2.0" {
		t.Errorf("relocated: warnings %v, assessment %+v", warnings, r)
	}
}

func TestEncryptedPasswordProblems(t *testing.T) {
	missing := func(dir string) string { return filepath.Join(dir, "settings-security.xml") }
	for _, tt := range []struct {
		name, password string
		security       func(dir string) string
		want           string
	}{
		{"no settings-security.xml", "{" + pbeEncrypt(t, "s3cret", "m") + "}", missing, "does not exist"},
		{"wrong master", "{" + pbeEncrypt(t, "s3cret", "m") + "}", func(dir string) string {
			return writeFile(t, filepath.Join(dir, "settings-security.xml"), `<settingsSecurity><master>{`+pbeEncrypt(t, "other", "settings.security")+`}</master></settingsSecurity>`)
		}, "does not decrypt"},
		{"Maven 4", "{[name=master,cipher=AES/GCM/NoPadding,version=4.0]vvq66pZ7rkvzSPStGTI9q4QDnsmuDwo+LtjraRel2b0XpcGJFdXcYAHAS75HUA6GSkqatntYpfFl9}", missing, "Maven 4"},
	} {
		a, p, warnings, auths := encryptedFixture(t, tt.password, tt.security)
		if len(warnings) != 1 || !strings.Contains(warnings[0], "server corp") || !strings.Contains(warnings[0], tt.want) || strings.Contains(warnings[0], "s3cret") {
			t.Errorf("%s: warnings = %v, want one containing %q", tt.name, warnings, tt.want)
		}
		ecosystem.AssessAll(context.Background(), a, []ecosystem.Project{p})
		for _, auth := range auths() {
			if auth != "" {
				t.Errorf("%s: sent Authorization %q", tt.name, auth)
			}
		}
	}
}

func TestEncryptedProxyPassword(t *testing.T) {
	dir := t.TempDir()
	security := writeFile(t, filepath.Join(dir, "settings-security.xml"),
		`<settingsSecurity><master>{`+pbeEncrypt(t, "mm", "settings.security")+`}</master></settingsSecurity>`)
	settings := writeFile(t, filepath.Join(dir, "settings.xml"), `<settings><proxies>
  <proxy><id>p</id><host>proxy.example</host><port>3128</port><username>u</username><password>{`+pbeEncrypt(t, "pp", "mm")+`}</password></proxy>
</proxies></settings>`)
	s := readSettings(settings, "", security)
	if len(s.proxies) != 1 || len(s.problems) != 0 {
		t.Fatalf("proxies %+v, problems %v", s.proxies, s.problems)
	}
	if got := s.proxies[0].url.String(); got != "http://u:pp@proxy.example:3128" {
		t.Errorf("proxy = %s", got)
	}
}

// A resolved version whose POM relocates the artifact is deprecated.
func TestAssessRelocation(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/central/mysql/mysql-connector-java/maven-metadata.xml", "/central/org/example/lib/maven-metadata.xml":
			fmt.Fprint(w, `<metadata><versioning><versions><version>8.0.31</version><version>8.0.33</version></versions></versioning></metadata>`)
		case "/central/mysql/mysql-connector-java/8.0.33/mysql-connector-java-8.0.33.pom":
			fmt.Fprint(w, `<project><groupId>mysql</groupId><artifactId>mysql-connector-java</artifactId><version>8.0.33</version>
  <distributionManagement><relocation><groupId>com.mysql</groupId><artifactId>mysql-connector-j</artifactId><message>MySQL Connector/J artifacts moved to reverse-DNS compliant Maven 2+ coordinates.</message></relocation></distributionManagement></project>`)
		case "/central/org/example/lib/8.0.33/lib-8.0.33.pom":
			fmt.Fprint(w, `<project><groupId>org.example</groupId><artifactId>lib</artifactId><version>8.0.33</version></project>`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	a := New(Options{HTTP: srv.Client(), Central: srv.URL + "/central/", MavenSettings: filepath.Join(t.TempDir(), "s.xml"), OSV: quietOSVClient(t)})
	p := loadTree(t, a, writeTree(t, map[string]string{"pom.xml": `<project><groupId>x</groupId><artifactId>app</artifactId><version>1</version><dependencies>
  <dependency><groupId>mysql</groupId><artifactId>mysql-connector-java</artifactId><version>8.0.33</version></dependency>
  <dependency><groupId>org.example</groupId><artifactId>lib</artifactId><version>8.0.33</version></dependency>
  <dependency><groupId>org.example</groupId><artifactId>lib</artifactId><version>9.9</version><scope>test</scope></dependency>
</dependencies></project>`}))[0]
	out := ecosystem.AssessAll(context.Background(), a, []ecosystem.Project{p})[0]
	want := "relocated to com.mysql:mysql-connector-j: MySQL Connector/J artifacts moved to reverse-DNS compliant Maven 2+ coordinates."
	if got := out[0].Deprecated; got != want {
		t.Errorf("Deprecated = %q, want %q", got, want)
	}
	if out[1].Deprecated != "" || out[2].Deprecated != "" {
		t.Errorf("unrelocated = %+v, %+v", out[1], out[2])
	}
}
