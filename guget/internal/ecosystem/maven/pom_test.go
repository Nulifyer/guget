package maven

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
)

type wantDep struct {
	project, name, kind string
	spec, effective     string
	resolved            string
	owner               string // relative to the scenario root
	source              string // "central", "google", "portal", or "" for none
	reason              string // "" when editable
}

func (a *Adapter) sourceLabel(src string) string {
	switch src {
	case a.central:
		return "central"
	case a.google:
		return "google"
	case a.portal:
		return "portal"
	}
	return src
}

func checkDeps(t *testing.T, a *Adapter, root string, projects []ecosystem.Project, wants []wantDep) {
	t.Helper()
	for _, w := range wants {
		d := findDep(t, findProject(t, projects, w.project), w.name, w.kind)
		got := wantDep{
			project: w.project, name: d.Name, kind: d.Kind, spec: d.Spec, effective: d.EffectiveSpec, resolved: d.Resolved,
			owner: rel(root, d.VersionOwner), source: a.sourceLabel(d.Source), reason: d.Edit.Reason,
		}
		if got != w {
			t.Errorf("%s %s:\n got  %+v\n want %+v", w.project, w.name, got, w)
		}
		if d.Edit.Supported != (w.reason == "") {
			t.Errorf("%s %s: Supported = %v with reason %q", w.project, w.name, d.Edit.Supported, d.Edit.Reason)
		}
	}
}

func TestLoadMavenMultiModule(t *testing.T) {
	a := New(Options{})
	root := scenario(t, "maven-multimodule")
	projects := loadTree(t, a, root)

	if len(projects) != 3 {
		t.Fatalf("got %d projects, want 3 (shop-api lives under packages/, which the walk skips)", len(projects))
	}
	for name, ws := range map[string]string{"shop-parent": "", "shop-core": "pom.xml", "shop-api": "pom.xml"} {
		p := findProject(t, projects, name)
		if p.Tool != "maven" || p.Ecosystem != ecosystem.Maven || rel(root, p.WorkspaceRoot) != ws || p.Lockfile != "" {
			t.Errorf("%s: tool %q ecosystem %q workspace %q lockfile %q", name, p.Tool, p.Ecosystem, rel(root, p.WorkspaceRoot), p.Lockfile)
		}
	}

	checkDeps(t, a, root, projects, []wantDep{
		{"shop-parent", "org.springframework.boot:spring-boot-starter-parent", "parent", "3.2.2", "3.2.2", "3.2.2", "pom.xml", "central", ""},
		{"shop-parent", "com.google.guava:guava", "managed", "${guava.version}", "32.1.3-jre", "32.1.3-jre", "pom.xml", "central", ""},
		{"shop-parent", "com.fasterxml.jackson:jackson-bom", "import", "${jackson.version}", "2.16.1", "2.16.1", "pom.xml", "central", ""},
		// A property defined through another property is edited where the literal is.
		{"shop-parent", "org.mapstruct:mapstruct", "managed", "${mapstruct.version}", "1.5.5.Final", "1.5.5.Final", "pom.xml", "central", ""},
		{"shop-parent", "org.apache.maven.plugins:maven-enforcer-plugin", "plugin", "3.4.1", "3.4.1", "3.4.1", "pom.xml", "central", ""},
		// pluginManagement plugin without a groupId gets Maven's default.
		{"shop-parent", "org.apache.maven.plugins:maven-surefire-plugin", "plugin", "3.2.5", "3.2.5", "3.2.5", "pom.xml", "central", ""},

		{"shop-core", "com.example:shop-parent", "parent", "1.0.0-SNAPSHOT", "1.0.0-SNAPSHOT", "1.0.0-SNAPSHOT", "shop-core/pom.xml", "", "module in this build"},
		{"shop-core", "com.google.guava:guava", "compile", "", "32.1.3-jre", "32.1.3-jre", "pom.xml", "central", "version managed by shop-parent"},
		{"shop-core", "org.apache.commons:commons-lang3", "compile", "${commons.version}", "3.14.0", "3.14.0", "shop-core/pom.xml", "central", ""},
		{"shop-core", "com.fasterxml.jackson.core:jackson-databind", "compile", "", "", "", "shop-core/pom.xml", "central", "version managed by jackson-bom or spring-boot-starter-parent"},
		{"shop-core", "org.mapstruct:mapstruct", "compile", "", "1.5.5.Final", "1.5.5.Final", "pom.xml", "central", "version managed by shop-parent"},
		{"shop-core", "org.apache.logging.log4j:log4j-core", "compile", "2.14.1", "2.14.1", "2.14.1", "shop-core/pom.xml", "central", ""},
		{"shop-core", "org.springframework:spring-web", "compile", "[6.0,6.2)", "[6.0,6.2)", "", "shop-core/pom.xml", "central", "version range [6.0,6.2)"},
		{"shop-core", "org.junit.jupiter:junit-jupiter", "test", "5.10.2", "5.10.2", "5.10.2", "shop-core/pom.xml", "central", ""},
		{"shop-core", "org.apache.maven.plugins:maven-surefire-plugin", "plugin", "", "3.2.5", "3.2.5", "pom.xml", "central", "version managed by shop-parent"},

		{"shop-api", "com.example:shop-core", "compile", "${project.version}", "1.0.0-SNAPSHOT", "1.0.0-SNAPSHOT", "packages/shop-api/pom.xml", "", "module in this build"},
		{"shop-api", "org.yaml:snakeyaml", "compile", "1.33", "1.33", "1.33", "packages/shop-api/pom.xml", "central", ""},
		{"shop-api", "io.micrometer:micrometer-core", "compile", "${revision}", "", "", "packages/shop-api/pom.xml", "central", "property ${revision} is not defined in this workspace"},
		{"shop-api", "org.springframework.boot:spring-boot-starter-test", "test", "${project.parent.version}", "1.0.0-SNAPSHOT", "1.0.0-SNAPSHOT", "packages/shop-api/pom.xml", "central", "version comes from ${project.parent.version}"},
	})

	// Repositories are kept without credentials, inherited by modules.
	for _, p := range projects {
		repos := a.repos[p.Manifest]
		want := []repoRef{{id: "internal", url: "https://repo.example.com/maven2/"}}
		if !slices.Equal(repos.libs, want) || len(repos.plugins) != 0 {
			t.Errorf("%s repositories = %+v", p.Name, repos)
		}
	}
}

func TestLoadMavenEdgeCases(t *testing.T) {
	root := writeTree(t, map[string]string{
		"pom.xml": `<?xml version="1.0" encoding="ISO-8859-1"?>
<project>
  <groupId>org.acme</groupId>
  <artifactId>standalone</artifactId>
  <version>2.0</version>
  <properties>
    <self>${self}</self>
    <mixed>1.0-${suffix}</mixed>
    <suffix>jre</suffix>
  </properties>
  <dependencies>
    <dependency><groupId>a</groupId><artifactId>self-ref</artifactId><version>${self}</version></dependency>
    <dependency><groupId>a</groupId><artifactId>mixed</artifactId><version>${mixed}</version></dependency>
    <dependency><groupId>a</groupId><artifactId>built</artifactId><version>1.0-${suffix}</version></dependency>
    <dependency><groupId>a</groupId><artifactId>runtime</artifactId><version>1.0</version><scope>runtime</scope></dependency>
    <dependency><groupId>a</groupId><artifactId>provided</artifactId><version>1.0</version><scope>provided</scope></dependency>
    <dependency><groupId>a</groupId><artifactId>none</artifactId></dependency>
    <dependency><groupId>a</groupId><artifactId>latest</artifactId><version>LATEST</version></dependency>
    <dependency><groupId>androidx.core</groupId><artifactId>core</artifactId><version>1.12.0</version></dependency>
  </dependencies>
  <build>
    <plugins><plugin><artifactId>maven-compiler-plugin</artifactId></plugin></plugins>
    <extensions><extension><groupId>kr.motd.maven</groupId><artifactId>os-maven-plugin</artifactId><version>1.7.1</version></extension></extensions>
  </build>
</project>`,
		"broken/pom.xml": `<project><dependencies>`,
	})
	a := New(Options{})
	files := walk(t, a, root)
	projects, warnings := a.Load(root, files)
	if len(warnings) != 1 || !strings.Contains(warnings[0], filepath.FromSlash("broken/pom.xml")) {
		t.Errorf("warnings = %v, want one for broken/pom.xml", warnings)
	}
	checkDeps(t, a, root, projects, []wantDep{
		{"standalone", "a:self-ref", "compile", "${self}", "", "", "pom.xml", "central", "property ${self} refers to itself"},
		{"standalone", "a:mixed", "compile", "${mixed}", "1.0-jre", "1.0-jre", "pom.xml", "central", "version is built from property expressions"},
		{"standalone", "a:built", "compile", "1.0-${suffix}", "1.0-jre", "1.0-jre", "pom.xml", "central", "version is built from property expressions"},
		{"standalone", "a:runtime", "runtime", "1.0", "1.0", "1.0", "pom.xml", "central", ""},
		{"standalone", "a:provided", "provided", "1.0", "1.0", "1.0", "pom.xml", "central", ""},
		{"standalone", "a:none", "compile", "", "", "", "pom.xml", "central", "no version declared"},
		{"standalone", "a:latest", "compile", "LATEST", "LATEST", "", "pom.xml", "central", "dynamic version LATEST"},
		{"standalone", "androidx.core:core", "compile", "1.12.0", "1.12.0", "1.12.0", "pom.xml", "central", ""},
		{"standalone", "org.apache.maven.plugins:maven-compiler-plugin", "plugin", "", "", "", "pom.xml", "central", "version chosen by Maven"},
		{"standalone", "kr.motd.maven:os-maven-plugin", "extension", "1.7.1", "1.7.1", "1.7.1", "pom.xml", "central", ""},
	})
}

func TestLoadMavenNestedAggregators(t *testing.T) {
	root := writeTree(t, map[string]string{
		"pom.xml": `<project><groupId>g</groupId><artifactId>top</artifactId><version>1</version>
  <modules><module>out/mid</module><module>missing</module></modules></project>`,
		"out/mid/pom.xml": `<project><groupId>g</groupId><artifactId>mid</artifactId><version>1</version>
  <modules><module>leaf</module></modules></project>`,
		"out/mid/leaf/pom.xml": `<project><parent><groupId>g</groupId><artifactId>mid</artifactId><version>1</version><relativePath>..</relativePath></parent>
  <artifactId>leaf</artifactId>
  <dependencies><dependency><groupId>g</groupId><artifactId>top</artifactId><version>1</version></dependency></dependencies></project>`,
	})
	a := New(Options{})
	projects, warnings := a.Load(root, walk(t, a, root))
	if len(warnings) != 1 || !strings.Contains(warnings[0], "module missing") {
		t.Errorf("warnings = %v", warnings)
	}
	if len(projects) != 3 {
		t.Fatalf("got %d projects", len(projects))
	}
	if ws := rel(root, findProject(t, projects, "mid").WorkspaceRoot); ws != "pom.xml" {
		t.Errorf("mid workspace = %q", ws)
	}
	leaf := findProject(t, projects, "leaf")
	if ws := rel(root, leaf.WorkspaceRoot); ws != "out/mid/pom.xml" {
		t.Errorf("leaf workspace = %q, want the innermost aggregator", ws)
	}
	if d := findDep(t, leaf, "g:mid", "parent"); d.Edit.Reason != "module in this build" || d.Source != "" {
		t.Errorf("parent link = %+v", d)
	}
	if d := findDep(t, leaf, "g:top", "compile"); d.Edit.Reason != "module in this build" || d.Resolved != "1" {
		t.Errorf("module dependency = %+v", d)
	}
}
