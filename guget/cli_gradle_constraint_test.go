package main

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

// update of a Gradle module the script already constrains writes the new
// version in that constraint, or refuses with the reason: never a second
// constraint beside it.
func TestUpdateAddsNoSecondGradleConstraint(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	const pom = "<project><groupId>com.example</groupId><artifactId>%A%</artifactId><version>%V%</version>%D%</project>"
	const leafDep = "<dependencies><dependency><groupId>com.example</groupId><artifactId>leaf</artifactId><version>1.0</version></dependency></dependencies>"
	const metadata = "<metadata><versioning><versions>%V%</versions></versioning></metadata>"
	served := map[string]string{
		"/com/example/lib/maven-metadata.xml":  strings.Replace(metadata, "%V%", "<version>1.0</version>", 1),
		"/com/example/leaf/maven-metadata.xml": strings.Replace(metadata, "%V%", "<version>1.0</version><version>1.1</version>", 1),
		"/com/example/lib/1.0/lib-1.0.pom":     strings.NewReplacer("%A%", "lib", "%V%", "1.0", "%D%", leafDep).Replace(pom),
		"/com/example/leaf/1.0/leaf-1.0.pom":   strings.NewReplacer("%A%", "leaf", "%V%", "1.0", "%D%", "").Replace(pom),
		"/com/example/leaf/1.1/leaf-1.1.pom":   strings.NewReplacer("%A%", "leaf", "%V%", "1.1", "%D%", "").Replace(pom),
	}
	repo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if body, ok := served[r.URL.Path]; ok {
			w.Write([]byte(body))
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(repo.Close)
	for _, tc := range []struct{ name, file, constraint, want, refusal string }{
		{"plain", "build.gradle", `implementation 'com.example:leaf:1.0'`, `implementation 'com.example:leaf:1.1'`, ""},
		{"add", "build.gradle", `add('implementation', 'com.example:leaf:1.0')`, `add('implementation', 'com.example:leaf:1.1')`, ""},
		{"kotlin string call", "build.gradle.kts", `"implementation"("com.example:leaf:1.0")`, `"implementation"("com.example:leaf:1.1")`, ""},
		{"no plain version", "build.gradle.kts", `add("implementation", "com.example:leaf") { version { strictly("1.0") } }`, "", "already constrains com.example:leaf"},
		{"another configuration", "build.gradle.kts", `add("testImplementation", "com.example:leaf:1.0")`, "", "already constrains com.example:leaf"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resetEcosystemsAfter(t)
			root := t.TempDir()
			url, insecure, lib := "url '"+repo.URL+"/'", "allowInsecureProtocol = true", "implementation 'com.example:lib:1.0'"
			if strings.HasSuffix(tc.file, ".kts") {
				url, insecure, lib = `url = uri("`+repo.URL+`/")`, "isAllowInsecureProtocol = true", `implementation("com.example:lib:1.0")`
			}
			script := "plugins {\n    java\n}\nrepositories {\n    maven {\n        " + url + "\n        " + insecure + "\n    }\n}\ndependencies {\n    " + lib + "\n    constraints {\n        " + tc.constraint + "\n    }\n}\n"
			file := filepath.Join(root, tc.file)
			mustWriteFile(t, file, script)
			code, stdout, stderr := runHermetic(t, "update", "com.example:leaf", "--project", root, "--all", "--version", "1.1", "--format", "json")
			want, wantCode := script, ExitRefused
			if tc.refusal == "" {
				want, wantCode = strings.Replace(script, tc.constraint, tc.want, 1), ExitSuccess
			}
			if got := readText(t, file); code != wantCode || got != want {
				t.Errorf("code %d, want %d: %s\n%s", code, wantCode, stderr, got)
			}
			if !strings.Contains(stdout+stderr, tc.refusal) {
				t.Errorf("no reason %q: %s", tc.refusal, stderr)
			}
		})
	}
}
