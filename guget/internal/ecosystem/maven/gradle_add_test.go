package maven

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/edit"
)

func gradleAdapter(t *testing.T) *Adapter {
	return New(Options{MavenSettings: filepath.Join(t.TempDir(), "none.xml")})
}

// changed maps each changed file, relative to root, to its new content.
func changed(t *testing.T, root string, changes []edit.Change) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, c := range changes {
		out[rel(root, c.Path)] = string(c.After)
	}
	return out
}

func manifestProject(t *testing.T, a *Adapter, root, manifest string) ecosystem.Project {
	t.Helper()
	for _, p := range loadTree(t, a, root) {
		if rel(root, p.Manifest) == manifest {
			return p
		}
	}
	t.Fatalf("no project with manifest %s", manifest)
	return ecosystem.Project{}
}

func TestAddGradleWithoutCatalog(t *testing.T) {
	tests := []struct {
		name, file, script, kind, want string
	}{
		{
			name: "groovy, after the last declaration of the same configuration, in its quoting",
			file: "build.gradle", kind: "implementation",
			script: "plugins { id 'java' }\n\ndependencies {\n    implementation \"a:b:1\"\n    testImplementation \"c:d:2\"\n}\n",
			want:   "plugins { id 'java' }\n\ndependencies {\n    implementation \"a:b:1\"\n    implementation \"com.example:lib:2.0\"\n    testImplementation \"c:d:2\"\n}\n",
		},
		{
			name: "groovy with parentheses, at the end of the block for a new configuration",
			file: "build.gradle", kind: "runtimeOnly",
			script: "dependencies {\n\timplementation('a:b:1') {\n\t\texclude group: 'x'\n\t}\n}\n",
			want:   "dependencies {\n\timplementation('a:b:1') {\n\t\texclude group: 'x'\n\t}\n\truntimeOnly('com.example:lib:2.0')\n}\n",
		},
		{
			name: "kotlin after a declaration with a closure",
			file: "build.gradle.kts", kind: "implementation",
			script: "dependencies {\n  implementation(\"a:b:1\") {\n    isTransitive = false\n  }\n  api(\"c:d:2\")\n}\n",
			want:   "dependencies {\n  implementation(\"a:b:1\") {\n    isTransitive = false\n  }\n  implementation(\"com.example:lib:2.0\")\n  api(\"c:d:2\")\n}\n",
		},
		{
			name: "kotlin with no dependencies block",
			file: "build.gradle.kts", kind: "testImplementation",
			script: "plugins {\n    java\n}",
			want:   "plugins {\n    java\n}\n\ndependencies {\n    testImplementation(\"com.example:lib:2.0\")\n}\n",
		},
		{
			name: "groovy with an empty one-line block, CRLF",
			file: "build.gradle", kind: "compileOnly",
			script: "plugins {\r\n  id 'java'\r\n}\r\ndependencies {}\r\n",
			want:   "plugins {\r\n  id 'java'\r\n}\r\ndependencies {\r\n  compileOnly 'com.example:lib:2.0'\r\n}\r\n",
		},
		{
			name: "the buildscript block's dependencies are not the project's",
			file: "build.gradle.kts", kind: "implementation",
			script: "buildscript {\n    dependencies {\n        classpath(\"x:y:1\")\n    }\n}\ndependencies {\n}\n",
			want:   "buildscript {\n    dependencies {\n        classpath(\"x:y:1\")\n    }\n}\ndependencies {\n    implementation(\"com.example:lib:2.0\")\n}\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := writeTree(t, map[string]string{tt.file: tt.script})
			a := gradleAdapter(t)
			p := manifestProject(t, a, root, tt.file)
			changes, err := a.AddDependency(context.Background(), nil, p, "com.example:lib", "2.0", tt.kind)
			if err != nil {
				t.Fatal(err)
			}
			got := changed(t, root, changes)
			if len(got) != 1 || got[tt.file] != tt.want {
				t.Errorf("got\n%q\nwant\n%q", got[tt.file], tt.want)
			}
		})
	}
}

func TestAddGradleCatalog(t *testing.T) {
	script := "plugins {\n    `java-library`\n}\n\ndependencies {\n    implementation(libs.alpha)\n}\n"
	tests := []struct {
		name, catalog, wantCatalog, wantDecl string
	}{
		{
			name:        "version.ref style, sorted tables keep their order",
			catalog:     "[versions]\nalpha = \"1\"\nzeta = \"2\"\n\n[libraries]\nalpha = { module = \"x:alpha\", version.ref = \"alpha\" }\nzeta = { module = \"x:zeta\", version.ref = \"zeta\" }\n",
			wantCatalog: "[versions]\nalpha = \"1\"\nlib = \"2.0\"\nzeta = \"2\"\n\n[libraries]\nalpha = { module = \"x:alpha\", version.ref = \"alpha\" }\nlib = { module = \"com.example:lib\", version.ref = \"lib\" }\nzeta = { module = \"x:zeta\", version.ref = \"zeta\" }\n",
			wantDecl:    "implementation(libs.lib)",
		},
		{
			name:        "inline versions, unsorted table appended to",
			catalog:     "[libraries]\nzeta = { group = \"x\", name = \"zeta\", version = \"2\" }\nalpha = { group = \"x\", name = \"alpha\", version = \"1\" }\n",
			wantCatalog: "[libraries]\nzeta = { group = \"x\", name = \"zeta\", version = \"2\" }\nalpha = { group = \"x\", name = \"alpha\", version = \"1\" }\nlib = { group = \"com.example\", name = \"lib\", version = \"2.0\" }\n",
			wantDecl:    "implementation(libs.lib)",
		},
		{
			name:        "shorthand strings",
			catalog:     "[libraries]\nalpha = \"x:alpha:1\"\n",
			wantCatalog: "[libraries]\nalpha = \"x:alpha:1\"\nlib = \"com.example:lib:2.0\"\n",
			wantDecl:    "implementation(libs.lib)",
		},
		{
			name:        "an empty catalog gets Gradle's own style, [versions] first",
			catalog:     "[libraries]\n",
			wantCatalog: "[versions]\nlib = \"2.0\"\n\n[libraries]\nlib = { module = \"com.example:lib\", version.ref = \"lib\" }\n",
			wantDecl:    "implementation(libs.lib)",
		},
		{
			name:        "a taken alias gets the group's last part",
			catalog:     "[libraries]\nlib = { module = \"other:lib\", version = \"1\" }\n",
			wantCatalog: "[libraries]\nlib = { module = \"other:lib\", version = \"1\" }\nexample-lib = { module = \"com.example:lib\", version = \"2.0\" }\n",
			wantDecl:    "implementation(libs.example.lib)",
		},
		{
			name:        "an entry already at the version is reused",
			catalog:     "[libraries]\nmy-lib = { module = \"com.example:lib\", version = \"2.0\" }\n",
			wantCatalog: "",
			wantDecl:    "implementation(libs.my.lib)",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := writeTree(t, map[string]string{"build.gradle.kts": script, "gradle/libs.versions.toml": tt.catalog})
			a := gradleAdapter(t)
			p := manifestProject(t, a, root, "build.gradle.kts")
			changes, err := a.AddDependency(context.Background(), nil, p, "com.example:lib", "2.0", "api")
			if err != nil {
				t.Fatal(err)
			}
			got := changed(t, root, changes)
			if got["gradle/libs.versions.toml"] != tt.wantCatalog {
				t.Errorf("catalog\n%s\nwant\n%s", got["gradle/libs.versions.toml"], tt.wantCatalog)
			}
			wantScript := strings.Replace(script, "    implementation(libs.alpha)\n", "    implementation(libs.alpha)\n    "+strings.Replace(tt.wantDecl, "implementation", "api", 1)+"\n", 1)
			if got["build.gradle.kts"] != wantScript {
				t.Errorf("script\n%s\nwant\n%s", got["build.gradle.kts"], wantScript)
			}
		})
	}
}

func TestAddGradleRefusals(t *testing.T) {
	root := writeTree(t, map[string]string{
		"settings.gradle":           "include 'app'\n",
		"app/build.gradle":          "plugins { id 'java' }\ndependencies {\n    implementation libs.lib\n}\n",
		"gradle/libs.versions.toml": "[libraries]\nlib = { module = \"com.example:lib\", version = \"1.0\" }\n",
	})
	a := gradleAdapter(t)
	app := manifestProject(t, a, root, "app/build.gradle")
	if kinds := ecosystem.PlaceKinds(a.AddPlaces(app)); strings.Join(kinds, ",") != "implementation,testImplementation,compileOnly,runtimeOnly" {
		t.Errorf("AddPlaces without java-library = %v", kinds)
	}
	for _, tt := range []struct{ name, version, kind, want string }{
		{"com.example:lib", "2.0", "implementation", "already declares com.example:lib in implementation"},
		{"com.example:lib", "2.0", "testImplementation", "already has com.example:lib as libs.lib at 1.0"},
		{"com.example:lib", "2.0", "api", "choose one of implementation, testImplementation"},
	} {
		if _, err := a.AddDependency(context.Background(), nil, app, tt.name, tt.version, tt.kind); err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("AddDependency(%s, %s) = %v, want %q", tt.name, tt.kind, err, tt.want)
		}
	}
	rootProject := manifestProject(t, a, root, "settings.gradle")
	if _, err := a.AddDependency(context.Background(), nil, rootProject, "com.example:x", "1", "implementation"); err == nil || !strings.Contains(err.Error(), "no build script") {
		t.Errorf("adding to a settings-only root = %v", err)
	}
}

func TestRemoveGradle(t *testing.T) {
	files := map[string]string{
		"settings.gradle.kts": "include(\"app\", \"lib\")\n",
		"app/build.gradle.kts": `plugins {
    java
    id("org.example.tool") version "1.0"
}

dependencies {
    implementation(libs.alpha) // the main one
    implementation(libs.beta)
    implementation(libs.bundles.web)
    testImplementation("com.example:gamma:3.0") {
        exclude(group = "x")
    }
    runtimeOnly("com.example:delta:${libs.versions.shared.get()}")
}
`,
		"lib/build.gradle.kts": "dependencies {\n    implementation(libs.beta)\n}\n",
		"gradle/libs.versions.toml": `[versions]
alpha = "1.0"
shared = "2.0"

[libraries]
alpha = { module = "com.example:alpha", version.ref = "alpha" }
beta = { module = "com.example:beta", version.ref = "shared" }
web = { module = "com.example:web", version.ref = "shared" }

[bundles]
web = ["web"]
`,
	}
	root := writeTree(t, files)
	a := gradleAdapter(t)
	app := manifestProject(t, a, root, "app/build.gradle.kts")
	remove := func(name, spec string) (map[string]string, error) {
		t.Helper()
		for i, d := range app.Dependencies {
			if d.Name == name && (spec == "" || d.Spec == spec) {
				changes, err := a.RemoveDependency(context.Background(), nil, app, i)
				return changed(t, root, changes), err
			}
		}
		t.Fatalf("no %s in %+v", name, app.Dependencies)
		return nil, nil
	}

	got, err := remove("com.example:alpha", "")
	if err != nil {
		t.Fatal(err)
	}
	if want := strings.Replace(files["app/build.gradle.kts"], "    implementation(libs.alpha) // the main one\n", "", 1); got["app/build.gradle.kts"] != want {
		t.Errorf("script\n%s\nwant\n%s", got["app/build.gradle.kts"], want)
	}
	wantCatalog := strings.Replace(strings.Replace(files["gradle/libs.versions.toml"], "alpha = \"1.0\"\n", "", 1),
		"alpha = { module = \"com.example:alpha\", version.ref = \"alpha\" }\n", "", 1)
	if got["gradle/libs.versions.toml"] != wantCatalog {
		t.Errorf("catalog\n%s\nwant\n%s", got["gradle/libs.versions.toml"], wantCatalog)
	}

	// lib still uses libs.beta: the catalog is left alone.
	got, err = remove("com.example:beta", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := got["gradle/libs.versions.toml"]; ok || strings.Contains(got["app/build.gradle.kts"], "libs.beta") {
		t.Errorf("removing beta: %v", got)
	}

	got, err = remove("com.example:gamma", "")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(got["app/build.gradle.kts"], "gamma") || strings.Contains(got["app/build.gradle.kts"], "exclude") {
		t.Errorf("removing gamma left its closure:\n%s", got["app/build.gradle.kts"])
	}

	for _, tt := range []struct{ name, spec, want string }{
		{"com.example:web", "", "bundle libs.bundles.web"},
		{"org.example.tool", "", "does not remove Gradle plugins"},
	} {
		if _, err := remove(tt.name, tt.spec); err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("removing %s = %v, want %q", tt.name, err, tt.want)
		}
	}
}

func TestCatalogAliasCandidates(t *testing.T) {
	for _, tt := range []struct{ group, artifact, want string }{
		{"com.google.guava", "guava", "guava,guava-guava,com-google-guava-guava"},
		{"org.apache.logging.log4j", "log4j-1.2-api", "log4j12-api,log4j-log4j12-api,org-apache-logging-log4j-log4j12-api"},
		{"org.example", "plugins_core", "example-plugins-core,org-example-plugins-core"},
		{"io.x", "Jackson.Core", "jackson-core,x-jackson-core,io-x-jackson-core"},
	} {
		if got := strings.Join(catalogAliasCandidates(tt.group, tt.artifact), ","); got != tt.want {
			t.Errorf("candidates(%s:%s) = %s, want %s", tt.group, tt.artifact, got, tt.want)
		}
	}
}

func TestTOMLLayout(t *testing.T) {
	data := []byte("# top\n[versions]\na = \"1\" # c\n\n[libraries]\nx = { module = \"g:x\" }\n[bundles]\nb = [\n  \"x\", # [\n  \"y\",\n]\nc = \"\"\"\n]\n\"\"\"\n")
	var got []string
	for _, tb := range tomlLayout(data) {
		for _, e := range tb.entries {
			got = append(got, tb.name+"."+e.key+"="+strings.TrimSpace(string(data[e.start:e.end])))
		}
	}
	want := []string{
		`versions.a=a = "1" # c`,
		`libraries.x=x = { module = "g:x" }`,
		"bundles.b=b = [\n  \"x\", # [\n  \"y\",\n]",
		"bundles.c=c = \"\"\"\n]\n\"\"\"",
	}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("layout\n%q\nwant\n%q", got, want)
	}
}
