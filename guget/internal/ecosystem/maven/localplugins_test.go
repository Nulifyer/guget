package maven

import (
	"context"
	"github.com/nulifyer/guget/internal/ecosystem"
	"slices"
	"sort"
	"testing"
	"time"
)

// A build laid out like android/nowinandroid: convention plugins come from
// the included build build-logic, registered by catalog accessor or by
// literal id, and are applied through catalog entries without a version.
func TestPluginsBuiltInTheWorkspace(t *testing.T) {
	root := writeTree(t, map[string]string{
		"settings.gradle.kts": `pluginManagement {
    includeBuild("build-logic")
    repositories {
        google()
        gradlePluginPortal()
    }
}
include(":app")
`,
		"gradle/libs.versions.toml": `[versions]
agp = "8.2.2"

[libraries]
compose-ui = { group = "androidx.compose.ui", name = "ui" }
android-gradlePlugin = { group = "com.android.tools.build", name = "gradle", version.ref = "agp" }

[plugins]
android-application = { id = "com.android.application", version.ref = "agp" }
kotlin-serialization = { id = "org.jetbrains.kotlin.plugin.serialization" }
nowinandroid-android-library = { id = "nowinandroid.android.library" }
nowinandroid-jvm-library = { id = "nowinandroid.jvm.library" }
nowinandroid-hilt = { id = "nowinandroid.hilt" }
buildsrc-conventions = { id = "com.example.buildsrc" }
`,
		"build-logic/settings.gradle.kts": `dependencyResolutionManagement {
    repositories {
        google()
        mavenCentral()
    }
    versionCatalogs {
        create("libs") {
            from(files("../gradle/libs.versions.toml"))
        }
    }
}
include(":convention")
`,
		"build-logic/convention/build.gradle.kts": `plugins {
    ` + "`kotlin-dsl`" + `
}
dependencies {
    compileOnly(libs.android.gradlePlugin)
}
gradlePlugin {
    plugins {
        register("androidLibrary") {
            id = libs.plugins.nowinandroid.android.library.get().pluginId
            implementationClass = "AndroidLibraryConventionPlugin"
        }
        register("jvmLibrary") {
            id = "nowinandroid.jvm.library"
            implementationClass = "JvmLibraryConventionPlugin"
        }
    }
}
`,
		// A precompiled script plugin in the included build.
		"build-logic/convention/src/main/kotlin/nowinandroid.hilt.gradle.kts": "plugins { id(\"com.google.dagger.hilt.android\") }\n",
		"buildSrc/build.gradle": `gradlePlugin {
    plugins {
        conventions {
            id = 'com.example.buildsrc'
            implementationClass = 'Conventions'
        }
    }
}
`,
		"app/build.gradle.kts": `plugins {
    alias(libs.plugins.android.application)
    alias(libs.plugins.nowinandroid.android.library)
    alias(libs.plugins.nowinandroid.jvm.library)
    alias(libs.plugins.nowinandroid.hilt)
    alias(libs.plugins.buildsrc.conventions)
    alias(libs.plugins.kotlin.serialization)
}
dependencies {
    implementation(libs.compose.ui)
}
`,
	})
	repos := &fakeRepos{t: t, hits: map[string]int{}, statuses: map[string][]int{}, delay: time.Millisecond, versions: map[string][]string{
		"google/com/android/application/com.android.application.gradle.plugin": {"8.2.2", "8.5.0"},
		"google/com/android/tools/build/gradle":                                {"8.2.2", "8.5.0"},
	}}
	a, _ := newTestAdapter(t, repos)
	projects := loadTree(t, a, root)

	const toml = "gradle/libs.versions.toml"
	checkDeps(t, a, root, projects, []wantDep{
		{"app", "com.android.application", "plugin", "libs.plugins.android.application", "8.2.2", "8.2.2", toml, "google", ""},
		{"app", "nowinandroid.android.library", "plugin", "libs.plugins.nowinandroid.android.library", "", "", toml, "", "plugin built in this workspace (build-logic)"},
		{"app", "nowinandroid.jvm.library", "plugin", "libs.plugins.nowinandroid.jvm.library", "", "", toml, "", "plugin built in this workspace (build-logic)"},
		{"app", "nowinandroid.hilt", "plugin", "libs.plugins.nowinandroid.hilt", "", "", toml, "", "plugin built in this workspace (build-logic)"},
		{"app", "com.example.buildsrc", "plugin", "libs.plugins.buildsrc.conventions", "", "", toml, "", "plugin built in this workspace (buildSrc)"},
		{"app", "org.jetbrains.kotlin.plugin.serialization", "plugin", "libs.plugins.kotlin.serialization", "", "", toml, "portal", "no version; applied from the build classpath"},
		{"app", "androidx.compose.ui:ui", "implementation", "libs.compose.ui", "", "", toml, "google", "version managed by a platform or plugin"},
	})

	// Only the versioned artifacts are looked up: no workspace plugin and
	// nothing without a version reaches a repository. The other public
	// repositories the build declares are asked too.
	out := ecosystem.AssessAll(context.Background(), a, projects)
	for i, p := range projects {
		for j, d := range p.Dependencies {
			if r := out[i][j]; r.Err != "" {
				t.Errorf("%s %s: Err %q", p.Name, d.Name, r.Err)
			}
		}
	}
	var hit []string
	repos.mu.Lock()
	for key := range repos.hits {
		hit = append(hit, key)
	}
	repos.mu.Unlock()
	sort.Strings(hit)
	// The resolved library's POM is read for a relocation.
	want := []string{"central/com/android/tools/build/gradle", "google/com/android/application/com.android.application.gradle.plugin", "google/com/android/tools/build/gradle", "google/com/android/tools/build/gradle/8.2.2/gradle-8.2.2.pom", "portal/com/android/application/com.android.application.gradle.plugin"}
	if !slices.Equal(hit, want) {
		t.Errorf("requested %v, want %v", hit, want)
	}
}
