//go:build integration

package maven

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/edit"
)

// gradleOracle is a fake repository with the universe published and a
// Gradle environment.
type gradleOracle struct {
	repo    *fakeM2
	url     string
	env     *gradleEnv
	adapter func(t *testing.T) *Adapter
}

func newGradleOracle(t *testing.T) *gradleOracle {
	t.Helper()
	requireTool(t, "gradle", "java")
	f, srv := newFakeM2(t, "")
	publishUniverse(f)
	o := &gradleOracle{repo: f, url: srv.URL + "/", env: newGradleEnv(t)}
	o.adapter = func(t *testing.T) *Adapter {
		return New(Options{HTTP: srv.Client(), OSV: quietOSV(t), MavenSettings: filepath.Join(t.TempDir(), "none.xml")})
	}
	return o
}

// kotlinBuild is a multi-project Kotlin DSL build with a version catalog;
// groovyBuild a single Groovy build with versions written inline.
func (o *gradleOracle) kotlinBuild(locking bool) map[string]string {
	lock := ""
	if locking {
		lock = "\ndependencyLocking {\n    lockAllConfigurations()\n    lockMode.set(LockMode.STRICT)\n}\n"
	}
	return map[string]string{
		"settings.gradle.kts": fmt.Sprintf(`rootProject.name = "demo"

dependencyResolutionManagement {
    repositories {
        maven {
            url = uri("%s")
            isAllowInsecureProtocol = true
        }
    }
}

include("app")
`, o.url),
		"gradle/libs.versions.toml": `[versions]
alpha = "1.0"

[libraries]
alpha = { module = "com.example:alpha", version.ref = "alpha" }
gamma = { module = "com.example:gamma", version = "3.0" }
`,
		"app/build.gradle.kts": `plugins {
    ` + "`java-library`" + `
}

dependencies {
    implementation(libs.alpha)
    testImplementation(libs.gamma)
}
` + lock,
	}
}

func (o *gradleOracle) groovyBuild() map[string]string {
	return map[string]string{
		"build.gradle": fmt.Sprintf(`plugins {
    id 'java'
}

repositories {
    maven {
        url '%s'
        allowInsecureProtocol = true
    }
}

dependencies {
    implementation 'com.example:alpha:1.0'
    testImplementation 'com.example:gamma:3.0'
}
`, o.url),
	}
}

// configurationFor is the classpath a configuration's dependencies reach.
func configurationFor(kind string) string {
	switch kind {
	case "testImplementation":
		return "testRuntimeClasspath"
	case "compileOnly":
		return "compileClasspath"
	}
	return "runtimeClasspath"
}

// topLevel lists the first-level entries of a "gradle dependencies" tree.
func topLevel(out string) []string {
	var entries []string
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "+--- ") || strings.HasPrefix(line, `\--- `) {
			entries = append(entries, strings.TrimSpace(line[5:]))
		}
	}
	return entries
}

func readAll(t *testing.T, root string, files map[string]string) map[string]string {
	t.Helper()
	out := map[string]string{}
	for rel := range files {
		data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatal(err)
		}
		out[rel] = string(data)
	}
	return out
}

// TestGradleAddAndRemoveAcceptedByGradle adds a library in every kind
// AddPlaces offers, to a Kotlin DSL build with a version catalog and a
// Groovy build without one, has Gradle resolve the configuration it lands
// in, then removes it and checks the build is byte-for-byte as before.
func TestGradleAddAndRemoveAcceptedByGradle(t *testing.T) {
	o := newGradleOracle(t)
	for _, build := range []string{"kotlin-catalog", "groovy"} {
		files := o.kotlinBuild(false)
		project, task := "app", ":app:dependencies"
		if build == "groovy" {
			files, project, task = o.groovyBuild(), "", "dependencies"
		}
		root := writeTree(t, files)
		a := o.adapter(t)
		var p ecosystem.Project
		for _, q := range loadTree(t, a, root) {
			if project == "" || q.Name == project {
				p = q
			}
		}
		kinds := ecosystem.PlaceKinds(a.AddPlaces(p))
		wantKinds := []string{"implementation", "api", "testImplementation", "compileOnly", "runtimeOnly"}
		if build == "groovy" {
			wantKinds = slices.Delete(wantKinds, 1, 2) // plain java has no api
		}
		if !slices.Equal(kinds, wantKinds) {
			t.Errorf("%s: AddPlaces = %v, want %v", build, kinds, wantKinds)
		}
		for _, kind := range kinds {
			t.Run(build+"/"+kind, func(t *testing.T) {
				changes, err := a.AddDependency(context.Background(), nil, p, "com.example:delta", "1.1", kind)
				if err != nil {
					t.Fatal(err)
				}
				apply(t, changes)
				out := o.env.mustGradle(t, root, "-q", task, "--configuration", configurationFor(kind))
				if !slices.Contains(topLevel(out), "com.example:delta:1.1") {
					var after []string
					for _, c := range changes {
						after = append(after, string(c.After))
					}
					t.Fatalf("Gradle's %s lacks com.example:delta:1.1:\n%s\n%s", configurationFor(kind), out, strings.Join(after, "\n----\n"))
				}
				var reloaded ecosystem.Project
				for _, q := range loadTree(t, a, root) {
					if q.Manifest == p.Manifest {
						reloaded = q
					}
				}
				idx := -1
				for i, d := range reloaded.Dependencies {
					if d.Name == "com.example:delta" && d.Kind == kind {
						idx = i
					}
				}
				if idx < 0 {
					t.Fatalf("guget does not read the added declaration back: %+v", reloaded.Dependencies)
				}
				changes, err = a.RemoveDependency(context.Background(), nil, reloaded, idx)
				if err != nil {
					t.Fatal(err)
				}
				apply(t, changes)
				if got := readAll(t, root, files); !mapsEqual(got, files) {
					for rel := range files {
						if got[rel] != files[rel] {
							t.Errorf("%s after add and remove:\n%s\nwant\n%s", rel, got[rel], files[rel])
						}
					}
				}
				out = o.env.mustGradle(t, root, "-q", task, "--configuration", configurationFor(kind))
				if slices.Contains(topLevel(out), "com.example:delta:1.1") {
					t.Errorf("Gradle still resolves delta after removal:\n%s", out)
				}
			})
		}
	}
}

func mapsEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

// TestGradleRemoveKeepsSharedCatalogEntry removes one of two declarations
// of a catalog library and checks the entry stays, then the other and
// checks the entry and its [versions] key go, with Gradle accepting the
// build each time.
func TestGradleRemoveKeepsSharedCatalogEntry(t *testing.T) {
	o := newGradleOracle(t)
	files := o.kotlinBuild(false)
	files["settings.gradle.kts"] = strings.Replace(files["settings.gradle.kts"], `include("app")`, `include("app", "lib")`, 1)
	files["lib/build.gradle.kts"] = "plugins {\n    java\n}\n\ndependencies {\n    implementation(libs.alpha)\n}\n"
	root := writeTree(t, files)
	a := o.adapter(t)
	for i, project := range []string{"app", "lib"} {
		p := findProject(t, loadTree(t, a, root), project)
		changes, err := a.RemoveDependency(context.Background(), nil, p, depIndex(t, p, "com.example:alpha"))
		if err != nil {
			t.Fatal(err)
		}
		apply(t, changes)
		catalog, _ := os.ReadFile(filepath.Join(root, "gradle", "libs.versions.toml"))
		switch i {
		case 0:
			if len(changes) != 1 || !strings.Contains(string(catalog), "alpha = {") {
				t.Fatalf("the catalog entry lib still uses was removed:\n%s", catalog)
			}
		case 1:
			want := "[versions]\n\n[libraries]\ngamma = { module = \"com.example:gamma\", version = \"3.0\" }\n"
			if string(catalog) != want {
				t.Fatalf("catalog after removing its last use:\n%s\nwant\n%s", catalog, want)
			}
		}
		o.env.mustGradle(t, root, "-q", ":app:dependencies", ":lib:dependencies", "--configuration", "runtimeClasspath")
	}
}

var latestLine = regexp.MustCompile(`(?m)^LATEST (\S+) (\S+)$`)

// TestGradleUpdateTargetMatchesDynamicVersion compares the newest version
// Assess offers with what Gradle resolves for the dynamic version + when told to
// reject prerelease qualifiers, as guget does for a stable version.
func TestGradleUpdateTargetMatchesDynamicVersion(t *testing.T) {
	o := newGradleOracle(t)
	files := o.groovyBuild()
	files["build.gradle"] = strings.Replace(files["build.gradle"], "    testImplementation 'com.example:gamma:3.0'\n",
		"    testImplementation 'com.example:gamma:3.0'\n    implementation 'com.example:beta:1.0'\n    implementation 'com.example:delta:1.1'\n", 1)
	root := writeTree(t, files)
	a := o.adapter(t)
	projects := loadTree(t, a, root)
	got := ecosystem.AssessAll(context.Background(), a, projects)

	probe := files["build.gradle"] + `
tasks.register('latest') {
    def names = ['com.example:alpha', 'com.example:beta', 'com.example:gamma', 'com.example:delta']
    def confs = names.collect { name ->
        def c = configurations.detachedConfiguration(dependencies.create(name + ':+'))
        c.transitive = false
        c.resolutionStrategy.componentSelection.all { sel ->
            if (sel.candidate.version ==~ /(?i).*-(alpha|beta|m|rc|cr|snapshot)[0-9.-]*/) {
                sel.reject('prerelease')
            }
        }
        [name, c]
    }
    doLast {
        confs.each { pair ->
            def r = pair[1].incoming.resolutionResult.root.dependencies.first()
            if (r.hasProperty('failure')) {
                throw r.failure
            }
            println "LATEST ${pair[0]} ${r.selected.moduleVersion.version}"
        }
    }
}
`
	if err := os.WriteFile(filepath.Join(root, "build.gradle"), []byte(probe), 0o644); err != nil {
		t.Fatal(err)
	}
	out := o.env.mustGradle(t, root, "-q", "--no-configuration-cache", "latest")
	tool := map[string]string{}
	// Gradle ends lines with CRLF on Windows.
	for _, m := range latestLine.FindAllStringSubmatch(strings.ReplaceAll(out, "\r\n", "\n"), -1) {
		tool[m[1]] = m[2]
	}
	if len(tool) != 4 {
		t.Fatalf("Gradle printed %v\n%s", tool, out)
	}
	for j, dep := range projects[0].Dependencies {
		res := got[0][j]
		if res.Err != "" {
			t.Fatalf("%s: %s", dep.Name, res.Err)
		}
		if got := offeredLatest(dep, res); got != tool[dep.Name] {
			t.Errorf("%s: guget offers %s, Gradle's + %s", dep.Name, got, tool[dep.Name])
		}
	}
}

// TestGradleGraphMatchesGradle estimates the graph of a build without
// locking and compares it with the tree Gradle prints, then turns locking
// on and checks the lockfile graph lists the same modules.
func TestGradleGraphMatchesGradle(t *testing.T) {
	o := newGradleOracle(t)
	files := o.kotlinBuild(false)
	files["gradle/libs.versions.toml"] = strings.Replace(files["gradle/libs.versions.toml"], `alpha = "1.0"`, `alpha = "1.2"`, 1)
	root := writeTree(t, files)
	a := o.adapter(t)
	p := findProject(t, loadTree(t, a, root), "app")
	g, err := a.Graph(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	if g.From != "build.gradle.kts and POM files" || !g.Approximate {
		t.Errorf("From = %q, Approximate = %v", g.From, g.Approximate)
	}
	want := parseGradleTree([]byte(o.env.mustGradle(t, root, "-q", ":app:dependencies", "--configuration", "runtimeClasspath")))
	if got, wantDesc := describeGraph(g), describeGraph(want); !slices.Equal(got, wantDesc) {
		t.Errorf("guget\n%s\ngradle\n%s", strings.Join(got, "\n"), strings.Join(wantDesc, "\n"))
	}
	var nodes []string
	for _, n := range g.Nodes {
		nodes = append(nodes, n.Name+":"+n.Version)
	}
	sort.Strings(nodes)
	// alpha 1.2 needs beta 1.5 (from a property) and, optionally, delta
	// 1.1, which does not reach a consumer; beta needs delta 1.0.
	if want := []string{"com.example:alpha:1.2", "com.example:beta:1.5", "com.example:delta:1.0"}; !slices.Equal(nodes, want) {
		t.Errorf("nodes = %v, want %v", nodes, want)
	}

	locked := o.kotlinBuild(true)
	locked["gradle/libs.versions.toml"] = files["gradle/libs.versions.toml"]
	root = writeTree(t, locked)
	o.env.mustGradle(t, root, "-q", ":app:dependencies", "--write-locks")
	p = findProject(t, loadTree(t, a, root), "app")
	if p.Lockfile == "" {
		t.Fatal("no gradle.lockfile written")
	}
	lg, err := a.Graph(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	var lockNodes []string
	for _, n := range lg.Nodes {
		lockNodes = append(lockNodes, n.Name+":"+n.Version)
	}
	sort.Strings(lockNodes)
	// The lockfile covers every configuration: the test classpath adds
	// gamma.
	wantLocked := append(slices.Clone(nodes), "com.example:gamma:3.0")
	sort.Strings(wantLocked)
	if !slices.Equal(lockNodes, wantLocked) || lg.From != "gradle.lockfile and POM files" || lg.Approximate {
		t.Errorf("lockfile graph %v from %q (approximate %v), want %v", lockNodes, lg.From, lg.Approximate, wantLocked)
	}
}

// TestGradleLockfileRefreshAfterEdits changes a locked build with
// UpdateVersion, AddDependency, and RemoveDependency, runs refreshCommands
// after each, and has Gradle resolve in strict lock mode.
func TestGradleLockfileRefreshAfterEdits(t *testing.T) {
	o := newGradleOracle(t)
	root := writeTree(t, o.kotlinBuild(true))
	o.env.mustGradle(t, root, "-q", ":app:dependencies", "--write-locks")
	a := o.adapter(t)
	run := func(p ecosystem.Project, changed []int) {
		t.Helper()
		cmds, ok := a.refreshCommands(p, changed)
		if !ok {
			t.Fatal("no refresh command")
		}
		for _, c := range cmds {
			if _, err := o.env.runner()(context.Background(), c); err != nil {
				t.Fatal(err)
			}
		}
		// Strict lock mode fails resolution when the lockfile is stale.
		o.env.mustGradle(t, root, "-q", ":app:dependencies")
	}
	lockHas := func(want string) bool {
		data, _ := os.ReadFile(filepath.Join(root, "app", "gradle.lockfile"))
		return strings.Contains(string(data), want+"=")
	}

	p := findProject(t, loadTree(t, a, root), "app")
	i := depIndex(t, p, "com.example:alpha")
	change, err := manifestChange(a.UpdateVersion(context.Background(), nil, p, i, "1.2"))
	if err != nil {
		t.Fatal(err)
	}
	apply(t, []edit.Change{change})
	p = findProject(t, loadTree(t, a, root), "app")
	run(p, []int{depIndex(t, p, "com.example:alpha")})
	if !lockHas("com.example:alpha:1.2") {
		t.Error("lockfile does not lock alpha 1.2")
	}

	changes, err := a.AddDependency(context.Background(), nil, p, "com.example:delta", "1.1", "runtimeOnly")
	if err != nil {
		t.Fatal(err)
	}
	apply(t, changes)
	p = findProject(t, loadTree(t, a, root), "app")
	run(p, []int{depIndex(t, p, "com.example:delta")})
	if !lockHas("com.example:delta:1.1") {
		t.Error("lockfile does not lock the added delta 1.1")
	}

	changes, err = a.RemoveDependency(context.Background(), nil, p, depIndex(t, p, "com.example:delta"))
	if err != nil {
		t.Fatal(err)
	}
	apply(t, changes)
	p = findProject(t, loadTree(t, a, root), "app")
	run(p, nil)
	if lockHas("com.example:delta:1.1") {
		t.Error("lockfile still locks the removed delta 1.1")
	}
}
