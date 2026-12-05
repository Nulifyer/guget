//go:build integration

package maven

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
)

const (
	oracleUser     = "deploy"
	oraclePassword = "s3cret"
)

// guardedRepo serves inner to requests with the oracle's basic auth and
// challenges the rest, as Nexus and Artifactory do.
func guardedRepo(t *testing.T, inner http.Handler) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u, p, ok := r.BasicAuth(); !ok || u != oracleUser || p != oraclePassword {
			w.Header().Set("WWW-Authenticate", `Basic realm="corp"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		inner.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// trapRepo stands for Maven Central: no request may reach it.
func trapRepo(t *testing.T) *httptest.Server {
	var once sync.Once
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		once.Do(func() { t.Errorf("Central was asked for %s (auth %q)", r.URL.Path, r.Header.Get("Authorization")) })
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// assessed is each dependency's latest version, or its error.
func assessed(a *Adapter, project ecosystem.Project) map[string]string {
	out := map[string]string{}
	for j, r := range ecosystem.AssessAll(context.Background(), a, []ecosystem.Project{project})[0] {
		name := project.Dependencies[j].Name
		if r.Err != "" {
			out[name] = "error: " + r.Err
		} else {
			out[name] = latestFor(r)
		}
	}
	return out
}

// TestOracleMavenCredentials serves the repository behind basic auth and a
// settings.xml mirror of everything. Maven resolves with the mirror's
// <server> (its password read through ${env.}), and fails without it; guget
// reads the same settings.xml, succeeds with it and fails without it, and
// never sends the credentials to Central.
func TestOracleMavenCredentials(t *testing.T) {
	requireTool(t, "mvn", "java")
	f, _ := newFakeM2(t, pluginRepo(t))
	publishUniverse(f)
	repo := guardedRepo(t, f)
	central := trapRepo(t)
	e := newMavenEnv(t, repo.URL)
	dir := writeProject(t, map[string]string{"pom.xml": oraclePOM})
	adapter := func() *Adapter {
		return New(Options{HTTP: repo.Client(), Central: central.URL + "/", OSV: quietOSV(t),
			MavenSettings: e.settings, MavenGlobalSettings: filepath.Join(t.TempDir(), "none.xml")})
	}

	// Without a <server>.
	out, err := e.mvn(t, dir, "dependency:tree")
	if err == nil || !strings.Contains(out, "401") {
		t.Fatalf("mvn without credentials: err %v, want a 401\n%s", err, out)
	}
	a := adapter()
	project := loadTree(t, a, dir)[0]
	if got := assessed(a, project)["com.example:alpha"]; !strings.Contains(got, "401") {
		t.Errorf("guget without credentials: alpha = %q, want a 401", got)
	}
	if _, err := a.Package(context.Background(), project, "com.example:alpha"); err == nil || !strings.Contains(err.Error(), "401") {
		t.Errorf("guget Package without credentials: %v, want a 401", err)
	}

	// With a <server> for the mirror's id; a fresh local repository, as
	// Maven caches the failure.
	settings := fmt.Sprintf(`<settings>
  <servers>
    <server><id>central</id><username>%s</username><password>${env.GUGET_ORACLE_PASSWORD}</password></server>
  </servers>
  <mirrors>
    <mirror><id>central</id><mirrorOf>*</mirrorOf><url>%s/</url></mirror>
  </mirrors>
</settings>
`, oracleUser, repo.URL)
	if err := os.WriteFile(e.settings, []byte(settings), 0o644); err != nil {
		t.Fatal(err)
	}
	e.local = t.TempDir()
	e.extra = []string{"GUGET_ORACLE_PASSWORD=" + oraclePassword}
	t.Setenv("GUGET_ORACLE_PASSWORD", oraclePassword)
	out = e.mustMvn(t, dir, "dependency:tree")
	if !strings.Contains(out, "com.example:alpha:jar:1.0:compile") {
		t.Fatalf("mvn with credentials did not resolve alpha:\n%s", out)
	}
	a = adapter()
	project = loadTree(t, a, dir)[0]
	got := assessed(a, project)
	if got["com.example:alpha"] != "1.2" || got["com.example:gamma"] != "3.1" {
		t.Errorf("guget with credentials: %v, want alpha 1.2 and gamma 3.1", got)
	}
	info, err := a.Package(context.Background(), project, "com.example:alpha")
	if err != nil || info.Description != "Alpha library" || info.License != "Apache-2.0" {
		t.Errorf("guget Package with credentials = %+v, %v", info, err)
	}
	deps, err := a.Dependencies(context.Background(), project, "com.example:alpha", "1.2")
	if err != nil || len(deps) != 3 {
		t.Errorf("guget Dependencies with credentials = %+v, %v", deps, err)
	}
	for _, r := range a.Registries(project) {
		if r.URL == repo.URL+"/" && (!r.Authenticated || r.ConfiguredIn != e.settings) {
			t.Errorf("registry %+v, want authenticated, configured in %s", r, e.settings)
		}
	}
}

// TestOracleGradleCredentials serves the repository behind basic auth to a
// Groovy build that reads its credentials with findProperty and
// providers.gradleProperty, and a Kotlin build using
// credentials(PasswordCredentials::class); the properties come from
// ORG_GRADLE_PROJECT_ variables. Gradle and guget resolve with the right
// password and both fail with a wrong one.
func TestOracleGradleCredentials(t *testing.T) {
	requireTool(t, "gradle", "java")
	builds := map[string]func(url string) map[string]string{
		"groovy": func(url string) map[string]string {
			return map[string]string{"build.gradle": fmt.Sprintf(`plugins {
    id 'java'
}

repositories {
    maven {
        url '%s'
        allowInsecureProtocol = true
        credentials {
            username = findProperty('corpUser')
            password = providers.gradleProperty('corpPass').get()
        }
    }
}

dependencies {
    implementation 'com.example:alpha:1.0'
}
`, url)}
		},
		"kotlin": func(url string) map[string]string {
			return map[string]string{"build.gradle.kts": fmt.Sprintf(`plugins {
    java
}

repositories {
    maven {
        name = "corp"
        url = uri("%s")
        isAllowInsecureProtocol = true
        credentials(PasswordCredentials::class)
    }
}

dependencies {
    implementation("com.example:alpha:1.0")
}
`, url)}
		},
	}
	for name, build := range builds {
		t.Run(name, func(t *testing.T) {
			for _, password := range []string{"wrong", oraclePassword} {
				f, _ := newFakeM2(t, "")
				publishUniverse(f)
				// A new server for each run: Gradle remembers a repository
				// by its URL.
				repo := guardedRepo(t, f)
				url := repo.URL + "/"
				env := newGradleEnv(t)
				vars := map[string]string{
					"ORG_GRADLE_PROJECT_corpUser": oracleUser, "ORG_GRADLE_PROJECT_corpPass": password,
					"ORG_GRADLE_PROJECT_corpUsername": oracleUser, "ORG_GRADLE_PROJECT_corpPassword": password,
				}
				for k, v := range vars {
					env.extra = append(env.extra, k+"="+v)
					t.Setenv(k, v)
				}
				dir := writeProject(t, build(url))
				out := env.mustGradle(t, dir, "dependencies", "--configuration", "runtimeClasspath")
				a := New(Options{HTTP: repo.Client(), Central: trapRepo(t).URL + "/", OSV: quietOSV(t),
					MavenSettings: filepath.Join(t.TempDir(), "none.xml"), GradleUserHome: t.TempDir()})
				project := loadTree(t, a, dir)[0]
				got := assessed(a, project)["com.example:alpha"]
				_, pkgErr := a.Package(context.Background(), project, "com.example:alpha")
				authenticated := false
				for _, r := range a.Registries(project) {
					authenticated = authenticated || (r.URL == url && r.Authenticated)
				}
				if !authenticated {
					t.Errorf("Registries does not mark %s authenticated", url)
				}
				if password == "wrong" {
					if !strings.Contains(out, "com.example:alpha:1.0 FAILED") {
						t.Errorf("gradle resolved alpha with a wrong password:\n%s", out)
					}
					if !strings.Contains(got, "401") || pkgErr == nil {
						t.Errorf("guget with a wrong password: Assess %q, Package %v; want 401s", got, pkgErr)
					}
					if strings.Contains(got, password) {
						t.Errorf("the error reveals the password: %s", got)
					}
					continue
				}
				if strings.Contains(out, "FAILED") || !strings.Contains(out, "com.example:alpha:1.0") {
					t.Errorf("gradle did not resolve alpha:\n%s", out)
				}
				if got != "1.2" || pkgErr != nil {
					t.Errorf("guget with credentials: Assess %q, Package %v; want 1.2", got, pkgErr)
				}
			}
		})
	}
}
