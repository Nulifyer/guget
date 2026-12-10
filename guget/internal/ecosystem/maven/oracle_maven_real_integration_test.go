//go:build integration && realrepos

package maven

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestMavenGraphMatchesRealProjects compares Graph with dependency:tree on
// real builds, every module, both reading Maven Central. It needs the
// network, so it runs only when GUGET_MAVEN_ORACLE_PROJECTS lists the
// builds' directories, separated by the path list separator. Each is
// copied first; neither tool changes the original. Maven gets a fresh
// home and an empty settings file; its local repository is
// GUGET_MAVEN_ORACLE_LOCAL when set, so a rerun need not download again,
// or a fresh one.
func TestMavenGraphMatchesRealProjects(t *testing.T) {
	list := os.Getenv("GUGET_MAVEN_ORACLE_PROJECTS")
	if list == "" {
		t.Skip("GUGET_MAVEN_ORACLE_PROJECTS names no builds")
	}
	requireTool(t, "mvn", "java")
	env := &mavenEnv{local: os.Getenv("GUGET_MAVEN_ORACLE_LOCAL"), home: t.TempDir()}
	if env.local == "" {
		env.local = t.TempDir()
	}
	env.settings = filepath.Join(t.TempDir(), "settings.xml")
	if err := os.WriteFile(env.settings, []byte("<settings/>\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv("MAVEN_ARGS", "")
	for _, src := range filepath.SplitList(list) {
		t.Run(filepath.Base(src), func(t *testing.T) {
			root := filepath.Join(t.TempDir(), filepath.Base(src))
			if out, err := exec.Command("cp", "-a", src, root).CombinedOutput(); err != nil {
				t.Fatalf("copy: %v\n%s", err, out)
			}
			start := time.Now()
			mvnArgs := []string{"-B", "-q", "-s", env.settings, "-Dmaven.repo.local=" + env.local,
				"dependency:tree", "-DoutputFile=guget-oracle-tree.txt"}
			cmd := exec.Command("mvn", mvnArgs...)
			cmd.Dir = root
			cmd.Env = env.env()
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("mvn dependency:tree: %v\n%s", err, out)
			}
			t.Logf("mvn dependency:tree: %v", time.Since(start).Round(time.Millisecond))

			a := New(Options{MavenSettings: env.settings})
			projects := loadTree(t, a, root)
			compared := 0
			for _, p := range projects {
				if filepath.Base(p.Manifest) != "pom.xml" {
					continue
				}
				tree := filepath.Join(filepath.Dir(p.Manifest), "guget-oracle-tree.txt")
				if _, err := os.Stat(tree); err != nil {
					t.Errorf("%s: Maven wrote no tree", p.Manifest)
					continue
				}
				start := time.Now()
				g, err := a.Graph(context.Background(), p)
				if err != nil {
					t.Errorf("%s: %v", p.Manifest, err)
					continue
				}
				cold := time.Since(start)
				start = time.Now()
				if _, err := a.Graph(context.Background(), p); err != nil {
					t.Errorf("%s: %v", p.Manifest, err)
				}
				rel, _ := filepath.Rel(root, p.Manifest)
				t.Logf("%s: %d artifacts in %v (again %v)", rel, len(g.Nodes), cold.Round(time.Millisecond), time.Since(start).Round(time.Millisecond))
				matchTree(t, rel, g, readMavenTree(t, tree))
				compared++
			}
			if compared == 0 {
				t.Fatalf("no Maven projects in %s", strings.TrimSpace(src))
			}
		})
	}
}
