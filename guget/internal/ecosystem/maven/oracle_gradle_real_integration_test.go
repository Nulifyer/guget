//go:build integration && realrepos

package maven

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// oracleToolchainInit makes every Java toolchain the JDK Gradle runs on,
// so that a build asking for a JDK the machine lacks still resolves its
// dependencies, with the API isolated projects allow. A newer JVM version
// can only widen which variants a library offers.
const oracleToolchainInit = `gradle.lifecycle.afterProject {
    def java = extensions.findByName('java')
    if (java != null) {
        java.toolchain.languageVersion = JavaLanguageVersion.of(JavaVersion.current().majorVersion)
    }
}
`

// TestGradleGraphAgainstRealBuilds compares guget's estimated Gradle tree
// with what gradle dependencies prints for real builds, reading Maven
// Central and Google's repository. It needs the network, so it runs only
// when GUGET_GRADLE_ORACLE lists entries "dir|:project|configuration",
// separated by ";". Each build is copied first and Gradle gets a fresh
// home; its user home is GUGET_GRADLE_ORACLE_HOME when set, so a rerun
// need not download again. The tree is guget's estimate, so the test
// reports how far the two agree rather than requiring them to match; it
// fails only when guget cannot read a tree.
func TestGradleGraphAgainstRealBuilds(t *testing.T) {
	list := os.Getenv("GUGET_GRADLE_ORACLE")
	if list == "" {
		t.Skip("GUGET_GRADLE_ORACLE names no builds")
	}
	requireTool(t, "gradle", "java")
	userHome := os.Getenv("GUGET_GRADLE_ORACLE_HOME")
	if userHome == "" {
		userHome = t.TempDir()
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	initScript := filepath.Join(t.TempDir(), "toolchain.init.gradle")
	if err := os.WriteFile(initScript, []byte(oracleToolchainInit), 0o644); err != nil {
		t.Fatal(err)
	}
	base := t.TempDir()
	copies := map[string]string{}
	for _, entry := range strings.Split(list, ";") {
		parts := strings.Split(strings.TrimSpace(entry), "|")
		if len(parts) != 3 {
			t.Fatalf("entry %q is not dir|:project|configuration", entry)
		}
		src, path, conf := parts[0], parts[1], parts[2]
		t.Run(filepath.Base(src)+path, func(t *testing.T) {
			root, ok := copies[src]
			if !ok {
				root = filepath.Join(base, filepath.Base(src))
				if out, err := exec.Command("cp", "-a", src, root).CombinedOutput(); err != nil {
					t.Fatalf("copy: %v\n%s", err, out)
				}
				copies[src] = root
			}
			task := "dependencies"
			if path != ":" {
				task = path + ":dependencies"
			}
			start := time.Now()
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
			defer cancel()
			cmd := exec.CommandContext(ctx, "gradle", "--console=plain", "--warning-mode=none", "-q", "--init-script", initScript, task, "--configuration", conf)
			cmd.Dir = root
			cmd.Env = []string{"HOME=" + home, "PATH=" + os.Getenv("PATH"), "GRADLE_USER_HOME=" + userHome, "GRADLE_OPTS=", "JAVA_OPTS="}
			if jh := os.Getenv("JAVA_HOME"); jh != "" {
				cmd.Env = append(cmd.Env, "JAVA_HOME="+jh)
			}
			cmd.WaitDelay = ecosystem.ToolWaitDelay
			var stderr strings.Builder
			cmd.Stderr = &stderr
			out, err := cmd.Output()
			if err != nil {
				t.Fatalf("gradle %s: %v\n%s", task, ecosystem.ToolErr(err), stderr.String())
			}
			gradleTime := time.Since(start)
			want := parseGradleTree(out)

			a := New(Options{MavenSettings: filepath.Join(t.TempDir(), "none.xml"), GradleUserHome: filepath.Join(home, ".gradle")})
			var project *ecosystem.Project
			for _, p := range loadTree(t, a, root) {
				if p.Tool == "gradle" && a.gradleTarget(p).path == path {
					project = &p
				}
			}
			if project == nil {
				t.Fatalf("guget found no Gradle project %s", path)
			}
			project.Lockfile = "" // the estimate, even for a locked project
			start = time.Now()
			got, err := a.Graph(context.Background(), *project)
			if err != nil {
				t.Fatal(err)
			}
			cold := time.Since(start)
			// T again: the POMs and module metadata are cached.
			start = time.Now()
			if _, err := a.Graph(context.Background(), *project); err != nil {
				t.Fatal(err)
			}
			t.Logf("%s %s: gradle %v, guget %v (again %v)", path, conf, gradleTime.Round(time.Millisecond), cold.Round(time.Millisecond), time.Since(start).Round(time.Millisecond))
			reportAgreement(t, got, want)
		})
	}
}

// reportAgreement logs how far graph got agrees with want: the modules
// both have, the share of those at the same version, and the edges both
// have, by module name.
func reportAgreement(t *testing.T, got, want ecosystem.Graph) {
	t.Helper()
	modules := func(g ecosystem.Graph) map[string]string {
		out := map[string]string{}
		for _, n := range g.Nodes {
			if !strings.HasPrefix(n.Name, ":") {
				out[n.Name] = n.Version
			}
		}
		return out
	}
	edges := func(g ecosystem.Graph) map[string]bool {
		out := map[string]bool{}
		for _, n := range g.Nodes {
			for _, e := range n.Requires {
				out[n.Name+" -> "+g.Nodes[e.Node].Name] = true
			}
		}
		return out
	}
	gm, wm := modules(got), modules(want)
	var both, sameVersion int
	var onlyGot, onlyWant, otherVersion []string
	for name, v := range wm {
		gv, ok := gm[name]
		switch {
		case !ok:
			onlyWant = append(onlyWant, name+"@"+v)
		case gv == v:
			both++
			sameVersion++
		default:
			both++
			otherVersion = append(otherVersion, name+" "+gv+" (gradle "+v+")")
		}
	}
	for name, v := range gm {
		if _, ok := wm[name]; !ok {
			onlyGot = append(onlyGot, name+"@"+v)
		}
	}
	ge, we := edges(got), edges(want)
	edgesBoth := 0
	for e := range we {
		if ge[e] {
			edgesBoth++
		}
	}
	slices.Sort(onlyGot)
	slices.Sort(onlyWant)
	slices.Sort(otherVersion)
	pct := func(n, of int) float64 {
		if of == 0 {
			return 100
		}
		return float64(100*n) / float64(of)
	}
	t.Logf("modules: gradle %d, guget %d, both %d (%.1f%% of gradle's); same version %d (%.1f%% of both); edges: gradle %d, guget %d, both %d (%.1f%% of gradle's)",
		len(wm), len(gm), both, pct(both, len(wm)), sameVersion, pct(sameVersion, both), len(we), len(ge), edgesBoth, pct(edgesBoth, len(we)))
	limit := func(s []string) []string {
		if len(s) > 25 {
			return append(s[:25:25], "...")
		}
		return s
	}
	if len(onlyWant) > 0 {
		t.Logf("only gradle (%d): %s", len(onlyWant), strings.Join(limit(onlyWant), ", "))
	}
	if len(onlyGot) > 0 {
		t.Logf("only guget (%d): %s", len(onlyGot), strings.Join(limit(onlyGot), ", "))
	}
	if len(otherVersion) > 0 {
		t.Logf("other version (%d): %s", len(otherVersion), strings.Join(limit(otherVersion), ", "))
	}
}
