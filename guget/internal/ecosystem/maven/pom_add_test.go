package maven

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
)

func addToPOM(t *testing.T, pom, name, version, scope string) string {
	t.Helper()
	root := writeTree(t, map[string]string{"pom.xml": pom})
	a := New(Options{MavenSettings: filepath.Join(t.TempDir(), "none.xml")})
	project := loadTree(t, a, root)[0]
	changes, err := a.AddDependency(context.Background(), nil, project, name, version, scope)
	if err != nil {
		t.Fatal(err)
	}
	if len(changes) != 1 || changes[0].Path != filepath.Join(root, "pom.xml") {
		t.Fatalf("changes = %+v", changes)
	}
	return string(changes[0].After)
}

func TestAddPOMShapes(t *testing.T) {
	tests := []struct {
		name, pom, scope, want string
	}{
		{
			name:  "appends after the last dependency with its indentation",
			scope: "test",
			pom: `<project>
    <modelVersion>4.0.0</modelVersion>
    <artifactId>app</artifactId>
    <dependencies>
        <dependency>
            <groupId>a</groupId>
            <artifactId>b</artifactId>
            <version>1</version>
        </dependency>
    </dependencies>
</project>
`,
			want: `<project>
    <modelVersion>4.0.0</modelVersion>
    <artifactId>app</artifactId>
    <dependencies>
        <dependency>
            <groupId>a</groupId>
            <artifactId>b</artifactId>
            <version>1</version>
        </dependency>
        <dependency>
            <groupId>com.example</groupId>
            <artifactId>lib</artifactId>
            <version>2.0</version>
            <scope>test</scope>
        </dependency>
    </dependencies>
</project>
`,
		},
		{
			name:  "creates dependencies after properties, before build, with blank lines kept",
			scope: "compile",
			pom:   "<project>\r\n\t<artifactId>app</artifactId>\r\n\r\n\t<properties>\r\n\t\t<x>1</x>\r\n\t</properties>\r\n\r\n\t<build/>\r\n</project>\r\n",
			want: "<project>\r\n\t<artifactId>app</artifactId>\r\n\r\n\t<properties>\r\n\t\t<x>1</x>\r\n\t</properties>\r\n\r\n" +
				"\t<dependencies>\r\n\t\t<dependency>\r\n\t\t\t<groupId>com.example</groupId>\r\n\t\t\t<artifactId>lib</artifactId>\r\n\t\t\t<version>2.0</version>\r\n\t\t</dependency>\r\n\t</dependencies>\r\n\r\n\t<build/>\r\n</project>\r\n",
		},
		{
			name:  "fills an empty element",
			scope: "provided",
			pom:   "<project>\n  <artifactId>app</artifactId>\n  <dependencies/>\n</project>\n",
			want: "<project>\n  <artifactId>app</artifactId>\n  <dependencies>\n    <dependency>\n      <groupId>com.example</groupId>\n" +
				"      <artifactId>lib</artifactId>\n      <version>2.0</version>\n      <scope>provided</scope>\n    </dependency>\n  </dependencies>\n</project>\n",
		},
		{
			name:  "fills an element holding only whitespace",
			scope: "runtime",
			pom:   "<project>\n  <artifactId>app</artifactId>\n  <dependencies>\n  </dependencies>\n</project>\n",
			want: "<project>\n  <artifactId>app</artifactId>\n  <dependencies>\n    <dependency>\n      <groupId>com.example</groupId>\n" +
				"      <artifactId>lib</artifactId>\n      <version>2.0</version>\n      <scope>runtime</scope>\n    </dependency>\n  </dependencies>\n</project>\n",
		},
		{
			name:  "fills an element with nothing between its tags",
			scope: "compile",
			pom:   "<project>\n  <artifactId>app</artifactId>\n  <dependencies></dependencies>\n</project>\n",
			want: "<project>\n  <artifactId>app</artifactId>\n  <dependencies>\n    <dependency>\n      <groupId>com.example</groupId>\n" +
				"      <artifactId>lib</artifactId>\n      <version>2.0</version>\n    </dependency>\n  </dependencies>\n</project>\n",
		},
		{
			name:  "leaves dependencyManagement and profiles alone",
			scope: "compile",
			pom: `<project>
  <artifactId>app</artifactId>
  <dependencyManagement>
    <dependencies>
      <dependency><groupId>x</groupId><artifactId>y</artifactId><version>1</version></dependency>
    </dependencies>
  </dependencyManagement>
  <profiles>
    <profile><id>p</id><dependencies></dependencies></profile>
  </profiles>
</project>
`,
			want: `<project>
  <artifactId>app</artifactId>
  <dependencyManagement>
    <dependencies>
      <dependency><groupId>x</groupId><artifactId>y</artifactId><version>1</version></dependency>
    </dependencies>
  </dependencyManagement>
  <dependencies>
    <dependency>
      <groupId>com.example</groupId>
      <artifactId>lib</artifactId>
      <version>2.0</version>
    </dependency>
  </dependencies>
  <profiles>
    <profile><id>p</id><dependencies></dependencies></profile>
  </profiles>
</project>
`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := addToPOM(t, tt.pom, "com.example:lib", "2.0", tt.scope); got != tt.want {
				t.Errorf("got\n%s\nwant\n%s", got, tt.want)
			}
		})
	}
}

func TestAddPOMRefusals(t *testing.T) {
	pom := `<project>
  <artifactId>app</artifactId>
  <properties><g>com.example</g></properties>
  <dependencies>
    <dependency><groupId>${g}</groupId><artifactId>lib</artifactId><version>1</version><scope>test</scope></dependency>
  </dependencies>
</project>
`
	root := writeTree(t, map[string]string{"pom.xml": pom})
	a := New(Options{MavenSettings: filepath.Join(t.TempDir(), "none.xml")})
	project := loadTree(t, a, root)[0]
	for _, tt := range []struct{ name, version, kind, want string }{
		{"com.example:lib", "2.0", "compile", "already declares com.example:lib (scope test)"},
		{"com.example", "2.0", "compile", "not a package name"},
		{"com.example:other", "[1,2)", "compile", "not a version"},
		{"com.example:other", "1.0", "implementation", "choose one of compile, test, provided, runtime"},
	} {
		_, err := a.AddDependency(context.Background(), nil, project, tt.name, tt.version, tt.kind)
		if err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("AddDependency(%s, %s, %s) = %v, want %q", tt.name, tt.version, tt.kind, err, tt.want)
		}
	}
	if got := ecosystem.PlaceKinds(a.AddPlaces(project)); strings.Join(got, ",") != "compile,test,provided,runtime" {
		t.Errorf("AddPlaces = %v", got)
	}
}

func TestRemovePOM(t *testing.T) {
	pom := `<project>
  <artifactId>app</artifactId>
  <packaging>jar</packaging>
  <parent><groupId>p</groupId><artifactId>parent</artifactId><version>1</version></parent>
  <properties>
    <lib.version>1.0</lib.version>
    <shared.version>2.0</shared.version>
  </properties>
  <dependencyManagement>
    <dependencies>
      <dependency><groupId>x</groupId><artifactId>bom</artifactId><version>1</version><type>pom</type><scope>import</scope></dependency>
      <dependency><groupId>x</groupId><artifactId>managed</artifactId><version>1</version></dependency>
    </dependencies>
  </dependencyManagement>
  <dependencies>
    <dependency>
      <groupId>com.example</groupId>
      <artifactId>lib</artifactId>
      <version>${lib.version}</version>
    </dependency>
    <dependency> <!-- shares a version -->
      <groupId>com.example</groupId>
      <artifactId>one</artifactId>
      <version>${shared.version}</version>
    </dependency>
    <dependency>
      <groupId>com.example</groupId>
      <artifactId>two</artifactId>
      <version>${shared.version}</version>
      <scope>test</scope>
    </dependency>
  </dependencies>
  <build><plugins><plugin><artifactId>maven-jar-plugin</artifactId><version>3</version></plugin></plugins></build>
</project>
`
	root := writeTree(t, map[string]string{"pom.xml": pom})
	a := New(Options{MavenSettings: filepath.Join(t.TempDir(), "none.xml")})
	project := loadTree(t, a, root)[0]
	remove := func(name, kind string) (string, error) {
		for i, d := range project.Dependencies {
			if d.Name == name && d.Kind == kind {
				changes, err := a.RemoveDependency(context.Background(), nil, project, i)
				if err != nil {
					return "", err
				}
				return string(changes[0].After), nil
			}
		}
		t.Fatalf("no %s %s", kind, name)
		return "", nil
	}
	got, err := remove("com.example:lib", "compile")
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Replace(pom, "    <lib.version>1.0</lib.version>\n", "", 1)
	want = strings.Replace(want, `    <dependency>
      <groupId>com.example</groupId>
      <artifactId>lib</artifactId>
      <version>${lib.version}</version>
    </dependency>
`, "", 1)
	if got != want {
		t.Errorf("removing lib:\n%s\nwant\n%s", got, want)
	}
	got, err = remove("com.example:two", "test")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, "<shared.version>2.0</shared.version>") || strings.Contains(got, "<artifactId>two</artifactId>") {
		t.Errorf("removing two dropped the property one still uses, or kept two:\n%s", got)
	}
	got, err = remove("com.example:one", "compile")
	if err != nil {
		t.Fatal(err)
	}
	// The comment inside the element goes with it; the property stays for
	// two.
	if strings.Contains(got, "<artifactId>one</artifactId>") || strings.Contains(got, "shares a version") ||
		!strings.Contains(got, "<shared.version>2.0</shared.version>") {
		t.Errorf("removing one:\n%s", got)
	}
	for _, tt := range []struct{ name, kind, want string }{
		{"p:parent", "parent", "parent POM"},
		{"x:bom", "import", "BOM import"},
		{"x:managed", "managed", "dependencyManagement"},
		{"org.apache.maven.plugins:maven-jar-plugin", "plugin", "build plugins"},
	} {
		if _, err := remove(tt.name, tt.kind); err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("removing %s = %v, want %q", tt.name, err, tt.want)
		}
	}
}

func TestRemovePOMKeepsPropertyOfParentPOM(t *testing.T) {
	pom := `<project>
  <artifactId>parent</artifactId>
  <packaging>pom</packaging>
  <properties>
    <lib.version>1.0</lib.version>
  </properties>
  <dependencies>
    <dependency>
      <groupId>com.example</groupId>
      <artifactId>lib</artifactId>
      <version>${lib.version}</version>
    </dependency>
  </dependencies>
</project>
`
	root := writeTree(t, map[string]string{"pom.xml": pom})
	a := New(Options{MavenSettings: filepath.Join(t.TempDir(), "none.xml")})
	project := loadTree(t, a, root)[0]
	changes, err := a.RemoveDependency(context.Background(), nil, project, depIndex(t, project, "com.example:lib"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(changes[0].After), "<lib.version>1.0</lib.version>") {
		t.Errorf("a pom-packaged POM's property may be used by modules, but was removed:\n%s", changes[0].After)
	}
}

func TestRemovePOMRejectsStaleIndex(t *testing.T) {
	root := writeTree(t, map[string]string{"pom.xml": `<project><artifactId>a</artifactId><dependencies>
<dependency><groupId>g</groupId><artifactId>x</artifactId><version>1</version></dependency>
</dependencies></project>`})
	a := New(Options{MavenSettings: filepath.Join(t.TempDir(), "none.xml")})
	project := loadTree(t, a, root)[0]
	if err := os.WriteFile(project.Manifest, []byte(`<project><artifactId>a</artifactId></project>`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := a.RemoveDependency(context.Background(), nil, project, 0); err == nil || !strings.Contains(err.Error(), "changed since it was read") {
		t.Errorf("err = %v", err)
	}
	if _, err := a.RemoveDependency(context.Background(), nil, project, 5); err == nil {
		t.Error("out-of-range index accepted")
	}
}

// A version the parent in the workspace manages at the requested value is
// left out, so the managed entry keeps owning it; another version is
// written as a literal.
func TestAddPOMLeavesOutManagedVersion(t *testing.T) {
	root := writeTree(t, map[string]string{
		"pom.xml": `<project><groupId>g</groupId><artifactId>parent</artifactId><version>1</version><packaging>pom</packaging>
  <modules><module>app</module></modules>
  <properties><lib.version>2.0</lib.version></properties>
  <dependencyManagement><dependencies>
    <dependency><groupId>com.example</groupId><artifactId>lib</artifactId><version>${lib.version}</version></dependency>
  </dependencies></dependencyManagement>
</project>`,
		"app/pom.xml": "<project>\n  <parent><groupId>g</groupId><artifactId>parent</artifactId><version>1</version></parent>\n  <artifactId>app</artifactId>\n</project>\n",
	})
	a := New(Options{MavenSettings: filepath.Join(t.TempDir(), "none.xml")})
	app := findProject(t, loadTree(t, a, root), "app")
	for version, want := range map[string]bool{"2.0": false, "2.1": true} {
		changes, err := a.AddDependency(context.Background(), nil, app, "com.example:lib", version, "")
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(string(changes[0].After), "<version>"+version+"</version>"); got != want {
			t.Errorf("adding %s writes a version = %v, want %v:\n%s", version, got, want, changes[0].After)
		}
	}
}
