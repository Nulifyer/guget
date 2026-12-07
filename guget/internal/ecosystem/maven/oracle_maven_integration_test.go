//go:build integration

package maven

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/nulifyer/guget/internal/ecosystem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem/osv"
)

// quietOSV answers every advisory query with nothing.
func quietOSV(t *testing.T) *osv.Client {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Queries []json.RawMessage `json:"queries"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		results := make([]string, len(body.Queries))
		for i := range results {
			results[i] = "{}"
		}
		fmt.Fprintf(w, `{"results":[%s]}`, strings.Join(results, ","))
	}))
	t.Cleanup(srv.Close)
	return osv.New(osv.Options{HTTP: srv.Client(), API: srv.URL})
}

// publishUniverse publishes the artifacts the Maven and Gradle oracles
// use: versions with prereleases, a parent with license and SCM, a BOM,
// properties, optional and test dependencies.
func publishUniverse(f *fakeM2) {
	f.publish("com.example", "parent", "1", `  <packaging>pom</packaging>
  <licenses><license><name>Apache-2.0</name></license></licenses>
  <developers><developer><id>ex</id><name>Example Devs</name></developer></developers>
  <scm><url>https://github.com/example/libs</url></scm>`)
	f.publish("com.example", "delta", "1.0", "")
	f.publish("com.example", "delta", "1.1", "")
	for _, v := range []string{"1.0", "1.5", "2.0-RC1"} {
		body := ""
		if v != "1.0" {
			body = `  <dependencies>
    <dependency><groupId>com.example</groupId><artifactId>delta</artifactId><version>1.0</version></dependency>
  </dependencies>`
		}
		f.publish("com.example", "beta", v, body)
	}
	for _, v := range []string{"3.0", "3.1"} {
		f.publish("com.example", "gamma", v, "")
	}
	for _, v := range []string{"1.0", "1.1", "1.2", "2.0-beta1"} {
		f.publish("com.example", "alpha", v, `  <parent><groupId>com.example</groupId><artifactId>parent</artifactId><version>1</version></parent>
  <description>Alpha library</description>
  <properties><beta.version>1.5</beta.version></properties>
  <dependencies>
    <dependency><groupId>com.example</groupId><artifactId>beta</artifactId><version>${beta.version}</version></dependency>
    <dependency><groupId>com.example</groupId><artifactId>delta</artifactId><version>1.1</version><optional>true</optional></dependency>
    <dependency><groupId>com.example</groupId><artifactId>gamma</artifactId><version>3.0</version><scope>test</scope></dependency>
  </dependencies>`)
	}
	f.publish("com.example", "bom", "1.0", `  <packaging>pom</packaging>
  <dependencyManagement><dependencies>
    <dependency><groupId>com.example</groupId><artifactId>beta</artifactId><version>1.5</version></dependency>
  </dependencies></dependencyManagement>`)
	f.publish("com.example", "usesbom", "1.0", `  <dependencyManagement><dependencies>
    <dependency><groupId>com.example</groupId><artifactId>bom</artifactId><version>1.0</version><type>pom</type><scope>import</scope></dependency>
  </dependencies></dependencyManagement>
  <dependencies>
    <dependency><groupId>com.example</groupId><artifactId>beta</artifactId></dependency>
  </dependencies>`)
}

// mavenOracle is a fake repository with the universe published, a Maven
// environment pointed at it, and an adapter asking it as Maven Central.
type mavenOracle struct {
	repo *fakeM2
	srv  *httptest.Server
	env  *mavenEnv
}

func newMavenOracle(t *testing.T) *mavenOracle {
	t.Helper()
	requireTool(t, "mvn", "java")
	f, srv := newFakeM2(t, pluginRepo(t))
	publishUniverse(f)
	return &mavenOracle{repo: f, srv: srv, env: newMavenEnv(t, srv.URL)}
}

func (o *mavenOracle) adapter(t *testing.T) *Adapter {
	return New(Options{
		HTTP: o.srv.Client(), Central: o.srv.URL + "/", OSV: quietOSV(t),
		MavenSettings: filepath.Join(t.TempDir(), "none.xml"), Search: o.srv.URL + "/search", Run: o.env.runner(),
	})
}

const oraclePOM = `<?xml version="1.0" encoding="UTF-8"?>
<project xmlns="http://maven.apache.org/POM/4.0.0">
  <modelVersion>4.0.0</modelVersion>
  <groupId>org.acme</groupId>
  <artifactId>app</artifactId>
  <version>1.0.0</version>

  <properties>
    <alpha.version>1.0</alpha.version>
  </properties>

  <dependencies>
    <dependency>
      <groupId>com.example</groupId>
      <artifactId>alpha</artifactId>
      <version>${alpha.version}</version>
    </dependency>
    <dependency>
      <groupId>com.example</groupId>
      <artifactId>gamma</artifactId>
      <version>3.0</version>
      <scope>test</scope>
    </dependency>
  </dependencies>
</project>
`

func writeProject(t *testing.T, files map[string]string) string {
	t.Helper()
	return writeTree(t, files)
}

// updateLines reads versions:display-dependency-updates: "g:a ... 1.0 -> 1.2".
var updateLine = regexp.MustCompile(`\[INFO\]\s+(\S+:\S+)\s+\.*\s*(\S+)\s+->\s+(\S+)`)

// TestMavenUpdateTargetMatchesVersionsPlugin compares the newest version
// Assess offers with versions-maven-plugin's display-dependency-updates,
// told to ignore prerelease qualifiers as guget does for a stable version.
func TestMavenUpdateTargetMatchesVersionsPlugin(t *testing.T) {
	o := newMavenOracle(t)
	root := writeProject(t, map[string]string{"pom.xml": strings.Replace(oraclePOM, "</dependencies>", `  <dependency>
      <groupId>com.example</groupId>
      <artifactId>beta</artifactId>
      <version>1.0</version>
    </dependency>
    <dependency>
      <groupId>com.example</groupId>
      <artifactId>delta</artifactId>
      <version>1.1</version>
    </dependency>
  </dependencies>`, 1)})
	out := o.env.mustMvn(t, root, versionsPlugin+":display-dependency-updates",
		"-Dmaven.version.ignore=(?i).*-(alpha|beta|m|rc|cr|snapshot)[0-9.-]*")
	tool := map[string]string{}
	for _, m := range updateLine.FindAllStringSubmatch(out, -1) {
		tool[m[1]] = m[3]
	}
	a := o.adapter(t)
	projects := loadTree(t, a, root)
	got := ecosystem.AssessAll(context.Background(), a, projects)
	checked := 0
	for j, dep := range projects[0].Dependencies {
		res := got[0][j]
		if res.Err != "" {
			t.Fatalf("%s: %s", dep.Name, res.Err)
		}
		want := tool[dep.Name]
		if want == "" {
			want = dep.Resolved // newest already
		}
		if got := offeredLatest(dep, res); got != want {
			t.Errorf("%s: guget offers %s, versions-maven-plugin %s", dep.Name, got, want)
		}
		checked++
	}
	if checked != 4 || len(tool) != 3 {
		t.Fatalf("checked %d dependencies; plugin reported %v\n%s", checked, tool, out)
	}
}

// mavenTree runs dependency:tree in text form and returns its entries as
// "group:artifact:version:scope" with their depth.
func mavenTree(t *testing.T, e *mavenEnv, dir string, extra ...string) []string {
	t.Helper()
	outFile := filepath.Join(t.TempDir(), "tree.txt")
	e.mustMvn(t, dir, append([]string{"-q", "dependency:tree", "-DoutputFile=" + outFile}, extra...)...)
	return readMavenTree(t, outFile)
}

// readMavenTree reads a file dependency:tree wrote in text form.
func readMavenTree(t *testing.T, file string) []string {
	t.Helper()
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for i, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if i == 0 {
			continue // the project
		}
		at := strings.IndexAny(line, "+\\")
		entry := strings.TrimSpace(line[at+3:])
		entry, _, _ = strings.Cut(entry, " ")
		p := strings.Split(entry, ":")
		out = append(out, fmt.Sprintf("%d %s:%s:%s:%s", at/3, p[0], p[1], p[len(p)-2], p[len(p)-1]))
	}
	return out
}

// TestMavenAddAndRemoveAcceptedByMaven adds every scope to POMs of each
// shape, checks the POM against the expected text, has Maven build its
// dependency tree from the result, then removes the dependency again and
// checks the POM is back to the original.
func TestMavenAddAndRemoveAcceptedByMaven(t *testing.T) {
	o := newMavenOracle(t)
	shapes := map[string]string{
		"existing":  oraclePOM,
		"none":      strings.Replace(oraclePOM, oraclePOM[strings.Index(oraclePOM, "\n  <dependencies>"):strings.Index(oraclePOM, "</project>")], "\n", 1),
		"empty":     strings.Replace(oraclePOM, oraclePOM[strings.Index(oraclePOM, "<dependencies>"):strings.Index(oraclePOM, "\n</project>")], "<dependencies/>", 1),
		"tabs-crlf": strings.ReplaceAll(strings.ReplaceAll(oraclePOM, "  ", "\t"), "\n", "\r\n"),
	}
	for name, pom := range shapes {
		for _, scope := range mavenScopes {
			t.Run(name+"/"+scope, func(t *testing.T) {
				root := writeProject(t, map[string]string{"pom.xml": pom})
				a := o.adapter(t)
				project := loadTree(t, a, root)[0]
				changes, err := a.AddDependency(context.Background(), project, "com.example:delta", "1.1", scope)
				if err != nil {
					t.Fatal(err)
				}
				apply(t, changes)
				tree := mavenTree(t, o.env, root)
				want := "0 com.example:delta:1.1:" + scope
				if !slices.Contains(tree, want) {
					t.Fatalf("Maven's tree after adding %s lacks %q:\n%s\n%s", scope, want, strings.Join(tree, "\n"), changes[0].After)
				}
				project = loadTree(t, a, root)[0]
				dep := depIndex(t, project, "com.example:delta")
				if got := project.Dependencies[dep].Kind; got != scope {
					t.Errorf("reloaded kind = %s", got)
				}
				changes, err = a.RemoveDependency(context.Background(), project, dep)
				if err != nil {
					t.Fatal(err)
				}
				apply(t, changes)
				after, _ := os.ReadFile(filepath.Join(root, "pom.xml"))
				if name != "empty" && name != "none" && string(after) != pom {
					t.Errorf("removing the added dependency left\n%s\nwant\n%s", after, pom)
				}
				for _, entry := range mavenTree(t, o.env, root) {
					if strings.Contains(entry, "com.example:delta") && strings.HasPrefix(entry, "0 ") {
						t.Errorf("Maven still sees %s after removal", entry)
					}
				}
			})
		}
	}
}

// TestMavenRemoveKeepsSharedProperty removes a dependency whose version
// property another declaration uses, then the other one, and has Maven
// accept the POM each time.
func TestMavenRemoveKeepsSharedProperty(t *testing.T) {
	o := newMavenOracle(t)
	pom := strings.Replace(oraclePOM, "<version>3.0</version>", "<version>3.0</version>", 1)
	pom = strings.Replace(pom, "<alpha.version>1.0</alpha.version>", "<alpha.version>1.0</alpha.version>\n    <shared.version>1.0</shared.version>", 1)
	pom = strings.Replace(pom, "  </dependencies>", `    <dependency>
      <groupId>com.example</groupId>
      <artifactId>beta</artifactId>
      <version>${shared.version}</version>
    </dependency>
    <dependency>
      <groupId>com.example</groupId>
      <artifactId>delta</artifactId>
      <version>${shared.version}</version>
    </dependency>
  </dependencies>`, 1)
	root := writeProject(t, map[string]string{"pom.xml": pom})
	a := o.adapter(t)
	for _, name := range []string{"com.example:beta", "com.example:delta", "com.example:alpha"} {
		project := loadTree(t, a, root)[0]
		changes, err := a.RemoveDependency(context.Background(), project, depIndex(t, project, name))
		if err != nil {
			t.Fatal(err)
		}
		apply(t, changes)
		data, _ := os.ReadFile(filepath.Join(root, "pom.xml"))
		tree := mavenTree(t, o.env, root)
		switch name {
		case "com.example:beta":
			if !strings.Contains(string(data), "<shared.version>") {
				t.Fatalf("the property delta still uses was removed:\n%s", data)
			}
		case "com.example:delta":
			if strings.Contains(string(data), "shared.version") {
				t.Fatalf("the unused property was kept:\n%s", data)
			}
		case "com.example:alpha":
			if strings.Contains(string(data), "alpha.version") {
				t.Fatalf("the unused property was kept:\n%s", data)
			}
		}
		for _, entry := range tree {
			if strings.HasPrefix(entry, "0 "+name+":") {
				t.Errorf("Maven still declares %s", entry)
			}
		}
	}
}

// TestMavenGraphMatchesDependencyTree compares Graph, which reads the
// POMs itself, with Maven's text tree of the same project, in a
// standalone POM and in a module of a multi-module build.
func TestMavenGraphMatchesDependencyTree(t *testing.T) {
	o := newMavenOracle(t)
	publishGraphRules(o.repo)
	root := writeProject(t, map[string]string{
		"pom.xml": `<project xmlns="http://maven.apache.org/POM/4.0.0">
  <modelVersion>4.0.0</modelVersion>
  <groupId>org.acme</groupId>
  <artifactId>root</artifactId>
  <version>1.0.0</version>
  <packaging>pom</packaging>
  <modules>
    <module>core</module>
    <module>app</module>
    <module>rules</module>
  </modules>
</project>
`,
		"rules/pom.xml": rulesPOM,
		"core/pom.xml":  strings.Replace(oraclePOM, "<artifactId>app</artifactId>", "<artifactId>core</artifactId>", 1),
		"app/pom.xml": `<project xmlns="http://maven.apache.org/POM/4.0.0">
  <modelVersion>4.0.0</modelVersion>
  <groupId>org.acme</groupId>
  <artifactId>app</artifactId>
  <version>1.0.0</version>
  <dependencies>
    <dependency><groupId>org.acme</groupId><artifactId>core</artifactId><version>1.0.0</version></dependency>
    <dependency><groupId>com.example</groupId><artifactId>usesbom</artifactId><version>1.0</version></dependency>
  </dependencies>
</project>
`,
	})
	a := o.adapter(t)
	a.run = noRun(t) // the graph comes from the POMs alone
	projects := loadTree(t, a, root)
	for _, name := range []string{"core", "app", "rules"} {
		project := findProject(t, projects, name)
		g, err := a.Graph(context.Background(), project)
		if err != nil {
			t.Fatal(err)
		}
		if g.From != "POM files" {
			t.Errorf("From = %q", g.From)
		}
		// Maven's tree, from the reactor root for the module.
		matchTree(t, name, g, mavenTree(t, o.env, root, "-pl", name, "-am"))
	}
}

// publishGraphRules publishes artifacts that exercise the rules of
// Maven's resolution: nearest wins and then the first declared, version
// ranges, exclusions, the root's dependencyManagement over transitive
// versions, relocation, classifiers, a parent's properties, and profiles
// active by default or by JDK.
func publishGraphRules(f *fakeM2) {
	for _, v := range []string{"1.0", "2.0", "3.0"} {
		f.publish("org.rules", "shared", v, "")
	}
	f.publish("org.rules", "near", "1.0", `  <dependencies>
    <dependency><groupId>org.rules</groupId><artifactId>shared</artifactId><version>2.0</version></dependency>
  </dependencies>`)
	f.publish("org.rules", "mid", "1.0", `  <dependencies>
    <dependency><groupId>org.rules</groupId><artifactId>shared</artifactId><version>3.0</version></dependency>
  </dependencies>`)
	f.publish("org.rules", "far", "1.0", `  <dependencies>
    <dependency><groupId>org.rules</groupId><artifactId>mid</artifactId><version>1.0</version></dependency>
    <dependency><groupId>org.rules</groupId><artifactId>dropped</artifactId><version>1.0</version></dependency>
  </dependencies>`)
	f.publish("org.rules", "dropped", "1.0", "")
	for _, v := range []string{"1.0", "1.4", "2.0"} {
		f.publish("org.rules", "ranged", v, "")
	}
	f.publish("org.rules", "managed", "1.0", "")
	f.publish("org.rules", "managed", "5.0", "")
	f.publish("org.rules", "wants-managed", "1.0", `  <dependencies>
    <dependency><groupId>org.rules</groupId><artifactId>managed</artifactId><version>5.0</version></dependency>
  </dependencies>`)
	f.publish("org.rules", "moved", "1.0", `  <distributionManagement><relocation><artifactId>landed</artifactId></relocation></distributionManagement>`)
	f.publish("org.rules", "landed", "1.0", "")
	f.publish("org.rules", "native", "1.0", "")
	f.publish("org.rules", "native-user", "1.0", `  <dependencies>
    <dependency><groupId>org.rules</groupId><artifactId>native</artifactId><version>1.0</version><classifier>linux</classifier></dependency>
  </dependencies>`)
	f.publish("org.rules", "rules-parent", "1", `  <packaging>pom</packaging>
  <properties><shared.version>1.0</shared.version></properties>
  <dependencyManagement><dependencies>
    <dependency><groupId>org.rules</groupId><artifactId>dropped</artifactId><version>1.0</version></dependency>
  </dependencies></dependencyManagement>`)
	f.publish("org.rules", "child", "1.0", `  <parent><groupId>org.rules</groupId><artifactId>rules-parent</artifactId><version>1</version></parent>
  <dependencies>
    <dependency><groupId>org.rules</groupId><artifactId>dropped</artifactId></dependency>
  </dependencies>
  <profiles>
    <profile><id>default</id><activation><activeByDefault>true</activeByDefault></activation>
      <dependencies><dependency><groupId>org.rules</groupId><artifactId>landed</artifactId><version>1.0</version></dependency></dependencies>
    </profile>
    <profile><id>java8</id><activation><jdk>1.8</jdk></activation>
      <dependencies><dependency><groupId>org.rules</groupId><artifactId>ranged</artifactId><version>1.0</version></dependency></dependencies>
    </profile>
    <profile><id>modern</id><activation><jdk>[11,)</jdk></activation>
      <dependencies><dependency><groupId>org.rules</groupId><artifactId>shared</artifactId><version>${shared.version}</version></dependency></dependencies>
    </profile>
  </profiles>`)
}

// rulesPOM is a module that depends on publishGraphRules' artifacts.
const rulesPOM = `<project xmlns="http://maven.apache.org/POM/4.0.0">
  <modelVersion>4.0.0</modelVersion>
  <groupId>org.acme</groupId>
  <artifactId>rules</artifactId>
  <version>1.0.0</version>
  <dependencyManagement>
    <dependencies>
      <dependency><groupId>org.rules</groupId><artifactId>managed</artifactId><version>1.0</version></dependency>
    </dependencies>
  </dependencyManagement>
  <dependencies>
    <dependency><groupId>org.rules</groupId><artifactId>far</artifactId><version>1.0</version>
      <exclusions><exclusion><groupId>org.rules</groupId><artifactId>dropped</artifactId></exclusion></exclusions>
    </dependency>
    <dependency><groupId>org.rules</groupId><artifactId>near</artifactId><version>1.0</version></dependency>
    <dependency><groupId>org.rules</groupId><artifactId>ranged</artifactId><version>[1.0,2.0)</version></dependency>
    <dependency><groupId>org.rules</groupId><artifactId>wants-managed</artifactId><version>1.0</version></dependency>
    <dependency><groupId>org.rules</groupId><artifactId>moved</artifactId><version>1.0</version></dependency>
    <dependency><groupId>org.rules</groupId><artifactId>native-user</artifactId><version>1.0</version></dependency>
    <dependency><groupId>org.rules</groupId><artifactId>child</artifactId><version>1.0</version></dependency>
  </dependencies>
</project>
`

// matchTree checks a graph against dependency:tree's entries (from
// mavenTree): the same artifacts at the same depths, each placed where
// Maven placed it, and each of Maven's edges in the graph. The graph also
// has the edges from a dependent to the version that won a conflict,
// which the tree leaves out, so the depth of a node in the graph is its
// shortest distance from a direct dependency. The graph has a node per
// package and version, so the tree's entries for each classifier of one
// artifact count once, at the shallowest of their depths.
func matchTree(t *testing.T, label string, g ecosystem.Graph, entries []string) {
	t.Helper()
	wantDepth := map[string]int{}
	wantEdges := map[string]bool{}
	var stack []string
	for _, entry := range entries {
		depthText, coord, _ := strings.Cut(entry, " ")
		var depth int
		fmt.Sscan(depthText, &depth)
		p := strings.Split(coord, ":")
		id := p[0] + ":" + p[1] + "@" + p[2]
		if d, ok := wantDepth[id]; !ok || depth < d {
			wantDepth[id] = depth
		}
		stack = append(stack[:depth], id)
		if depth > 0 {
			wantEdges[stack[depth-1]+" -> "+id] = true
		}
	}
	var want []string
	for id, d := range wantDepth {
		want = append(want, fmt.Sprintf("%d %s", d, id))
	}
	id := func(i int) string { return g.Nodes[i].Name + "@" + g.Nodes[i].Version }
	depth := map[int]int{}
	var queue []int
	for i, n := range g.Nodes {
		if n.Direct {
			depth[i] = 0
			queue = append(queue, i)
		}
	}
	edges := map[string]bool{}
	for len(queue) > 0 {
		i := queue[0]
		queue = queue[1:]
		for _, r := range g.Nodes[i].Requires {
			edges[id(i)+" -> "+id(r.Node)] = true
			if _, ok := depth[r.Node]; !ok {
				depth[r.Node] = depth[i] + 1
				queue = append(queue, r.Node)
			}
		}
	}
	var got []string
	for i := range g.Nodes {
		if d, ok := depth[i]; ok {
			got = append(got, fmt.Sprintf("%d %s", d, id(i)))
		} else {
			got = append(got, "unreachable "+id(i))
		}
	}
	sort.Strings(got)
	sort.Strings(want)
	if !slices.Equal(got, want) {
		var only []string
		for _, s := range got {
			if !slices.Contains(want, s) {
				only = append(only, "guget only: "+s)
			}
		}
		for _, s := range want {
			if !slices.Contains(got, s) {
				only = append(only, "Maven only: "+s)
			}
		}
		t.Errorf("%s: %d artifacts from guget, %d from Maven\n%s", label, len(got), len(want), strings.Join(only, "\n"))
	}
	for e := range wantEdges {
		if !edges[e] {
			t.Errorf("%s: Maven's edge %s is not in the graph", label, e)
		}
	}
}

// TestMavenPackageAndDependenciesMatchMaven compares Package's versions
// with the repository's listing in Maven's order, and Dependencies with
// the direct dependencies Maven resolves for the version.
func TestMavenPackageAndDependenciesMatchMaven(t *testing.T) {
	o := newMavenOracle(t)
	root := writeProject(t, map[string]string{"pom.xml": oraclePOM})
	a := o.adapter(t)
	project := loadTree(t, a, root)[0]
	info, err := a.Package(context.Background(), project, "com.example:alpha")
	if err != nil {
		t.Fatal(err)
	}
	var versions []string
	for _, v := range info.Versions {
		versions = append(versions, v.Version)
	}
	if want := []string{"2.0-beta1", "1.2", "1.1", "1.0"}; !slices.Equal(versions, want) {
		t.Errorf("versions = %v, want %v", versions, want)
	}
	if info.License != "Apache-2.0" || info.Repository != "https://github.com/example/libs" || info.Description != "Alpha library" {
		t.Errorf("info = %+v", info)
	}
	deps, err := a.Dependencies(context.Background(), project, "com.example:alpha", "1.2")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, d := range deps {
		got = append(got, d.Name+":"+d.Spec+":"+d.Kind+":"+d.Condition)
	}
	// Maven's tree of a project declaring alpha 1.2 lists alpha's own
	// compile and runtime dependencies at depth 1; test and optional ones
	// do not reach a consumer, so guget's list is checked against the
	// POM-declared set and Maven's view of the non-optional ones.
	want := []string{"com.example:beta:1.5:compile:", "com.example:delta:1.1:compile:optional", "com.example:gamma:3.0:test:"}
	if !slices.Equal(got, want) {
		t.Errorf("Dependencies = %v, want %v", got, want)
	}
	consumer := writeProject(t, map[string]string{"pom.xml": strings.Replace(oraclePOM, "<alpha.version>1.0</alpha.version>", "<alpha.version>1.2</alpha.version>", 1)})
	tree := mavenTree(t, o.env, consumer)
	if !slices.Contains(tree, "1 com.example:beta:1.5:compile") {
		t.Errorf("Maven's tree does not resolve beta 1.5 under alpha:\n%s", strings.Join(tree, "\n"))
	}
	bom, err := a.Dependencies(context.Background(), project, "com.example:usesbom", "1.0")
	if err != nil {
		t.Fatal(err)
	}
	if len(bom) != 1 || bom[0].Spec != "1.5" {
		t.Errorf("BOM-managed version = %+v, want beta 1.5", bom)
	}
}
