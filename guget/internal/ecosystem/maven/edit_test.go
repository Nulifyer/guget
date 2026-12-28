package maven

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type editCase struct {
	project, name, version string
	owner                  string // relative to root
	old, new               string // a fragment occurring once in the owner, and what it becomes
}

// checkEdits proves each edit changes only the version: After must equal
// Before with exactly one fragment replaced.
func checkEdits(t *testing.T, root string, cases []editCase) {
	t.Helper()
	a := New(Options{})
	projects := loadTree(t, a, root)
	for _, c := range cases {
		project := findProject(t, projects, c.project)
		change, err := manifestChange(a.UpdateVersion(context.Background(), nil, project, depIndex(t, project, c.name), c.version))
		if err != nil {
			t.Errorf("%s %s: %v", c.project, c.name, err)
			continue
		}
		if got := rel(root, change.Path); got != c.owner {
			t.Errorf("%s %s: edits %s, want %s", c.project, c.name, got, c.owner)
		}
		before, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(c.owner)))
		if err != nil {
			t.Fatal(err)
		}
		if string(change.Before) != string(before) {
			t.Errorf("%s %s: Before is not the file's content", c.project, c.name)
		}
		if n := strings.Count(string(before), c.old); n != 1 {
			t.Fatalf("%s %s: fragment %q occurs %d times in %s", c.project, c.name, c.old, n, c.owner)
		}
		want := strings.Replace(string(before), c.old, c.new, 1)
		if string(change.After) != want {
			t.Errorf("%s %s: After differs beyond the version\n got: %q\nwant: %q", c.project, c.name, diffWindow(string(change.After), want), diffWindow(want, string(change.After)))
		}
	}
}

// diffWindow shows a around the first byte where it differs from b.
func diffWindow(a, b string) string {
	i := 0
	for i < len(a) && i < len(b) && a[i] == b[i] {
		i++
	}
	return a[max(0, i-30):min(len(a), i+30)]
}

func TestUpdateVersionMaven(t *testing.T) {
	checkEdits(t, scenario(t, "maven-multimodule"), []editCase{
		{"shop-core", "org.apache.logging.log4j:log4j-core", "2.17.1", "shop-core/pom.xml", "<version>2.14.1</version>", "<version>2.17.1</version>"},
		{"shop-core", "org.apache.commons:commons-lang3", "3.15.0", "shop-core/pom.xml", "<commons.version>3.14.0</commons.version>", "<commons.version>3.15.0</commons.version>"},
		{"shop-core", "org.junit.jupiter:junit-jupiter", "5.11.0", "shop-core/pom.xml", "<version>5.10.2</version>", "<version>5.11.0</version>"},
		{"shop-parent", "org.mapstruct:mapstruct", "1.6.0", "pom.xml", "<mapstruct.base>1.5.5.Final</mapstruct.base>", "<mapstruct.base>1.6.0</mapstruct.base>"},
		{"shop-parent", "com.google.guava:guava", "33.0.0-jre", "pom.xml", "<guava.version>32.1.3-jre</guava.version>", "<guava.version>33.0.0-jre</guava.version>"},
		{"shop-parent", "com.fasterxml.jackson:jackson-bom", "2.17.0", "pom.xml", "<jackson.version>2.16.1</jackson.version>", "<jackson.version>2.17.0</jackson.version>"},
		{"shop-parent", "org.apache.maven.plugins:maven-surefire-plugin", "3.3.0", "pom.xml", "<version>3.2.5</version>", "<version>3.3.0</version>"},
		{"shop-parent", "org.springframework.boot:spring-boot-starter-parent", "3.3.0", "pom.xml", "<version>3.2.2</version>", "<version>3.3.0</version>"},
		{"shop-api", "org.yaml:snakeyaml", "2.2", "packages/shop-api/pom.xml", "<version>1.33</version>", "<version>2.2</version>"},
	})
}

func TestUpdateVersionMavenKeepsWhitespaceAndParentProperty(t *testing.T) {
	root := writeTree(t, map[string]string{
		"pom.xml": "<project>\r\n  <groupId>g</groupId><artifactId>parent</artifactId><version>1</version>\r\n" +
			"  <modules><module>child</module></modules>\r\n" +
			"  <properties>\r\n    <lib.version>\r\n      1.0\r\n    </lib.version>\r\n  </properties>\r\n</project>\r\n",
		"child/pom.xml": "<project>\n  <parent><groupId>g</groupId><artifactId>parent</artifactId><version>1</version></parent>\n" +
			"  <artifactId>child</artifactId>\n" +
			"  <dependencies>\n    <dependency><groupId>x</groupId><artifactId>lib</artifactId><version>${lib.version}</version></dependency>\n" +
			"    <dependency><groupId>x</groupId><artifactId>spaced</artifactId><version>  2.0 </version></dependency>\n  </dependencies>\n</project>\n",
	})
	checkEdits(t, root, []editCase{
		{"child", "x:lib", "1.1", "pom.xml", "<lib.version>\r\n      1.0\r\n    </lib.version>", "<lib.version>\r\n      1.1\r\n    </lib.version>"},
		{"child", "x:spaced", "2.1", "child/pom.xml", "<version>  2.0 </version>", "<version>  2.1 </version>"},
	})
}

func TestUpdateVersionGradle(t *testing.T) {
	checkEdits(t, scenario(t, "gradle-catalog"), []editCase{
		// Literals inside build scripts.
		{"app", "com.jakewharton.timber:timber", "5.1.0", "app/build.gradle.kts", `"com.jakewharton.timber:timber:5.0.1"`, `"com.jakewharton.timber:timber:5.1.0"`},
		{"data", "org.slf4j:slf4j-api", "2.0.13", "core/data/build.gradle", "version: '2.0.12'", "version: '2.0.13'"},
		{"data", "org.jetbrains.kotlin.jvm", "2.0.0", "core/data/build.gradle", "version '1.9.22'", "version '2.0.0'"},
		{"data", "com.google.guava:guava", "33.2.1-jre", "core/data/build.gradle", "'com.google.guava:guava:32.1.3-jre'", "'com.google.guava:guava:33.2.1-jre'"},
		{"catalog-demo", "org.gradle.toolchains.foojay-resolver-convention", "0.9.0", "settings.gradle.kts", `version "0.8.0"`, `version "0.9.0"`},
		{"model", "org.projectlombok:lombok", "1.18.32", "core/model/build.gradle.kts", `version = "1.18.30"`, `version = "1.18.32"`},
		{"tools", "info.picocli:picocli", "4.7.6", "packages/tools/build.gradle", "picocli:4.7.5'", "picocli:4.7.6'"},
		// Variables and extra properties in the script.
		{"app", "androidx.lifecycle:lifecycle-runtime-ktx", "2.8.0", "app/build.gradle.kts", `val lifecycleVersion = "2.7.0"`, `val lifecycleVersion = "2.8.0"`},
		{"data", "com.squareup.moshi:moshi", "1.15.1", "core/data/build.gradle", `def moshiVersion = "1.15.0"`, `def moshiVersion = "1.15.1"`},
		{"data", "androidx.room:room-runtime", "2.7.0", "core/data/build.gradle", "roomVersion = '2.6.1'", "roomVersion = '2.7.0'"},
		// gradle.properties.
		{"app", "io.coil-kt:coil", "2.6.0", "gradle.properties", "coilVersion=2.5.0", "coilVersion=2.6.0"},
		{"data", "ch.qos.logback:logback-classic", "1.5.6", "gradle.properties", "logbackVersion = 1.4.14\n", "logbackVersion = 1.5.6\n"},
		// The version catalog.
		{"app", "androidx.core:core-ktx", "1.13.0", "gradle/libs.versions.toml", `coreKtx = "1.12.0"`, `coreKtx = "1.13.0"`},
		{"app", "androidx.compose:compose-bom", "2024.06.00", "gradle/libs.versions.toml", `version = "2024.02.00"`, `version = "2024.06.00"`},
		{"app", "com.squareup.okhttp3:logging-interceptor", "4.12.1", "gradle/libs.versions.toml", `okhttp = "4.12.0"`, `okhttp = "4.12.1"`},
		{"app", "com.squareup.retrofit2:retrofit", "2.11.0", "gradle/libs.versions.toml", `{ require = "2.9.0" }`, `{ require = "2.11.0" }`},
		{"model", "com.google.code.gson:gson", "2.11.0", "gradle/libs.versions.toml", `"com.google.code.gson:gson:2.10.1"`, `"com.google.code.gson:gson:2.11.0"`},
		{"catalog-demo", "com.android.application", "8.5.0", "gradle/libs.versions.toml", `agp = "8.2.2"`, `agp = "8.5.0"`},
		{"catalog-demo", "io.gitlab.arturbosch.detekt", "1.23.6", "gradle/libs.versions.toml", `"io.gitlab.arturbosch.detekt:1.23.5"`, `"io.gitlab.arturbosch.detekt:1.23.6"`},
	})
}

func TestUpdateVersionGradleReferences(t *testing.T) {
	root := writeTree(t, map[string]string{
		"settings.gradle.kts": "include(\":kts\", \":lib\")\n",
		"build.gradle":        "ext.kotlin_version = '1.9.22' // shared\r\next['indexed'] = \"4.0\"\r\n",
		"gradle/libs.versions.toml": "[versions]\r\nkotlin = '1.9.22' # pinned\r\n" +
			"[libraries]\r\nstdlib = { module = \"org.jetbrains.kotlin:kotlin-stdlib\", version.ref = \"kotlin\" }\r\n" +
			"[plugins]\r\nkapt.id = \"org.jetbrains.kotlin.kapt\"\r\nkapt.version.ref = \"kotlin\"\r\n",
		"gradle.properties": "# versions\r\nidentVersion: 3.1\r\n",
		"lib/build.gradle": "plugins {\n  id 'org.example.ident' version identVersion\n  alias(libs.plugins.kapt)\n}\n" +
			"dependencies {\n  implementation \"g:root-ext:$rootProject.ext.kotlin_version\"\n  implementation \"g:indexed:${indexed}\"\n" +
			"  implementation(libs.stdlib)\n  implementation 'g:twice:1.0'\n  testImplementation 'g:twice:1.0'\n  implementation 'g:twice:1.0'\n}\n",
		"kts/build.gradle.kts": "val viaExtra by extra(\"3.3\")\nextra[\"indexed\"] = \"4.4\"\nval fromProps: String by project\n" +
			"dependencies {\n  implementation(\"g:extra:${viaExtra}\")\n  implementation(\"g:kt-indexed:${extra[\"indexed\"]}\")\n" +
			"  implementation(\"g:props:$fromProps\")\n  implementation(\"g:catalog:${libs.versions.kotlin.get()}\")\n}\n",
		"kts/gradle.properties": "fromProps   =   8.8   \n",
	})
	checkEdits(t, root, []editCase{
		{"lib", "org.example.ident", "3.2", "gradle.properties", "identVersion: 3.1\r\n", "identVersion: 3.2\r\n"},
		{"lib", "org.jetbrains.kotlin.kapt", "2.0.0", "gradle/libs.versions.toml", "kotlin = '1.9.22' # pinned", "kotlin = '2.0.0' # pinned"},
		{"lib", "g:root-ext", "2.0.0", "build.gradle", "ext.kotlin_version = '1.9.22' // shared", "ext.kotlin_version = '2.0.0' // shared"},
		{"lib", "g:indexed", "4.1", "build.gradle", `ext['indexed'] = "4.0"`, `ext['indexed'] = "4.1"`},
		{"lib", "org.jetbrains.kotlin:kotlin-stdlib", "2.0.0", "gradle/libs.versions.toml", "kotlin = '1.9.22'", "kotlin = '2.0.0'"},
		{"kts", "g:extra", "3.4", "kts/build.gradle.kts", `by extra("3.3")`, `by extra("3.4")`},
		{"kts", "g:kt-indexed", "4.5", "kts/build.gradle.kts", `extra["indexed"] = "4.4"`, `extra["indexed"] = "4.5"`},
		{"kts", "g:props", "8.9", "kts/gradle.properties", "fromProps   =   8.8   \n", "fromProps   =   8.9   \n"},
		{"kts", "g:catalog", "2.0.0", "gradle/libs.versions.toml", "kotlin = '1.9.22'", "kotlin = '2.0.0'"},
	})

	// Each declaration is its own row, and the index picks exactly that
	// one, even among identical declarations.
	a := New(Options{})
	projects := loadTree(t, a, root)
	lib := findProject(t, projects, "lib")
	var twice []int
	for i, d := range lib.Dependencies {
		if d.Name == "g:twice" {
			twice = append(twice, i)
		}
	}
	if len(twice) != 3 {
		t.Fatalf("g:twice rows = %v, want 3", twice)
	}
	file := "  implementation 'g:twice:1.0'\n  testImplementation 'g:twice:1.0'\n  implementation 'g:twice:1.0'\n"
	for k, want := range []string{
		"  implementation 'g:twice:1.1'\n  testImplementation 'g:twice:1.0'\n  implementation 'g:twice:1.0'\n",
		"  implementation 'g:twice:1.0'\n  testImplementation 'g:twice:1.1'\n  implementation 'g:twice:1.0'\n",
		"  implementation 'g:twice:1.0'\n  testImplementation 'g:twice:1.0'\n  implementation 'g:twice:1.1'\n",
	} {
		change, err := manifestChange(a.UpdateVersion(context.Background(), nil, lib, twice[k], "1.1"))
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Replace(string(change.Before), file, want, 1); got != string(change.After) {
			t.Errorf("row %d edited the wrong declaration:\n%s", twice[k], change.After)
		}
	}
	for _, index := range []int{-1, len(lib.Dependencies)} {
		if _, err := manifestChange(a.UpdateVersion(context.Background(), nil, lib, index, "1.1")); err == nil {
			t.Errorf("UpdateVersion(%d) succeeded", index)
		}
	}
}

func TestUpdateVersionMavenDuplicateDeclarations(t *testing.T) {
	root := writeTree(t, map[string]string{
		"pom.xml": "<project><artifactId>p</artifactId><dependencies>\n" +
			"<dependency><groupId>g</groupId><artifactId>a</artifactId><version>1.0</version></dependency>\n" +
			"<dependency><groupId>g</groupId><artifactId>a</artifactId><version>1.0</version><classifier>tests</classifier></dependency>\n" +
			"</dependencies></project>\n",
	})
	a := New(Options{})
	project := loadTree(t, a, root)[0]
	change, err := manifestChange(a.UpdateVersion(context.Background(), nil, project, 1, "2.0"))
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Replace(string(change.Before), "<version>1.0</version><classifier>", "<version>2.0</version><classifier>", 1)
	if string(change.After) != want {
		t.Errorf("After = %s", change.After)
	}
}

func TestUpdateVersionErrors(t *testing.T) {
	a := New(Options{})
	gradleRoot := scenario(t, "gradle-catalog")
	gradle := loadTree(t, a, gradleRoot)
	mavenRoot := scenario(t, "maven-multimodule")
	maven := loadTree(t, a, mavenRoot)
	tests := []struct {
		projects            []string
		project, name, vers string
		want                string
	}{
		{nil, "data", "org.jetbrains.kotlinx:kotlinx-coroutines-core", "1.8.0", "rich version constraint"},
		{nil, "app", "androidx.compose.ui:ui", "1.6.0", "version managed by a platform or plugin"},
		{nil, "app", "com.jakewharton.timber:timber", "[1,2)", "is not a version"},
		{[]string{"maven"}, "shop-core", "com.google.guava:guava", "33.0.0-jre", "version managed by shop-parent"},
		{[]string{"maven"}, "shop-core", "org.springframework:spring-web", "6.1.0", "version range"},
		{[]string{"maven"}, "shop-api", "com.example:shop-core", "2.0", "module in this build"},
	}
	for _, tt := range tests {
		projects := gradle
		if tt.projects != nil {
			projects = maven
		}
		project := findProject(t, projects, tt.project)
		_, err := manifestChange(a.UpdateVersion(context.Background(), nil, project, depIndex(t, project, tt.name), tt.vers))
		if err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s %s: err = %v, want %q", tt.project, tt.name, err, tt.want)
		}
	}
}

func TestUpdateVersionDetectsStaleFile(t *testing.T) {
	root := writeTree(t, map[string]string{
		"build.gradle":      "dependencies { implementation 'g:a:1.0' }\n",
		"gradle.properties": "v=1.0\n",
	})
	a := New(Options{})
	projects := loadTree(t, a, root)
	if err := os.WriteFile(filepath.Join(root, "build.gradle"), []byte("dependencies { implementation 'g:a:1.5' }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := manifestChange(a.UpdateVersion(context.Background(), nil, projects[0], 0, "2.0")); err == nil {
		t.Error("UpdateVersion succeeded against a file that changed after Load")
	}
}

// Gradle's prefix version is a hold: going past it keeps its form.
func TestUpdateVersionKeepsAPrefixVersionsForm(t *testing.T) {
	a := New(Options{})
	root := scenario(t, "gradle-catalog")
	project := findProject(t, loadTree(t, a, root), "app")
	change, err := manifestChange(a.UpdateVersion(context.Background(), nil, project, depIndex(t, project, "com.github.bumptech.glide:glide"), "5.0.0"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(change.After), `glide:5.+"`) && !strings.Contains(string(change.After), `"5.+"`) {
		t.Errorf("%s:\n%s", change.Path, change.After)
	}
}
