package maven

import (
	"context"
	"path/filepath"
	"slices"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
)

type wantRole struct {
	project, name, kind string
	role                ecosystem.Role
	via                 ecosystem.Via
	ref                 string
}

func checkRoles(t *testing.T, projects []ecosystem.Project, wants []wantRole) {
	t.Helper()
	for _, w := range wants {
		d := findDep(t, findProject(t, projects, w.project), w.name, w.kind)
		if d.Role != w.role || d.Via != w.via || d.VersionRef != w.ref {
			t.Errorf("%s %s %s: Role %q Via %q VersionRef %q, want %q %q %q", w.project, w.name, w.kind, d.Role, d.Via, d.VersionRef, w.role, w.via, w.ref)
		}
	}
}

func TestRolesAndViaMaven(t *testing.T) {
	a := New(Options{MavenSettings: filepath.Join(t.TempDir(), "settings.xml")})
	projects := loadTree(t, a, scenario(t, "maven-multimodule"))
	checkRoles(t, projects, []wantRole{
		{"shop-parent", "org.springframework.boot:spring-boot-starter-parent", "parent", ecosystem.RoleParent, "", ""},
		{"shop-parent", "com.google.guava:guava", "managed", ecosystem.RoleManaged, ecosystem.ViaProperty, "guava.version"},
		{"shop-parent", "com.fasterxml.jackson:jackson-bom", "import", ecosystem.RolePlatform, ecosystem.ViaProperty, "jackson.version"},
		// The property that holds the literal, through ${mapstruct.version}.
		{"shop-parent", "org.mapstruct:mapstruct", "managed", ecosystem.RoleManaged, ecosystem.ViaProperty, "mapstruct.base"},
		{"shop-parent", "org.apache.maven.plugins:maven-enforcer-plugin", "plugin", ecosystem.RoleBuild, "", ""},
		{"shop-core", "com.example:shop-parent", "parent", ecosystem.RoleParent, "", ""},
		// A managed version written through a property moves with it.
		{"shop-core", "com.google.guava:guava", "compile", ecosystem.RoleRuntime, ecosystem.ViaProperty, "guava.version"},
		{"shop-core", "org.apache.commons:commons-lang3", "compile", ecosystem.RoleRuntime, ecosystem.ViaProperty, "commons.version"},
		{"shop-core", "org.apache.logging.log4j:log4j-core", "compile", ecosystem.RoleRuntime, "", ""},
		{"shop-core", "org.junit.jupiter:junit-jupiter", "test", ecosystem.RoleDev, "", ""},
		{"shop-api", "com.example:shop-core", "compile", ecosystem.RoleRuntime, ecosystem.ViaProperty, "project.version"},
		{"shop-api", "io.micrometer:micrometer-core", "compile", ecosystem.RoleRuntime, ecosystem.ViaProperty, "revision"},
	})

	root := writeTree(t, map[string]string{"pom.xml": `<project><groupId>g</groupId><artifactId>x</artifactId><version>1</version>
  <dependencies>
    <dependency><groupId>a</groupId><artifactId>p</artifactId><version>1</version><scope>provided</scope></dependency>
    <dependency><groupId>a</groupId><artifactId>r</artifactId><version>1</version><scope>runtime</scope></dependency>
  </dependencies>
  <build><extensions><extension><groupId>a</groupId><artifactId>e</artifactId><version>1</version></extension></extensions></build>
</project>`})
	checkRoles(t, loadTree(t, a, root), []wantRole{
		{"x", "a:p", "provided", ecosystem.RoleCompile, "", ""},
		{"x", "a:r", "runtime", ecosystem.RoleRuntime, "", ""},
		{"x", "a:e", "extension", ecosystem.RoleBuild, "", ""},
	})
}

func TestRolesAndViaGradle(t *testing.T) {
	a := New(Options{})
	projects := loadTree(t, a, scenario(t, "gradle-catalog"))
	checkRoles(t, projects, []wantRole{
		{"catalog-demo", "org.gradle.toolchains.foojay-resolver-convention", "plugin", ecosystem.RoleBuild, "", ""},
		{"catalog-demo", "io.gitlab.arturbosch.detekt", "plugin", ecosystem.RoleBuild, ecosystem.ViaCatalog, "detekt"},
		{"app", "com.android.application", "plugin", ecosystem.RoleBuild, ecosystem.ViaCatalog, "agp"},
		{"app", "androidx.core:core-ktx", "implementation", ecosystem.RoleRuntime, ecosystem.ViaCatalog, "coreKtx"},
		// An inline catalog version is held by the library's own entry.
		{"app", "androidx.compose:compose-bom", "platform", ecosystem.RolePlatform, ecosystem.ViaCatalog, "compose-bom"},
		{"app", "com.squareup.okhttp3:logging-interceptor", "implementation", ecosystem.RoleRuntime, ecosystem.ViaCatalog, "okhttp"},
		{"app", "androidx.lifecycle:lifecycle-runtime-ktx", "implementation", ecosystem.RoleRuntime, ecosystem.ViaProperty, "lifecycleVersion"},
		{"app", "com.jakewharton.timber:timber", "implementation", ecosystem.RoleRuntime, "", ""},
		{"app", "junit:junit", "testImplementation", ecosystem.RoleDev, ecosystem.ViaCatalog, "junit"},
		{"app", "androidx.test.ext:junit", "androidTestImplementation", ecosystem.RoleDev, "", ""},
		{"data", "org.jetbrains.kotlinx:kotlinx-coroutines-core", "implementation", ecosystem.RoleRuntime, ecosystem.ViaCatalog, "coroutines"},
		{"data", "com.squareup.moshi:moshi", "implementation", ecosystem.RoleRuntime, ecosystem.ViaProperty, "moshiVersion"},
		{"data", "androidx.room:room-runtime", "implementation", ecosystem.RoleRuntime, ecosystem.ViaProperty, "roomVersion"},
		// gradle.properties
		{"data", "ch.qos.logback:logback-classic", "runtimeOnly", ecosystem.RoleRuntime, ecosystem.ViaProperty, "logbackVersion"},
		{"data", "org.junit.jupiter:junit-jupiter", "testImplementation", ecosystem.RoleDev, "", ""},
		{"model", "org.projectlombok:lombok", "compileOnly", ecosystem.RoleCompile, "", ""},
	})

	for kind, want := range map[string]ecosystem.Role{
		"implementation": ecosystem.RoleRuntime, "api": ecosystem.RoleRuntime, "runtimeOnly": ecosystem.RoleRuntime,
		"debugImplementation": ecosystem.RoleRuntime,
		"testImplementation":  ecosystem.RoleDev, "testCompileOnly": ecosystem.RoleDev, "testRuntimeOnly": ecosystem.RoleDev,
		"androidTestImplementation": ecosystem.RoleDev, "kspTest": ecosystem.RoleDev, "kaptAndroidTest": ecosystem.RoleDev,
		"testFixturesApi": ecosystem.RoleDev, "developmentOnly": ecosystem.RoleDev,
		"kapt": ecosystem.RoleBuild, "ksp": ecosystem.RoleBuild, "annotationProcessor": ecosystem.RoleBuild,
		"debugAnnotationProcessor": ecosystem.RoleBuild, "classpath": ecosystem.RoleBuild, "lintChecks": ecosystem.RoleBuild,
		"plugin":      ecosystem.RoleBuild,
		"compileOnly": ecosystem.RoleCompile, "compileOnlyApi": ecosystem.RoleCompile, "debugCompileOnly": ecosystem.RoleCompile,
		"provided": ecosystem.RoleCompile, "platform": ecosystem.RolePlatform,
	} {
		if got := gradleRole(kind); got != want {
			t.Errorf("gradleRole(%q) = %q, want %q", kind, got, want)
		}
	}
}

func TestInputs(t *testing.T) {
	settings := filepath.Join(t.TempDir(), "settings.xml")
	global := filepath.Join(t.TempDir(), "global-settings.xml")
	security := filepath.Join(t.TempDir(), "settings-security.xml")
	gradleHome := t.TempDir()
	a := New(Options{MavenSettings: settings, MavenGlobalSettings: global, MavenSettingsSecurity: security, GradleUserHome: gradleHome})
	mroot := scenario(t, "maven-multimodule")
	projects := loadTree(t, a, mroot)
	j := func(root string, parts ...string) string { return filepath.Join(append([]string{root}, parts...)...) }
	for name, want := range map[string][]string{
		"shop-parent": {j(mroot, "pom.xml"), settings, global, security},
		"shop-core":   {j(mroot, "shop-core", "pom.xml"), j(mroot, "pom.xml"), settings, global, security},
		"shop-api":    {j(mroot, "packages", "shop-api", "pom.xml"), j(mroot, "pom.xml"), settings, global, security},
	} {
		if got := findProject(t, projects, name).Inputs; !slices.Equal(got, want) {
			t.Errorf("%s Inputs = %v\nwant %v", name, got, want)
		}
	}

	groot := scenario(t, "gradle-catalog")
	projects = loadTree(t, a, groot)
	app := findProject(t, projects, "app")
	for _, want := range []string{
		j(groot, "app", "build.gradle.kts"), j(groot, "app", "gradle.lockfile"), j(groot, "app", "buildscript-gradle.lockfile"),
		j(groot, "app", "gradle.properties"), // read if created
		j(groot, "gradle.properties"), j(groot, "build.gradle.kts"), j(groot, "settings.gradle.kts"),
		j(groot, "gradle", "libs.versions.toml"),
		j(gradleHome, "gradle.properties"), // credentials
	} {
		if !slices.Contains(app.Inputs, want) {
			t.Errorf("app Inputs %v lack %s", app.Inputs, want)
		}
	}
	if slices.Contains(app.Inputs, settings) {
		t.Errorf("Gradle project lists settings.xml, which Gradle does not read")
	}

	// A lone build file would become part of a build if settings, a
	// catalog, or a lockfile appeared.
	lone := writeTree(t, map[string]string{"build.gradle": ""})
	p := loadTree(t, a, lone)[0]
	for _, want := range []string{j(lone, "build.gradle"), j(lone, "gradle.lockfile"), j(lone, "settings.gradle"), j(lone, "settings.gradle.kts"), j(lone, "gradle", "libs.versions.toml")} {
		if !slices.Contains(p.Inputs, want) {
			t.Errorf("lone Inputs %v lack %s", p.Inputs, want)
		}
	}
}

func TestInfo(t *testing.T) {
	a := New(Options{})
	info := a.Info()
	if info.DisplayName != "Maven/Gradle" {
		t.Errorf("DisplayName = %q", info.DisplayName)
	}
	for _, m := range info.Manifests {
		if !a.Wants(m) {
			t.Errorf("Manifests lists %s, which Wants refuses", m)
		}
	}
	for host, label := range map[string]string{"repo1.maven.org": "central", "repo.maven.apache.org": "central", "dl.google.com": "google", "maven.google.com": "google", "plugins.gradle.org": "gradle"} {
		if info.Registries[host] != label {
			t.Errorf("Registries[%s] = %q, want %q", host, info.Registries[host], label)
		}
	}
}

func TestPackageURL(t *testing.T) {
	a := New(Options{})
	projects := loadTree(t, a, writeTree(t, map[string]string{
		"build.gradle": `plugins { id 'org.example.tool' version '1.0' }
repositories { mavenCentral(); google() }
dependencies {
    implementation 'com.google.guava:guava:33.0.0-jre'
    implementation 'androidx.core:core:1.12.0'
}`,
		"private/build.gradle": `repositories { maven { url 'https://repo.acme.example/m2' }; mavenCentral() }
dependencies { implementation 'com.acme:billing:2.0' }`,
	}))
	root := projects[0]
	if filepath.Base(filepath.Dir(root.Manifest)) == "private" {
		root = projects[1]
	}
	for name, want := range map[string]string{
		"com.google.guava:guava": "https://central.sonatype.com/artifact/com.google.guava/guava",
		"androidx.core:core":     "https://maven.google.com/web/index.html#androidx.core:core",
		"org.example.tool":       "https://plugins.gradle.org/plugin/org.example.tool",
	} {
		if got := a.PackageURL(root.Dependencies[depIndex(t, root, name)]); got != want {
			t.Errorf("PackageURL(%s) = %q, want %q", name, got, want)
		}
	}
	// A project that asks its own repository may declare private
	// artifacts: no public link until Assess sees a public answer.
	private := findProject(t, projects, "private")
	billing := private.Dependencies[0]
	if got := a.PackageURL(billing); got != "" {
		t.Errorf("PackageURL(billing) = %q before Assess", got)
	}
	if got := a.PackageURL(ecosystem.Dependency{Name: "g:module"}); got != "" {
		t.Errorf("PackageURL of a workspace module = %q", got)
	}
}

func TestPackageURLAfterAssess(t *testing.T) {
	repos := acmeRepos(t)
	a, srv := newTestAdapter(t, repos)
	projects := loadTree(t, a, writeTree(t, map[string]string{"pom.xml": acmePOM(srv.URL)}))
	shop := projects[0]
	billing := shop.Dependencies[depIndex(t, shop, "com.acme:billing")]
	shared := shop.Dependencies[depIndex(t, shop, "com.example:shared")]
	if a.PackageURL(billing) != "" || a.PackageURL(shared) != "" {
		t.Errorf("links before Assess in a project with a private repository")
	}
	ecosystem.AssessAll(context.Background(), a, projects)
	if got := a.PackageURL(billing); got != "" {
		t.Errorf("PackageURL(billing) = %q; only the private repository has it", got)
	}
	if got, want := a.PackageURL(shared), "https://central.sonatype.com/artifact/com.example/shared"; got != want {
		t.Errorf("PackageURL(shared) = %q, want %q", got, want)
	}
}
