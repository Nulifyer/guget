package maven

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/toml"
)

func TestLoadGradleCatalogScenario(t *testing.T) {
	a := New(Options{})
	root := scenario(t, "gradle-catalog")
	projects := loadTree(t, a, root)

	var names []string
	for _, p := range projects {
		names = append(names, p.Name)
	}
	// tools is included from packages/tools, a directory the walk skips.
	if want := []string{"catalog-demo", "app", "data", "model", "tools"}; !slices.Equal(names, want) {
		t.Fatalf("projects = %v, want %v", names, want)
	}
	for _, p := range projects {
		want := "build.gradle.kts"
		if p.Name == "catalog-demo" {
			want = ""
		}
		if p.Tool != "gradle" || rel(root, p.WorkspaceRoot) != want {
			t.Errorf("%s: tool %q workspace %q", p.Name, p.Tool, rel(root, p.WorkspaceRoot))
		}
	}
	if lock := rel(root, findProject(t, projects, "app").Lockfile); lock != "app/gradle.lockfile" {
		t.Errorf("app lockfile = %q", lock)
	}

	const toml = "gradle/libs.versions.toml"
	checkDeps(t, a, root, projects, []wantDep{
		// Root: catalog plugins and the settings plugin.
		{"catalog-demo", "com.android.application", "plugin", "libs.plugins.android.application", "8.2.2", "8.2.2", toml, "google", ""},
		{"catalog-demo", "org.jetbrains.kotlin.android", "plugin", "libs.plugins.kotlin.android", "1.9.22", "1.9.22", toml, "portal", ""},
		{"catalog-demo", "io.gitlab.arturbosch.detekt", "plugin", "libs.plugins.detekt", "1.23.5", "1.23.5", toml, "portal", ""},
		{"catalog-demo", "org.gradle.toolchains.foojay-resolver-convention", "plugin", "0.8.0", "0.8.0", "0.8.0", "settings.gradle.kts", "portal", ""},

		// app: Kotlin DSL, catalog accessors, bundles, a lockfile.
		{"app", "androidx.core:core-ktx", "implementation", "libs.androidx.core.ktx", "1.12.0", "1.12.0", toml, "google", ""},
		{"app", "androidx.compose:compose-bom", "platform", "libs.compose.bom", "2024.02.00", "2024.02.00", toml, "google", ""},
		{"app", "androidx.compose.ui:ui", "implementation", "libs.compose.ui", "", "", toml, "google", "version managed by a platform or plugin"},
		{"app", "com.squareup.okhttp3:okhttp", "implementation", "libs.bundles.network", "4.12.0", "4.12.0", toml, "central", ""},
		{"app", "com.squareup.okhttp3:logging-interceptor", "implementation", "libs.bundles.network", "4.12.0", "4.12.0", toml, "central", ""},
		{"app", "com.squareup.retrofit2:retrofit", "implementation", "libs.bundles.network", "2.9.0", "2.9.0", toml, "central", ""},
		{"app", "androidx.lifecycle:lifecycle-runtime-ktx", "implementation", "$lifecycleVersion", "2.7.0", "2.7.0", "app/build.gradle.kts", "google", ""},
		{"app", "com.jakewharton.timber:timber", "implementation", "5.0.1", "5.0.1", "5.0.1", "app/build.gradle.kts", "central", ""},
		{"app", "io.coil-kt:coil", "implementation", `${property("coilVersion")}`, "2.5.0", "2.5.0", "gradle.properties", "central", ""},
		{"app", "com.github.bumptech.glide:glide", "implementation", "4.+", "4.+", "4.16.0", "app/build.gradle.kts", "central", "dynamic version 4.+"},
		{"app", "junit:junit", "testImplementation", "libs.junit", "4.13.2", "4.13.2", toml, "central", ""},
		{"app", "androidx.test.ext:junit", "androidTestImplementation", "1.1.5", "1.1.5", "1.1.5", "app/build.gradle.kts", "google", ""},

		// data: Groovy DSL, ext block, def, map notation, gradle.properties.
		{"data", "org.jetbrains.kotlin.jvm", "plugin", "1.9.22", "1.9.22", "1.9.22", "core/data/build.gradle", "portal", ""},
		{"data", "org.jetbrains.kotlinx:kotlinx-coroutines-core", "implementation", "libs.kotlinx.coroutines.core", "[1.7, 1.8[", "", toml, "central", "rich version constraint (strictly [1.7, 1.8[)"},
		{"data", "com.squareup.moshi:moshi", "implementation", "$moshiVersion", "1.15.0", "1.15.0", "core/data/build.gradle", "central", ""},
		{"data", "androidx.room:room-runtime", "implementation", "${roomVersion}", "2.6.1", "2.6.1", "core/data/build.gradle", "google", ""},
		{"data", "org.slf4j:slf4j-api", "implementation", "2.0.12", "2.0.12", "2.0.12", "core/data/build.gradle", "central", ""},
		{"data", "com.google.guava:guava", "implementation", "32.1.3-jre", "32.1.3-jre", "32.1.3-jre", "core/data/build.gradle", "central", ""},
		{"data", "org.apache.commons:commons-lang3", "implementation", "3.+", "3.+", "", "core/data/build.gradle", "central", "dynamic version 3.+"},
		{"data", "ch.qos.logback:logback-classic", "runtimeOnly", "${logbackVersion}", "1.4.14", "1.4.14", "gradle.properties", "central", ""},
		{"data", "org.junit.jupiter:junit-jupiter", "testImplementation", "5.10.2", "5.10.2", "5.10.2", "core/data/build.gradle", "central", ""},

		{"model", "com.google.code.gson:gson", "implementation", "libs.gson", "2.10.1", "2.10.1", toml, "central", ""},
		{"model", "org.projectlombok:lombok", "compileOnly", "1.18.30", "1.18.30", "1.18.30", "core/model/build.gradle.kts", "central", ""},

		{"tools", "info.picocli:picocli", "implementation", "4.7.5", "4.7.5", "4.7.5", "packages/tools/build.gradle", "central", ""},
	})

	data := findProject(t, projects, "data")
	for _, d := range data.Dependencies {
		if d.Name == "commented:out" || strings.Contains(d.Name, "core:model") {
			t.Errorf("unexpected dependency %s", d.Name)
		}
	}
	if n := len(findProject(t, projects, "model").Dependencies); n != 2 {
		t.Errorf("model has %d dependencies; kotlin(\"jvm\") without a version should not count", n)
	}
	repos := a.repos[findProject(t, projects, "app").Manifest]
	if want := []repoRef{{id: idGoogle}, {id: idCentral}, {url: "https://jitpack.io/"}}; !slices.Equal(repos.libs, want) {
		t.Errorf("app library repositories = %+v, want %+v", repos.libs, want)
	}
	if want := []repoRef{{id: idGoogle}, {id: idCentral}, {id: idPortal}}; !slices.Equal(repos.plugins, want) {
		t.Errorf("app plugin repositories = %+v, want %+v", repos.plugins, want)
	}
}

func TestLoadGradleNotations(t *testing.T) {
	root := writeTree(t, map[string]string{
		"settings.gradle": `rootProject.name = 'notations'
include ':lib', ':kts'
include 'nested:deep'
dependencyResolutionManagement {
    versionCatalogs {
        deps {
            from(files('gradle/deps.versions.toml'))
        }
    }
}
`,
		"gradle/deps.versions.toml": `[versions]
kotlin = "1.9.22"
[libraries]
kotlin-stdlib = { module = "org.jetbrains.kotlin:kotlin-stdlib", version.ref = "kotlin" }
`,
		"gradle.properties": "kotlinVersion=1.9.22\nspanned=1.0\\\n  .1\n",
		"build.gradle": `buildscript {
    ext.kotlin_version = '1.9.22'
    ext {
        agp_version = "8.2.2"
    }
    repositories { google() }
    dependencies {
        classpath "com.android.tools.build:gradle:$agp_version"
        classpath("org.jetbrains.kotlin:kotlin-gradle-plugin:${kotlin_version}")
    }
}
project.ext.shared = '3.0'
ext["indexed"] = "4.0"
allprojects {
    repositories {
        maven { url 'https://maven.example.com/releases' }
        maven {
            url = uri("https://other.example.com/m2")
        }
    }
}
`,
		"lib/build.gradle": `plugins {
    id "com.diffplug.spotless" version "6.25.0"
    id 'org.example.ident' version kotlinVersion
}
def localOnly = '9.9'
String typed = "7.0"
dependencies {
    implementation "g:double:1.0"
    implementation('g:parens:1.1')
    implementation(group: 'g', name: 'map-parens', version: '1.2')
    implementation group: "g", name: "map-novers"
    implementation group: 'g', name: 'map-var', version: kotlinVersion
    implementation "g:root-ext:$rootProject.ext.kotlin_version"
    implementation "g:shared:${shared}"
    implementation "g:indexed:${indexed}"
    implementation "g:local:${localOnly}"
    implementation "g:typed:$typed"
    implementation "g:classifier:2.0:sources@jar"
    implementation "g:noversion@aar"
    implementation enforcedPlatform("g:bom:5.0")
    implementation "g:concat:" + kotlinVersion
    implementation "g:mixed:${kotlinVersion}-SNAPSHOT"
    implementation "g:unknown:${somethingElse}"
    implementation "g:spanned:${spanned}"
    implementation deps.kotlin.stdlib
    implementation project(':kts')
    implementation files('libs/local.jar')
    testImplementation("g:strict:1.0!!")
    constraints {
        implementation('g:constrained:2.2') {
            because 'security'
        }
    }
    /*
    implementation "g:block-comment:1.0"
    */
    // implementation "g:line-comment:1.0"
    println "url://not-a-comment"
}
`,
		"kts/build.gradle.kts": `plugins {
    id("org.example.dotted").version("2.0")
    kotlin("plugin.serialization") version "1.9.22"
    ` + "`java-library`" + `
}
val ktVersion = "1.1"
val fromProps: String by project
val viaExtra by extra("3.3")
extra["indexed"] = "4.4"
dependencies {
    implementation("g:kt:$ktVersion")
    implementation("g:kt-props:$fromProps")
    implementation("g:kt-extra:${viaExtra}")
    implementation("g:kt-indexed:${extra["indexed"]}")
    implementation("g:kt-gradleprop:${providers.gradleProperty("kotlinVersion").get()}")
    implementation("g:kt-catalog-ver:${deps.versions.kotlin.get()}")
    implementation(group = "g", name = "kt-named", version = "1.2")
    api(platform("g:kt-bom:1.0"))
    "kapt"("g:quoted-conf:1.0")
    implementation("g:multi-line-string:1.0") { isTransitive = false }
}
`,
		"kts/gradle.properties":    "fromProps=8.8\n",
		"nested/deep/build.gradle": "dependencies { implementation 'g:deep:1.0' }\n",
	})
	a := New(Options{})
	projects := loadTree(t, a, root)

	expr := "version comes from a build script expression"
	checkDeps(t, a, root, projects, []wantDep{
		{"notations", "com.android.tools.build:gradle", "classpath", "$agp_version", "8.2.2", "8.2.2", "build.gradle", "google", ""},
		{"notations", "org.jetbrains.kotlin:kotlin-gradle-plugin", "classpath", "${kotlin_version}", "1.9.22", "1.9.22", "build.gradle", "central", ""},

		{"lib", "com.diffplug.spotless", "plugin", "6.25.0", "6.25.0", "6.25.0", "lib/build.gradle", "portal", ""},
		{"lib", "org.example.ident", "plugin", "kotlinVersion", "1.9.22", "1.9.22", "gradle.properties", "portal", ""},
		{"lib", "g:double", "implementation", "1.0", "1.0", "1.0", "lib/build.gradle", "central", ""},
		{"lib", "g:parens", "implementation", "1.1", "1.1", "1.1", "lib/build.gradle", "central", ""},
		{"lib", "g:map-parens", "implementation", "1.2", "1.2", "1.2", "lib/build.gradle", "central", ""},
		{"lib", "g:map-novers", "implementation", "", "", "", "lib/build.gradle", "central", "version managed by a platform or plugin"},
		{"lib", "g:map-var", "implementation", "kotlinVersion", "1.9.22", "1.9.22", "gradle.properties", "central", ""},
		{"lib", "g:root-ext", "implementation", "$rootProject.ext.kotlin_version", "1.9.22", "1.9.22", "build.gradle", "central", ""},
		{"lib", "g:shared", "implementation", "${shared}", "3.0", "3.0", "build.gradle", "central", ""},
		{"lib", "g:indexed", "implementation", "${indexed}", "4.0", "4.0", "build.gradle", "central", ""},
		{"lib", "g:local", "implementation", "${localOnly}", "9.9", "9.9", "lib/build.gradle", "central", ""},
		{"lib", "g:typed", "implementation", "$typed", "7.0", "7.0", "lib/build.gradle", "central", ""},
		{"lib", "g:classifier", "implementation", "2.0", "2.0", "2.0", "lib/build.gradle", "central", ""},
		{"lib", "g:noversion", "implementation", "", "", "", "lib/build.gradle", "central", "version managed by a platform or plugin"},
		{"lib", "g:bom", "platform", "5.0", "5.0", "5.0", "lib/build.gradle", "central", ""},
		{"lib", "g:concat", "implementation", "", "", "", "lib/build.gradle", "central", expr},
		{"lib", "g:mixed", "implementation", "${kotlinVersion}-SNAPSHOT", "${kotlinVersion}-SNAPSHOT", "", "lib/build.gradle", "central", expr},
		{"lib", "g:unknown", "implementation", "${somethingElse}", "", "", "lib/build.gradle", "central", expr},
		{"lib", "g:spanned", "implementation", "${spanned}", "1.0\\", "", "gradle.properties", "central", "the property value spans lines or uses escapes"},
		{"lib", "org.jetbrains.kotlin:kotlin-stdlib", "implementation", "deps.kotlin.stdlib", "1.9.22", "1.9.22", "gradle/deps.versions.toml", "central", ""},
		{"lib", "g:strict", "testImplementation", "1.0!!", "1.0!!", "", "lib/build.gradle", "central", "strict version 1.0!!"},
		{"lib", "g:constrained", "implementation", "2.2", "2.2", "2.2", "lib/build.gradle", "central", ""},

		{"kts", "org.example.dotted", "plugin", "2.0", "2.0", "2.0", "kts/build.gradle.kts", "portal", ""},
		{"kts", "org.jetbrains.kotlin.plugin.serialization", "plugin", "1.9.22", "1.9.22", "1.9.22", "kts/build.gradle.kts", "portal", ""},
		{"kts", "g:kt", "implementation", "$ktVersion", "1.1", "1.1", "kts/build.gradle.kts", "central", ""},
		{"kts", "g:kt-props", "implementation", "$fromProps", "8.8", "8.8", "kts/gradle.properties", "central", ""},
		{"kts", "g:kt-extra", "implementation", "${viaExtra}", "3.3", "3.3", "kts/build.gradle.kts", "central", ""},
		{"kts", "g:kt-indexed", "implementation", `${extra["indexed"]}`, "4.4", "4.4", "kts/build.gradle.kts", "central", ""},
		{"kts", "g:kt-gradleprop", "implementation", `${providers.gradleProperty("kotlinVersion").get()}`, "1.9.22", "1.9.22", "gradle.properties", "central", ""},
		{"kts", "g:kt-catalog-ver", "implementation", "${deps.versions.kotlin.get()}", "1.9.22", "1.9.22", "gradle/deps.versions.toml", "central", ""},
		{"kts", "g:kt-named", "implementation", "1.2", "1.2", "1.2", "kts/build.gradle.kts", "central", ""},
		{"kts", "g:kt-bom", "platform", "1.0", "1.0", "1.0", "kts/build.gradle.kts", "central", ""},
		{"kts", "g:multi-line-string", "implementation", "1.0", "1.0", "1.0", "kts/build.gradle.kts", "central", ""},

		{"deep", "g:deep", "implementation", "1.0", "1.0", "1.0", "nested/deep/build.gradle", "central", ""},
	})
	lib := findProject(t, projects, "lib")
	for _, d := range lib.Dependencies {
		if strings.Contains(d.Name, "comment") || strings.Contains(d.Name, "kts") || d.Name == "g:quoted-conf" {
			t.Errorf("unexpected dependency %s", d.Name)
		}
	}
	rootProject := findProject(t, projects, "notations")
	// allprojects repositories serve the libraries; buildscript's serve the
	// classpath dependencies alone.
	want := []repoRef{{url: "https://maven.example.com/releases/"}, {url: "https://other.example.com/m2/"}}
	if got := a.repos[rootProject.Manifest].libs; !slices.Equal(got, want) {
		t.Errorf("repositories = %+v, want %+v", got, want)
	}
	if got, want := a.repos[rootProject.Manifest].script, []repoRef{{id: idGoogle}}; !slices.Equal(got, want) {
		t.Errorf("buildscript repositories = %+v, want %+v", got, want)
	}
	if rel(root, rootProject.Manifest) != "build.gradle" {
		t.Errorf("root manifest = %s", rootProject.Manifest)
	}
}

func TestLoadGradleStandaloneAndSettingsOnly(t *testing.T) {
	root := writeTree(t, map[string]string{
		"single/build.gradle.kts": `dependencies { implementation("g:a:1.0") }`,
		"single/gradle.lockfile":  "g:a:1.0.1=runtimeClasspath\n",
		"multi/settings.gradle.kts": `plugins { id("com.gradle.develocity") version "3.17" }
include("app")`,
		"multi/app/build.gradle.kts":      `dependencies { implementation("g:b:2.0") }`,
		"multi/gradle/libs.versions.toml": "[versions\nbroken",
	})
	a := New(Options{})
	projects, warnings := a.Load(root, walk(t, a, root))
	if len(warnings) != 1 || !strings.Contains(warnings[0], "libs.versions.toml") {
		t.Errorf("warnings = %v, want one for the broken catalog", warnings)
	}
	single := findProject(t, projects, "single")
	if single.WorkspaceRoot != "" || rel(root, single.Lockfile) != "single/gradle.lockfile" {
		t.Errorf("single = %+v", single)
	}
	if d := findDep(t, single, "g:a", ""); d.Resolved != "1.0.1" || d.EffectiveSpec != "1.0" {
		t.Errorf("locked dependency = %+v", d)
	}
	multi := findProject(t, projects, "multi")
	if rel(root, multi.Manifest) != "multi/settings.gradle.kts" {
		t.Errorf("settings-only root manifest = %s", multi.Manifest)
	}
	if d := findDep(t, multi, "com.gradle.develocity", "plugin"); !d.Edit.Supported {
		t.Errorf("settings plugin = %+v", d)
	}
	app := findProject(t, projects, "app")
	if rel(root, app.WorkspaceRoot) != "multi/settings.gradle.kts" {
		t.Errorf("app workspace = %s", app.WorkspaceRoot)
	}
}

// refresh is refreshCommands for a project that needs one command.
func refresh(t *testing.T, a *Adapter, p ecosystem.Project, changed ...int) (string, []string, bool) {
	t.Helper()
	cmds, ok := a.refreshCommands(p, changed)
	if !ok {
		return "", nil, false
	}
	if len(cmds) != 1 || len(cmds[0].Env) != 0 {
		t.Fatalf("%s: refreshCommands = %+v", p.Name, cmds)
	}
	return cmds[0].Dir, cmds[0].Argv, true
}

func TestRefreshCommands(t *testing.T) {
	root := writeTree(t, map[string]string{
		"settings.gradle": "include ':app'",
		"build.gradle":    "",
		"gradle.lockfile": "",
		"app/build.gradle": `plugins { id 'org.example.tool' version '1.0' }
def kotlinVersion = '1.9.0'
dependencies {
    implementation 'g:a:1'
    implementation "org.jetbrains.kotlin:kotlin-stdlib:$kotlinVersion"
    testImplementation "org.jetbrains.kotlin:kotlin-reflect:$kotlinVersion"
}`,
		"app/gradle.lockfile":     "g:a:1=runtimeClasspath\n",
		"nolock/build.gradle":     "",
		"mvn/pom.xml":             "<project><artifactId>m</artifactId></project>",
		"wrapped/build.gradle":    "",
		"wrapped/gradlew":         "#!/bin/sh\n",
		"wrapped/gradle.lockfile": "",
	})
	a := New(Options{})
	projects := loadTree(t, a, root)
	app := findProject(t, projects, "app")
	type refreshCase struct {
		project string
		changed []int
		dir     string
		argv    []string
		ok      bool
	}
	tests := []refreshCase{
		{filepath.Base(root), nil, ".", []string{"gradle", "dependencies", "--write-locks"}, true},
		{"app", nil, ".", []string{"gradle", ":app:dependencies", "--write-locks"}, true},
		{"app", []int{depIndex(t, app, "g:a")}, ".", []string{"gradle", ":app:dependencies", "--update-locks", "g:a"}, true},
		// A shared variable moves every declaration using it.
		{"app", []int{depIndex(t, app, "org.jetbrains.kotlin:kotlin-reflect")}, ".",
			[]string{"gradle", ":app:dependencies", "--update-locks", "org.jetbrains.kotlin:kotlin-stdlib,org.jetbrains.kotlin:kotlin-reflect"}, true},
		// A plugin change leaves the dependency locks alone: no command,
		// rather than --write-locks re-resolving every dynamic version.
		{"app", []int{depIndex(t, app, "org.example.tool"), 99, -1}, "", nil, false},
		{"nolock", nil, "", nil, false},
		{"m", nil, "", nil, false},
	}
	// A wrapper without its executable bit runs through sh. Windows runs
	// only gradlew.bat (TestGradleCommand), so this build uses gradle there.
	if runtime.GOOS == "windows" {
		tests = append(tests, refreshCase{"wrapped", nil, "wrapped", []string{"gradle", "dependencies", "--write-locks"}, true})
	} else {
		tests = append(tests, refreshCase{"wrapped", nil, "wrapped", []string{"sh", filepath.Join(root, "wrapped", "gradlew"), "dependencies", "--write-locks"}, true})
	}
	for _, tt := range tests {
		dir, argv, ok := refresh(t, a, findProject(t, projects, tt.project), tt.changed...)
		if ok != tt.ok || !slices.Equal(argv, tt.argv) || (ok && rel(root, dir) != tt.dir) {
			t.Errorf("%s %v: refreshCommands = %q %q %v", tt.project, tt.changed, rel(root, dir), argv, ok)
		}
	}
	// An executable wrapper runs by its absolute path, not one looked up
	// on PATH. Windows has no executable bit.
	if runtime.GOOS != "windows" {
		if err := os.Chmod(filepath.Join(root, "wrapped", "gradlew"), 0o755); err != nil {
			t.Fatal(err)
		}
		if _, argv, _ := refresh(t, a, findProject(t, projects, "wrapped")); !slices.Equal(argv, []string{filepath.Join(root, "wrapped", "gradlew"), "dependencies", "--write-locks"}) {
			t.Errorf("executable wrapper: %v", argv)
		}
	}

	// Without Load's record, the directory comes from the project itself.
	fresh := New(Options{})
	dir, argv, ok := refresh(t, fresh, ecosystem.Project{
		Tool: "gradle", Manifest: filepath.Join(root, "app", "build.gradle"), WorkspaceRoot: filepath.Join(root, "build.gradle"),
		Lockfile: filepath.Join(root, "app", "gradle.lockfile"),
	})
	if !ok || dir != root || !slices.Equal(argv, []string{"gradle", ":app:dependencies", "--write-locks"}) {
		t.Errorf("fresh refreshCommands = %q %v %v", dir, argv, ok)
	}
}

func TestWants(t *testing.T) {
	a := New(Options{})
	for _, name := range []string{"pom.xml", "build.gradle", "build.gradle.kts", "settings.gradle", "settings.gradle.kts", "libs.versions.toml", "gradle.properties", "gradle.lockfile"} {
		if !a.Wants(name) {
			t.Errorf("Wants(%q) = false", name)
		}
	}
	for _, name := range []string{"package.json", "pom.xml.bak", "init.gradle"} {
		if a.Wants(name) {
			t.Errorf("Wants(%q) = true", name)
		}
	}
	if _, err := os.Stat(scenario(t, "gradle-catalog")); err != nil {
		t.Fatal(err)
	}
}

func TestMalformedInputDoesNotPanic(t *testing.T) {
	inputs := []string{
		`dependencies { implementation "g:a:${`,
		`dependencies { implementation 'g:a:1.0`,
		"dependencies { implementation \"\"\"g:a:1.0",
		`}}}} dependencies ))) { implementation( "g:a:1" `,
		`plugins { id( } version`,
		`ext { v = } dependencies { implementation "g:a:$" }`,
		`dependencies { implementation group: , name: 'x' }`,
		"/* unterminated comment",
		"`unterminated backtick",
		`val x: String by`,
		`project(":x").projectDir = `,
		`versionCatalogs { create("x") { from(files(`,
		`maven { url = uri(`,
		`"\`,
		"$",
	}
	for _, in := range inputs {
		for _, name := range []string{"build.gradle", "build.gradle.kts"} {
			s := lexScript(name, []byte(in))
			s.decls()
			s.defs()
			s.settings()
			s.repoDecls()
			s.repositoriesMode()
		}
	}
	for _, in := range []string{"[libraries]\nx = { module = 1 }", "[versions]\na = [", "a.b = 'x'\n[[plugins]]\n", ""} {
		if doc, err := toml.Parse([]byte(in)); err == nil {
			buildCatalog("libs", "x.toml", doc)
		}
	}
	root := writeTree(t, map[string]string{
		"settings.gradle": inputs[0], "build.gradle": inputs[3],
		"a/pom.xml": "<project><version>${", "b/pom.xml": "<notaproject/>",
	})
	a := New(Options{})
	projects, warnings := a.Load(root, walk(t, a, root))
	if len(warnings) != 2 {
		t.Errorf("warnings = %v, want one per unreadable POM", warnings)
	}
	if len(projects) != 1 {
		t.Errorf("projects = %+v", projects)
	}
}

func TestGradleCommandWindows(t *testing.T) {
	dir := writeTree(t, map[string]string{"gradlew.bat": "@echo off\r\n", "gradlew": "#!/bin/sh\n"})
	if got := gradleCommand(dir, "windows"); !slices.Equal(got, []string{filepath.Join(dir, "gradlew.bat")}) {
		t.Errorf("windows wrapper = %v, want the absolute gradlew.bat", got)
	}
	if got := gradleCommand(t.TempDir(), "windows"); !slices.Equal(got, []string{"gradle"}) {
		t.Errorf("windows without wrapper = %v", got)
	}
}
