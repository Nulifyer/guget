//go:build integration

package maven

// The oracle tests run the real Maven and Gradle against a Maven repository
// served from httptest, and compare what they do with what guget does.
//
// Maven is pointed at the fake repository by a settings.xml mirror of every
// repository (mirrorOf *), with a fresh -Dmaven.repo.local, so it reaches
// no other host. The Maven plugins the tests run (maven-dependency-plugin
// and versions-maven-plugin) come from a read-only local repository named
// by GUGET_MAVEN_PLUGIN_REPO, chained behind the fresh one with
// -Dmaven.repo.local.tail. Fetch them once with network access:
//
//	mvn -Dmaven.repo.local=$DIR dependency:tree
//	mvn -Dmaven.repo.local=$DIR org.codehaus.mojo:versions-maven-plugin:2.18.0:display-dependency-updates
//
// run in any directory holding a pom.xml. CI does the same before running
// the tests. Gradle needs no plugins: java and java-library are built in.

import (
	"archive/zip"
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/edit"
)

// versionsPlugin is the versions-maven-plugin the update-target oracle runs.
const versionsPlugin = "org.codehaus.mojo:versions-maven-plugin:2.18.0"

// fakeM2 is a Maven repository: POMs and empty jars of the artifacts a test
// publishes, with maven-metadata.xml listing their versions, then the
// files of seed, a local repository holding Maven's own plugins.
type fakeM2 struct {
	mu       sync.Mutex
	files    map[string][]byte
	versions map[string][]string // group/path/artifact -> versions, in publish order
	seed     string
	asked    []string
}

func newFakeM2(t *testing.T, seed string) (*fakeM2, *httptest.Server) {
	f := &fakeM2{files: map[string][]byte{}, versions: map[string][]string{}, seed: seed}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return f, srv
}

var emptyJar = func() []byte {
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	fw, _ := w.Create("META-INF/MANIFEST.MF")
	fmt.Fprint(fw, "Manifest-Version: 1.0\r\n\r\n")
	w.Close()
	return buf.Bytes()
}()

// publish adds group:artifact:version with a POM whose body (dependencies,
// parent, packaging, anything after the coordinates) is body.
func (f *fakeM2) publish(group, artifact, version, body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	dir := strings.ReplaceAll(group, ".", "/") + "/" + artifact
	pom := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<project xmlns="http://maven.apache.org/POM/4.0.0">
  <modelVersion>4.0.0</modelVersion>
  <groupId>%s</groupId>
  <artifactId>%s</artifactId>
  <version>%s</version>
%s
</project>
`, group, artifact, version, body)
	f.files[dir+"/"+version+"/"+artifact+"-"+version+".pom"] = []byte(pom)
	if !strings.Contains(body, "<packaging>pom</packaging>") {
		f.files[dir+"/"+version+"/"+artifact+"-"+version+".jar"] = emptyJar
	}
	f.versions[dir] = append(f.versions[dir], version)
}

func (f *fakeM2) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/")
	f.mu.Lock()
	f.asked = append(f.asked, path)
	data, ok := f.files[path]
	if dir, isMeta := strings.CutSuffix(path, "/maven-metadata.xml"); isMeta && f.versions[dir] != nil {
		group, artifact := filepath.Dir(dir), filepath.Base(dir)
		var b strings.Builder
		fmt.Fprintf(&b, "<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<metadata>\n  <groupId>%s</groupId>\n  <artifactId>%s</artifactId>\n  <versioning>\n    <versions>\n",
			strings.ReplaceAll(group, "/", "."), artifact)
		for _, v := range f.versions[dir] {
			fmt.Fprintf(&b, "      <version>%s</version>\n", v)
		}
		b.WriteString("    </versions>\n    <lastUpdated>20260101000000</lastUpdated>\n  </versioning>\n</metadata>\n")
		data, ok = []byte(b.String()), true
	}
	f.mu.Unlock()
	if !ok && f.seed != "" && !strings.Contains(path, "..") && !strings.HasSuffix(path, "maven-metadata.xml") {
		if d, err := os.ReadFile(filepath.Join(f.seed, filepath.FromSlash(path))); err == nil {
			data, ok = d, true
		}
	}
	if !ok {
		http.NotFound(w, r)
		return
	}
	if r.Method == http.MethodHead {
		return
	}
	w.Write(data)
}

// requireTool skips the test when name is not on PATH.
func requireTool(t *testing.T, names ...string) {
	t.Helper()
	for _, name := range names {
		if _, err := exec.LookPath(name); err != nil {
			t.Skipf("%s not on PATH", name)
		}
	}
}

// pluginRepo is the local repository holding the Maven plugins the oracle
// runs, or skips the test when none is named.
func pluginRepo(t *testing.T) string {
	t.Helper()
	dir := os.Getenv("GUGET_MAVEN_PLUGIN_REPO")
	if dir == "" {
		t.Skip("GUGET_MAVEN_PLUGIN_REPO names no local repository with maven-dependency-plugin and versions-maven-plugin")
	}
	return dir
}

// mavenEnv runs mvn against a fake repository, with a fresh local
// repository, a fake home, and nothing from the user's configuration.
type mavenEnv struct {
	settings, local, tail, home string
	// extra holds more NAME=value environment variables.
	extra []string
}

func newMavenEnv(t *testing.T, repoURL string) *mavenEnv {
	t.Helper()
	requireTool(t, "mvn", "java")
	e := &mavenEnv{local: t.TempDir(), tail: pluginRepo(t), home: t.TempDir()}
	e.settings = filepath.Join(t.TempDir(), "settings.xml")
	// The mirror is named central so the plugins in the tail, which Maven
	// recorded as coming from central, count as available from it.
	settings := fmt.Sprintf(`<settings>
  <mirrors>
    <mirror>
      <id>central</id>
      <mirrorOf>*</mirrorOf>
      <url>%s/</url>
    </mirror>
  </mirrors>
</settings>
`, repoURL)
	if err := os.WriteFile(e.settings, []byte(settings), 0o644); err != nil {
		t.Fatal(err)
	}
	return e
}

func (e *mavenEnv) env() []string {
	env := []string{"HOME=" + e.home, "PATH=" + os.Getenv("PATH"), "MAVEN_OPTS=", "MAVEN_ARGS="}
	if jh := os.Getenv("JAVA_HOME"); jh != "" {
		env = append(env, "JAVA_HOME="+jh)
	}
	return append(env, e.extra...)
}

// args are the options every mvn run of the oracle takes.
func (e *mavenEnv) args() []string {
	return []string{"-B", "-s", e.settings, "-Dmaven.repo.local=" + e.local, "-Dmaven.repo.local.tail=" + e.tail}
}

func (e *mavenEnv) mvn(t *testing.T, dir string, args ...string) (string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "mvn", append(e.args(), args...)...)
	cmd.Dir = dir
	cmd.Env = e.env()
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (e *mavenEnv) mustMvn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := e.mvn(t, dir, args...)
	if err != nil {
		t.Fatalf("mvn %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return out
}

// runner runs Graph's commands with the oracle's options added after the
// program name and its environment.
func (e *mavenEnv) runner() cmdRunner {
	return func(ctx context.Context, cmd ecosystem.Command) ([]byte, error) {
		argv := slices.Clone(cmd.Argv)
		if filepath.Base(argv[0]) == "mvn" {
			argv = append([]string{argv[0]}, append(e.args(), argv[1:]...)...)
		}
		c := exec.CommandContext(ctx, argv[0], argv[1:]...)
		c.Dir = cmd.Dir
		c.Env = append(e.env(), cmd.Env...)
		out, err := c.CombinedOutput()
		if err != nil {
			return nil, fmt.Errorf("%v\n%s", err, out)
		}
		return out, nil
	}
}

// gradleEnv runs gradle with a fresh user home shared by the package's
// tests, so its daemon and Kotlin DSL caches are built once.
type gradleEnv struct {
	home, userHome string
	// extra holds more NAME=value environment variables.
	extra []string
}

var (
	sharedGradleOnce sync.Once
	sharedGradleHome string
)

func newGradleEnv(t *testing.T) *gradleEnv {
	t.Helper()
	requireTool(t, "gradle", "java")
	sharedGradleOnce.Do(func() {
		dir, err := os.MkdirTemp("", "guget-gradle-oracle-")
		if err != nil {
			t.Fatal(err)
		}
		sharedGradleHome = dir
	})
	return &gradleEnv{home: t.TempDir(), userHome: sharedGradleHome}
}

func (g *gradleEnv) env() []string {
	env := []string{"HOME=" + g.home, "PATH=" + os.Getenv("PATH"), "GRADLE_USER_HOME=" + g.userHome, "GRADLE_OPTS=", "JAVA_OPTS="}
	if jh := os.Getenv("JAVA_HOME"); jh != "" {
		env = append(env, "JAVA_HOME="+jh)
	}
	return append(env, g.extra...)
}

func (g *gradleEnv) gradle(t *testing.T, dir string, args ...string) (string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "gradle", append([]string{"--console=plain", "--warning-mode=none"}, args...)...)
	cmd.Dir = dir
	cmd.Env = g.env()
	// On Windows the Gradle daemon inherits these pipes and holds them open.
	cmd.WaitDelay = ecosystem.ToolWaitDelay
	out, err := cmd.CombinedOutput()
	return string(out), ecosystem.ToolErr(err)
}

func (g *gradleEnv) mustGradle(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := g.gradle(t, dir, args...)
	if err != nil {
		t.Fatalf("gradle %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return out
}

func (g *gradleEnv) runner() cmdRunner {
	return func(ctx context.Context, cmd ecosystem.Command) ([]byte, error) {
		c := exec.CommandContext(ctx, cmd.Argv[0], cmd.Argv[1:]...)
		c.Dir = cmd.Dir
		c.Env = append(g.env(), cmd.Env...)
		var stdout, stderr bytes.Buffer
		c.Stdout, c.Stderr = &stdout, &stderr
		c.WaitDelay = ecosystem.ToolWaitDelay
		if err := ecosystem.ToolErr(c.Run()); err != nil {
			return nil, fmt.Errorf("%v\n%s%s", err, stdout.String(), stderr.String())
		}
		return stdout.Bytes(), nil
	}
}

func init() { afterTests = append(afterTests, stopSharedGradle) }

// stopSharedGradle stops the shared Gradle daemon and removes its home.
func stopSharedGradle() {
	if sharedGradleHome != "" {
		cmd := exec.Command("gradle", "--stop")
		cmd.Env = []string{"HOME=" + sharedGradleHome, "PATH=" + os.Getenv("PATH"), "GRADLE_USER_HOME=" + sharedGradleHome}
		_ = cmd.Run()
		// A stopping daemon may still write its registry: retry until the
		// home stays gone.
		for range 20 {
			os.RemoveAll(sharedGradleHome)
			time.Sleep(250 * time.Millisecond)
			if _, err := os.Stat(sharedGradleHome); os.IsNotExist(err) {
				break
			}
		}
	}
}

// apply writes changes planned by guget to disk.
func apply(t *testing.T, changes []edit.Change) {
	t.Helper()
	for _, c := range changes {
		if err := os.WriteFile(c.Path, c.After, c.Mode); err != nil {
			t.Fatal(err)
		}
	}
}
