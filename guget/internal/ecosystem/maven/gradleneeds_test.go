package maven

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// TestGradleReach reads which projects a root script's declaration is for, as
// Gradle 8.14.3 and 9.9.4 gave each to the projects a, b, c and a:n. Where the
// script chooses with code, guget says so.
func TestGradleReach(t *testing.T) {
	const unread = "?"
	for _, tc := range []struct{ groovy, kotlin, want string }{
		{"%s", "%s", ":"},
		{"subprojects { %s }", "subprojects { %s }", ":a :b :c :a:n"},
		{"allprojects { %s }", "allprojects { %s }", ": :a :b :c :a:n"},
		{"project(':a') { %s }", `project(":a") { %s }`, ":a"},
		{"project('b') { %s }", `project("b") { %s }`, ":b"},
		{"project(':a:n') { %s }", `rootProject.project(":a:n") { %s }`, ":a:n"},
		{"project(':a').%s", `project(":a").%s`, ":a"},
		{"project.%s", "project.%s", ":"},
		{"configure(project(':b')) { %s }", `configure(setOf(project(":b"))) { %s }`, ":b"},
		{"configure([project(':a'), project(':c')]) { %s }", "configure(listOf(\n  project(\":a\"),\n  project(\":c\"),\n)) { %s }", ":a :c"},
		{"configure(subprojects) { %s }", "configure(subprojects) { %s }", ":a :b :c :a:n"},
		{"configure(rootProject.allprojects) { %s }", "configure(allprojects) { %s }", ": :a :b :c :a:n"},
		{"configure(rootProject) { %s }", "configure(listOf(rootProject)) { %s }", ":"},
		{"configure(subprojects - project(':c')) { %s }", `configure(subprojects - project(":c")) { %s }`, ":a :b :a:n"},
		{"configure(allprojects - [project(':a'), project(':b')]) { %s }", `configure(allprojects - setOf(project(":a"), project(":b"))) { %s }`, ": :c :a:n"},
		{"subprojects.each { %s }", "subprojects.forEach { %s }", ":"},
		{"subprojects.each { it.%s }", "subprojects.forEach { it.%s }", unread},
		{"configure(subprojects.findAll { it.name != 'a' }) { %s }", `configure(subprojects.filter { it.name != "a" }) { %s }`, unread},
		{"configure(libraries) { %s }", "configure(libraries) { %s }", unread},
		{"project(\":$name\") { %s }", `project(":$name") { %s }`, unread},
		{"project(':a') { subprojects { %s } }", `project(":a") { subprojects { %s } }`, unread},
		{"subprojects { if (name == 'a') { %s } }", `subprojects { if (name == "a") { %s } }`, ":a :b :c :a:n " + unread},
	} {
		for file, body := range map[string]string{"build.gradle": tc.groovy, "build.gradle.kts": tc.kotlin} {
			s := lexScript(filepath.Join("dir", file), []byte(fmt.Sprintf(body, `dependencies { implementation("g:a:1") }`)))
			r := s.reach(s.decls()[0].at)
			var got []string
			for _, path := range []string{":", ":a", ":b", ":c", ":a:n"} {
				if r.takes(path) {
					got = append(got, path)
				}
			}
			if r.unread != "" {
				got = append(got, unread)
				if !strings.HasPrefix(r.unread, file+":") {
					t.Errorf("%s: unread at %q", body, r.unread)
				}
			}
			if strings.Join(got, " ") != tc.want {
				t.Errorf("%s: for %q, want %q", body, got, tc.want)
			}
		}
	}
}

// needCase is a project's declarations and what Gradle 8.14.3 and 9.9.4 resolved
// g:codec to with them. h needs codec 1.11 as httpclient 4.5.14 needs
// commons-codec, bom manages 1.15 as Spring Boot 2.7.18's does, and rt needs codec
// 1.11 at runtime only. The integration tests ask Gradle again.
type needCase struct {
	name, body string
	libs       map[string]string
	// want is the version on each classpath the named version, g:codec 1.10 or
	// 1.16, is declared on, with * where something asks for more than 1.10 and !
	// where something sets it.
	want string
}

func needCases() []needCase {
	const (
		codec = "g:codec:1.10"
		above = "g:codec:1.16"
		all   = "runtime %s, compile %s, test runtime %s, test compile %s"
	)
	every := func(v string) string { return fmt.Sprintf(all, v, v, v, v) }
	split := func(runtime, compile string) string { return fmt.Sprintf(all, runtime, compile, runtime, compile) }
	lib := func(body string) map[string]string { return map[string]string{"lib": body} }
	return []needCase{
		{"platform", "implementation platform('g:bom:1'); implementation '" + codec + "'", nil, every("1.15*")},
		{"enforced platform", "implementation enforcedPlatform('g:bom:1'); implementation '" + codec + "'", nil, every("1.15*!")},
		{"enforced platform below", "implementation enforcedPlatform('g:bom:1'); implementation '" + above + "'", nil, every("1.15*!")},
		{"enforced platform, constraint", "implementation enforcedPlatform('g:bom:1'); implementation 'g:h:1'; constraints { implementation '" + codec + "' }", nil, every("1.15*!")},
		{"enforced platform below, constraint", "implementation enforcedPlatform('g:bom:1'); implementation 'g:h:1'; constraints { implementation '" + above + "' }", nil, every("1.15*!")},
		{"enforced platform below, for tests", "testImplementation enforcedPlatform('g:bom:1'); implementation '" + above + "'", nil, fmt.Sprintf(all, "1.16", "1.16", "1.15*!", "1.15*!")},
		{"two enforced platforms", "implementation enforcedPlatform('g:bom:1'); implementation enforcedPlatform(project(':lib')); implementation '" + above + "'",
			lib("java-platform; constraints { api 'g:codec:1.10' }"), every("1.15*!")},
		{"enforced platform below the need", "implementation enforcedPlatform(project(':lib')); implementation 'g:h:1'; constraints { implementation '" + codec + "' }",
			lib("java-platform; constraints { api 'g:codec:1.10' }"), every("1.10!")},
		{"test platform", "testImplementation platform('g:bom:1'); implementation '" + codec + "'", nil, fmt.Sprintf(all, "1.10", "1.10", "1.15*", "1.15*")},
		{"compile-only platform", "compileOnly platform('g:bom:1'); implementation '" + codec + "'", nil, fmt.Sprintf(all, "1.10", "1.15*", "1.10", "1.10")},
		{"platform of a project", "implementation platform(project(':lib')); implementation '" + codec + "'", lib("java-platform; constraints { api 'g:codec:1.15' }"), every("1.15*")},
		{"runtime platform of a project", "implementation platform(project(':lib')); implementation '" + codec + "'", lib("java-platform; constraints { runtime 'g:codec:1.15' }"), split("1.15*", "1.10")},
		{"platform a project uses", "implementation project(':lib'); implementation '" + codec + "'", lib("implementation platform('g:bom:1')"), split("1.15*", "1.10")},
		{"platform a project exposes", "implementation project(':lib'); implementation '" + codec + "'", lib("api platform('g:bom:1')"), every("1.15*")},
		{"constraint a project exposes", "implementation project(':lib'); implementation '" + codec + "'", lib("constraints { api 'g:codec:1.15' }"), every("1.15*")},
		{"compile only", "implementation 'g:h:1'; compileOnly '" + codec + "'", nil, "compile 1.11*"},
		{"compile only, needed there", "compileOnly 'g:h:1'; implementation '" + codec + "'", nil, fmt.Sprintf(all, "1.10", "1.11*", "1.10", "1.10")},
		{"compile only, needed at runtime", "runtimeOnly 'g:h:1'; compileOnly '" + codec + "'", nil, "compile 1.10"},
		{"compile only, a runtime need", "implementation 'g:rt:1'; compileOnly '" + codec + "'", nil, "compile 1.10"},
		{"compile only, a project's own", "implementation project(':lib'); compileOnly '" + codec + "'", lib("implementation 'g:h:1'"), "compile 1.10"},
		{"compile only, exposed by a project", "implementation project(':lib'); compileOnly '" + codec + "'", lib("api 'g:h:1'"), "compile 1.11*"},
		{"test compile only", "implementation 'g:h:1'; testCompileOnly '" + codec + "'", nil, "test compile 1.11*"},
		{"test compile only, not needed there", "compileOnly 'g:h:1'; testCompileOnly '" + codec + "'", nil, "test compile 1.10"},
		{"test runtime only", "testImplementation 'g:h:1'; testRuntimeOnly '" + codec + "'", nil, "test runtime 1.11*"},
		{"annotation processor", "annotationProcessor 'g:h:1'; annotationProcessor '" + codec + "'", nil, "annotation processor 1.11*"},
		{"annotation processor, needed elsewhere", "implementation platform('g:bom:1'); implementation 'g:h:1'; annotationProcessor '" + codec + "'", nil, "annotation processor 1.10"},
		{"constraint for compile only", "runtimeOnly 'g:h:1'; constraints { compileOnly '" + codec + "' }", nil, "compile -"},
		{"two declarations", "implementation 'g:codec:1.15'; compileOnly '" + codec + "'", nil, "compile 1.15*"},
		{"Spring's plugin, declared", "plugin; implementation 'g:h:1'; implementation '" + codec + "'", nil, ""},
		{"Spring's plugin, constraint", "plugin; implementation 'g:h:1'; constraints { implementation '" + codec + "' }", nil, every("1.15*!")},
		{"Spring's plugin, constraint above", "plugin; implementation 'g:h:1'; constraints { implementation '" + above + "' }", nil, every("1.15*!")},
		{"Spring's plugin, declared above", "plugin; implementation '" + above + "'", nil, ""},
	}
}

// TestGradleNeedGraphs compares what each classpath a declaration is on
// installs, and what asks for it there, with what Gradle resolves.
func TestGradleNeedGraphs(t *testing.T) {
	for _, tc := range needCases() {
		version := "1.10"
		if strings.Contains(tc.body, "g:codec:1.16") {
			version = "1.16"
		}
		for _, kotlin := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, kotlin %v", tc.name, kotlin), func(t *testing.T) {
				repo, srv := newMemRepo(t)
				publishNeeds(repo.pom)
				ext := ""
				if kotlin {
					ext = ".kts"
				}
				files := map[string]string{"settings.gradle" + ext: "include(\"app\")\n", "app/build.gradle" + ext: gradleBody(tc.body, kotlin)}
				for name, body := range tc.libs {
					files["settings.gradle"+ext] += "include(\"" + name + "\")\n"
					files[name+"/build.gradle"+ext] = gradleBody(body, kotlin)
				}
				a := New(Options{HTTP: srv.Client(), Central: srv.URL, MavenSettings: filepath.Join(t.TempDir(), "none.xml")})
				app := findProject(t, loadTree(t, a, writeTree(t, files)), "app")
				at := slices.IndexFunc(app.Dependencies, func(d ecosystem.Dependency) bool { return d.Name == "g:codec" && d.EffectiveSpec == version })
				var got []string
				for _, g := range a.NeedGraphs(context.Background(), ecosystem.NamedVersion{Project: app, Dep: at, Name: "g:codec", Version: version, Kind: app.Dependencies[at].Kind}, app) {
					if g.Err != nil || g.Unread != "" {
						t.Errorf("%s: %v %s", g.Where, g.Err, g.Unread)
					}
					set := ""
					if g.Set != "" {
						set = "!"
					}
					got = append(got, strings.NewReplacer("the ", "", " classpath", "", " path", "").Replace(g.Where)+" "+installed(g.Graph, "g:codec")+set)
				}
				if strings.Join(got, ", ") != tc.want {
					t.Errorf("got %q\nwant %q", strings.Join(got, ", "), tc.want)
				}
			})
		}
	}
}

// publishNeeds publishes what needCases declare.
func publishNeeds(pom func(group, artifact, version, body string)) {
	for _, v := range []string{"1.10", "1.11", "1.15", "1.16"} {
		pom("g", "codec", v, "")
	}
	pom("g", "h", "1", deps(dep("g:codec:1.11")))
	pom("g", "rt", "1", deps(dep("g:codec:1.11", "<scope>runtime</scope>")))
	pom("g", "bom", "1", "<packaging>pom</packaging><dependencyManagement>"+deps(dep("g:codec:1.15"))+"</dependencyManagement>")
}

// gradleBody is a build script with the declarations of body, separated by
// semicolons. "plugin" applies Spring's dependency-management with the BOM.
func gradleBody(body string, kotlin bool) string {
	head := "repositories { mavenCentral() }\n"
	if rest, ok := strings.CutPrefix(body, "plugin; "); ok {
		body = rest
		head = "plugins { id(\"io.spring.dependency-management\") }\n" + head + "dependencyManagement { imports { mavenBom(\"g:bom:1\") } }\n"
	}
	body = strings.TrimPrefix(body, "java-platform; ")
	if kotlin {
		for _, conf := range []string{"implementation", "compileOnly", "testImplementation", "testCompileOnly", "testRuntimeOnly", "runtimeOnly", "annotationProcessor", "api", "runtime"} {
			for _, sep := range []string{"; ", "{ "} {
				body = strings.ReplaceAll("; "+body, sep+conf+" ", sep+conf+"~")[2:]
			}
		}
		parts := strings.Split(body, "~")
		for i := 1; i < len(parts); i++ {
			end := strings.IndexAny(parts[i], ";}")
			if end < 0 {
				end = len(parts[i])
			}
			parts[i] = "(" + strings.TrimSpace(parts[i][:end]) + ")" + parts[i][end:]
		}
		body = strings.ReplaceAll(strings.Join(parts, ""), "'", `"`)
	}
	return head + "dependencies {\n" + strings.ReplaceAll(body, "; ", "\n") + "\n}\n"
}

// installed is the version g has of name, with * when something needs more
// than 1.10, or - when it has none.
func installed(g ecosystem.Graph, name string) string {
	at := slices.IndexFunc(g.Nodes, func(n ecosystem.GraphNode) bool { return n.Name == name })
	if at < 0 {
		return "-"
	}
	out := g.Nodes[at].Version
	for _, n := range g.Nodes {
		for _, e := range n.Requires {
			// One that asks for more than is installed does not decide.
			if e.Node == at && compareVersions(e.Spec, "1.10") > 0 && compareVersions(e.Spec, g.Nodes[at].Version) <= 0 && !strings.HasSuffix(out, "*") {
				out += "*"
			}
		}
	}
	return out
}

// TestGradleNeedGraphsLowersAPlatform: what only the old version of the platform
// raised does not ask for that version again. Gradle 8.14.3 and 9.9.4 install
// jackson-bom 2.15.2 with jackson-databind 2.15.2 when 2.13.5 is declared, and
// 2.13.5 when databind has no version of its own.
func TestGradleNeedGraphsLowersAPlatform(t *testing.T) {
	for declared, want := range map[string]string{"g:data:2.15": "2.15 g:data 2.15", "g:data": "2.13"} {
		repo, srv := newMemRepo(t)
		for _, v := range []string{"2.13", "2.15", "2.17"} {
			repo.pom("g", "bom", v, "<packaging>pom</packaging><dependencyManagement>"+deps(dep("g:data:"+v))+"</dependencyManagement>")
			repo.pom("g", "data", v, "<!-- "+gmmMarker+" -->")
			repo.files["g/data/"+v+"/data-"+v+".module"] = `{"formatVersion": "1.1", "variants": [{"name": "runtime", "attributes": {"org.gradle.usage": "java-runtime"},
				"dependencies": [{"group": "g", "module": "bom", "version": {"requires": "` + v + `"}, "attributes": {"org.gradle.category": "platform"}}]}]}`
		}
		root := writeTree(t, map[string]string{"build.gradle": "repositories { mavenCentral() }\ndependencies {\nimplementation platform('g:bom:2.17')\nimplementation '" + declared + "'\n}\n"})
		a := New(Options{HTTP: srv.Client(), Central: srv.URL, MavenSettings: filepath.Join(t.TempDir(), "none.xml")})
		p := loadTree(t, a, root)[0]
		for _, g := range a.NeedGraphs(context.Background(), ecosystem.NamedVersion{Project: p, Dep: 0, Name: "g:bom", Version: "2.13", Kind: "platform"}, p) {
			got := ""
			at := slices.IndexFunc(g.Graph.Nodes, func(n ecosystem.GraphNode) bool { return n.Name == "g:bom" })
			for _, n := range g.Graph.Nodes {
				if slices.ContainsFunc(n.Requires, func(e ecosystem.Edge) bool { return e.Node == at && compareVersions(e.Spec, "2.13") > 0 }) {
					got += " " + n.Name + " " + n.Version
				}
			}
			if got = g.Graph.Nodes[at].Version + got; got != want || g.Err != nil || g.Unread != "" {
				t.Errorf("%s: %s has %q, want %q (%v %s)", declared, g.Where, got, want, g.Err, g.Unread)
			}
		}
	}
}

// TestGradleNeedGraphsSaysWhatItCannotRead: a platform, a configuration or a
// choice of projects that only running the script can tell is named.
func TestGradleNeedGraphsSaysWhatItCannotRead(t *testing.T) {
	const h, codec = "implementation 'g:h:1'\n", "implementation 'g:codec:1.10'\n"
	for _, tc := range []struct{ name, root, core, of, want string }{
		{"a platform", "", "dependencies {\n" + codec + "implementation platform(boms.spring)\n}\n", "core", "guget cannot read the platform at build.gradle:3"},
		{"a platform for others", "", "dependencies {\n" + codec + "annotationProcessor platform(boms.spring)\n}\n", "core", ""},
		{"a configuration", "", "dependencies { kapt 'g:codec:1.10' }\n", "core", "guget does not know what configuration kapt extends"},
		{"another's projects", "configure(subprojects.findAll { it.name == 'x' }) {\n dependencies { " + h + " }\n}\n", "dependencies { " + codec + " }\n", "core", "guget cannot tell which projects build.gradle:2 is for"},
		{"a rule", "", "dependencies {\n" + codec + "}\nconfigurations.all { resolutionStrategy { force 'g:codec:1.11' } }\n", "core", "guget does not read the resolutionStrategy at build.gradle:4"},
		{"a rule from the root", "subprojects { configurations.all { resolutionStrategy.force 'g:codec:1.11' } }\n", "dependencies { " + codec + " }\n", "core", "guget does not read the resolutionStrategy at build.gradle:1"},
		{"a rule for another", "configurations.all { resolutionStrategy.force 'g:codec:1.11' }\n", "dependencies { " + codec + " }\n", "core", ""},
		{"a rule for build plugins", "", "buildscript { configurations.all { resolutionStrategy.force 'g:codec:1.11' } }\ndependencies { " + codec + " }\n", "core", ""},
		{"an applied script", "", "apply from: 'more.gradle'\ndependencies { " + codec + " }\n", "core", "guget does not read the script applied at build.gradle:1"},
		{"an applied script from the root", "allprojects { apply(from: rootProject.file('more.gradle')) }\n", "dependencies { " + codec + " }\n", "core", "guget does not read the script applied at build.gradle:1"},
		{"an applied plugin", "", "apply plugin: 'java'\ndependencies { " + codec + " }\n", "core", ""},
		{"its projects", "configure(subprojects.findAll { it.name == 'x' }) {\n dependencies { " + codec + " }\n}\n", "", "root", "guget cannot tell which projects build.gradle:2 is for"},
		{"a subproject's own subprojects", "", "subprojects { dependencies { " + codec + " } }\n", "core", "guget cannot tell which projects build.gradle:1 is for"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo, srv := newMemRepo(t)
			repo.pom("g", "codec", "1.10", "")
			repo.pom("g", "codec", "1.11", "")
			repo.pom("g", "h", "1", deps(dep("g:codec:1.11")))
			root := writeTree(t, map[string]string{"settings.gradle": "rootProject.name = 'root'\ninclude 'core'\n", "build.gradle": tc.root, "core/build.gradle": tc.core})
			a := New(Options{HTTP: srv.Client(), Central: srv.URL, MavenSettings: filepath.Join(t.TempDir(), "none.xml")})
			p := findProject(t, loadTree(t, a, root), tc.of)
			at := slices.IndexFunc(p.Dependencies, func(d ecosystem.Dependency) bool { return d.Name == "g:codec" })
			got := map[string]bool{}
			for _, g := range a.NeedGraphs(context.Background(), ecosystem.NamedVersion{Project: p, Dep: at, Name: "g:codec", Version: "1.10", Kind: p.Dependencies[at].Kind}, p) {
				got[g.Unread] = true
			}
			if !got[tc.want] || len(got) != 1 {
				t.Errorf("unread %v, want %q", got, tc.want)
			}
		})
	}
}
