package maven

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/osv"
	guget "github.com/nulifyer/guget/internal/model"
	"github.com/nulifyer/guget/internal/updates"
)

// javaRepo is a Maven repository whose artifacts publish Gradle Module
// Metadata naming the Java each version needs.
type javaRepo struct {
	t  *testing.T
	mu sync.Mutex
	// artifacts maps group:artifact to its versions, oldest first, and
	// each version's .module: a Java version, 0 for a .module with no
	// org.gradle.jvm.version, or -1 for none.
	artifacts map[string][][2]any
	// modules overrides the .module of group:artifact:version.
	modules map[string]string
	hits    map[string]int // .module requests by group:artifact
}

func (r *javaRepo) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	path := strings.TrimPrefix(req.URL.Path, "/central/")
	for coord, versions := range r.artifacts {
		group, artifact, _ := strings.Cut(coord, ":")
		base := strings.ReplaceAll(group, ".", "/") + "/" + artifact + "/"
		if !strings.HasPrefix(path, base) {
			continue
		}
		rest := strings.TrimPrefix(path, base)
		if rest == "maven-metadata.xml" {
			fmt.Fprint(w, `<metadata><versioning><versions>`)
			for _, v := range versions {
				fmt.Fprintf(w, "<version>%s</version>", v[0])
			}
			fmt.Fprint(w, `</versions></versioning></metadata>`)
			return
		}
		version, file, _ := strings.Cut(rest, "/")
		if file != artifact+"-"+version+".module" {
			continue
		}
		r.mu.Lock()
		r.hits[coord]++
		r.mu.Unlock()
		if body, ok := r.modules[coord+":"+version]; ok {
			fmt.Fprint(w, body)
			return
		}
		for _, v := range versions {
			if v[0] != version {
				continue
			}
			switch java := v[1].(int); {
			case java < 0:
				http.NotFound(w, req)
			case java == 0:
				fmt.Fprint(w, `{"formatVersion":"1.1","variants":[{"name":"apiElements","attributes":{"org.gradle.category":"library","org.gradle.usage":"java-api"}}]}`)
			default:
				fmt.Fprint(w, gmmWithJava(java))
			}
			return
		}
	}
	http.NotFound(w, req)
}

// gmmWithJava is a .module whose JVM variants need java, beside an Android
// variant and a documentation variant that need more.
func gmmWithJava(java int) string {
	return fmt.Sprintf(`{"formatVersion":"1.1","variants":[
		{"name":"apiElements","attributes":{"org.gradle.category":"library","org.gradle.usage":"java-api","org.gradle.jvm.version":%[1]d}},
		{"name":"runtimeElements","attributes":{"org.gradle.category":"library","org.gradle.usage":"java-runtime","org.gradle.jvm.version":%[1]d}},
		{"name":"androidRuntime","attributes":{"org.gradle.category":"library","org.gradle.usage":"java-runtime","org.gradle.jvm.environment":"android","org.gradle.jvm.version":6}},
		{"name":"javadocElements","attributes":{"org.gradle.category":"documentation","org.gradle.jvm.version":6}}]}`, java)
}

func (r *javaRepo) moduleHits(coord string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.hits[coord]
}

func newJavaAdapter(t *testing.T, repo *javaRepo) *Adapter {
	srv := httptest.NewServer(repo)
	t.Cleanup(srv.Close)
	osvSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"results":[]}`)
	}))
	t.Cleanup(osvSrv.Close)
	return New(Options{
		HTTP: srv.Client(), Central: srv.URL + "/central/", Google: srv.URL + "/google/", PluginPortal: srv.URL + "/portal/",
		OSV:           osv.New(osv.Options{HTTP: osvSrv.Client(), API: osvSrv.URL}),
		MavenSettings: filepath.Join(t.TempDir(), "settings.xml"),
	})
}

// versions makes a version list from java needs: lines of "version java".
func versionsNeeding(spec ...any) [][2]any {
	var out [][2]any
	for i := 0; i < len(spec); i += 2 {
		out = append(out, [2]any{spec[i], spec[i+1]})
	}
	return out
}

// A version whose .module needs a newer Java than the project's release is
// not offered by u; one that fits is Compatible; one with no .module, or
// none naming a Java version, is not checked and offered.
func TestAssessChecksJava(t *testing.T) {
	var split []any
	for minor := 0; minor < 30; minor++ {
		split = append(split, fmt.Sprintf("1.%d.0", minor), 8)
	}
	for minor := 0; minor < 30; minor++ {
		split = append(split, fmt.Sprintf("2.%d.0", minor), 17)
	}
	repo := &javaRepo{t: t, hits: map[string]int{},
		artifacts: map[string][][2]any{
			"com.example:fits":                               versionsNeeding("1.0", 8, "1.1", 11, "1.2", 11),
			"com.example:split":                              versionsNeeding(split...),
			"com.example:nomodule":                           versionsNeeding("1.0", -1, "2.0", -1),
			"com.example:noattr":                             versionsNeeding("1.0", 0, "2.0", 0),
			"com.example:newmaven":                           versionsNeeding("1.0", 8, "2.0", 17, "3.0", -1),
			"com.example:kmp":                                versionsNeeding("1.0", 8, "2.0", 0),
			"com.example:kmp-jvm":                            versionsNeeding("2.0", 17),
			"com.example:held":                               versionsNeeding("1.0", 8, "1.1", 8, "1.2", 17, "2.0", 17),
			"com.example:bom":                                versionsNeeding("1.0", 8, "2.0", 17),
			"org.apache.maven.plugins:maven-compiler-plugin": versionsNeeding("3.0", 8, "4.0", 17),
		},
		modules: map[string]string{
			// Kotlin Multiplatform: the JVM variant lives in another module.
			"com.example:kmp:2.0": `{"formatVersion":"1.1","variants":[
				{"name":"metadataApiElements","attributes":{"org.gradle.category":"library","org.gradle.usage":"kotlin-metadata","org.jetbrains.kotlin.platform.type":"common"}},
				{"name":"jvmApiElements-published","attributes":{"org.gradle.category":"library","org.gradle.usage":"java-api","org.jetbrains.kotlin.platform.type":"jvm"},"available-at":{"url":"../../kmp-jvm/2.0/kmp-jvm-2.0.module","group":"com.example","module":"kmp-jvm","version":"2.0"}}]}`,
		},
	}
	a := newJavaAdapter(t, repo)
	root := writeTree(t, map[string]string{
		"pom.xml": `<project><groupId>g</groupId><artifactId>app</artifactId><version>1</version>
  <properties><maven.compiler.release>11</maven.compiler.release></properties>
  <dependencyManagement><dependencies>
    <dependency><groupId>com.example</groupId><artifactId>bom</artifactId><version>1.0</version><type>pom</type><scope>import</scope></dependency>
  </dependencies></dependencyManagement>
  <dependencies>
    <dependency><groupId>com.example</groupId><artifactId>fits</artifactId><version>1.0</version></dependency>
    <dependency><groupId>com.example</groupId><artifactId>split</artifactId><version>1.0.0</version></dependency>
    <dependency><groupId>com.example</groupId><artifactId>nomodule</artifactId><version>1.0</version></dependency>
    <dependency><groupId>com.example</groupId><artifactId>noattr</artifactId><version>1.0</version></dependency>
    <dependency><groupId>com.example</groupId><artifactId>newmaven</artifactId><version>1.0</version></dependency>
    <dependency><groupId>com.example</groupId><artifactId>kmp</artifactId><version>1.0</version></dependency>
    <dependency><groupId>com.example</groupId><artifactId>held</artifactId><version>[1.0,2.0)</version></dependency>
  </dependencies>
  <build><plugins><plugin><artifactId>maven-compiler-plugin</artifactId><version>3.0</version></plugin></plugins></build>
</project>`,
	})
	projects := loadTree(t, a, root)
	app := findProject(t, projects, "app")
	if fmt.Sprint(app.Platforms) != "[11]" || guget.PlatformLabel(app) != "java 11" {
		t.Fatalf("Platforms = %q, label %q", app.Platforms, guget.PlatformLabel(app))
	}
	out := ecosystem.AssessAll(context.Background(), a, projects)

	offer := func(name string) (updates.Offer, ecosystem.Assessment) {
		t.Helper()
		j := depIndex(t, app, name)
		dep, r := app.Dependencies[j], out[0][j]
		if r.Err != "" {
			t.Fatalf("%s: %s", name, r.Err)
		}
		floor := updates.Floor{Version: dep.Resolved, Spec: dep.EffectiveSpec, Pinned: dep.Pinned, Held: dep.Held}
		return updates.Choose(updates.Input{V: Versioning{}, Versions: r.Versions, Floors: []updates.Floor{floor}, PastSpec: true}, updates.CompatibleStable), r
	}
	compatOf := func(r ecosystem.Assessment, v string) ecosystem.PublishedVersion {
		for _, pv := range r.Versions {
			if pv.Version == v {
				return pv
			}
		}
		t.Fatalf("no version %s", v)
		return ecosystem.PublishedVersion{}
	}

	o, r := offer("com.example:fits")
	if o.Update != "1.2" || o.Limit != "" || compatOf(r, "1.2").Compat != ecosystem.Compatible {
		t.Errorf("fits: update %q limit %q compat %v", o.Update, o.Limit, compatOf(r, "1.2").Compat)
	}

	o, r = offer("com.example:split")
	if o.Update != "1.29.0" || o.Latest != "2.29.0" || o.Limit != updates.LimitPlatform || o.Skipped != "2.29.0" {
		t.Errorf("split: %+v", o)
	}
	if got := compatOf(r, "2.29.0"); got.Compat != ecosystem.Incompatible || got.Reason != "2.29.0 needs Java 17, but this project builds for Java 11." {
		t.Errorf("split 2.29.0: %+v", got)
	}
	if got := compatOf(r, "1.29.0").Compat; got != ecosystem.Compatible {
		t.Errorf("split 1.29.0: %v", got)
	}
	// The newest that fits is found by halves, not one read per version.
	if hits := repo.moduleHits("com.example:split"); hits > 10 {
		t.Errorf("split: %d .module reads", hits)
	}
	for _, pv := range r.Versions {
		if strings.HasPrefix(pv.Version, "2.") && pv.Compat != ecosystem.Incompatible && pv.Compat != ecosystem.Unchecked {
			t.Errorf("split %s is offered: %v", pv.Version, pv.Compat)
		}
	}

	for _, name := range []string{"com.example:nomodule", "com.example:noattr"} {
		o, r = offer(name)
		if o.Update != "2.0" || o.Limit != "" || compatOf(r, "2.0").Compat != ecosystem.CompatUnknown {
			t.Errorf("%s: update %q limit %q compat %v", name, o.Update, o.Limit, compatOf(r, "2.0").Compat)
		}
	}

	// A project that left Gradle: 3.0 has no .module and is offered.
	if o, _ = offer("com.example:newmaven"); o.Update != "3.0" {
		t.Errorf("newmaven: %+v", o)
	}

	o, r = offer("com.example:kmp")
	if o.Update != "" || o.Limit != updates.LimitPlatform || compatOf(r, "2.0").Reason != "2.0 needs Java 17, but this project builds for Java 11." {
		t.Errorf("kmp: %+v %+v", o, compatOf(r, "2.0"))
	}

	// Inside a hold, u's own choice is checked too.
	o, r = offer("com.example:held")
	if o.Update != "1.1" || compatOf(r, "1.2").Compat != ecosystem.Incompatible {
		t.Errorf("held: %+v, 1.2 %v", o, compatOf(r, "1.2").Compat)
	}

	// A BOM and a build plugin are not checked.
	for _, coord := range []string{"com.example:bom", "org.apache.maven.plugins:maven-compiler-plugin"} {
		if hits := repo.moduleHits(coord); hits != 0 {
			t.Errorf("%s: %d .module reads", coord, hits)
		}
	}
}

// With no Java release to judge by, nothing is fetched or filtered.
func TestAssessJavaUnknownRelease(t *testing.T) {
	repo := &javaRepo{t: t, hits: map[string]int{},
		artifacts: map[string][][2]any{"com.example:lib": versionsNeeding("1.0", 8, "2.0", 17)},
	}
	a := newJavaAdapter(t, repo)
	root := writeTree(t, map[string]string{
		"pom.xml": `<project><groupId>g</groupId><artifactId>app</artifactId><version>1</version>
  <dependencies><dependency><groupId>com.example</groupId><artifactId>lib</artifactId><version>1.0</version></dependency></dependencies></project>`,
	})
	projects := loadTree(t, a, root)
	if len(projects[0].Platforms) != 0 || guget.PlatformLabel(projects[0]) != "" {
		t.Fatalf("Platforms = %q", projects[0].Platforms)
	}
	out := ecosystem.AssessAll(context.Background(), a, projects)
	for _, pv := range out[0][0].Versions {
		if pv.Compat != ecosystem.CompatUnknown {
			t.Errorf("%s: %v", pv.Version, pv.Compat)
		}
	}
	if hits := repo.moduleHits("com.example:lib"); hits != 0 {
		t.Errorf("%d .module reads", hits)
	}
}

// Projects with different releases share the lookup but not the marks.
func TestAssessJavaPerProject(t *testing.T) {
	repo := &javaRepo{t: t, hits: map[string]int{},
		artifacts: map[string][][2]any{"com.example:lib": versionsNeeding("1.0", 8, "1.1", 11, "2.0", 17)},
	}
	a := newJavaAdapter(t, repo)
	dep := `<dependencies><dependency><groupId>com.example</groupId><artifactId>lib</artifactId><version>1.0</version></dependency></dependencies>`
	root := writeTree(t, map[string]string{
		"pom.xml":     `<project><groupId>g</groupId><artifactId>root</artifactId><version>1</version><packaging>pom</packaging><modules><module>a</module><module>b</module></modules></project>`,
		"a/pom.xml":   `<project><groupId>g</groupId><artifactId>a</artifactId><version>1</version><properties><maven.compiler.release>11</maven.compiler.release></properties>` + dep + `</project>`,
		"b/pom.xml":   `<project><groupId>g</groupId><artifactId>b</artifactId><version>1</version><properties><maven.compiler.release>17</maven.compiler.release></properties>` + dep + `</project>`,
		"README.text": "",
	})
	projects := loadTree(t, a, root)
	out := ecosystem.AssessAll(context.Background(), a, projects)
	for _, tc := range []struct{ project, want string }{{"a", "1.1"}, {"b", "2.0"}} {
		for i, p := range projects {
			if p.Name != tc.project {
				continue
			}
			o := updates.Choose(updates.Input{V: Versioning{}, Versions: out[i][0].Versions, Floors: []updates.Floor{{Version: "1.0", Spec: "1.0"}}, PastSpec: true}, updates.CompatibleStable)
			if o.Update != tc.want {
				t.Errorf("%s: update %q, want %s", tc.project, o.Update, tc.want)
			}
		}
	}
}

// A project whose workspace POMs leave its Java release unknown reads it
// through its parents in a repository during Assess: the first from the
// repository that lists it, its own parents from that repository alone.
// Load leaves Platforms empty; every assessment of the project carries
// the release.
func TestAssessJavaFromRepositoryParent(t *testing.T) {
	var mu sync.Mutex
	var asked []string
	files := map[string]string{
		"/corp/com/acme/acme-parent/maven-metadata.xml":      `<metadata><versioning><versions><version>1.0</version></versions></versioning></metadata>`,
		"/corp/com/acme/acme-parent/1.0/acme-parent-1.0.pom": `<project><parent><groupId>com.acme</groupId><artifactId>acme-base</artifactId><version>1.0</version></parent><artifactId>acme-parent</artifactId><packaging>pom</packaging><properties><maven.compiler.release>${java.version}</maven.compiler.release></properties></project>`,
		"/corp/com/acme/acme-base/1.0/acme-base-1.0.pom":     `<project><groupId>com.acme</groupId><artifactId>acme-base</artifactId><version>1.0</version><packaging>pom</packaging><properties><java.version>17</java.version></properties></project>`,
		"/central/com/example/lib/maven-metadata.xml":        `<metadata><versioning><versions><version>1.0</version><version>2.0</version></versions></versioning></metadata>`,
		"/central/com/example/lib/1.0/lib-1.0.module":        gmmWithJava(11),
		"/central/com/example/lib/2.0/lib-2.0.module":        gmmWithJava(17),
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		asked = append(asked, r.URL.Path)
		mu.Unlock()
		body, ok := files[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, body)
	}))
	t.Cleanup(srv.Close)
	osvSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, `{"results":[]}`) }))
	t.Cleanup(osvSrv.Close)
	a := New(Options{
		HTTP: srv.Client(), Central: srv.URL + "/central/", Google: srv.URL + "/google/", PluginPortal: srv.URL + "/portal/",
		OSV:           osv.New(osv.Options{HTTP: osvSrv.Client(), API: osvSrv.URL}),
		MavenSettings: filepath.Join(t.TempDir(), "settings.xml"),
	})
	child := func(name, props string) string {
		return `<project><parent><groupId>com.acme</groupId><artifactId>acme-parent</artifactId><version>1.0</version><relativePath/></parent>
  <artifactId>` + name + `</artifactId>` + props + `
  <repositories><repository><id>corp</id><url>` + srv.URL + `/corp/</url></repository></repositories>
  <dependencies><dependency><groupId>com.example</groupId><artifactId>lib</artifactId><version>1.0</version></dependency></dependencies></project>`
	}
	root := writeTree(t, map[string]string{
		"pom.xml":      `<project><groupId>g</groupId><artifactId>root</artifactId><version>1</version><packaging>pom</packaging><modules><module>boot</module><module>old</module><module>own</module></modules></project>`,
		"boot/pom.xml": child("boot", ""),
		"old/pom.xml":  child("old", `<properties><java.version>11</java.version></properties>`),
		"own/pom.xml":  child("own", `<properties><maven.compiler.release>21</maven.compiler.release></properties>`),
	})
	projects := loadTree(t, a, root)
	for _, p := range projects {
		if p.Name != "own" && len(p.Platforms) != 0 {
			t.Errorf("%s: Load set Platforms %q", p.Name, p.Platforms)
		}
	}
	out := ecosystem.AssessAll(context.Background(), a, projects)
	for _, tc := range []struct {
		project, platforms, update string
		compat2                    ecosystem.Compatibility
	}{
		{"boot", "[17]", "2.0", ecosystem.Compatible},
		{"old", "[11]", "", ecosystem.Incompatible},
		{"own", "[]", "2.0", ecosystem.Compatible},
	} {
		p := findProject(t, projects, tc.project)
		i := slices.IndexFunc(projects, func(q ecosystem.Project) bool { return q.Name == tc.project })
		j := depIndex(t, p, "com.example:lib")
		if got := fmt.Sprint(ecosystem.AssessedPlatforms(out[i])); got != tc.platforms {
			t.Errorf("%s: assessed platforms %s, want %s", tc.project, got, tc.platforms)
		}
		for k := range out[i] {
			if fmt.Sprint(out[i][k].Platforms) != fmt.Sprint(out[i][j].Platforms) {
				t.Errorf("%s: dependency %d carries %q", tc.project, k, out[i][k].Platforms)
			}
		}
		o := updates.Choose(updates.Input{V: Versioning{}, Versions: out[i][j].Versions, Floors: []updates.Floor{{Version: "1.0", Spec: "1.0"}}, PastSpec: true}, updates.CompatibleStable)
		if o.Update != tc.update {
			t.Errorf("%s: update %q, want %q", tc.project, o.Update, tc.update)
		}
		if got := out[i][j].Versions[0]; got.Version != "2.0" || got.Compat != tc.compat2 {
			t.Errorf("%s: %+v", tc.project, got)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	for _, path := range asked {
		if strings.HasPrefix(path, "/central/") && strings.Contains(path, "acme") {
			t.Errorf("asked Central for %s", path)
		}
	}
}

// TestAssessAddChecksJava checks that the versions add chooses from are
// judged against the project's Java release, except for a kind that runs
// on the build's JDK.
func TestAssessAddChecksJava(t *testing.T) {
	repo := &javaRepo{t: t, hits: map[string]int{},
		artifacts: map[string][][2]any{"com.example:lib": versionsNeeding("1.0", 8, "1.1", 11, "2.0", 17)},
	}
	a := newJavaAdapter(t, repo)
	root := writeTree(t, map[string]string{
		"pom.xml": `<project><groupId>g</groupId><artifactId>a</artifactId><version>1</version><properties><maven.compiler.release>11</maven.compiler.release></properties></project>`,
	})
	project := loadTree(t, a, root)[0]
	info, err := a.Package(context.Background(), project, "com.example:lib")
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct{ kind, want string }{{"compile", "1.1"}, {"import", "2.0"}} {
		o := updates.Choose(updates.Input{V: Versioning{}, Versions: a.AssessAdd(context.Background(), project, "com.example:lib", tt.kind, info), PastSpec: true}, updates.CompatibleStable)
		if o.Update != tt.want {
			t.Errorf("%s: add takes %q, want %s", tt.kind, o.Update, tt.want)
		}
	}
}
