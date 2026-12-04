//go:build integration

package maven

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// oracleVersions is a broad table of Maven versions: plain numbers, zero
// padding, every known qualifier and its aliases, qualifiers mixed with
// numbers by '.', '-', and transitions, -SNAPSHOT, .RELEASE, sp, and the
// variant qualifiers real artifacts use (Guava's -jre and -android).
var oracleVersions = []string{
	"1", "1.0", "1.0.0", "1-0", "1.0-0", "1.0.0.0.0", "1.0.0.0.1", "1.0.01",
	"1.0.0.Final", "1.0.0.RELEASE", "1.0.RELEASE", "1-ga", "1-final", "1-release", "1.0-ga-1", "1.0-final-1",
	"1.1", "1.9", "1.10", "1.0.1", "1.2.3.4", "1.2.3-4",
	"1.0-alpha", "1.0-alpha-1", "1.0-alpha-2", "1.0-alpha-10", "1.0a1", "1.0-a1", "1.0-alpha1", "1.0-alpha.1",
	"1.0-b1", "1.0-beta", "1.0-beta-2", "1.0b2", "1.0.0-beta.2", "1.0.0-beta.11",
	"1.0-m1", "1.0-M1", "1.0-milestone-1", "1.0-mileStone1",
	"1.0-rc", "1.0-RC1", "1.0-cr", "1.0-CR2", "2.0.0-rc.1", "2.0.0-rc.2", "2.0.0-rc.10",
	"1.0-SNAPSHOT", "1.0.0-SNAPSHOT", "1.0.1-SNAPSHOT", "1.0-alpha-1-SNAPSHOT",
	"1.0-sp", "1.0-sp1", "1.0-SP2", "1.0.sp1", "2.0-1-sp",
	"1.0-foo", "1.0-bar", "1.0-jre", "1.0-android", "1.0-a", "1.0-b", "1.0-m", "1.0-x1", "1.0.x",
	"1-abc", "1-abc1", "1-1abc", "1-1.foo", "1-1-foo", "1-0.1", "1.0-1", "1.0-2", "1.0.0-1",
	"2.0.0", "2.0.0-M3", "2.0.0.CR1", "2.0.0.Final", "6.0.0-M1", "5.3.20.RELEASE", "5.3.20",
	"31.1-jre", "32.1.3-jre", "32.1.3-android", "33.4.8-jre",
	"1.0.0-alpha01", "1.9.20-Beta2", "1.9.20-RC", "1.9.20", "3.0.0-preview1", "21-ea",
	"1.2.3-dev", "1.2.3.dev", "1.2.3-pre", "1.2.3-preview", "1.2.3-ea", "2.0.0-dev-123",
	"20230227", "20231013", "2024.02.00", "12345678901234567890", "12345678901234567891",
}

// mavenLib is the lib directory of the Maven installation mvn on PATH
// runs, or "" when there is none.
func mavenLib(t *testing.T) string {
	t.Helper()
	mvn, err := exec.LookPath("mvn")
	if err != nil {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(mvn); err == nil {
		mvn = resolved
	}
	return filepath.Join(filepath.Dir(filepath.Dir(mvn)), "lib")
}

const comparableVersionMain = `import org.apache.maven.artifact.versioning.ComparableVersion;
public class Cmp {
  public static void main(String[] args) throws Exception {
    java.io.BufferedReader r = new java.io.BufferedReader(new java.io.InputStreamReader(System.in));
    java.util.List<String> vs = new java.util.ArrayList<>();
    for (String l; (l = r.readLine()) != null;) if (!l.isEmpty()) vs.add(l);
    for (String a : vs) for (String b : vs) {
      System.out.println(a + "\t" + b + "\t" + Integer.signum(new ComparableVersion(a).compareTo(new ComparableVersion(b))));
    }
  }
}
`

// TestComparableVersionMatchesMaven orders every pair of oracleVersions
// with Maven's own ComparableVersion, from the maven-artifact jar of the
// Maven on PATH, and with guget's compareVersions.
func TestComparableVersionMatchesMaven(t *testing.T) {
	lib := mavenLib(t)
	if lib == "" {
		t.Skip("mvn not on PATH")
	}
	if _, err := exec.LookPath("java"); err != nil {
		t.Skip("java not on PATH")
	}
	jars, _ := filepath.Glob(filepath.Join(lib, "maven-artifact-*.jar"))
	if len(jars) == 0 {
		t.Skipf("no maven-artifact jar in %s", lib)
	}
	dir := t.TempDir()
	src := filepath.Join(dir, "Cmp.java")
	if err := os.WriteFile(src, []byte(comparableVersionMain), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("java", "-cp", jars[0], src)
	cmd.Stdin = strings.NewReader(strings.Join(oracleVersions, "\n") + "\n")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("java: %v\n%s", err, stderr.String())
	}
	checked := 0
	// Java's println ends lines with CRLF on Windows.
	for _, line := range strings.Split(strings.TrimSpace(strings.ReplaceAll(string(out), "\r\n", "\n")), "\n") {
		parts := strings.Split(line, "\t")
		if len(parts) != 3 {
			t.Fatalf("unexpected line %q", line)
		}
		want, err := strconv.Atoi(parts[2])
		if err != nil {
			t.Fatalf("unexpected line %q: %v", line, err)
		}
		if got := compareVersions(parts[0], parts[1]); got != want {
			t.Errorf("compare(%q, %q) = %d, Maven says %d", parts[0], parts[1], got, want)
		}
		checked++
	}
	if checked != len(oracleVersions)*len(oracleVersions) {
		t.Fatalf("checked %d pairs, want %d", checked, len(oracleVersions)*len(oracleVersions))
	}
	t.Logf("%d pairs agree with %s", checked, filepath.Base(jars[0]))
}
