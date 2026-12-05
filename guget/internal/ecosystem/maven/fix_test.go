package maven

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// The build's own modules resolve from the reactor and get no Source in
// the graph, so their names never reach a repository or OSV; everything
// else gets the repository Load gives a declaration of its group.
func TestGraphSourcesLeaveOutTheReactor(t *testing.T) {
	root := writeTree(t, map[string]string{
		"pom.xml":     `<project><groupId>org.acme</groupId><artifactId>root</artifactId><version>1</version><packaging>pom</packaging><modules><module>app</module><module>lib</module></modules></project>`,
		"app/pom.xml": `<project><groupId>org.acme</groupId><artifactId>app</artifactId><version>1.0.0</version><dependencies><dependency><groupId>org.acme</groupId><artifactId>lib</artifactId><version>1.0.0</version></dependency></dependencies></project>`,
		"lib/pom.xml": `<project><groupId>org.acme</groupId><artifactId>lib</artifactId><version>1.0.0</version></project>`,
	})
	tree := "100 org.acme:app:jar:1.0.0\n200 org.acme:lib:jar:1.0.0:compile\n300 com.example:alpha:jar:1.2:compile\n400 androidx.core:core:jar:1.12.0:compile\n#\n100 200 compile\n200 300 compile\n300 400 compile\n"
	runner := &fakeRunner{answer: func(cmd ecosystem.Command) ([]byte, error) {
		for _, arg := range cmd.Argv {
			if out, ok := strings.CutPrefix(arg, "-DoutputFile="); ok {
				return nil, os.WriteFile(out, []byte(tree), 0o644)
			}
		}
		return nil, errors.New("no output file")
	}}
	a := New(Options{MavenSettings: filepath.Join(t.TempDir(), "none.xml"), Run: runner.run})
	app := findProject(t, loadTree(t, a, root), "app")
	g, err := a.Graph(context.Background(), app)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"org.acme:lib": "", "com.example:alpha": a.central, "androidx.core:core": a.google}
	for _, n := range g.Nodes {
		if w, ok := want[n.Name]; ok && n.Source != w {
			t.Errorf("%s source = %q, want %q", n.Name, n.Source, w)
		}
	}
}

func TestOverrideManagesTheArtifact(t *testing.T) {
	a := New(Options{MavenSettings: filepath.Join(t.TempDir(), "none.xml")})
	for _, tc := range []struct {
		name, pom, want string
	}{{
		name: "new dependencyManagement before dependencies",
		pom:  "<project>\n  <artifactId>app</artifactId>\n  <dependencies>\n  </dependencies>\n</project>\n",
		want: "<project>\n  <artifactId>app</artifactId>\n  <dependencyManagement>\n    <dependencies>\n      <dependency>\n        <groupId>com.example</groupId>\n        <artifactId>vuln</artifactId>\n        <version>1.0.5</version>\n      </dependency>\n    </dependencies>\n  </dependencyManagement>\n  <dependencies>\n  </dependencies>\n</project>\n",
	}, {
		name: "appended to the managed dependencies",
		pom:  "<project>\n  <artifactId>app</artifactId>\n  <dependencyManagement>\n    <dependencies>\n      <dependency>\n        <groupId>com.example</groupId>\n        <artifactId>other</artifactId>\n        <version>2.0</version>\n      </dependency>\n    </dependencies>\n  </dependencyManagement>\n</project>\n",
		want: "<project>\n  <artifactId>app</artifactId>\n  <dependencyManagement>\n    <dependencies>\n      <dependency>\n        <groupId>com.example</groupId>\n        <artifactId>other</artifactId>\n        <version>2.0</version>\n      </dependency>\n      <dependency>\n        <groupId>com.example</groupId>\n        <artifactId>vuln</artifactId>\n        <version>1.0.5</version>\n      </dependency>\n    </dependencies>\n  </dependencyManagement>\n</project>\n",
	}, {
		name: "the managed version rewritten",
		pom:  "<project>\n  <artifactId>app</artifactId>\n  <dependencyManagement>\n    <dependencies>\n      <dependency>\n        <groupId>com.example</groupId>\n        <artifactId>vuln</artifactId>\n        <version>1.0.0</version>\n      </dependency>\n    </dependencies>\n  </dependencyManagement>\n</project>\n",
		want: "<project>\n  <artifactId>app</artifactId>\n  <dependencyManagement>\n    <dependencies>\n      <dependency>\n        <groupId>com.example</groupId>\n        <artifactId>vuln</artifactId>\n        <version>1.0.5</version>\n      </dependency>\n    </dependencies>\n  </dependencyManagement>\n</project>\n",
	}} {
		t.Run(tc.name, func(t *testing.T) {
			root := writeTree(t, map[string]string{"pom.xml": tc.pom})
			p := findProject(t, loadTree(t, a, root), "app")
			changes, err := a.Override(context.Background(), p, "com.example:vuln", "1.0.5")
			if err != nil {
				t.Fatal(err)
			}
			if len(changes) != 1 || string(changes[0].After) != tc.want {
				var got string
				if len(changes) > 0 {
					got = string(changes[0].After)
				}
				t.Errorf("pom.xml =\n%s\nwant\n%s", got, tc.want)
			}
		})
	}
	if _, err := a.LockMove(ecosystem.Project{}, "com.example:vuln", "1.0.5"); !errors.Is(err, ecosystem.ErrUnsupportedFix) {
		t.Errorf("LockMove: %v", err)
	}
}

func TestOverrideAddsAGradleConstraint(t *testing.T) {
	a := New(Options{MavenSettings: filepath.Join(t.TempDir(), "none.xml")})
	for _, tc := range []struct {
		file, script, want string
	}{
		{"build.gradle.kts", "dependencies {\n    implementation(\"com.example:web:1.0.0\")\n}\n", "constraints { implementation(\"com.example:vuln:1.0.5\") }"},
		{"build.gradle", "dependencies {\n    implementation 'com.example:web:1.0.0'\n}\n", "constraints { implementation 'com.example:vuln:1.0.5' }"},
	} {
		t.Run(tc.file, func(t *testing.T) {
			root := writeTree(t, map[string]string{"settings.gradle": "rootProject.name = 'app'\n", tc.file: tc.script})
			projects := loadTree(t, a, root)
			if len(projects) != 1 {
				t.Fatalf("projects = %+v", projects)
			}
			changes, err := a.Override(context.Background(), projects[0], "com.example:vuln", "1.0.5")
			if err != nil {
				t.Fatal(err)
			}
			if len(changes) != 1 || !strings.Contains(string(changes[0].After), tc.want) || !strings.HasPrefix(string(changes[0].After), "dependencies {\n") {
				t.Errorf("%s =\n%s\nwant a line %q in dependencies", tc.file, changes[0].After, tc.want)
			}
		})
	}
}
