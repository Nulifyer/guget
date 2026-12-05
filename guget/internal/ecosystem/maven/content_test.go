package maven

import (
	"slices"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// nowinandroidSettings is android/nowinandroid's settings.gradle.kts
// repository blocks, as Android Studio generates them: google with a
// content filter, in block form.
const nowinandroidSettings = `pluginManagement {
    includeBuild("build-logic")
    repositories {
        google {
            content {
                includeGroupByRegex("com\\.android.*")
                includeGroupByRegex("com\\.google.*")
                includeGroupByRegex("androidx.*")
            }
        }
        mavenCentral()
        gradlePluginPortal()
    }
}

dependencyResolutionManagement {
    repositoriesMode = RepositoriesMode.FAIL_ON_PROJECT_REPOS
    repositories {
        google {
            content {
                includeGroupByRegex("com\\.android.*")
                includeGroupByRegex("com\\.google.*")
                includeGroupByRegex("androidx.*")
            }
        }
        mavenCentral()
    }
}
rootProject.name = "nowinandroid"
include(":app")
`

func TestReposForContentFilters(t *testing.T) {
	a := New(Options{Central: "https://central.test/", Google: "https://google.test/", PluginPortal: "https://portal.test/"})
	root := writeTree(t, map[string]string{
		"settings.gradle.kts": nowinandroidSettings,
		"app/build.gradle.kts": `plugins {
    id("com.android.application") version "8.5.0"
    id("org.jetbrains.kotlin.android") version "2.0.0"
}
dependencies {
    implementation("androidx.core:core-ktx:1.13.1")
    implementation("com.google.dagger:hilt-android:2.51")
    implementation("org.jetbrains.kotlinx:kotlinx-coroutines-core:1.8.1")
    implementation("com.android.tools.build:gradle:8.5.0")
}`,
	})
	app := findProject(t, loadTree(t, a, root), "app")
	google, central, portal := "https://google.test/", "https://central.test/", "https://portal.test/"
	for _, tt := range []struct {
		name string
		want []string
	}{
		{"androidx.core:core-ktx", []string{google, central}},
		{"com.google.dagger:hilt-android", []string{google, central}},
		{"com.android.tools.build:gradle", []string{google, central}},
		// The filter keeps other groups away from Google.
		{"org.jetbrains.kotlinx:kotlinx-coroutines-core", []string{central}},
		{"com.android.application", []string{google, central, portal}},
		{"org.jetbrains.kotlin.android", []string{central, portal}},
	} {
		d := app.Dependencies[depIndex(t, app, tt.name)]
		_, _, plugin := artifactOf(d)
		if got := a.reposFor(d, app, plugin); !slices.Equal(got, tt.want) {
			t.Errorf("%s: repositories %v, want %v", tt.name, got, tt.want)
		}
	}
}

func TestRepositoryForms(t *testing.T) {
	for name, src := range map[string]string{
		"build.gradle": `repositories {
    google()
    mavenCentral { content { excludeGroup 'com.acme' } }
    gradlePluginPortal() {
        content { includeModule 'org.example', 'tool' }
    }
    mavenLocal()
    maven { url 'https://repo.acme.example/m2'; content { includeGroupAndSubgroups 'com.acme' } }
    maven {
        url = uri('https://regex.example/m2')
        mavenContent { includeModuleByRegex 'org\\.re.*', 'lib-.*' ; excludeGroupByRegex '.*\\.internal' }
    }
}`,
		"build.gradle.kts": `repositories {
    google()
    mavenCentral { content { excludeGroup("com.acme") } }
    gradlePluginPortal() {
        content { includeModule("org.example", "tool") }
    }
    mavenLocal()
    maven("https://repo.acme.example/m2") { content { includeGroupAndSubgroups("com.acme") } }
    maven {
        url = uri("https://regex.example/m2")
        mavenContent { includeModuleByRegex("org\\.re.*", "lib-.*"); excludeGroupByRegex(".*\\.internal") }
    }
}`,
	} {
		s := lexScript(name, []byte(src))
		var libs []repoRef
		for _, r := range s.declaredRepos() {
			libs = append(libs, r.ref)
		}
		var ids []string
		for _, r := range libs {
			ids = append(ids, r.id+r.url)
		}
		want := []string{idGoogle, idCentral, idPortal, idMavenLocal, "https://repo.acme.example/m2/", "https://regex.example/m2/"}
		if !slices.Equal(ids, want) {
			t.Fatalf("%s: repositories %q, want %q", name, ids, want)
		}
		for _, tt := range []struct {
			repo            int
			group, artifact string
			want            bool
		}{
			{0, "com.acme", "x", true},
			{1, "com.acme", "x", false},
			{1, "com.acme.sub", "x", true},
			{2, "org.example", "tool", true},
			{2, "org.example", "other", false},
			{4, "com.acme", "x", true},
			{4, "com.acme.billing", "x", true},
			{4, "com.acmecorp", "x", false},
			{5, "org.regex", "lib-core", true},
			{5, "org.regex", "core", false},
			{5, "org.regex.internal", "lib-core", false},
		} {
			if got := libs[tt.repo].accepts(tt.group, tt.artifact); got != tt.want {
				t.Errorf("%s: %s accepts %s:%s = %v, want %v", name, ids[tt.repo], tt.group, tt.artifact, got, tt.want)
			}
		}
	}
}

// A dependency no repository's filter accepts is not looked up anywhere.
func TestAssessFilteredOut(t *testing.T) {
	repos := acmeRepos(t)
	a, _ := newTestAdapter(t, repos)
	projects := loadTree(t, a, writeTree(t, map[string]string{
		"build.gradle": "repositories { google { content { includeGroup 'androidx.core' } } }\ndependencies { implementation 'com.example:shared:1.0' }",
	}))
	r := ecosystem.AssessAll(t.Context(), a, projects)[0][0]
	if r.Err != "" || latestFor(r) != "" || r.AdvisoryErr != ecosystem.NotChecked+"no repository this build declares accepts com.example" {
		t.Errorf("assessment = %+v", r)
	}
	if n := repos.hitCount("google/com/example/shared") + repos.hitCount("central/com/example/shared"); n != 0 {
		t.Errorf("requested %d times", n)
	}
}
