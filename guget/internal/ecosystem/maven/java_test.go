package maven

import (
	"fmt"
	"testing"
)

func TestJavaReleaseForms(t *testing.T) {
	for text, want := range map[string]int{
		"17": 17, "1.8": 8, "8": 8, "11.0": 11, " 21 ": 21, "1.6": 6,
		"JavaVersion.VERSION_1_8": 8, "JavaVersion.VERSION_17": 17, "VERSION_11": 11,
		"JvmTarget.JVM_1_8": 8, "JvmTarget.JVM_21": 21,
		"": 0, "${java.version}": 0, "JavaVersion.VERSION_HIGHER": 0, "abc": 0, "17-ea": 0,
	} {
		if got := javaRelease(text); got != want {
			t.Errorf("javaRelease(%q) = %d, want %d", text, got, want)
		}
	}
}

// The Maven release is read through the POM and its parents in the
// workspace: the compiler plugin's configuration first, then the user
// properties, release before target before source.
func TestMavenJavaRelease(t *testing.T) {
	pom := func(body string) string {
		return `<project><groupId>g</groupId><artifactId>app</artifactId><version>1</version>` + body + `</project>`
	}
	compiler := func(conf string) string {
		return `<build><plugins><plugin><artifactId>maven-compiler-plugin</artifactId><configuration>` + conf + `</configuration></plugin></plugins></build>`
	}
	for _, tc := range []struct {
		name  string
		files map[string]string
		want  []string
	}{
		{"release property", map[string]string{"pom.xml": pom(`<properties><maven.compiler.release>17</maven.compiler.release></properties>`)}, []string{"17"}},
		{"target property 1.8", map[string]string{"pom.xml": pom(`<properties><maven.compiler.source>1.8</maven.compiler.source><maven.compiler.target>1.8</maven.compiler.target></properties>`)}, []string{"8"}},
		{"source only", map[string]string{"pom.xml": pom(`<properties><maven.compiler.source>11</maven.compiler.source></properties>`)}, []string{"11"}},
		{"release wins over target", map[string]string{"pom.xml": pom(`<properties><maven.compiler.target>1.8</maven.compiler.target><maven.compiler.release>11</maven.compiler.release></properties>`)}, []string{"11"}},
		{"plugin release", map[string]string{"pom.xml": pom(compiler(`<release>21</release>`))}, []string{"21"}},
		{"plugin wins over property", map[string]string{"pom.xml": pom(`<properties><maven.compiler.release>8</maven.compiler.release></properties>` + compiler(`<release>17</release>`))}, []string{"17"}},
		{"plugin target through a property", map[string]string{"pom.xml": pom(`<properties><java.version>11</java.version></properties>` + compiler(`<source>${java.version}</source><target>${java.version}</target>`))}, []string{"11"}},
		{"plugin release from pluginManagement", map[string]string{"pom.xml": pom(`<build><pluginManagement><plugins><plugin><groupId>org.apache.maven.plugins</groupId><artifactId>maven-compiler-plugin</artifactId><configuration><release>17</release></configuration></plugin></plugins></pluginManagement></build>`)}, []string{"17"}},
		{"parent in the workspace", map[string]string{
			"pom.xml":     `<project><groupId>g</groupId><artifactId>parent</artifactId><version>1</version><packaging>pom</packaging><modules><module>app</module></modules><properties><java.version>11</java.version><maven.compiler.release>${java.version}</maven.compiler.release></properties></project>`,
			"app/pom.xml": `<project><parent><groupId>g</groupId><artifactId>parent</artifactId><version>1</version></parent><artifactId>app</artifactId><properties><java.version>17</java.version></properties></project>`,
		}, []string{"17"}},
		{"property from a parent guget cannot read", map[string]string{"pom.xml": `<project><parent><groupId>org.springframework.boot</groupId><artifactId>spring-boot-starter-parent</artifactId><version>3.3.0</version><relativePath/></parent><artifactId>app</artifactId>` + compiler(`<release>${java.version}</release>`) + `</project>`}, nil},
		{"none", map[string]string{"pom.xml": pom(``)}, nil},
		{"another plugin's release", map[string]string{"pom.xml": pom(`<build><plugins><plugin><artifactId>maven-release-plugin</artifactId><configuration><release>17</release></configuration></plugin></plugins></build>`)}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := writeTree(t, tc.files)
			a := New(Options{})
			p := findProject(t, loadTree(t, a, root), "app")
			if fmt.Sprint(p.Platforms) != fmt.Sprint(tc.want) {
				t.Errorf("Platforms = %q, want %q", p.Platforms, tc.want)
			}
		})
	}
}

// The Gradle release is read from literal forms in the project's script
// and the root script's allprojects and subprojects blocks.
func TestGradleJavaRelease(t *testing.T) {
	for _, tc := range []struct {
		name, file, script string
		want               []string
	}{
		{"toolchain kts", "build.gradle.kts", `java { toolchain { languageVersion.set(JavaLanguageVersion.of(17)) } }`, []string{"17"}},
		{"toolchain assignment", "build.gradle.kts", `java { toolchain { languageVersion = JavaLanguageVersion.of(21) } }`, []string{"21"}},
		{"toolchain groovy chain", "build.gradle", `java.toolchain.languageVersion = JavaLanguageVersion.of(11)`, []string{"11"}},
		{"sourceCompatibility groovy", "build.gradle", "sourceCompatibility = 1.8\n", []string{"8"}},
		{"sourceCompatibility string", "build.gradle", "java {\n  sourceCompatibility = '11'\n}\n", []string{"11"}},
		{"targetCompatibility wins over source", "build.gradle.kts", "java {\n sourceCompatibility = JavaVersion.VERSION_1_8\n targetCompatibility = JavaVersion.VERSION_11\n}\n", []string{"11"}},
		{"target wins over toolchain", "build.gradle.kts", "java {\n toolchain { languageVersion.set(JavaLanguageVersion.of(21)) }\n targetCompatibility = JavaVersion.VERSION_17\n}\n", []string{"17"}},
		{"options.release wins", "build.gradle.kts", "java { toolchain { languageVersion.set(JavaLanguageVersion.of(21)) } }\ntasks.withType<JavaCompile> { options.release.set(11) }\n", []string{"11"}},
		{"options.release groovy", "build.gradle", "tasks.withType(JavaCompile).configureEach {\n options.release = 17\n}\n", []string{"17"}},
		{"kotlin jvmToolchain", "build.gradle.kts", "kotlin {\n jvmToolchain(17)\n}\n", []string{"17"}},
		{"kotlin jvmToolchain block", "build.gradle.kts", "kotlin { jvmToolchain { languageVersion.set(JavaLanguageVersion.of(11)) } }\n", []string{"11"}},
		{"kotlin jvmTarget", "build.gradle.kts", "kotlin { compilerOptions { jvmTarget.set(JvmTarget.JVM_1_8) } }\n", []string{"8"}},
		{"kotlinOptions jvmTarget", "build.gradle", "kotlinOptions {\n jvmTarget = '17'\n}\n", []string{"17"}},
		{"android compileOptions", "build.gradle", "android {\n compileOptions {\n  sourceCompatibility JavaVersion.VERSION_1_8\n  targetCompatibility JavaVersion.VERSION_1_8\n }\n kotlinOptions { jvmTarget = JavaVersion.VERSION_1_8.toString() }\n}\n", []string{"8"}},
		{"kotlin languageVersion is not Java", "build.gradle", "kotlinOptions {\n languageVersion = '1.9'\n}\n", nil},
		{"variable", "build.gradle.kts", "val javaVersion = 17\njava { toolchain { languageVersion.set(JavaLanguageVersion.of(javaVersion)) } }\n", nil},
		{"variable decides even with a lower setting", "build.gradle", "targetCompatibility = javaTarget\nkotlinOptions { jvmTarget = '11' }\n", nil},
		{"catalog accessor", "build.gradle.kts", "kotlin { jvmToolchain(libs.versions.jdk.get().toInt()) }\n", nil},
		{"read, not set", "build.gradle", "println(java.targetCompatibility)\nif (java.sourceCompatibility == JavaVersion.VERSION_11) {}\n", nil},
		{"none", "build.gradle", "dependencies { implementation 'g:a:1' }\n", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := writeTree(t, map[string]string{"settings.gradle": "rootProject.name = 'app'\n", tc.file: tc.script})
			p := findProject(t, loadTree(t, New(Options{}), root), "app")
			if fmt.Sprint(p.Platforms) != fmt.Sprint(tc.want) {
				t.Errorf("Platforms = %q, want %q", p.Platforms, tc.want)
			}
		})
	}

	root := writeTree(t, map[string]string{
		"settings.gradle": "rootProject.name = 'app'\ninclude ':lib', ':tool'\n",
		"build.gradle": "java { toolchain { languageVersion = JavaLanguageVersion.of(21) } }\n" +
			"allprojects { java { targetCompatibility = '11' } }\n" +
			"subprojects { java { toolchain { languageVersion = JavaLanguageVersion.of(17) } } }\n",
		"lib/build.gradle":  "dependencies { }\n",
		"tool/build.gradle": "java { targetCompatibility = JavaVersion.VERSION_17 }\n",
	})
	projects := loadTree(t, New(Options{}), root)
	for name, want := range map[string]string{"app": "[11]", "lib": "[11]", "tool": "[17]"} {
		if got := fmt.Sprint(findProject(t, projects, name).Platforms); got != want {
			t.Errorf("%s: Platforms = %s, want %s", name, got, want)
		}
	}
}
