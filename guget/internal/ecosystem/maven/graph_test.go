package maven

import (
	"context"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// describeGraph renders nodes as "name@version" with a * for direct ones
// and their requirements, sorted.
func describeGraph(g ecosystem.Graph) []string {
	var out []string
	for _, n := range g.Nodes {
		line := n.Name + "@" + n.Version
		if n.Direct {
			line += "*"
		}
		var reqs []string
		for _, r := range n.Requires {
			reqs = append(reqs, g.Nodes[r.Node].Name+"@"+g.Nodes[r.Node].Version)
		}
		sort.Strings(reqs)
		if len(reqs) > 0 {
			line += " -> " + strings.Join(reqs, ", ")
		}
		out = append(out, line)
	}
	sort.Strings(out)
	return out
}

// TestGradleGraph estimates Gradle trees from the build scripts and the
// POMs, with no Gradle (or anything else) on PATH: the highest version
// asked for wins, a module that moves drops what only its old version
// asked for, platforms raise versions, exclusions apply below their
// dependency, and project dependencies bring their own declarations.
func TestGradleGraph(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	repo, srv := newMemRepo(t)
	repo.pom("com.example", "alpha", "1.2", deps(
		dep("com.example:beta:1.4"),
		dep("com.example:delta:1.1", "<optional>true</optional>"),
		dep("com.example:gamma:1.0", "<exclusions><exclusion><groupId>com.example</groupId><artifactId>epsilon</artifactId></exclusion></exclusions>"),
		dep("com.example:tester:1.0", "<scope>test</scope>"),
	))
	repo.pom("com.example", "beta", "1.4", deps(dep("com.example:zeta:1.0")))
	repo.pom("com.example", "beta", "1.5", deps(dep("com.example:delta:1.0")))
	repo.pom("com.example", "gamma", "1.0", deps(dep("com.example:epsilon:1.0")))
	repo.pom("com.example", "epsilon", "1.0", "")
	repo.pom("com.example", "zeta", "1.0", "")
	repo.pom("com.example", "delta", "1.0", "")
	repo.pom("com.example", "delta", "1.2", "")
	repo.pom("com.example", "bom", "1.0", "<packaging>pom</packaging><dependencyManagement>"+deps(dep("com.example:managed:3.0"), dep("com.example:delta:1.2"))+"</dependencyManagement>")
	repo.pom("com.example", "managed", "3.0", "")
	for _, v := range []string{"1.0", "1.5", "2.0"} {
		repo.pom("com.example", "ranged", v, "")
	}
	repo.pom("com.example", "rel", "1.0", "")
	root := writeTree(t, map[string]string{
		"settings.gradle.kts": `dependencyResolutionManagement { repositories { mavenCentral() } }
include("app", "lib", "android", "locked")`,
		"app/build.gradle.kts": `plugins { java }
dependencies {
    implementation("com.example:alpha:1.2")
    implementation(project(":lib"))
    implementation(platform("com.example:bom:1.0"))
    implementation("com.example:managed")
    runtimeOnly("com.example:ranged:1.+")
    testImplementation("com.example:tester:1.0")
    compileOnly("com.example:compileonly:1.0")
}
`,
		"lib/build.gradle.kts": "plugins { `java-library` }\ndependencies { api(\"com.example:beta:1.5\") }\n",
		"android/build.gradle.kts": `plugins { id("com.android.library") }
dependencies {
    implementation(projects.lib)
    releaseImplementation("com.example:rel:1.0")
    debugImplementation("com.example:dbg:1.0")
}
`,
		"locked/build.gradle.kts": "plugins { java }\n",
		"locked/gradle.lockfile":  "# comment\ncom.example:beta:1.5=compileClasspath,runtimeClasspath\ncom.example:delta:1.0=runtimeClasspath\nempty=annotationProcessor\n",
	})
	a := New(Options{HTTP: srv.Client(), Central: srv.URL, MavenSettings: filepath.Join(t.TempDir(), "none.xml")})
	projects := loadTree(t, a, root)
	g, err := a.Graph(context.Background(), findProject(t, projects, "app"))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		":lib@* -> com.example:beta@1.5",
		"com.example:alpha@1.2* -> com.example:beta@1.5, com.example:gamma@1.0",
		"com.example:beta@1.5 -> com.example:delta@1.2",
		"com.example:bom@1.0*",
		"com.example:delta@1.2",
		"com.example:gamma@1.0",
		"com.example:managed@3.0*",
		"com.example:ranged@1.5*",
	}
	if got := describeGraph(g); !slices.Equal(got, want) {
		t.Errorf("graph\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if g.From != "build.gradle.kts and POM files" || !g.Approximate {
		t.Errorf("From = %q, Approximate = %v", g.From, g.Approximate)
	}
	// Each edge keeps the version its dependent asked for: alpha asks for
	// beta 1.4, which the project's 1.5 raised.
	var specs []string
	for _, n := range g.Nodes {
		for _, e := range n.Requires {
			specs = append(specs, n.Name+" -> "+g.Nodes[e.Node].Name+" "+e.Spec)
		}
	}
	slices.Sort(specs)
	wantSpecs := []string{
		":lib -> com.example:beta 1.5",
		"com.example:alpha -> com.example:beta 1.4",
		"com.example:alpha -> com.example:gamma 1.0",
		"com.example:beta -> com.example:delta 1.0",
	}
	if !slices.Equal(specs, wantSpecs) {
		t.Errorf("edge specs\n%s\nwant\n%s", strings.Join(specs, "\n"), strings.Join(wantSpecs, "\n"))
	}

	ag, err := a.Graph(context.Background(), findProject(t, projects, "android"))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := describeGraph(ag), []string{":lib@* -> com.example:beta@1.5", "com.example:beta@1.5 -> com.example:delta@1.0", "com.example:delta@1.0", "com.example:rel@1.0*"}; !slices.Equal(got, want) {
		t.Errorf("Android graph\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}

	lg, err := a.Graph(context.Background(), findProject(t, projects, "locked"))
	if err != nil {
		t.Fatal(err)
	}
	if got := describeGraph(lg); !slices.Equal(got, []string{"com.example:beta@1.5 -> com.example:delta@1.0", "com.example:delta@1.0"}) || lg.From != "gradle.lockfile and POM files" || lg.Approximate {
		t.Errorf("lockfile graph %v from %s, approximate %v", got, lg.From, lg.Approximate)
	}
}

// TestGradleGraphSpringDependencyManagement follows the Spring
// dependency-management plugin: Spring Boot's BOM, at the Boot plugin's
// version, sets every module's version but one the project declares, and
// its exclusions; Boot's plugin puts developmentOnly on the runtime
// classpath.
func TestGradleGraphSpringDependencyManagement(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	repo, srv := newMemRepo(t)
	repo.pom("org.springframework.boot", "spring-boot-dependencies", "3.0.0", "<packaging>pom</packaging><dependencyManagement>"+
		deps(dep("org.springframework.boot:spring-boot-starter:3.0.0"), dep("com.example:delta:1.0"), dep("com.example:devtool:1.1"),
			dep("com.example:driver:2.0", "<exclusions><exclusion><groupId>com.example</groupId><artifactId>proto</artifactId></exclusion></exclusions>"))+"</dependencyManagement>")
	repo.pom("com.example", "driver", "2.0", deps(dep("com.example:proto:1.0")))
	repo.pom("com.example", "proto", "1.0", "")
	repo.pom("org.springframework.boot", "spring-boot-starter", "3.0.0", deps(dep("com.example:delta:1.2")))
	repo.pom("com.example", "delta", "1.0", "")
	repo.pom("com.example", "delta", "1.2", "")
	repo.pom("com.example", "devtool", "1.1", "")
	root := writeTree(t, map[string]string{
		"build.gradle": `plugins {
  id 'java'
  id 'org.springframework.boot' version '3.0.0'
  id 'io.spring.dependency-management' version '1.1.0'
}
repositories { mavenCentral() }
dependencies {
  implementation 'org.springframework.boot:spring-boot-starter'
  developmentOnly 'com.example:devtool:1.0'
  runtimeOnly 'com.example:driver'
  testImplementation 'com.example:tester:1.0'
}
`,
	})
	a := New(Options{HTTP: srv.Client(), Central: srv.URL, MavenSettings: filepath.Join(t.TempDir(), "none.xml")})
	p := loadTree(t, a, root)[0]
	g, err := a.Graph(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"com.example:delta@1.0",
		"com.example:devtool@1.0*",
		"com.example:driver@2.0*",
		"org.springframework.boot:spring-boot-starter@3.0.0* -> com.example:delta@1.0",
	}
	if got := describeGraph(g); !slices.Equal(got, want) {
		t.Errorf("graph\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// TestGradleGraphModuleMetadata reads modules published with Gradle Module
// Metadata from their .module files: the variant for the project's
// classpath (Android's for an Android project), the module it is available
// at, dependency constraints, and a dependency on a platform.
func TestGradleGraphModuleMetadata(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	repo, srv := newMemRepo(t)
	const marker = "<!-- do_not_remove: published-with-gradle-metadata -->"
	module := func(group, artifact, version, variants string) {
		repo.pom(group, artifact, version, marker)
		repo.files[strings.ReplaceAll(group, ".", "/")+"/"+artifact+"/"+version+"/"+artifact+"-"+version+".module"] =
			`{"formatVersion":"1.1","component":{"group":"` + group + `","module":"` + artifact + `","version":"` + version + `"},"variants":[` + variants + `]}`
	}
	runtime := func(platformType, extra string) string {
		return `{"name":"` + platformType + `Runtime","attributes":{"org.gradle.category":"library","org.gradle.usage":"java-runtime","org.jetbrains.kotlin.platform.type":"` + platformType + `"},` + extra + `}`
	}
	module("com.example", "kmp", "1.0", strings.Join([]string{
		`{"name":"metadataApiElements","attributes":{"org.gradle.category":"library","org.gradle.usage":"kotlin-metadata","org.jetbrains.kotlin.platform.type":"common"},"dependencies":[{"group":"com.example","module":"common","version":{"requires":"1.0"}}]}`,
		runtime("jvm", `"available-at":{"url":"../../kmp-jvm/1.0/kmp-jvm-1.0.module","group":"com.example","module":"kmp-jvm","version":"1.0"}`),
		runtime("androidJvm", `"available-at":{"url":"../../kmp-android/1.0/kmp-android-1.0.module","group":"com.example","module":"kmp-android","version":"1.0"}`),
	}, ","))
	module("com.example", "kmp-android", "1.0", strings.Join([]string{
		`{"name":"androidApiElements","attributes":{"org.gradle.category":"library","org.gradle.usage":"java-api","org.jetbrains.kotlin.platform.type":"androidJvm"},"dependencies":[{"group":"com.example","module":"apionly","version":{"requires":"1.0"}}]}`,
		runtime("androidJvm", `"dependencies":[{"group":"com.example","module":"lib","version":{"requires":"1.0"}},{"group":"com.example","module":"bom2","version":{"requires":"1.0"},"attributes":{"org.gradle.category":"platform"}}],"dependencyConstraints":[{"group":"com.example","module":"aligned","version":{"requires":"2.0"}},{"group":"com.example","module":"absent","version":{"requires":"5.0"}}]`),
	}, ","))
	module("com.example", "bom2", "1.0", `{"name":"platformRuntime","attributes":{"org.gradle.category":"platform","org.gradle.usage":"java-runtime"},"dependencyConstraints":[{"group":"com.example","module":"lib","version":{"requires":"1.1"}}]}`)
	repo.pom("com.example", "kmp-jvm", "1.0", deps(dep("com.example:plain:1.0")))
	repo.pom("com.example", "plain", "1.0", "")
	repo.pom("com.example", "lib", "1.0", "")
	repo.pom("com.example", "lib", "1.1", deps(dep("com.example:aligned:1.0")))
	repo.pom("com.example", "aligned", "1.0", "")
	repo.pom("com.example", "aligned", "2.0", "")
	root := writeTree(t, map[string]string{
		"settings.gradle.kts":      "dependencyResolutionManagement { repositories { mavenCentral() } }\ninclude(\"android\", \"jvm\")\n",
		"android/build.gradle.kts": "plugins { id(\"com.android.library\") }\ndependencies { implementation(\"com.example:kmp:1.0\") }\n",
		"jvm/build.gradle.kts":     "plugins { `java-library` }\ndependencies { implementation(\"com.example:kmp:1.0\") }\n",
	})
	a := New(Options{HTTP: srv.Client(), Central: srv.URL, MavenSettings: filepath.Join(t.TempDir(), "none.xml")})
	projects := loadTree(t, a, root)
	for name, want := range map[string][]string{
		"android": {
			"com.example:aligned@2.0",
			"com.example:bom2@1.0",
			"com.example:kmp-android@1.0 -> com.example:bom2@1.0, com.example:lib@1.1",
			"com.example:kmp@1.0* -> com.example:kmp-android@1.0",
			"com.example:lib@1.1 -> com.example:aligned@2.0",
		},
		"jvm": {
			"com.example:kmp-jvm@1.0 -> com.example:plain@1.0",
			"com.example:kmp@1.0* -> com.example:kmp-jvm@1.0",
			"com.example:plain@1.0",
		},
	} {
		g, err := a.Graph(context.Background(), findProject(t, projects, name))
		if err != nil {
			t.Fatal(err)
		}
		if got := describeGraph(g); !slices.Equal(got, want) {
			t.Errorf("%s graph\n%s\nwant\n%s", name, strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	}
}

func TestProjectAccessor(t *testing.T) {
	for path, want := range map[string]string{
		":lib":             "projects.lib",
		":core:data-sync":  "projects.core.dataSync",
		":feature:for_you": "projects.feature.forYou",
		":app-nia-catalog": "projects.appNiaCatalog",
	} {
		if got := projectAccessor(path); got != want {
			t.Errorf("projectAccessor(%q) = %q, want %q", path, got, want)
		}
	}
}
