//go:build integration

package maven

import (
	"fmt"
	"regexp"
	"strings"
	"testing"
)

// TestOracleGradleNeeds asks Gradle what needCases resolve to, in one build. The
// cases with Spring's plugin need the plugin portal and are left out.
func TestOracleGradleNeeds(t *testing.T) {
	requireTool(t, "gradle", "java")
	repo, srv := newMemRepo(t)
	publishNeeds(repo.pom)
	files := map[string]string{}
	settings := "rootProject.name = 'needs'\n"
	want := map[string]string{}
	add := func(path, body, plugin string) {
		settings += "include '" + path + "'\n"
		files[path+"/build.gradle"] = "apply plugin: '" + plugin + "'\n" + strings.Replace(gradleBody(body, false), "mavenCentral()", "maven { url = '"+srv.URL+"'; allowInsecureProtocol = true }", 1)
	}
	for i, tc := range needCases() {
		if strings.HasPrefix(tc.body, "plugin; ") {
			continue
		}
		name := fmt.Sprintf("c%d", i)
		add(name, strings.ReplaceAll(tc.body, "':lib'", "':"+name+"lib'"), "java-library")
		for _, body := range tc.libs {
			plugin := "java-library"
			if strings.HasPrefix(body, "java-platform; ") {
				plugin = "java-platform"
			}
			add(name+"lib", body, plugin)
		}
		want[name] = strings.NewReplacer("*", "", "!", "").Replace(tc.want)
	}
	files["settings.gradle"] = settings
	files["build.gradle"] = `def classpaths = ['runtime': 'runtimeClasspath', 'compile': 'compileClasspath', 'test runtime': 'testRuntimeClasspath',
    'test compile': 'testCompileClasspath', 'annotation processor': 'annotationProcessor', 'test annotation processor': 'testAnnotationProcessor']
subprojects { p ->
    tasks.register('codec') {
        doLast {
            classpaths.each { name, conf ->
                def found = p.configurations.findByName(conf)?.incoming?.resolutionResult?.allComponents?.find { it.moduleVersion?.name == 'codec' }
                println "NEED ${p.name} ${name} ${found ? found.moduleVersion.version : '-'}"
            }
        }
    }
}
`
	out := newGradleEnv(t).mustGradle(t, writeTree(t, files), "-q", "codec")
	got := map[string]map[string]string{}
	// Gradle ends its lines with \r\n on Windows.
	for _, m := range regexp.MustCompile(`(?m)^NEED (c\d+) (.+) (\S+)\r?$`).FindAllStringSubmatch(out, -1) {
		if got[m[1]] == nil {
			got[m[1]] = map[string]string{}
		}
		got[m[1]][m[2]] = m[3]
	}
	if len(got) == 0 {
		t.Fatalf("no NEED line in Gradle's output:\n%s", out)
	}
	for i, tc := range needCases() {
		name := fmt.Sprintf("c%d", i)
		if want[name] == "" {
			continue
		}
		for _, on := range strings.Split(want[name], ", ") {
			at := strings.LastIndex(on, " ")
			if version := got[name][on[:at]]; version != on[at+1:] {
				t.Errorf("%s: Gradle has %q on %s, want %s", tc.name, version, on[:at], on[at+1:])
			}
		}
	}
}
