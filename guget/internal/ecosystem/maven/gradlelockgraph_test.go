package maven

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// lockedNodes are the module versions lock locks, sorted.
func lockedNodes(lock string) []string {
	var out []string
	for _, entries := range readLockConfs(lock) {
		for key, v := range entries {
			out = append(out, key+"@"+v)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func graphNodes(g ecosystem.Graph) []string {
	var out []string
	for _, n := range g.Nodes {
		if !n.Local {
			out = append(out, n.Name+"@"+n.Version)
		}
	}
	slices.Sort(out)
	return out
}

// graphDiffers are the scenarios whose outdated lockfile gives another
// graph than Gradle's, all builds the lock writer refuses, so that the
// estimate answers: it reads neither strict versions, single tasks' Java
// versions, nor test fixtures.
var graphDiffers = []string{"refuse-strictly", "jvm-release-main-only", "refuse-test-fixtures"}

// TestLockedGraphMatchesGradle: with the lockfile Gradle writes for a
// build, the graph is that lockfile's; with one from before an edit, it
// has what Gradle locks after it.
func TestLockedGraphMatchesGradle(t *testing.T) {
	outdated := 0
	for _, sc := range lockScenarios {
		golden := func(name string) string {
			data, _ := os.ReadFile(filepath.Join("testdata", "gradlelock", sc.name, "9.9.4", name))
			return string(data)
		}
		if golden("lock0") == "" {
			continue
		}
		load := func(t *testing.T, files map[string]string, lock string) (*Adapter, ecosystem.Project) {
			srv := httptest.NewServer(newLockRepo(sc.repo, sc.repo1))
			t.Cleanup(srv.Close)
			dir := t.TempDir()
			files = maps.Clone(files)
			files[sc.lockPath()] = lock
			writeLockBuild(t, dir, files, srv.URL+"/", "9.9.4")
			a := New(Options{HTTP: srv.Client(), Central: srv.URL + "/", Google: srv.URL + "/", MavenSettings: filepath.Join(t.TempDir(), "none.xml"), GradleUserHome: t.TempDir()})
			for _, p := range loadTree(t, a, dir) {
				if p.Lockfile == filepath.Join(dir, filepath.FromSlash(sc.lockPath())) {
					return a, p
				}
			}
			t.Fatal("no project has the lockfile")
			return nil, ecosystem.Project{}
		}
		check := func(t *testing.T, a *Adapter, p ecosystem.Project, want string) {
			t.Helper()
			g, err := a.Graph(context.Background(), p)
			if err != nil {
				t.Fatal(err)
			}
			if got, want := graphNodes(g), lockedNodes(want); !slices.Equal(got, want) {
				t.Errorf("got  %q\nwant %q", got, want)
			}
			if g.Outdated != "" || g.Approximate != (p.LockOutdated != "") {
				t.Errorf("outdated %q, approximate %v", g.Outdated, g.Approximate)
			}
		}
		t.Run(sc.name+"/current", func(t *testing.T) {
			a, p := load(t, sc.files, golden("lock0"))
			if p.LockOutdated != "" {
				t.Errorf("outdated: %s", p.LockOutdated)
			}
			check(t, a, p, golden("lock0"))
			p.LockOutdated = "again"
			check(t, a, p, golden("lock0"))
		})
		if golden("lock1") == "" || slices.Contains(graphDiffers, sc.name) {
			continue
		}
		t.Run(sc.name+"/outdated", func(t *testing.T) {
			files := maps.Clone(sc.files)
			maps.Copy(files, sc.after)
			a, p := load(t, files, golden("lock1"))
			if p.LockOutdated != "" {
				t.Errorf("Gradle's own lockfile is outdated: %s", p.LockOutdated)
			}
			a, p = load(t, files, golden("lock0"))
			if p.LockOutdated == "" {
				return
			}
			outdated++
			t.Log(strings.TrimPrefix(p.LockOutdated, "gradle.lockfile is out of date: "))
			check(t, a, p, golden("lock1"))
		})
	}
	if outdated == 0 {
		t.Error("no scenario leaves the lockfile outdated")
	}
}

// TestGradleLockOutdated: what edits the locks no longer fit, and what the
// lockfile alone cannot tell.
func TestGradleLockOutdated(t *testing.T) {
	const lock = "com.ex:alpha:1.0=compileClasspath,runtimeClasspath\ncom.ex:beta:1.5=compileClasspath,runtimeClasspath\ncom.ex:tool:1.0=runtimeClasspath\nempty=annotationProcessor\n"
	build := func(extra string, deps ...string) string { return groovyBuild("java", deps...) + extra }
	const alpha, beta, tool = "implementation 'com.ex:alpha:1.0'", "implementation 'com.ex:beta:1.5'", "runtimeOnly 'com.ex:tool:1.0'"
	tests := map[string]struct {
		build, want string
	}{
		"fits":            {build("", alpha, beta, tool), ""},
		"raised by other": {build("", alpha, "implementation 'com.ex:beta:1.0'", tool), ""},
		"removed":         {build("", alpha), ""},
		"added":           {build("", alpha, beta, tool, "implementation 'com.ex:new:1.0'"), "it lacks com.ex:new"},
		"moved":           {build("", alpha, "implementation 'com.ex:beta:2.0'"), "it has com.ex:beta 1.5, not 2.0"},
		"other range":     {build("", "implementation 'com.ex:alpha:[2.0,3.0)'"), "it has com.ex:alpha 1.0, not [2.0,3.0)"},
		"range that fits": {build("", "implementation 'com.ex:alpha:1.+'"), ""},
		"not locked":      {build("", alpha, "testImplementation 'com.ex:new:1.0'"), ""},
		"a constraint":    {build("", alpha, "constraints { implementation 'com.ex:new:1.0' }"), ""},
		"forced":          {build("configurations.all { resolutionStrategy { force 'com.ex:beta:1.5' } }\n", "implementation 'com.ex:beta:2.0'"), ""},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			_, projects, _, _ := lockBuild(t, lockScenario{files: map[string]string{"settings.gradle": groovySettings, "build.gradle": tc.build}}, "9.9.4", lock)
			want := tc.want
			if want != "" {
				want = "gradle.lockfile is out of date: " + want
			}
			if got := projects[0].LockOutdated; got != want {
				t.Errorf("got %q, want %q", got, want)
			}
		})
	}
}

// TestGradleGraphOffline: with no repository answering, a current lockfile
// still names what it locks, and an outdated one is shown as it was.
func TestGradleGraphOffline(t *testing.T) {
	const lock = "com.ex:alpha:1.0=compileClasspath,runtimeClasspath\ncom.ex:beta:1.5=compileClasspath,runtimeClasspath\nempty=\n"
	want := []string{"com.ex:alpha@1.0", "com.ex:beta@1.5"}
	for spec, outdated := range map[string]string{"1.0": "", "2.0": "gradle.lockfile is out of date: it has com.ex:alpha 1.0, not 2.0; guget cannot resolve it: "} {
		a, projects, _, _ := lockBuild(t, lockScenario{files: groovyFiles("implementation 'com.ex:alpha:" + spec + "'")}, "9.9.4", lock)
		g, err := a.Graph(context.Background(), projects[0])
		if err != nil {
			t.Fatal(err)
		}
		if got := graphNodes(g); !slices.Equal(got, want) || !strings.HasPrefix(g.Outdated, outdated) || (outdated == "") != (g.Outdated == "") {
			t.Errorf("%s: %q, outdated %q", spec, got, g.Outdated)
		}
		if outdated == "" && g.Incomplete == "" {
			t.Error("Incomplete is empty")
		}
	}
}

// TestGraphReadsLocalFiles: what the project's tool has downloaded is not
// asked for again.
func TestGraphReadsLocalFiles(t *testing.T) {
	const pom = `<project><modelVersion>4.0.0</modelVersion><groupId>com.ex</groupId><artifactId>%s</artifactId><version>1.0</version>%s</project>`
	alpha := fmt.Sprintf(pom, "alpha", pomDeps(pomDep("com.ex", "beta", "1.0")))
	beta := fmt.Sprintf(pom, "beta", "")
	want := []string{"com.ex:alpha@1.0", "com.ex:beta@1.0"}
	t.Run("gradle", func(t *testing.T) {
		dir, home := t.TempDir(), t.TempDir()
		cache := "caches/modules-2/files-2.1/com.ex/"
		writeLockBuild(t, home, map[string]string{cache + "alpha/1.0/0a1b/alpha-1.0.pom": alpha, cache + "beta/1.0/2c3d/beta-1.0.pom": beta}, "", "")
		writeLockBuild(t, dir, groovyFiles("implementation 'com.ex:alpha:1.0'"), "https://repo.test/", "9.9.4")
		a := New(Options{HTTP: unreachable(), MavenSettings: filepath.Join(home, "settings.xml"), GradleUserHome: home})
		checkGraph(t, a, loadTree(t, a, dir)[0], want)
	})
	t.Run("maven", func(t *testing.T) {
		dir, home := t.TempDir(), t.TempDir()
		writeLockBuild(t, home, map[string]string{"repository/com/ex/alpha/1.0/alpha-1.0.pom": alpha, "repository/com/ex/beta/1.0/beta-1.0.pom": beta}, "", "")
		writeLockBuild(t, dir, map[string]string{"pom.xml": fmt.Sprintf(pom, "app", pomDeps(pomDep("com.ex", "alpha", "1.0")))}, "", "")
		a := New(Options{HTTP: unreachable(), MavenSettings: filepath.Join(home, "settings.xml"), GradleUserHome: home})
		checkGraph(t, a, loadTree(t, a, dir)[0], want)
	})
}

func unreachable() *http.Client {
	return &http.Client{Transport: roundTrip(func(*http.Request) (*http.Response, error) { return nil, errors.New("no network") })}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func checkGraph(t *testing.T, a *Adapter, p ecosystem.Project, want []string) {
	t.Helper()
	g, err := a.Graph(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	if got := graphNodes(g); !slices.Equal(got, want) || g.Incomplete != "" {
		t.Errorf("got %q, want %q, incomplete %q", got, want, g.Incomplete)
	}
}

// TestGradleSubprojectsInherit: what the root script gives its subprojects
// is theirs, not the root's.
func TestGradleSubprojectsInherit(t *testing.T) {
	sc := lockScenario{repo: lockBase, files: map[string]string{
		"settings.gradle":  groovySettings + "include 'app'\n",
		"build.gradle":     groovyBuild("java", "implementation 'com.ex:beta:1.0'") + "subprojects {\n    dependencies {\n        implementation 'com.ex:gamma:3.0'\n    }\n}\n",
		"app/build.gradle": groovyBuild("java", "constraints { implementation 'com.ex:delta:1.0' }"),
	}}
	a, projects, _, _ := lockBuild(t, sc, "9.9.4", "")
	for _, p := range projects {
		want := []string{"com.ex:beta@1.0"}
		if p.WorkspaceRoot != "" {
			want = []string{"com.ex:delta@1.0", "com.ex:gamma@3.0"}
		}
		checkGraph(t, a, p, want)
	}
}
