package maven

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/edit"
)

func TestGradleCompare(t *testing.T) {
	// Each version is lower than the next, in Gradle's order.
	ordered := []string{
		"1.0-dev", "1.0.a", "1.0-alpha", "1.0-beta", "1.0-rc", "1.0-snapshot", "1.0-final", "1.0-ga", "1.0-release", "1.0-sp",
		"1.0", "1.0.0", "1.0.1", "1.1", "1.10", "2.0-a", "2.0",
	}
	for i := range ordered {
		for j := range ordered {
			want := sign(i - j)
			if got := gradleCompare(ordered[i], ordered[j]); got != want {
				t.Errorf("gradleCompare(%q, %q) = %d, want %d", ordered[i], ordered[j], got, want)
			}
		}
	}
	for _, same := range [][2]string{{"1.0-beta", "1.0.beta"}, {"1_0", "1.0"}, {"1a", "1.a"}} {
		if gradleCompare(same[0], same[1]) != 0 {
			t.Errorf("gradleCompare(%q, %q) != 0", same[0], same[1])
		}
	}
}

func TestGradleSelector(t *testing.T) {
	cases := []struct {
		text     string
		accepts  []string
		rejects  []string
		dynamic  bool
		refusing bool
	}{
		{text: "1.0", accepts: []string{"1.0"}, rejects: []string{"1.0.0", "1.1"}},
		{text: "1.+", accepts: []string{"1.0", "1.9.9", "1.a"}, rejects: []string{"2.0", "10.0"}, dynamic: true},
		{text: "+", accepts: []string{"0.1", "9"}, dynamic: true},
		{text: "[1.0,2.0)", accepts: []string{"1.0", "1.9"}, rejects: []string{"0.9", "2.0", "2.0-beta"}, dynamic: true},
		{text: "[1.0,2.0]", accepts: []string{"2.0"}, rejects: []string{"2.0.1"}, dynamic: true},
		{text: "(,1.0]", accepts: []string{"0.1", "1.0"}, rejects: []string{"1.0.1"}, dynamic: true},
		{text: "[1.0,)", accepts: []string{"1.0", "99"}, rejects: []string{"0.9"}, dynamic: true},
		{text: "latest.release", accepts: []string{"1.0"}, dynamic: true},
		{text: "", refusing: true},
		{text: "1.0!!", refusing: true},
		{text: "[1.0,2.0),[3.0,4.0)", refusing: true},
		{text: "latest.milestone", refusing: true},
	}
	for _, c := range cases {
		sel, ok := parseGradleSelector(c.text)
		if ok == c.refusing {
			t.Errorf("parseGradleSelector(%q) ok = %v", c.text, ok)
			continue
		}
		if !ok {
			continue
		}
		if sel.dynamic() != c.dynamic {
			t.Errorf("%q: dynamic = %v", c.text, sel.dynamic())
		}
		for _, v := range c.accepts {
			if !sel.accepts(v) {
				t.Errorf("%q rejects %s", c.text, v)
			}
		}
		for _, v := range c.rejects {
			if sel.accepts(v) {
				t.Errorf("%q accepts %s", c.text, v)
			}
		}
	}
}

func TestParseGradleLock(t *testing.T) {
	for _, c := range []struct{ data, why string }{
		{"com.ex:a:1.0=compileClasspath\ncom.ex:a:1.1=compileClasspath\nempty=\n", "it locks com.ex:a twice in compileClasspath"},
		{"com.ex:a:1.0=compileClasspath=x\nempty=\n", "it has a line Gradle does not read"},
	} {
		_, err := parseGradleLock([]byte(c.data))
		if why, _ := refusalOf(err); !strings.HasPrefix(why, c.why) {
			t.Errorf("parseGradleLock(%q): %v, want %q", c.data, err, c.why)
		}
	}
}

func TestGradleLockHeader(t *testing.T) {
	if got := gradleLockHeader("9.6.0", ":app"); len(got) != 4 || got[3] != "# To regenerate this file, run: ./gradlew :app:dependencies --write-locks" {
		t.Errorf("9.6.0: %q", got)
	}
	if got := gradleLockHeader("9.5.1", ":"); len(got) != 3 {
		t.Errorf("9.5.1: %q", got)
	}
}

// lockBuild loads the first scenario's build with its lockfile and the
// wrapper of version, from a repository it serves.
func lockBuild(t *testing.T, sc lockScenario, version, lock string) (*Adapter, []ecosystem.Project, string, func(rel, content string) edit.Change) {
	t.Helper()
	repo := newLockRepo(sc.repo, sc.repo1)
	srv := httptest.NewServer(repo)
	t.Cleanup(srv.Close)
	dir := t.TempDir()
	writeLockBuild(t, dir, sc.files, srv.URL+"/", version)
	lockPath := filepath.Join(dir, "gradle.lockfile")
	if lock != "" {
		if err := os.WriteFile(lockPath, []byte(lock), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	a := New(Options{HTTP: srv.Client(), MavenSettings: filepath.Join(t.TempDir(), "none.xml"), GradleUserHome: t.TempDir()})
	projects := loadTree(t, a, dir)
	change := func(rel, content string) edit.Change {
		path := filepath.Join(dir, filepath.FromSlash(rel))
		before, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		c, err := edit.NewChange(path, before, []byte(strings.ReplaceAll(content, "{{repo}}", srv.URL+"/")))
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	return a, projects, lockPath, change
}

func TestGradleLockRefusals(t *testing.T) {
	sc := lockScenarios[0] // version-edit
	edited := groovyBuild("java", "implementation 'com.ex:alpha:1.1'", "testImplementation 'com.ex:gamma:3.0'")
	golden, err := os.ReadFile(filepath.Join("testdata", "gradlelock", sc.name, "9.9.4", "lock0"))
	if err != nil {
		t.Fatal(err)
	}
	t.Run("never creates", func(t *testing.T) {
		a, _, lockPath, change := lockBuild(t, sc, "9.9.4", "")
		c, _, ok, why, err := a.WriteLock(context.Background(), lockPath, []edit.Change{change("build.gradle", edited)}, sc.moves)
		if ok || why != "" || err != nil || c.Path != "" {
			t.Fatalf("WriteLock = %v, %q, %v, %q", ok, why, err, c.Path)
		}
	})
	for _, c := range []struct {
		name, version, lock string
		moves               []ecosystem.LockMove
		why                 string
	}{
		{"edited lock", "9.9.4", strings.Replace(string(golden), "com.ex:beta:1.0", "com.ex:beta:0.9", 1), sc.moves, "guget's resolution of compileClasspath differs from it"},
		{"Gradle 7.5", "7.5.1", string(golden), sc.moves, "guget writes the lockfiles of Gradle 7.6 to 9, not 7.5.1"},
		{"Gradle 10", "10.0.0", string(golden), sc.moves, "guget writes the lockfiles of Gradle 7.6 to 9, not 10.0.0"},
		{"pre-release", "9.10.0-rc-1", string(golden), sc.moves, "Gradle 9.10.0-rc-1 is a pre-release"},
		{"move held", "9.9.4", string(golden), []ecosystem.LockMove{{Name: "com.ex:alpha", Version: "1.2"}}, "Gradle would lock com.ex:alpha at 1.1"},
		{"plugin move", "9.9.4", string(golden), []ecosystem.LockMove{{Name: "java", Version: "1"}}, "plugin java moves"},
		{"unknown configuration", "9.9.4", string(golden) + "com.ex:x:1.0=jmh\n", sc.moves, "it locks jmh, which guget does not resolve"},
	} {
		t.Run(c.name, func(t *testing.T) {
			a, _, lockPath, change := lockBuild(t, sc, c.version, c.lock)
			_, _, ok, why, err := a.WriteLock(context.Background(), lockPath, []edit.Change{change("build.gradle", edited)}, c.moves)
			if ok || err != nil || !strings.HasPrefix(why, c.why) {
				t.Fatalf("WriteLock = %v, %q, %v; want %q", ok, why, err, c.why)
			}
		})
	}
	t.Run("no wrapper", func(t *testing.T) {
		a, _, lockPath, change := lockBuild(t, sc, "", string(golden))
		_, _, ok, why, _ := a.WriteLock(context.Background(), lockPath, []edit.Change{change("build.gradle", edited)}, sc.moves)
		if ok || why != "the build has no Gradle wrapper naming its Gradle version" {
			t.Fatalf("WriteLock = %v, %q", ok, why)
		}
	})
}

func TestUpdateVersionLockMoves(t *testing.T) {
	sc := lockScenarios[1] // dynamic-refresh
	golden, err := os.ReadFile(filepath.Join("testdata", "gradlelock", sc.name, "9.9.4", "lock0"))
	if err != nil {
		t.Fatal(err)
	}
	a, projects, _, _ := lockBuild(t, sc, "9.9.4", string(golden))
	p := projects[0]
	for i, d := range p.Dependencies {
		if d.Name != "com.ex:dyn" {
			continue
		}
		u, err := a.UpdateVersion(context.Background(), nil, p, i, "1.1")
		if err != nil {
			t.Fatal(err)
		}
		if len(u.Lock) != 1 || u.Lock[0] != (ecosystem.LockMove{Name: "com.ex:dyn", Version: "1.1", Refresh: true}) {
			t.Errorf("Lock = %+v", u.Lock)
		}
		return
	}
	t.Fatal("com.ex:dyn not loaded")
}

func TestGaveWay(t *testing.T) {
	lock, err := parseGradleLock([]byte("com.ex:alpha:1.0=compileClasspath\ncom.ex:beta:1.0=compileClasspath\ncom.ex:gamma:1.0=compileClasspath\ncom.ex:same:1.0=compileClasspath\nempty=\n"))
	if err != nil {
		t.Fatal(err)
	}
	now := map[string]map[string]string{"compileClasspath": {"com.ex:alpha": "1.1", "com.ex:gamma": "1.1", "com.ex:same": "1.0", "com.ex:new": "1.0"}}
	got := gaveWay(lock, now, map[string]bool{"com.ex:gamma": true})
	if want := []string{"com.ex:alpha"}; !slices.Equal(got, want) {
		t.Errorf("gaveWay = %q, want %q", got, want)
	}
}
