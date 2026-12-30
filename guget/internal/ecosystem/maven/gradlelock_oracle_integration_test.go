//go:build integration

package maven

import (
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestRecordGradleLocks runs real Gradle (the gradle images, through
// podman) on each lock scenario against the scenario's repository served
// on the loopback interface, and records the lockfiles it writes under
// testdata/gradlelock. Set GUGET_ORACLE_RECORD=1 to record, and
// GUGET_ORACLE_ONLY to record the scenarios whose names contain it.
func TestRecordGradleLocks(t *testing.T) {
	if os.Getenv("GUGET_ORACLE_RECORD") == "" {
		t.Skip("set GUGET_ORACLE_RECORD=1 to record Gradle's lockfiles")
	}
	if _, err := exec.LookPath("podman"); err != nil {
		t.Skip("podman is not installed")
	}
	only := os.Getenv("GUGET_ORACLE_ONLY")
	versions := oracleGradleVersions
	if v := os.Getenv("GUGET_ORACLE_GRADLE"); v != "" {
		versions = strings.Split(v, ",")
	}
	for _, sc := range lockScenarios {
		if only != "" && !strings.Contains(sc.name, only) {
			continue
		}
		for _, version := range versions {
			t.Run(sc.name+"/"+version, func(t *testing.T) {
				t.Parallel()
				recordGradleLock(t, sc, version)
			})
		}
	}
}

func recordGradleLock(t *testing.T, sc lockScenario, version string) {
	repo := newLockRepo(sc.repo)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: repo}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	url := "http://" + ln.Addr().String() + "/"

	dir := t.TempDir()
	writeLockBuild(t, dir, sc.files, url, version)
	golden := filepath.Join("testdata", "gradlelock", sc.name, version)
	if err := os.RemoveAll(golden); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(golden, 0o755); err != nil {
		t.Fatal(err)
	}
	lockPath := filepath.Join(dir, filepath.FromSlash(sc.lockPath()))
	if out, err := runGradle(dir, version, sc.task(), "--write-locks"); err != nil || strings.Contains(string(out), " FAILED") {
		t.Fatalf("stage 0: %v\n%s", err, out)
	}
	lock0, err := os.ReadFile(lockPath)
	if err != nil {
		t.Fatalf("Gradle wrote no lockfile: %v", err)
	}
	writeGolden(t, filepath.Join(golden, "lock0"), lock0)

	repo.publish(sc.repo1...)
	writeLockBuild(t, dir, sc.edited, url, "")
	after := map[string]string{}
	for rel, content := range sc.after {
		after[rel] = content
	}
	writeLockBuild(t, dir, after, url, "")
	args := []string{"--write-locks"}
	if len(sc.update) > 0 {
		args = []string{"--update-locks", strings.Join(sc.update, ",")}
	}
	// The dependencies report marks what fails to resolve, and Gradle
	// leaves the lockfile as it was then, though it succeeds.
	if out, err := runGradle(dir, version, sc.task(), args...); err != nil || strings.Contains(string(out), " FAILED") {
		writeGolden(t, filepath.Join(golden, "error.txt"), []byte(gradleFailure(strings.ReplaceAll(string(out), url, "{{repo}}"))))
		return
	}
	lock1, err := os.ReadFile(lockPath)
	if err != nil {
		t.Fatalf("Gradle removed the lockfile: %v", err)
	}
	writeGolden(t, filepath.Join(golden, "lock1"), lock1)
}

// runGradle runs gradle in a throwaway container with the build at dir,
// on the host network so it reaches the repository on 127.0.0.1.
// The other JDKs, mounted from their images, are the toolchains Gradle
// finds without downloading one.
func runGradle(dir, version, task string, args ...string) ([]byte, error) {
	argv := []string{"run", "--rm", "--network=host", "-v", dir + ":/w:Z", "-w", "/w", "-e", "GRADLE_USER_HOME=/tmp/gh"}
	var paths []string
	for _, jdk := range oracleToolchains {
		argv = append(argv, "--mount", "type=image,source=docker.io/library/eclipse-temurin:"+jdk+"-jdk,destination=/jdk"+jdk)
		paths = append(paths, "/jdk"+jdk+"/opt/java/openjdk")
	}
	jdk := "jdk21"
	switch {
	case gradleCompare(version, "7.3") < 0:
		jdk = "jdk11" // Gradle 7.0 to 7.2 run on Java 16 at most
	case gradleCompare(version, "8") < 0:
		jdk = "jdk17" // Gradle 7 does not run on Java 21
	}
	argv = append(argv, "docker.io/library/gradle:"+version+"-"+jdk, "gradle", "-q", "--no-daemon", "--console=plain",
		"-Porg.gradle.java.installations.paths="+strings.Join(paths, ","), "-Porg.gradle.java.installations.auto-download=false", task)
	return exec.Command("podman", append(argv, args...)...).CombinedOutput()
}

// oracleToolchains are the JDKs besides the one Gradle runs on.
var oracleToolchains = []string{"8", "11", "17", "21", "25"}

func writeGolden(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

// gradleFailure keeps what says why Gradle failed: the report's FAILED
// lines and the error's own lines.
func gradleFailure(out string) string {
	var keep []string
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, " FAILED") || strings.HasPrefix(strings.TrimSpace(line), "> ") && !strings.Contains(line, "Run with") && !strings.Contains(line, "Learn more") && !strings.Contains(line, "Get more help") {
			keep = append(keep, line)
		}
	}
	return strings.Join(keep, "\n") + "\n"
}
