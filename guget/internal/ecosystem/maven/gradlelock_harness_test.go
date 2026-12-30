package maven

import (
	"archive/zip"
	"bytes"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// The lock writer's scenarios: a build and a Maven repository at stage 0,
// then an edit (and modules published since) at stage 1. The oracle
// (gradlelock_oracle_integration_test.go) runs real Gradle on each, in a
// container, against the repository served from the test, and records
// what it writes under testdata/gradlelock/<scenario>/<gradle version>:
// lock0 after dependencies --write-locks at stage 0, lock1 after
// dependencies --update-locks with the scenario's modules at stage 1, or
// error.txt when Gradle fails. TestGradleLockScenarios replays each one
// through WriteLock and wants lock1 byte for byte, or a refusal.

// oracleGradleVersions are the Gradle versions the oracle records.
var oracleGradleVersions = []string{"9.9.4", "9.0.0", "8.14.3", "7.6.4"}

// lockModule is one module version the fake repository publishes: a POM
// whose body follows the coordinates, and Gradle Module Metadata when
// module is set (the POM then carries Gradle's marker).
type lockModule struct {
	group, artifact, version string
	pom                      string
	module                   string
}

type lockScenario struct {
	name string
	// path is the Gradle project path of the project whose lock is
	// written; files are relative to the build's root, with {{repo}} for
	// the repository's URL.
	path         string
	repo, repo1  []lockModule
	files, after map[string]string
	// edited are files changed by hand after the lockfile was written.
	edited map[string]string
	// log is the modules the log names, only for a lockfile that was behind.
	log string
	// update are the modules --update-locks is given at stage 1.
	update []string
	moves  []ecosystem.LockMove
	// held, when set, is what the writer reports it could not move.
	held []string
	// refuse, when set, is the start of the reason the writer gives for
	// leaving the lockfile to Gradle; with refuseIn, only for those
	// Gradle versions.
	refuse   string
	refuseIn []string
}

func (sc lockScenario) refusal(version string) string {
	if len(sc.refuseIn) > 0 && !slices.Contains(sc.refuseIn, version) {
		return ""
	}
	return sc.refuse
}

func (sc lockScenario) lockPath() string {
	if sc.path == "" || sc.path == ":" {
		return "gradle.lockfile"
	}
	return strings.ReplaceAll(strings.TrimPrefix(sc.path, ":"), ":", "/") + "/gradle.lockfile"
}

func (sc lockScenario) task() string {
	if sc.path == "" || sc.path == ":" {
		return ":dependencies"
	}
	return sc.path + ":dependencies"
}

// lockRepo serves lockModules as a Maven repository.
type lockRepo struct {
	mu       sync.Mutex
	files    map[string][]byte
	versions map[string][]string // dir -> versions in publish order
}

func newLockRepo(mods ...[]lockModule) *lockRepo {
	r := &lockRepo{files: map[string][]byte{}, versions: map[string][]string{}}
	for _, ms := range mods {
		r.publish(ms...)
	}
	return r
}

var lockJar = func() []byte {
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	fw, _ := w.Create("META-INF/MANIFEST.MF")
	fmt.Fprint(fw, "Manifest-Version: 1.0\r\n\r\n")
	w.Close()
	return buf.Bytes()
}()

func (r *lockRepo) publish(mods ...lockModule) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, m := range mods {
		dir := strings.ReplaceAll(m.group, ".", "/") + "/" + m.artifact
		base := dir + "/" + m.version + "/" + m.artifact + "-" + m.version
		marker := ""
		if m.module != "" {
			marker = "  <!-- do_not_remove: published-with-gradle-metadata -->\n"
			r.files[base+".module"] = []byte(m.module)
		}
		r.files[base+".pom"] = []byte(fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<project xmlns="http://maven.apache.org/POM/4.0.0">
%s  <modelVersion>4.0.0</modelVersion>
  <groupId>%s</groupId>
  <artifactId>%s</artifactId>
  <version>%s</version>
%s
</project>
`, marker, m.group, m.artifact, m.version, m.pom))
		if !strings.Contains(m.pom, "<packaging>pom</packaging>") {
			r.files[base+".jar"] = lockJar
		}
		r.versions[dir] = append(r.versions[dir], m.version)
	}
}

func (r *lockRepo) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	path := strings.TrimPrefix(req.URL.Path, "/")
	r.mu.Lock()
	data, ok := r.files[path]
	if dir, meta := strings.CutSuffix(path, "/maven-metadata.xml"); meta && r.versions[dir] != nil {
		var b strings.Builder
		fmt.Fprintf(&b, "<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<metadata>\n  <groupId>%s</groupId>\n  <artifactId>%s</artifactId>\n  <versioning>\n    <versions>\n",
			strings.ReplaceAll(filepath.Dir(dir), "/", "."), filepath.Base(dir))
		for _, v := range r.versions[dir] {
			fmt.Fprintf(&b, "      <version>%s</version>\n", v)
		}
		b.WriteString("    </versions>\n  </versioning>\n</metadata>\n")
		data, ok = []byte(b.String()), true
	}
	r.mu.Unlock()
	if !ok {
		http.NotFound(w, req)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if req.Method != http.MethodHead {
		w.Write(data)
	}
}

// writeLockBuild writes files, and the wrapper properties naming
// gradleVersion, under dir, with repo for {{repo}}.
func writeLockBuild(t *testing.T, dir string, files map[string]string, repo, gradleVersion string) {
	t.Helper()
	all := map[string]string{}
	for k, v := range files {
		all[k] = v
	}
	if gradleVersion != "" {
		all["gradle/wrapper/gradle-wrapper.properties"] = "distributionUrl=https\\://services.gradle.org/distributions/gradle-" + gradleVersion + "-bin.zip\n"
	}
	for rel, content := range all {
		path := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(strings.ReplaceAll(content, "{{repo}}", repo)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// POM bodies.
func pomDeps(deps ...string) string {
	return "  <dependencies>\n" + strings.Join(deps, "") + "  </dependencies>"
}

func pomDep(g, a, v string, extra ...string) string {
	return fmt.Sprintf("    <dependency><groupId>%s</groupId><artifactId>%s</artifactId><version>%s</version>%s</dependency>\n", g, a, v, strings.Join(extra, ""))
}

func pomManaged(deps ...string) string {
	return "  <dependencyManagement>\n" + pomDeps(deps...) + "\n  </dependencyManagement>"
}

func scope(s string) string { return "<scope>" + s + "</scope>" }

const optional = "<optional>true</optional>"

func exclude(g, a string) string {
	return "<exclusions><exclusion><groupId>" + g + "</groupId><artifactId>" + a + "</artifactId></exclusion></exclusions>"
}

func mod(g, a, v string, pom ...string) lockModule {
	return lockModule{group: g, artifact: a, version: v, pom: strings.Join(pom, "\n")}
}

// groovyBuild is a Groovy build script applying plugin, locking every
// configuration, with deps in its dependencies block.
func groovyBuild(plugin string, deps ...string) string {
	return "plugins {\n    id '" + plugin + "'\n}\n\nrepositories {\n    maven {\n        url '{{repo}}'\n        allowInsecureProtocol = true\n    }\n}\n\n" +
		"dependencyLocking {\n    lockAllConfigurations()\n}\n\ndependencies {\n" + indentLines(deps) + "}\n"
}

func kotlinBuild(plugin string, deps ...string) string {
	return "plugins {\n    " + plugin + "\n}\n\nrepositories {\n    maven {\n        url = uri(\"{{repo}}\")\n        isAllowInsecureProtocol = true\n    }\n}\n\n" +
		"dependencyLocking {\n    lockAllConfigurations()\n}\n\ndependencies {\n" + indentLines(deps) + "}\n"
}

func indentLines(lines []string) string {
	var b strings.Builder
	for _, l := range lines {
		b.WriteString("    " + l + "\n")
	}
	return b.String()
}

const groovySettings = "rootProject.name = 'demo'\n"
