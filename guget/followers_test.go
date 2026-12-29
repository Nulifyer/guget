package main

import (
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// A Maven module's dependency without a version moves with the
// dependencyManagement entry it takes it from: nothing says it stayed. It does
// stay when the update leaves the entry out.
func TestAManagedDependencyMovesWithItsEntry(t *testing.T) {
	const own = "<dependency><groupId>g</groupId><artifactId>a</artifactId><version>"
	entry := func(version string) string {
		return strings.Replace(parentPOM, "</project>", "<dependencyManagement><dependencies>"+own+version+"</version></dependency></dependencies></dependencyManagement></project>", 1)
	}
	child := strings.Replace(childPOM("one", "a 1.0.0"), "<version>1.0.0</version>", "", 1)
	for name, version := range map[string]string{"literal": "1.0.0", "property": "${shared}"} {
		t.Run(name, func(t *testing.T) {
			tc := bulkCase{
				files:   map[string]string{"root/pom.xml": entry(version), "root/one/pom.xml": child, "root/two/pom.xml": childPOM("two")},
				answers: map[string]ecosystem.Assessment{"g:a": listing("2.0.0", "1.0.0")},
			}
			for by, said := range bothSay(t, tc) {
				if strings.Contains(said, "read-only") {
					t.Errorf("%s says:\n%s", by, said)
				}
			}
			root := tc.write(t)
			for _, args := range [][]string{{"update", "g:a", "--all"}, {"update", "g:a", "--all", "--version", "2.0.0"}} {
				if code, stdout, stderr := runHermetic(t, append(args, "--dry-run", "--project", root)...); code != ExitSuccess || !strings.Contains(stdout, "2.0.0") || strings.Contains(stderr, "read-only") {
					t.Errorf("%v: exit %d\n%s%s", args, code, stdout, stderr)
				}
			}
			if _, _, stderr := runHermetic(t, "update", "--dry-run", "--project", root, "--file", "root/one/pom.xml"); !strings.Contains(stderr, "1 outdated read-only declaration(s) of g:a left unchanged: version managed by parent") {
				t.Errorf("the module alone:\n%s", stderr)
			}
			g := newGoldenApp(t, root, 160, 40)
			g.selectProject("All Projects")
			g.m.focus = focusPackages
			g.m.packages.cursor = rowNamed(t, g.m, "g:a")
			g.press("U")
			if status := g.m.ctx.StatusLine; !strings.Contains(status, "2.0.0") || strings.Contains(status, "read-only") {
				t.Errorf("U says %q", status)
			}
		})
	}
}
