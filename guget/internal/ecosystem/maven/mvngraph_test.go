package maven

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// memRepo is a Maven repository in memory: POMs, with maven-metadata.xml
// listing each artifact's versions.
type memRepo struct {
	mu       sync.Mutex
	files    map[string]string
	versions map[string][]string
	asked    []string
}

func newMemRepo(t *testing.T) (*memRepo, *httptest.Server) {
	m := &memRepo{files: map[string]string{}, versions: map[string][]string{}}
	srv := httptest.NewServer(m)
	t.Cleanup(srv.Close)
	return m, srv
}

// pom publishes group:artifact:version with body after its coordinates.
func (m *memRepo) pom(group, artifact, version, body string) {
	dir := strings.ReplaceAll(group, ".", "/") + "/" + artifact
	m.files[dir+"/"+version+"/"+artifact+"-"+version+".pom"] = fmt.Sprintf(
		"<project><modelVersion>4.0.0</modelVersion><groupId>%s</groupId><artifactId>%s</artifactId><version>%s</version>%s</project>",
		group, artifact, version, body)
	m.versions[dir] = append(m.versions[dir], version)
}

func (m *memRepo) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/")
	m.mu.Lock()
	m.asked = append(m.asked, path)
	m.mu.Unlock()
	if dir, ok := strings.CutSuffix(path, "/maven-metadata.xml"); ok && m.versions[dir] != nil {
		var b strings.Builder
		b.WriteString("<metadata><versioning><versions>")
		for _, v := range m.versions[dir] {
			b.WriteString("<version>" + v + "</version>")
		}
		b.WriteString("</versions></versioning></metadata>")
		w.Write([]byte(b.String()))
		return
	}
	if body, ok := m.files[path]; ok {
		w.Write([]byte(body))
		return
	}
	http.NotFound(w, r)
}

func dep(coord string, extra ...string) string {
	p := strings.Split(coord, ":")
	s := "<dependency><groupId>" + p[0] + "</groupId><artifactId>" + p[1] + "</artifactId>"
	if len(p) > 2 && p[2] != "" {
		s += "<version>" + p[2] + "</version>"
	}
	return s + strings.Join(extra, "") + "</dependency>"
}

func deps(ds ...string) string { return "<dependencies>" + strings.Join(ds, "") + "</dependencies>" }

func noRun(t *testing.T) Runner {
	return func(_ context.Context, cmd ecosystem.Command) ([]byte, error) {
		t.Errorf("ran %v", cmd.Argv)
		return nil, fmt.Errorf("no commands")
	}
}

func TestMavenGraphFromPOMs(t *testing.T) {
	t.Setenv("MAVEN_ARGS", "")
	jdk := t.TempDir()
	os.WriteFile(filepath.Join(jdk, "release"), []byte("IMPLEMENTOR=\"x\"\nJAVA_VERSION=\"21.0.2\"\n"), 0o644)
	t.Setenv("JAVA_HOME", jdk)
	t.Setenv("PATH", t.TempDir()) // no mvn, no java

	repo, srv := newMemRepo(t)
	repo.pom("com.example", "bom", "1.0", `<packaging>pom</packaging><dependencyManagement>`+deps(dep("com.example:gamma:2.0"), dep("com.example:beta:9.9"))+`</dependencyManagement>`)
	repo.pom("com.example", "alpha", "1.0", deps(
		dep("com.example:beta:1.0"),
		dep("com.example:gamma:1.0"),
		dep("com.example:opt:1.0", "<optional>true</optional>"),
		dep("com.example:tst:1.0", "<scope>test</scope>"),
		dep("com.example:excluded:1.0"),
		dep("com.example:tie:1.0"),
	))
	repo.pom("com.example", "beta", "1.0", "")
	repo.pom("com.example", "beta", "2.0", deps(dep("com.example:gamma:1.5")))
	repo.pom("com.example", "gamma", "1.0", "")
	repo.pom("com.example", "gamma", "2.0", "")
	repo.pom("com.example", "opt", "1.0", "")
	repo.pom("com.example", "tst", "1.0", "")
	repo.pom("com.example", "excluded", "1.0", "")
	repo.pom("com.example", "delta-parent", "1", `<packaging>pom</packaging><properties><eps.version>4.0</eps.version></properties>`+deps(dep("com.example:tie:2.0")))
	repo.pom("com.example", "delta", "3.0", `<parent><groupId>com.example</groupId><artifactId>delta-parent</artifactId><version>1</version></parent>`+
		deps(dep("com.example:epsilon:${eps.version}")))
	repo.pom("com.example", "epsilon", "4.0", "")
	repo.pom("com.example", "tie", "1.0", "")
	repo.pom("com.example", "tie", "2.0", "")
	repo.pom("com.example", "ranged", "1.0", "")
	repo.pom("com.example", "ranged", "1.5", "")
	repo.pom("com.example", "ranged", "2.0", "")
	repo.pom("com.example", "old", "1.0", `<distributionManagement><relocation><artifactId>new</artifactId></relocation></distributionManagement>`)
	repo.pom("com.example", "new", "1.0", deps(dep("com.example:gamma:1.0")))
	repo.pom("com.example", "prof", "1.0", "")
	repo.pom("com.example", "tester", "1.0", deps(dep("com.example:tdep:1.0")))
	repo.pom("com.example", "tdep", "1.0", "")
	repo.pom("com.example", "zeta", "1.0", "")
	repo.pom("com.example", "jdkdep", "1.0", `<profiles>
<profile><id>modern</id><activation><jdk>[11,)</jdk></activation>`+deps(dep("com.example:modern:1.0"))+`</profile>
<profile><id>ancient</id><activation><jdk>1.8</jdk></activation>`+deps(dep("com.example:ancient:1.0"))+`</profile>
<profile><id>fallback</id><activation><activeByDefault>true</activeByDefault></activation>`+deps(dep("com.example:fallback:1.0"))+`</profile>
<profile><id>noskip</id><activation><property><name>!skipExtra</name></property></activation>`+deps(dep("com.example:extra:1.0"))+`</profile>
</profiles>`)
	repo.pom("com.example", "modern", "1.0", "")
	repo.pom("com.example", "extra", "1.0", "")

	root := writeTree(t, map[string]string{
		"pom.xml": `<project><groupId>org.acme</groupId><artifactId>parent</artifactId><version>1.0.0</version><packaging>pom</packaging>
<modules><module>core</module><module>app</module></modules>
<properties><delta.version>3.0</delta.version></properties>
<dependencyManagement>` + deps(dep("com.example:delta:${delta.version}"), dep("com.example:bom:1.0", "<type>pom</type><scope>import</scope>")) + `</dependencyManagement>
</project>`,
		"core/pom.xml": `<project><parent><groupId>org.acme</groupId><artifactId>parent</artifactId><version>1.0.0</version></parent><artifactId>core</artifactId>` +
			deps(dep("com.example:zeta:1.0")) + `</project>`,
		"app/pom.xml": `<project><parent><groupId>org.acme</groupId><artifactId>parent</artifactId><version>1.0.0</version></parent><artifactId>app</artifactId>` +
			deps(
				dep("com.example:alpha:1.0", "<exclusions><exclusion><groupId>com.example</groupId><artifactId>excluded</artifactId></exclusion></exclusions>"),
				dep("com.example:beta:2.0"),
				dep("com.example:delta"),
				dep("com.example:ranged:[1.0,2.0)"),
				dep("com.example:old:1.0"),
				dep("com.example:tester:1.0", "<scope>test</scope>"),
				dep("org.acme:core:${project.version}"),
				dep("com.example:jdkdep:1.0"),
				dep("com.example:ghost:1.0"),
			) + `<profiles><profile><id>p</id><activation><activeByDefault>true</activeByDefault></activation>` + deps(dep("com.example:prof:1.0")) + `</profile></profiles></project>`,
	})
	a := New(Options{HTTP: srv.Client(), Central: srv.URL, MavenSettings: filepath.Join(t.TempDir(), "none.xml"), Run: noRun(t)})
	app := findProject(t, loadTree(t, a, root), "app")
	g, err := a.Graph(context.Background(), app)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"com.example:alpha@1.0* -> com.example:beta@2.0, com.example:gamma@2.0, com.example:tie@1.0",
		"com.example:beta@2.0* -> com.example:gamma@2.0",
		"com.example:delta@3.0* -> com.example:epsilon@4.0, com.example:tie@1.0",
		"com.example:epsilon@4.0",
		"com.example:extra@1.0",
		"com.example:gamma@2.0",
		"com.example:ghost@1.0*",
		"com.example:jdkdep@1.0* -> com.example:extra@1.0, com.example:modern@1.0",
		"com.example:modern@1.0",
		"com.example:new@1.0* -> com.example:gamma@2.0",
		"com.example:prof@1.0*",
		"com.example:ranged@1.5*",
		"com.example:tdep@1.0",
		"com.example:tester@1.0* -> com.example:tdep@1.0",
		"com.example:tie@1.0",
		"com.example:zeta@1.0",
		"org.acme:core@1.0.0* -> com.example:zeta@1.0",
	}
	if got := describeGraph(g); !slices.Equal(got, want) {
		t.Errorf("graph\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if g.From != "POM files" {
		t.Errorf("From = %q", g.From)
	}
	specs := map[string]string{}
	for _, n := range g.Nodes {
		for _, r := range n.Requires {
			specs[n.Name+" -> "+g.Nodes[r.Node].Name] = r.Spec
		}
		if n.Name == "org.acme:core" && !n.Local {
			t.Errorf("the reactor module is not Local")
		}
	}
	for edge, spec := range map[string]string{
		"com.example:alpha -> com.example:beta":  "1.0", // asked 1.0, the direct 2.0 is nearer
		"com.example:alpha -> com.example:gamma": "1.0", // asked 1.0, managed to 2.0 by the imported BOM
		"com.example:delta -> com.example:tie":   "2.0", // asked 2.0, alpha's 1.0 came first
	} {
		if specs[edge] != spec {
			t.Errorf("%s: spec %q, want %q", edge, specs[edge], spec)
		}
	}
	for _, path := range repo.asked {
		if strings.Contains(path, "org/acme") {
			t.Errorf("asked the repository for the build's own module: %s", path)
		}
	}
}

// A repository that fails, unlike one that lacks a POM, ends the graph
// with its error.
func TestMavenGraphRepositoryFailure(t *testing.T) {
	t.Setenv("MAVEN_ARGS", "")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "broken", http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)
	root := writeTree(t, map[string]string{"pom.xml": `<project><groupId>org.acme</groupId><artifactId>app</artifactId><version>1</version>` +
		deps(dep("com.example:alpha:1.0")) + `</project>`})
	a := New(Options{HTTP: srv.Client(), Central: srv.URL, MavenSettings: filepath.Join(t.TempDir(), "none.xml"), Run: noRun(t)})
	app := findProject(t, loadTree(t, a, root), "app")
	if _, err := a.Graph(context.Background(), app); err == nil || !strings.Contains(err.Error(), "500") {
		t.Errorf("err = %v", err)
	}
}

// BOMs that import each other, reached from two dependencies loaded at
// once, finish instead of each load waiting on the other.
func TestMavenGraphImportCycle(t *testing.T) {
	t.Setenv("MAVEN_ARGS", "")
	repo, srv := newMemRepo(t)
	imports := func(bom string) string {
		return `<dependencyManagement>` + deps(dep("com.example:"+bom+":1", "<type>pom</type><scope>import</scope>")) + `</dependencyManagement>`
	}
	repo.pom("com.example", "bom-a", "1", `<packaging>pom</packaging>`+imports("bom-b"))
	repo.pom("com.example", "bom-b", "1", `<packaging>pom</packaging>`+imports("bom-a"))
	repo.pom("com.example", "x", "1.0", imports("bom-a"))
	repo.pom("com.example", "y", "1.0", imports("bom-b"))
	root := writeTree(t, map[string]string{"pom.xml": `<project><groupId>org.acme</groupId><artifactId>app</artifactId><version>1</version>` +
		deps(dep("com.example:x:1.0"), dep("com.example:y:1.0")) + `</project>`})
	for range 20 {
		a := New(Options{HTTP: srv.Client(), Central: srv.URL, MavenSettings: filepath.Join(t.TempDir(), "none.xml"), Run: noRun(t)})
		app := findProject(t, loadTree(t, a, root), "app")
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		g, err := a.Graph(ctx, app)
		cancel()
		if err != nil {
			t.Fatal(err)
		}
		if got := describeGraph(g); !slices.Equal(got, []string{"com.example:x@1.0*", "com.example:y@1.0*"}) {
			t.Fatalf("graph %v", got)
		}
	}
}
