package maven

import (
	"context"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/edit"
	"github.com/nulifyer/guget/internal/logging"
)

// lockBase is the repository most scenarios start from.
var lockBase = []lockModule{
	mod("com.ex", "beta", "1.0"),
	mod("com.ex", "beta", "1.1"),
	mod("com.ex", "rt", "1.0"),
	mod("com.ex", "rt", "1.5"),
	mod("com.ex", "delta", "1.0"),
	mod("com.ex", "alpha", "1.0", pomDeps(pomDep("com.ex", "beta", "1.0"), pomDep("com.ex", "rt", "1.0", scope("runtime")))),
	mod("com.ex", "alpha", "1.1", pomDeps(pomDep("com.ex", "beta", "1.1"), pomDep("com.ex", "rt", "1.0", scope("runtime")))),
	mod("com.ex", "gamma", "3.0", pomDeps(pomDep("com.ex", "delta", "1.0"))),
}

func with(base []lockModule, more ...lockModule) []lockModule {
	return append(append([]lockModule(nil), base...), more...)
}

func groovyFiles(deps ...string) map[string]string {
	return map[string]string{"settings.gradle": groovySettings, "build.gradle": groovyBuild("java", deps...)}
}

// gmmVariantJSON is one variant of a .module file.
func gmmVariantJSON(name string, attrs map[string]string, deps, constraints []string, extra string) string {
	var a []string
	for _, k := range []string{attrCategory, attrBundling, attrEnvironment, attrJVM, attrElements, attrUsage, "org.gradle.docstype"} {
		if v, ok := attrs[k]; ok {
			if k == attrJVM {
				a = append(a, `"`+k+`": `+v)
			} else {
				a = append(a, `"`+k+`": "`+v+`"`)
			}
		}
	}
	out := `    {
      "name": "` + name + `",
      "attributes": {` + strings.Join(a, ", ") + `}`
	if len(deps) > 0 {
		out += `,
      "dependencies": [` + strings.Join(deps, ", ") + `]`
	}
	if len(constraints) > 0 {
		out += `,
      "dependencyConstraints": [` + strings.Join(constraints, ", ") + `]`
	}
	return out + extra + "\n    }"
}

func gmmReq(g, m, v string) string {
	return `{"group": "` + g + `", "module": "` + m + `", "version": {"requires": "` + v + `"}}`
}

func gmmFileJSON(g, m, v string, variants ...string) string {
	return `{
  "formatVersion": "1.1",
  "component": {"group": "` + g + `", "module": "` + m + `", "version": "` + v + `", "attributes": {"org.gradle.status": "release"}},
  "createdBy": {"gradle": {"version": "8.14.3"}},
  "variants": [
` + strings.Join(variants, ",\n") + `
  ]
}
`
}

func lib(usage, elems, env string, jvm string) map[string]string {
	m := map[string]string{attrCategory: "library", attrBundling: "external", attrElements: elems, attrUsage: usage}
	if env != "" {
		m[attrEnvironment] = env
	}
	if jvm != "" {
		m[attrJVM] = jvm
	}
	return m
}

// guavaLike is a module published the way Guava is: JRE and Android
// variants for the API and the runtime, sources, and a capability.
func guavaLike(v, dep string) lockModule {
	capability := `,
      "capabilities": [{"group": "com.ex", "name": "mm", "version": "` + v + `"}, {"group": "com.ex", "name": "old-mm", "version": "` + v + `"}]`
	return lockModule{group: "com.ex", artifact: "mm", version: v, module: gmmFileJSON("com.ex", "mm", v,
		gmmVariantJSON("jreApiElements", lib("java-api", "jar", "standard-jvm", "8"), []string{gmmReq("com.ex", "api-dep", dep)}, nil, capability),
		gmmVariantJSON("jreRuntimeElements", lib("java-runtime", "jar", "standard-jvm", "8"),
			[]string{gmmReq("com.ex", "api-dep", dep), gmmReq("com.ex", "rt-dep", "1.0")}, []string{gmmReq("com.ex", "beta", "1.1")}, capability),
		gmmVariantJSON("androidApiElements", lib("java-api", "jar", "android", "8"), []string{gmmReq("com.ex", "android-dep", "1.0")}, nil, capability),
		gmmVariantJSON("androidRuntimeElements", lib("java-runtime", "jar", "android", "8"), []string{gmmReq("com.ex", "android-dep", "1.0")}, nil, capability),
		gmmVariantJSON("sourcesElements", map[string]string{attrCategory: "documentation", attrBundling: "external", "org.gradle.docstype": "sources", attrUsage: "java-runtime"}, nil, nil, ""),
	)}
}

// jvmModule publishes API and runtime variants for each Java version in
// jvms, each depending on com.ex:on-<java>:1.0.
func jvmModule(artifact, v string, jvms ...string) lockModule {
	var variants []string
	for _, j := range jvms {
		dep := []string{gmmReq("com.ex", "on-"+j, "1.0")}
		variants = append(variants,
			gmmVariantJSON("java"+j+"ApiElements", lib("java-api", "jar", "standard-jvm", j), dep, nil, ""),
			gmmVariantJSON("java"+j+"RuntimeElements", lib("java-runtime", "jar", "standard-jvm", j), dep, nil, ""))
	}
	return lockModule{group: "com.ex", artifact: artifact, version: v, module: gmmFileJSON("com.ex", artifact, v, variants...)}
}

var onJava = []lockModule{mod("com.ex", "on-8", "1.0"), mod("com.ex", "on-11", "1.0"), mod("com.ex", "on-17", "1.0"), mod("com.ex", "on-21", "1.0"), mod("com.ex", "on-25", "1.0")}

func toolchain(n int) string {
	return fmt.Sprintf("\njava {\n    toolchain {\n        languageVersion = JavaLanguageVersion.of(%d)\n    }\n}\n", n)
}

// ktsJavaToolchain is a Kotlin DSL build with java and a toolchain.
func ktsJavaToolchain(n int, deps ...string) string {
	return "plugins {\n    java\n}\n\nrepositories {\n    maven {\n        url = uri(\"{{repo}}\")\n        isAllowInsecureProtocol = true\n    }\n}\n\n" +
		fmt.Sprintf("java {\n    toolchain {\n        languageVersion = JavaLanguageVersion.of(%d)\n    }\n}\n\n", n) +
		"dependencyLocking {\n    lockAllConfigurations()\n}\n\ndependencies {\n" + indentLines(deps) + "}\n"
}

func groovyJava(java string, deps ...string) map[string]string {
	return map[string]string{"settings.gradle": groovySettings, "build.gradle": groovyBuild("java", deps...) + java}
}

var lockScenarios = []lockScenario{
	{
		name:   "version-edit",
		repo:   lockBase,
		files:  groovyFiles("implementation 'com.ex:alpha:1.0'", "testImplementation 'com.ex:gamma:3.0'"),
		after:  map[string]string{"build.gradle": groovyBuild("java", "implementation 'com.ex:alpha:1.1'", "testImplementation 'com.ex:gamma:3.0'")},
		update: []string{"com.ex:alpha"},
		moves:  []ecosystem.LockMove{{Name: "com.ex:alpha", Version: "1.1"}},
	},
	{
		name: "dynamic-refresh",
		repo: with(lockBase, mod("com.ex", "dyn", "1.0", pomDeps(pomDep("com.ex", "beta", "1.0")))),
		repo1: []lockModule{
			mod("com.ex", "dyn", "1.1", pomDeps(pomDep("com.ex", "beta", "1.1"), pomDep("com.ex", "delta", "1.0"))),
			mod("com.ex", "dyn", "2.0"),
		},
		files:  groovyFiles("implementation 'com.ex:dyn:1.+'", "implementation 'com.ex:alpha:1.0'"),
		update: []string{"com.ex:dyn"},
		moves:  []ecosystem.LockMove{{Name: "com.ex:dyn", Version: "1.1", Refresh: true}},
	},
	{
		name:   "dynamic-kept",
		repo:   with(lockBase, mod("com.ex", "dyn", "1.0")),
		repo1:  []lockModule{mod("com.ex", "dyn", "1.1")},
		files:  groovyFiles("implementation 'com.ex:dyn:1.+'", "implementation 'com.ex:alpha:1.0'"),
		after:  map[string]string{"build.gradle": groovyBuild("java", "implementation 'com.ex:dyn:1.+'", "implementation 'com.ex:alpha:1.1'")},
		update: []string{"com.ex:alpha"},
		moves:  []ecosystem.LockMove{{Name: "com.ex:alpha", Version: "1.1"}},
	},
	{
		name:   "add-dependency",
		repo:   lockBase,
		files:  groovyFiles("implementation 'com.ex:alpha:1.0'"),
		after:  map[string]string{"build.gradle": groovyBuild("java", "implementation 'com.ex:alpha:1.0'", "implementation 'com.ex:gamma:3.0'")},
		update: []string{"com.ex:gamma"},
		moves:  []ecosystem.LockMove{{Name: "com.ex:gamma", Version: "3.0"}},
	},
	{
		name:   "remove-dependency",
		repo:   lockBase,
		files:  groovyFiles("implementation 'com.ex:alpha:1.0'", "implementation 'com.ex:gamma:3.0'"),
		after:  map[string]string{"build.gradle": groovyBuild("java", "implementation 'com.ex:alpha:1.0'")},
		update: []string{"com.ex:gamma"},
	},
	{
		name:   "constraint-fix",
		repo:   lockBase,
		files:  groovyFiles("implementation 'com.ex:alpha:1.0'"),
		after:  map[string]string{"build.gradle": groovyBuild("java", "implementation 'com.ex:alpha:1.0'", "constraints { implementation 'com.ex:beta:1.1' }")},
		update: []string{"com.ex:beta"},
	},
	{
		name:   "downgrade-keeps-locked",
		repo:   lockBase,
		files:  groovyFiles("implementation 'com.ex:alpha:1.1'"),
		after:  map[string]string{"build.gradle": groovyBuild("java", "implementation 'com.ex:alpha:1.0'")},
		update: []string{"com.ex:alpha"},
		moves:  []ecosystem.LockMove{{Name: "com.ex:alpha", Version: "1.0"}},
	},
	{
		// Gradle takes the highest version asked for: alpha 1.1 needs beta 1.1.
		name:   "downgrade-below-another",
		repo:   lockBase,
		files:  groovyFiles("implementation 'com.ex:alpha:1.1'", "implementation 'com.ex:beta:1.1'"),
		after:  map[string]string{"build.gradle": groovyBuild("java", "implementation 'com.ex:alpha:1.1'", "implementation 'com.ex:beta:1.0'")},
		update: []string{"com.ex:beta"},
		moves:  []ecosystem.LockMove{{Name: "com.ex:beta", Version: "1.0"}},
		held:   []string{"com.ex:beta stays at 1.1: another dependency asks for 1.1"},
	},
	{
		name: "downgrade-in-a-subproject",
		path: ":app",
		repo: lockBase,
		files: map[string]string{
			"settings.gradle":  "rootProject.name = 'demo'\ninclude 'app'\n",
			"app/build.gradle": groovyBuild("java", "implementation 'com.ex:alpha:1.1'", "implementation 'com.ex:rt:1.5'"),
		},
		after:  map[string]string{"app/build.gradle": groovyBuild("java", "implementation 'com.ex:alpha:1.1'", "implementation 'com.ex:rt:1.0'")},
		update: []string{"com.ex:rt"},
		moves:  []ecosystem.LockMove{{Name: "com.ex:rt", Version: "1.0"}},
	},
	{
		name: "kotlin-catalog",
		repo: lockBase,
		files: map[string]string{
			"settings.gradle.kts":       "rootProject.name = \"demo\"\n",
			"gradle/libs.versions.toml": "[versions]\nex = \"1.0\"\n\n[libraries]\nalpha = { module = \"com.ex:alpha\", version.ref = \"ex\" }\nbeta = { module = \"com.ex:beta\", version.ref = \"ex\" }\ngamma = \"com.ex:gamma:3.0\"\n",
			"build.gradle.kts":          kotlinBuild("`java-library`", "api(libs.alpha)", "implementation(libs.beta)", "testImplementation(libs.gamma)"),
		},
		after:  map[string]string{"gradle/libs.versions.toml": "[versions]\nex = \"1.1\"\n\n[libraries]\nalpha = { module = \"com.ex:alpha\", version.ref = \"ex\" }\nbeta = { module = \"com.ex:beta\", version.ref = \"ex\" }\ngamma = \"com.ex:gamma:3.0\"\n"},
		update: []string{"com.ex:alpha", "com.ex:beta"},
		moves:  []ecosystem.LockMove{{Name: "com.ex:alpha", Version: "1.1"}, {Name: "com.ex:beta", Version: "1.1"}},
	},
	{
		name: "platform-bom",
		repo: with(lockBase,
			mod("com.ex", "bom", "1.0", "<packaging>pom</packaging>", pomManaged(pomDep("com.ex", "beta", "1.0"), pomDep("com.ex", "rt", "1.0"))),
			mod("com.ex", "bom", "2.0", "<packaging>pom</packaging>", pomManaged(pomDep("com.ex", "beta", "1.1"), pomDep("com.ex", "rt", "1.5")))),
		files:  groovyFiles("implementation platform('com.ex:bom:1.0')", "implementation 'com.ex:beta'", "implementation 'com.ex:alpha:1.0'"),
		after:  map[string]string{"build.gradle": groovyBuild("java", "implementation platform('com.ex:bom:2.0')", "implementation 'com.ex:beta'", "implementation 'com.ex:alpha:1.0'")},
		update: []string{"com.ex:bom"},
		moves:  []ecosystem.LockMove{{Name: "com.ex:bom", Version: "2.0"}},
	},
	{
		name: "module-metadata",
		repo: with(lockBase,
			mod("com.ex", "api-dep", "1.0"), mod("com.ex", "api-dep", "1.1"), mod("com.ex", "rt-dep", "1.0"), mod("com.ex", "android-dep", "1.0"),
			guavaLike("1.0", "1.0"), guavaLike("1.1", "1.1")),
		files:  groovyFiles("implementation 'com.ex:mm:1.0'", "implementation 'com.ex:alpha:1.0'"),
		after:  map[string]string{"build.gradle": groovyBuild("java", "implementation 'com.ex:mm:1.1'", "implementation 'com.ex:alpha:1.0'")},
		update: []string{"com.ex:mm"},
		moves:  []ecosystem.LockMove{{Name: "com.ex:mm", Version: "1.1"}},
	},
	{
		name: "module-platform",
		repo: with(lockBase,
			lockModule{group: "com.ex", artifact: "jbom", version: "1.0", pom: "<packaging>pom</packaging>", module: gmmFileJSON("com.ex", "jbom", "1.0",
				gmmVariantJSON("apiElements", map[string]string{attrCategory: "platform", attrUsage: "java-api"}, nil, []string{gmmReq("com.ex", "beta", "1.0")}, ""),
				gmmVariantJSON("runtimeElements", map[string]string{attrCategory: "platform", attrUsage: "java-runtime"}, nil, []string{gmmReq("com.ex", "beta", "1.0"), gmmReq("com.ex", "rt", "1.0")}, ""))},
			lockModule{group: "com.ex", artifact: "jbom", version: "2.0", pom: "<packaging>pom</packaging>", module: gmmFileJSON("com.ex", "jbom", "2.0",
				gmmVariantJSON("apiElements", map[string]string{attrCategory: "platform", attrUsage: "java-api"}, nil, []string{gmmReq("com.ex", "beta", "1.1")}, ""),
				gmmVariantJSON("runtimeElements", map[string]string{attrCategory: "platform", attrUsage: "java-runtime"}, nil, []string{gmmReq("com.ex", "beta", "1.1"), gmmReq("com.ex", "rt", "1.5")}, ""))}),
		files:  groovyFiles("implementation platform('com.ex:jbom:1.0')", "implementation 'com.ex:alpha:1.0'"),
		after:  map[string]string{"build.gradle": groovyBuild("java", "implementation platform('com.ex:jbom:2.0')", "implementation 'com.ex:alpha:1.0'")},
		update: []string{"com.ex:jbom"},
		moves:  []ecosystem.LockMove{{Name: "com.ex:jbom", Version: "2.0"}},
	},
	{
		name: "scopes-and-configurations",
		repo: with(lockBase,
			mod("com.ex", "c1", "1.0"), mod("com.ex", "c1", "1.1"), mod("com.ex", "r1", "1.0"), mod("com.ex", "p1", "1.0"), mod("com.ex", "t1", "1.0"), mod("com.ex", "o1", "1.0"),
			mod("com.ex", "scoped", "1.0", pomDeps(pomDep("com.ex", "c1", "1.0"), pomDep("com.ex", "r1", "1.0", scope("runtime")), pomDep("com.ex", "p1", "1.0", scope("provided")),
				pomDep("com.ex", "t1", "1.0", scope("test")), pomDep("com.ex", "o1", "1.0", optional))),
			mod("com.ex", "scoped", "1.1", pomDeps(pomDep("com.ex", "c1", "1.1"), pomDep("com.ex", "r1", "1.0", scope("runtime")), pomDep("com.ex", "p1", "1.0", scope("provided")),
				pomDep("com.ex", "t1", "1.0", scope("test")), pomDep("com.ex", "o1", "1.0", optional))),
			mod("com.ex", "cap", "1.0"), mod("com.ex", "proc", "1.0", pomDeps(pomDep("com.ex", "delta", "1.0"))), mod("com.ex", "tco", "1.0"), mod("com.ex", "tro", "1.0")),
		files: map[string]string{"settings.gradle": groovySettings, "build.gradle": groovyBuild("java-library",
			"api 'com.ex:scoped:1.0'", "compileOnly 'com.ex:gamma:3.0'", "compileOnlyApi 'com.ex:cap:1.0'", "runtimeOnly 'com.ex:rt:1.0'",
			"testRuntimeOnly 'com.ex:tro:1.0'", "annotationProcessor 'com.ex:proc:1.0'", "testCompileOnly 'com.ex:tco:1.0'", "testImplementation 'com.ex:alpha:1.0'")},
		after: map[string]string{"build.gradle": groovyBuild("java-library",
			"api 'com.ex:scoped:1.1'", "compileOnly 'com.ex:gamma:3.0'", "compileOnlyApi 'com.ex:cap:1.0'", "runtimeOnly 'com.ex:rt:1.0'",
			"testRuntimeOnly 'com.ex:tro:1.0'", "annotationProcessor 'com.ex:proc:1.0'", "testCompileOnly 'com.ex:tco:1.0'", "testImplementation 'com.ex:alpha:1.0'")},
		update: []string{"com.ex:scoped"},
		moves:  []ecosystem.LockMove{{Name: "com.ex:scoped", Version: "1.1"}},
	},
	{
		name: "pom-inheritance",
		repo: with(lockBase,
			mod("com.ex", "parent", "1", "<packaging>pom</packaging>", "  <properties><ver.beta>1.1</ver.beta></properties>",
				pomManaged(pomDep("com.ex", "beta", "${ver.beta}"), pomDep("com.ex", "rt", "1.5"))),
			mod("com.ex", "bom2", "1", "<packaging>pom</packaging>", pomManaged(pomDep("com.ex", "delta", "1.0"))),
			mod("com.ex", "child", "1.0", "  <parent><groupId>com.ex</groupId><artifactId>parent</artifactId><version>1</version></parent>",
				pomManaged(pomDep("com.ex", "bom2", "1", "<type>pom</type>", scope("import"))),
				pomDeps(pomDep("com.ex", "beta", ""), pomDep("com.ex", "delta", ""), pomDep("com.ex", "rt", "", scope("runtime"))))),
		files:  groovyFiles("implementation 'com.ex:alpha:1.0'"),
		after:  map[string]string{"build.gradle": groovyBuild("java", "implementation 'com.ex:alpha:1.0'", "implementation 'com.ex:child:1.0'")},
		update: []string{"com.ex:child"},
		moves:  []ecosystem.LockMove{{Name: "com.ex:child", Version: "1.0"}},
	},
	{
		name: "exclusions",
		repo: with(lockBase,
			mod("com.ex", "ex1", "1.0", pomDeps(pomDep("com.ex", "gamma", "3.0", exclude("com.ex", "delta")))),
			mod("com.ex", "ex2", "1.0", pomDeps(pomDep("com.ex", "gamma", "3.0")))),
		files:  groovyFiles("implementation 'com.ex:alpha:1.0'"),
		after:  map[string]string{"build.gradle": groovyBuild("java", "implementation 'com.ex:alpha:1.0'", "implementation 'com.ex:ex1:1.0'", "testImplementation 'com.ex:ex2:1.0'")},
		update: []string{"com.ex:ex1", "com.ex:ex2"},
		moves:  []ecosystem.LockMove{{Name: "com.ex:ex1", Version: "1.0"}, {Name: "com.ex:ex2", Version: "1.0"}},
	},
	{
		name:   "range-kept",
		repo:   with(lockBase, mod("com.ex", "rng", "1.0"), mod("com.ex", "rng", "1.5"), mod("com.ex", "rng", "2.0-beta"), mod("com.ex", "rng", "2.0")),
		repo1:  []lockModule{mod("com.ex", "rng", "1.9")},
		files:  groovyFiles("implementation 'com.ex:rng:[1.0,2.0)'", "implementation 'com.ex:alpha:1.0'"),
		after:  map[string]string{"build.gradle": groovyBuild("java", "implementation 'com.ex:rng:[1.0,2.0)'", "implementation 'com.ex:alpha:1.1'")},
		update: []string{"com.ex:alpha"},
		moves:  []ecosystem.LockMove{{Name: "com.ex:alpha", Version: "1.1"}},
	},
	{
		name:   "latest-kept",
		repo:   with(lockBase, mod("com.ex", "lat", "1.0")),
		repo1:  []lockModule{mod("com.ex", "lat", "1.1")},
		files:  groovyFiles("implementation 'com.ex:lat:latest.release'", "implementation 'com.ex:alpha:1.0'"),
		after:  map[string]string{"build.gradle": groovyBuild("java", "implementation 'com.ex:lat:latest.release'", "implementation 'com.ex:alpha:1.1'")},
		update: []string{"com.ex:alpha"},
		moves:  []ecosystem.LockMove{{Name: "com.ex:alpha", Version: "1.1"}},
	},
	{
		name: "subproject",
		path: ":app",
		repo: lockBase,
		files: map[string]string{
			"settings.gradle":  "rootProject.name = 'demo'\ninclude 'app'\n",
			"app/build.gradle": groovyBuild("java", "implementation 'com.ex:alpha:1.0'"),
		},
		after:  map[string]string{"app/build.gradle": groovyBuild("java", "implementation 'com.ex:alpha:1.1'")},
		update: []string{"com.ex:alpha"},
		moves:  []ecosystem.LockMove{{Name: "com.ex:alpha", Version: "1.1"}},
	},
	{
		name:   "unrelated-edit",
		repo:   lockBase,
		files:  groovyFiles("implementation 'com.ex:alpha:1.0'", "testImplementation 'com.ex:gamma:3.0'"),
		after:  map[string]string{"build.gradle": groovyBuild("java", "implementation 'com.ex:alpha:1.0'", "testImplementation 'com.ex:gamma:3.0'") + "\n// a comment\n"},
		update: []string{"com.ex:gamma"},
	},
	{
		name:   "jvm-toolchain",
		repo:   with(lockBase, append(onJava, jvmModule("jv", "1.0", "8", "11", "17", "21", "25"))...),
		files:  groovyJava("\njava {\n    toolchain {\n        languageVersion = JavaLanguageVersion.of(21)\n    }\n}\n", "implementation 'com.ex:alpha:1.0'"),
		after:  map[string]string{"build.gradle": groovyBuild("java", "implementation 'com.ex:alpha:1.0'", "implementation 'com.ex:jv:1.0'") + "\njava {\n    toolchain {\n        languageVersion = JavaLanguageVersion.of(21)\n    }\n}\n"},
		update: []string{"com.ex:jv"},
		moves:  []ecosystem.LockMove{{Name: "com.ex:jv", Version: "1.0"}},
	},
	{
		// The toolchain picks the variant for its Java.
		name:   "jvm-toolchain-8",
		repo:   with(lockBase, append(onJava, jvmModule("jv", "1.0", "8", "11", "17", "21", "25"))...),
		files:  groovyJava(toolchain(8), "implementation 'com.ex:alpha:1.0'"),
		after:  map[string]string{"build.gradle": groovyBuild("java", "implementation 'com.ex:alpha:1.0'", "implementation 'com.ex:jv:1.0'") + toolchain(8)},
		update: []string{"com.ex:jv"},
		moves:  []ecosystem.LockMove{{Name: "com.ex:jv", Version: "1.0"}},
	},
	{
		// The toolchain picks the variant for its Java.
		name:   "jvm-toolchain-11",
		repo:   with(lockBase, append(onJava, jvmModule("jv", "1.0", "8", "11", "17", "21", "25"))...),
		files:  groovyJava(toolchain(11), "implementation 'com.ex:alpha:1.0'"),
		after:  map[string]string{"build.gradle": groovyBuild("java", "implementation 'com.ex:alpha:1.0'", "implementation 'com.ex:jv:1.0'") + toolchain(11)},
		update: []string{"com.ex:jv"},
		moves:  []ecosystem.LockMove{{Name: "com.ex:jv", Version: "1.0"}},
	},
	{
		// The toolchain picks the variant for its Java.
		name:   "jvm-toolchain-17",
		repo:   with(lockBase, append(onJava, jvmModule("jv", "1.0", "8", "11", "17", "21", "25"))...),
		files:  groovyJava(toolchain(17), "implementation 'com.ex:alpha:1.0'"),
		after:  map[string]string{"build.gradle": groovyBuild("java", "implementation 'com.ex:alpha:1.0'", "implementation 'com.ex:jv:1.0'") + toolchain(17)},
		update: []string{"com.ex:jv"},
		moves:  []ecosystem.LockMove{{Name: "com.ex:jv", Version: "1.0"}},
	},
	{
		// The toolchain picks the variant for its Java.
		name:   "jvm-toolchain-25",
		repo:   with(lockBase, append(onJava, jvmModule("jv", "1.0", "8", "11", "17", "21", "25"))...),
		files:  groovyJava(toolchain(25), "implementation 'com.ex:alpha:1.0'"),
		after:  map[string]string{"build.gradle": groovyBuild("java", "implementation 'com.ex:alpha:1.0'", "implementation 'com.ex:jv:1.0'") + toolchain(25)},
		update: []string{"com.ex:jv"},
		moves:  []ecosystem.LockMove{{Name: "com.ex:jv", Version: "1.0"}},
	},
	{
		// Java 11 takes the newest variant it runs: Java 8's.
		name:   "jvm-toolchain-between",
		repo:   with(lockBase, append(onJava, jvmModule("jv", "1.0", "8", "17", "21"))...),
		files:  groovyJava(toolchain(11), "implementation 'com.ex:alpha:1.0'"),
		after:  map[string]string{"build.gradle": groovyBuild("java", "implementation 'com.ex:alpha:1.0'", "implementation 'com.ex:jv:1.0'") + toolchain(11)},
		update: []string{"com.ex:jv"},
		moves:  []ecosystem.LockMove{{Name: "com.ex:jv", Version: "1.0"}},
	},
	{
		// The Kotlin DSL's toolchain.
		name: "jvm-toolchain-kts",
		repo: with(lockBase, append(onJava, jvmModule("jv", "1.0", "8", "11", "17", "21", "25"))...),
		files: map[string]string{"settings.gradle.kts": "rootProject.name = \"app\"\n",
			"build.gradle.kts": ktsJavaToolchain(17, "implementation(\"com.ex:alpha:1.0\")")},
		after:  map[string]string{"build.gradle.kts": ktsJavaToolchain(17, "implementation(\"com.ex:alpha:1.0\")", "implementation(\"com.ex:jv:1.0\")")},
		update: []string{"com.ex:jv"},
		moves:  []ecosystem.LockMove{{Name: "com.ex:jv", Version: "1.0"}},
	},
	{
		// signing, maven-publish and application add no configurations
		// Gradle locks.
		name: "publishing-plugins",
		repo: lockBase,
		files: map[string]string{"settings.gradle": groovySettings,
			"build.gradle": strings.Replace(groovyBuild("java", "implementation 'com.ex:alpha:1.0'"), "    id 'java'\n", "    id 'java'\n    id 'maven-publish'\n    id 'signing'\n    id 'application'\n", 1)},
		after:  map[string]string{"build.gradle": strings.Replace(groovyBuild("java", "implementation 'com.ex:alpha:1.1'"), "    id 'java'\n", "    id 'java'\n    id 'maven-publish'\n    id 'signing'\n    id 'application'\n", 1)},
		update: []string{"com.ex:alpha"},
		moves:  []ecosystem.LockMove{{Name: "com.ex:alpha", Version: "1.1"}},
	},
	{
		name:   "jvm-target",
		repo:   with(lockBase, append(onJava, jvmModule("jv", "1.0", "8", "11", "17", "21"))...),
		files:  groovyJava("\njava {\n    sourceCompatibility = JavaVersion.VERSION_11\n    targetCompatibility = JavaVersion.VERSION_11\n}\n", "implementation 'com.ex:alpha:1.0'"),
		after:  map[string]string{"build.gradle": groovyBuild("java", "implementation 'com.ex:alpha:1.0'", "implementation 'com.ex:jv:1.0'") + "\njava {\n    sourceCompatibility = JavaVersion.VERSION_11\n    targetCompatibility = JavaVersion.VERSION_11\n}\n"},
		update: []string{"com.ex:jv"},
		moves:  []ecosystem.LockMove{{Name: "com.ex:jv", Version: "1.0"}},
	},
	{
		name:   "jvm-release-main-only",
		repo:   with(lockBase, append(onJava, jvmModule("jv", "1.0", "8", "11", "17", "21"))...),
		files:  groovyJava("\ncompileJava {\n    options.release = 11\n}\n", "implementation 'com.ex:alpha:1.0'"),
		after:  map[string]string{"build.gradle": groovyBuild("java", "implementation 'com.ex:alpha:1.0'", "implementation 'com.ex:jv:1.0'") + "\ncompileJava {\n    options.release = 11\n}\n"},
		update: []string{"com.ex:jv"},
		moves:  []ecosystem.LockMove{{Name: "com.ex:jv", Version: "1.0"}},
		refuse: "build.gradle sets the Java version of single tasks",
	},
	{
		name:   "jvm-unknown",
		repo:   with(lockBase, append(onJava, jvmModule("jv", "1.0", "8", "11"))...),
		files:  groovyFiles("implementation 'com.ex:alpha:1.0'"),
		after:  map[string]string{"build.gradle": groovyBuild("java", "implementation 'com.ex:alpha:1.0'", "implementation 'com.ex:jv:1.0'")},
		update: []string{"com.ex:jv"},
		moves:  []ecosystem.LockMove{{Name: "com.ex:jv", Version: "1.0"}},
		// Gradle 7 and 8 run on Java 8 and later.
		refuse:   "com.ex:jv:1.0 has variants for Java 11",
		refuseIn: []string{"8.14.3", "7.6.4"},
	},
	{
		name:   "jvm-too-new",
		repo:   with(lockBase, append(onJava, jvmModule("jv", "1.0", "25"))...),
		files:  groovyJava("\njava {\n    toolchain {\n        languageVersion = JavaLanguageVersion.of(21)\n    }\n}\n", "implementation 'com.ex:alpha:1.0'"),
		after:  map[string]string{"build.gradle": groovyBuild("java", "implementation 'com.ex:alpha:1.0'", "implementation 'com.ex:jv:1.0'") + "\njava {\n    toolchain {\n        languageVersion = JavaLanguageVersion.of(21)\n    }\n}\n"},
		update: []string{"com.ex:jv"},
		moves:  []ecosystem.LockMove{{Name: "com.ex:jv", Version: "1.0"}},
	},
	{
		name: "range-meets-exact",
		repo: with(lockBase, mod("com.ex", "rng", "1.0"), mod("com.ex", "rng", "1.5"), mod("com.ex", "rng", "1.9"),
			mod("com.ex", "ra", "1.0", pomDeps(pomDep("com.ex", "rng", "[1.0,2.0)"))),
			mod("com.ex", "rb", "1.0", pomDeps(pomDep("com.ex", "rng", "1.5")))),
		files:  groovyFiles("implementation 'com.ex:alpha:1.0'"),
		after:  map[string]string{"build.gradle": groovyBuild("java", "implementation 'com.ex:alpha:1.0'", "implementation 'com.ex:ra:1.0'", "implementation 'com.ex:rb:1.0'")},
		update: []string{"com.ex:ra", "com.ex:rb"},
		moves:  []ecosystem.LockMove{{Name: "com.ex:ra", Version: "1.0"}, {Name: "com.ex:rb", Version: "1.0"}},
	},
	{
		name: "prefix-meets-exact",
		repo: with(lockBase, mod("com.ex", "px", "1.0"), mod("com.ex", "px", "1.2"),
			mod("com.ex", "pa", "1.0", pomDeps(pomDep("com.ex", "px", "1.0"))), mod("com.ex", "pa", "1.1", pomDeps(pomDep("com.ex", "px", "1.0")))),
		repo1:  []lockModule{mod("com.ex", "px", "1.3")},
		files:  groovyFiles("implementation 'com.ex:px:1.+'", "implementation 'com.ex:pa:1.0'"),
		after:  map[string]string{"build.gradle": groovyBuild("java", "implementation 'com.ex:px:1.+'", "implementation 'com.ex:pa:1.1'")},
		update: []string{"com.ex:pa"},
		moves:  []ecosystem.LockMove{{Name: "com.ex:pa", Version: "1.1"}},
	},
	{
		name: "version-order",
		repo: with(lockBase, mod("com.ex", "ord", "1.0"), mod("com.ex", "ord", "1.0.0"), mod("com.ex", "ord", "2.0-dev"), mod("com.ex", "ord", "2.0-a"),
			mod("com.ex", "o1", "1.0", pomDeps(pomDep("com.ex", "ord", "1.0.0"))), mod("com.ex", "o2", "1.0", pomDeps(pomDep("com.ex", "ord", "1.0"))),
			mod("com.ex", "o3", "1.0", pomDeps(pomDep("com.ex", "beta", "2.0-dev"))), mod("com.ex", "o4", "1.0", pomDeps(pomDep("com.ex", "beta", "2.0-a"))),
			mod("com.ex", "beta", "2.0-dev"), mod("com.ex", "beta", "2.0-a")),
		files:  groovyFiles("implementation 'com.ex:alpha:1.0'"),
		after:  map[string]string{"build.gradle": groovyBuild("java", "implementation 'com.ex:alpha:1.0'", "implementation 'com.ex:o2:1.0'", "implementation 'com.ex:o1:1.0'", "implementation 'com.ex:o3:1.0'", "implementation 'com.ex:o4:1.0'")},
		update: []string{"com.ex:o1", "com.ex:o2", "com.ex:o3", "com.ex:o4"},
	},
	{
		name:   "missing-version",
		repo:   lockBase,
		files:  groovyFiles("implementation 'com.ex:alpha:1.0'"),
		after:  map[string]string{"build.gradle": groovyBuild("java", "implementation 'com.ex:alpha:9.9'")},
		update: []string{"com.ex:alpha"},
		moves:  []ecosystem.LockMove{{Name: "com.ex:alpha", Version: "9.9"}},
	},
	{
		name:   "classifier-and-map",
		repo:   lockBase,
		files:  groovyFiles("implementation group: 'com.ex', name: 'alpha', version: '1.0'", "testImplementation \"com.ex:beta:1.0:tests\""),
		after:  map[string]string{"build.gradle": groovyBuild("java", "implementation group: 'com.ex', name: 'alpha', version: '1.1'", "testImplementation \"com.ex:beta:1.0:tests\"")},
		update: []string{"com.ex:alpha"},
		moves:  []ecosystem.LockMove{{Name: "com.ex:alpha", Version: "1.1"}},
	},
	{
		name: "pom-management-is-local",
		repo: with(lockBase,
			mod("com.ex", "ml", "1.0", pomManaged(pomDep("com.ex", "beta", "1.0")), pomDeps(pomDep("com.ex", "alpha", "1.1")))),
		files:  groovyFiles("implementation 'com.ex:gamma:3.0'"),
		after:  map[string]string{"build.gradle": groovyBuild("java", "implementation 'com.ex:gamma:3.0'", "implementation 'com.ex:ml:1.0'")},
		update: []string{"com.ex:ml"},
		moves:  []ecosystem.LockMove{{Name: "com.ex:ml", Version: "1.0"}},
	},
	{
		name: "pom-parent-dependencies",
		repo: with(lockBase,
			mod("com.ex", "pp", "2", "<packaging>pom</packaging>", "  <properties><gv>3.0</gv></properties>", pomDeps(pomDep("com.ex", "gamma", "${gv}"), pomDep("com.ex", "rt", "1.5", scope("test")))),
			mod("com.ex", "pc", "1.0", "  <parent><groupId>com.ex</groupId><artifactId>pp</artifactId><version>2</version></parent>",
				pomDeps(pomDep("com.ex", "beta", "${project.version}"), pomDep("com.ex", "delta", "${project.parent.version}.0")))),
		repo1:  []lockModule{mod("com.ex", "delta", "2.0")},
		files:  groovyFiles("implementation 'com.ex:alpha:1.0'"),
		after:  map[string]string{"build.gradle": groovyBuild("java", "implementation 'com.ex:alpha:1.0'", "implementation 'com.ex:pc:1.0'")},
		update: []string{"com.ex:pc"},
		moves:  []ecosystem.LockMove{{Name: "com.ex:pc", Version: "1.0"}},
	},
	{
		name: "exclusion-on-one-path",
		repo: with(lockBase,
			mod("com.ex", "ex1", "1.0", pomDeps(pomDep("com.ex", "gamma", "3.0", exclude("com.ex", "delta")))),
			mod("com.ex", "ex2", "1.0", pomDeps(pomDep("com.ex", "gamma", "3.0"))),
			mod("com.ex", "ex3", "1.0", pomDeps(pomDep("com.ex", "alpha", "1.1", exclude("*", "*"))))),
		files:  groovyFiles("implementation 'com.ex:ex1:1.0'"),
		after:  map[string]string{"build.gradle": groovyBuild("java", "implementation 'com.ex:ex1:1.0'", "implementation 'com.ex:ex2:1.0'", "testImplementation 'com.ex:ex3:1.0'")},
		update: []string{"com.ex:ex2", "com.ex:ex3"},
		moves:  []ecosystem.LockMove{{Name: "com.ex:ex2", Version: "1.0"}, {Name: "com.ex:ex3", Version: "1.0"}},
	},
	{
		name: "kotlin-platform",
		repo: with(lockBase,
			mod("com.ex", "bom", "1.0", "<packaging>pom</packaging>", pomManaged(pomDep("com.ex", "beta", "1.0"), pomDep("com.ex", "gamma", "3.0"))),
			mod("com.ex", "bom", "2.0", "<packaging>pom</packaging>", pomManaged(pomDep("com.ex", "beta", "1.1"), pomDep("com.ex", "gamma", "3.0")))),
		files: map[string]string{"settings.gradle.kts": "rootProject.name = \"demo\"\n",
			"build.gradle.kts": kotlinBuild("java", "implementation(platform(\"com.ex:bom:1.0\"))", "implementation(\"com.ex:gamma\")", "testImplementation(\"com.ex:beta\")")},
		after:  map[string]string{"build.gradle.kts": kotlinBuild("java", "implementation(platform(\"com.ex:bom:2.0\"))", "implementation(\"com.ex:gamma\")", "testImplementation(\"com.ex:beta\")")},
		update: []string{"com.ex:bom"},
		moves:  []ecosystem.LockMove{{Name: "com.ex:bom", Version: "2.0"}},
	},
	{
		name: "catalog-bundle",
		repo: lockBase,
		files: map[string]string{
			"settings.gradle":           groovySettings,
			"gradle/libs.versions.toml": "[versions]\nalpha = \"1.0\"\n\n[libraries]\nalpha = { group = \"com.ex\", name = \"alpha\", version.ref = \"alpha\" }\ngamma = { module = \"com.ex:gamma\", version = \"3.0\" }\n\n[bundles]\nall = [\"alpha\", \"gamma\"]\n",
			"build.gradle":              groovyBuild("java", "implementation libs.bundles.all"),
		},
		after:  map[string]string{"gradle/libs.versions.toml": "[versions]\nalpha = \"1.1\"\n\n[libraries]\nalpha = { group = \"com.ex\", name = \"alpha\", version.ref = \"alpha\" }\ngamma = { module = \"com.ex:gamma\", version = \"3.0\" }\n\n[bundles]\nall = [\"alpha\", \"gamma\"]\n"},
		update: []string{"com.ex:alpha"},
		moves:  []ecosystem.LockMove{{Name: "com.ex:alpha", Version: "1.1"}},
	},
	{
		name:   "refuse-force",
		repo:   lockBase,
		files:  groovyJava("\nconfigurations.all {\n    resolutionStrategy.force 'com.ex:beta:1.0'\n}\n", "implementation 'com.ex:alpha:1.0'"),
		after:  map[string]string{"build.gradle": groovyBuild("java", "implementation 'com.ex:alpha:1.1'") + "\nconfigurations.all {\n    resolutionStrategy.force 'com.ex:beta:1.0'\n}\n"},
		update: []string{"com.ex:alpha"},
		moves:  []ecosystem.LockMove{{Name: "com.ex:alpha", Version: "1.1"}},
		refuse: "build.gradle uses",
	},
	{
		name:   "refuse-strictly",
		repo:   lockBase,
		files:  groovyFiles("implementation 'com.ex:alpha:1.0'", "implementation('com.ex:beta') { version { strictly '1.0' } }"),
		after:  map[string]string{"build.gradle": groovyBuild("java", "implementation 'com.ex:alpha:1.1'", "implementation('com.ex:beta') { version { strictly '1.0' } }")},
		update: []string{"com.ex:alpha"},
		moves:  []ecosystem.LockMove{{Name: "com.ex:alpha", Version: "1.1"}},
		refuse: "a dependency in implementation has a configuration block",
	},
	{
		name: "refuse-test-fixtures",
		repo: lockBase,
		files: map[string]string{"settings.gradle": groovySettings,
			"build.gradle": strings.Replace(groovyBuild("java", "implementation 'com.ex:alpha:1.0'"), "    id 'java'\n", "    id 'java'\n    id 'java-test-fixtures'\n", 1)},
		after:  map[string]string{"build.gradle": strings.Replace(groovyBuild("java", "implementation 'com.ex:alpha:1.1'"), "    id 'java'\n", "    id 'java'\n    id 'java-test-fixtures'\n", 1)},
		update: []string{"com.ex:alpha"},
		moves:  []ecosystem.LockMove{{Name: "com.ex:alpha", Version: "1.1"}},
		refuse: "plugin java-test-fixtures",
	},
	{
		name: "refuse-buildsrc",
		repo: lockBase,
		files: map[string]string{"settings.gradle": groovySettings, "buildSrc/build.gradle": "",
			"build.gradle": groovyBuild("java", "implementation 'com.ex:alpha:1.0'")},
		after:  map[string]string{"build.gradle": groovyBuild("java", "implementation 'com.ex:alpha:1.1'")},
		update: []string{"com.ex:alpha"},
		moves:  []ecosystem.LockMove{{Name: "com.ex:alpha", Version: "1.1"}},
		refuse: "buildSrc adds build logic",
	},
	{
		// The code quality plugins resolve only configurations of their
		// own, which this build does not lock.
		name: "quality-plugins",
		repo: with(lockBase, mod("com.puppycrawl.tools", "checkstyle", "1.0"), mod("net.sourceforge.pmd", "pmd-java", "6.55.0"),
			mod("org.jacoco", "org.jacoco.agent", "1.0"), mod("org.jacoco", "org.jacoco.ant", "1.0")),
		files:  map[string]string{"settings.gradle": groovySettings, "build.gradle": qualityBuild("implementation 'com.ex:alpha:1.0'", "testImplementation 'com.ex:gamma:3.0'")},
		after:  map[string]string{"build.gradle": qualityBuild("implementation 'com.ex:alpha:1.1'", "testImplementation 'com.ex:gamma:3.0'")},
		update: []string{"com.ex:alpha"},
		moves:  []ecosystem.LockMove{{Name: "com.ex:alpha", Version: "1.1"}},
	},
	{
		// The script was edited by hand and the lockfile was not.
		name:   "behind-bumped-by-hand",
		log:    "com.ex:alpha, com.ex:beta",
		repo:   behindRepo,
		files:  groovyFiles("implementation 'com.ex:alpha:1.0'", "implementation 'com.ex:gamma:1.0'"),
		edited: groovyFiles("implementation 'com.ex:alpha:1.1'", "implementation 'com.ex:gamma:1.0'"),
		after:  map[string]string{"build.gradle": groovyBuild("java", "implementation 'com.ex:alpha:1.1'", "implementation 'com.ex:gamma:1.1'")},
		update: []string{"com.ex:gamma"},
		moves:  []ecosystem.LockMove{{Name: "com.ex:gamma", Version: "1.1"}},
	},
	{
		name:   "behind-added-by-hand",
		repo:   behindRepo,
		files:  groovyFiles("implementation 'com.ex:gamma:1.0'"),
		edited: groovyFiles("testImplementation 'com.ex:alpha:1.1'", "implementation 'com.ex:gamma:1.0'"),
		after:  map[string]string{"build.gradle": groovyBuild("java", "testImplementation 'com.ex:alpha:1.1'", "implementation 'com.ex:gamma:1.1'")},
		update: []string{"com.ex:gamma"},
		moves:  []ecosystem.LockMove{{Name: "com.ex:gamma", Version: "1.1"}},
	},
	{
		// A removed declaration looks like one build logic adds.
		name:   "behind-removed-by-hand",
		repo:   behindRepo,
		files:  groovyFiles("implementation 'com.ex:alpha:1.0'", "implementation 'com.ex:gamma:1.0'"),
		edited: groovyFiles("implementation 'com.ex:gamma:1.0'"),
		after:  map[string]string{"build.gradle": groovyBuild("java", "implementation 'com.ex:gamma:1.1'")},
		update: []string{"com.ex:gamma"},
		moves:  []ecosystem.LockMove{{Name: "com.ex:gamma", Version: "1.1"}},
		refuse: "guget's resolution of compileClasspath differs from it (com.ex:alpha is not in the graph)",
	},
}

var behindRepo = []lockModule{
	mod("com.ex", "alpha", "1.0", pomDeps(pomDep("com.ex", "beta", "1.0"))),
	mod("com.ex", "alpha", "1.1", pomDeps(pomDep("com.ex", "beta", "1.1"))),
	mod("com.ex", "beta", "1.0"), mod("com.ex", "beta", "1.1"),
	mod("com.ex", "gamma", "1.0"), mod("com.ex", "gamma", "1.1"),
}

// qualityBuild applies java with checkstyle, pmd, and jacoco, and locks
// the Java classpaths alone.
func qualityBuild(deps ...string) string {
	return "plugins {\n    id 'java'\n    id 'checkstyle'\n    id 'pmd'\n    id 'jacoco'\n}\n\nrepositories {\n    maven {\n        url '{{repo}}'\n        allowInsecureProtocol = true\n    }\n}\n\n" +
		"configurations {\n    compileClasspath.resolutionStrategy.activateDependencyLocking()\n    runtimeClasspath.resolutionStrategy.activateDependencyLocking()\n" +
		"    testCompileClasspath.resolutionStrategy.activateDependencyLocking()\n    testRuntimeClasspath.resolutionStrategy.activateDependencyLocking()\n}\n\n" +
		"checkstyle {\n    toolVersion = '1.0'\n}\n\npmd {\n    toolVersion = '6.55.0'\n}\n\njacoco {\n    toolVersion = '1.0'\n}\n\n" +
		"dependencies {\n" + indentLines(deps) + "}\n"
}

// TestGradleLockScenarios replays each recorded scenario through the
// writer: what it writes must be what Gradle wrote, byte for byte.
func TestGradleLockScenarios(t *testing.T) {
	ran := 0
	for _, sc := range lockScenarios {
		for _, version := range oracleGradleVersions {
			golden := filepath.Join("testdata", "gradlelock", sc.name, version)
			lock0, err := os.ReadFile(filepath.Join(golden, "lock0"))
			if err != nil {
				continue // not recorded
			}
			ran++
			t.Run(sc.name+"/"+version, func(t *testing.T) {
				replayLockScenario(t, sc, version, golden, lock0)
			})
		}
	}
	if ran == 0 {
		t.Fatal("no recorded scenarios; record them with GUGET_ORACLE_RECORD=1 go test -tags=integration -run TestRecordGradleLocks")
	}
}

func replayLockScenario(t *testing.T, sc lockScenario, version, golden string, lock0 []byte) {
	repo := newLockRepo(sc.repo, sc.repo1)
	srv := httptest.NewServer(repo)
	t.Cleanup(srv.Close)
	dir := t.TempDir()
	writeLockBuild(t, dir, sc.files, srv.URL+"/", version)
	writeLockBuild(t, dir, sc.edited, srv.URL+"/", "")
	lockPath := filepath.Join(dir, filepath.FromSlash(sc.lockPath()))
	if err := os.WriteFile(lockPath, lock0, 0o644); err != nil {
		t.Fatal(err)
	}
	a := New(Options{HTTP: srv.Client(), MavenSettings: filepath.Join(t.TempDir(), "none.xml"), GradleUserHome: t.TempDir()})
	loadTree(t, a, dir)
	var changes []edit.Change
	for rel, content := range sc.after {
		path := filepath.Join(dir, filepath.FromSlash(rel))
		before, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		c, err := edit.NewChange(path, before, []byte(strings.ReplaceAll(content, "{{repo}}", srv.URL+"/")))
		if err != nil {
			t.Fatal(err)
		}
		changes = append(changes, c)
	}
	log := captureLog(t)
	change, held, ok, why, err := a.WriteLock(context.Background(), lockPath, changes, sc.moves)
	if got := oldEntriesLogged(log.String()); got != sc.log {
		t.Errorf("logged old entries %q, want %q", got, sc.log)
	}
	gradleErr, _ := os.ReadFile(filepath.Join(golden, "error.txt"))
	switch {
	case sc.refusal(version) != "":
		if ok || err != nil || !strings.HasPrefix(why, sc.refusal(version)) {
			t.Fatalf("WriteLock = ok %v, why %q, err %v; want a refusal %q", ok, why, err, sc.refusal(version))
		}
		return
	case gradleErr != nil:
		if ok {
			t.Fatalf("Gradle failed, but the writer wrote the lockfile:\n%s", gradleErr)
		}
		return
	case err != nil || !ok:
		t.Fatalf("WriteLock: ok %v, why %q, err %v", ok, why, err)
	}
	want, err := os.ReadFile(filepath.Join(golden, "lock1"))
	if err != nil {
		t.Fatal(err)
	}
	got := lock0
	if change.Path != "" {
		got = change.After
	}
	if string(got) != string(want) {
		t.Errorf("lockfile differs from Gradle's\n got:\n%s\nwant:\n%s", got, want)
	}
	for _, h := range held {
		t.Logf("held: %s", h)
	}
	if sc.held != nil && !slices.Equal(held, sc.held) {
		t.Errorf("held %q, want %q", held, sc.held)
	}
}

// captureLog returns what is logged from here to the end of t.
func captureLog(t *testing.T) *strings.Builder {
	saved := logging.Current()
	t.Cleanup(func() { logging.Restore(saved) })
	log := &strings.Builder{}
	logging.SetOutput(log)
	logging.SetLevel(logging.LevelInfo)
	logging.SetColor(false)
	return log
}

// oldEntriesLogged are the packages log says old lockfile entries gave way
// for.
func oldEntriesLogged(log string) string {
	_, names, _ := strings.Cut(log, "old entries removed to resolve: ")
	names, _, _ = strings.Cut(names, "\n")
	return names
}
