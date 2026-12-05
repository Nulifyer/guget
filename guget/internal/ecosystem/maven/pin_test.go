package maven

import (
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// pinTree declares one fixed version in each form Maven and Gradle have,
// beside the forms that stay ordinary or read-only.
func pinTree(t *testing.T) string {
	t.Helper()
	return writeTree(t, map[string]string{
		"pom.xml": `<project><groupId>g</groupId><artifactId>app</artifactId><version>1</version>
  <properties><prop.version>[2.0]</prop.version></properties>
  <dependencies>
    <dependency><groupId>m</groupId><artifactId>bracket</artifactId><version>[1.0]</version></dependency>
    <dependency><groupId>m</groupId><artifactId>prop</artifactId><version>${prop.version}</version></dependency>
    <dependency><groupId>m</groupId><artifactId>range</artifactId><version>[1.0,2.0)</version></dependency>
  </dependencies>
</project>`,
		"groovy/build.gradle": `dependencies {
    implementation 'g:bang:1.0!!'
    implementation('g:strictly') {
        version {
            strictly '1.0'
        }
        because 'pinned on purpose'
    }
    implementation('g:require') { version { require '1.0' } }
    implementation libs.cat.strict
    implementation libs.cat.inline
    implementation libs.cat.dotted
    implementation libs.cat.bang
    implementation libs.cat.rich
}
`,
		"kts/build.gradle.kts": `dependencies {
    implementation("g:kbang:1.0!!")
    implementation("g:kstrictly") {
        version {
            strictly("1.0")
        }
    }
    implementation("g:krequire") { version { require("1.0") } }
    implementation("g:krich") {
        version {
            strictly("[1.0, 2.0)")
            prefer("1.5")
        }
    }
    constraints {
        implementation("g:kconstraint") { version { strictly("1.0") } }
    }
}
`,
		"settings.gradle": "include 'groovy', 'kts'\n",
		"gradle/libs.versions.toml": `[versions]
strict = { strictly = "1.0" }
rich = { strictly = "[1.0, 2.0)", prefer = "1.5" }

[libraries]
cat-strict = { module = "c:strict", version.ref = "strict" }
cat-inline = { module = "c:inline", version = { strictly = "1.0" } }
cat-dotted = { module = "c:dotted", version.strictly = "1.0" }
cat-bang = { module = "c:bang", version = "1.0!!" }
cat-rich = { module = "c:rich", version.ref = "rich" }
`,
	})
}

func TestLoadPinsEveryFixedForm(t *testing.T) {
	a := New(Options{})
	projects := loadTree(t, a, pinTree(t))
	tests := []struct {
		project, name string
		pinned        bool
		editable      bool
		resolved      string
	}{
		{"app", "m:bracket", true, true, "1.0"},
		{"app", "m:prop", true, true, "2.0"},
		{"app", "m:range", false, false, ""},
		{"groovy", "g:bang", true, true, "1.0"},
		{"groovy", "g:strictly", true, true, "1.0"},
		{"groovy", "g:require", false, true, "1.0"},
		{"groovy", "c:strict", true, true, "1.0"},
		{"groovy", "c:inline", true, true, "1.0"},
		{"groovy", "c:dotted", true, true, "1.0"},
		{"groovy", "c:bang", true, true, "1.0"},
		{"groovy", "c:rich", false, false, ""},
		{"kts", "g:kbang", true, true, "1.0"},
		{"kts", "g:kstrictly", true, true, "1.0"},
		{"kts", "g:krequire", false, true, "1.0"},
		{"kts", "g:krich", false, false, ""},
		{"kts", "g:kconstraint", true, true, "1.0"},
	}
	for _, tt := range tests {
		dep := findDep(t, findProject(t, projects, tt.project), tt.name, "")
		if dep.Pinned != tt.pinned || dep.Edit.Supported != tt.editable || dep.Resolved != tt.resolved {
			t.Errorf("%s %s: Pinned %v Supported %v (%s) Resolved %q, want %v %v %q",
				tt.project, tt.name, dep.Pinned, dep.Edit.Supported, dep.Edit.Reason, dep.Resolved, tt.pinned, tt.editable, tt.resolved)
		}
	}
	if dep := findDep(t, findProject(t, projects, "kts"), "g:krich", ""); dep.Edit.Reason != "rich version constraint (strictly [1.0, 2.0))" || dep.EffectiveSpec != "[1.0, 2.0)" {
		t.Errorf("krich: spec %q reason %q", dep.EffectiveSpec, dep.Edit.Reason)
	}
}

// An update of a pin keeps its form: the brackets, the !!, or the strictly
// call or catalog entry it is written in.
func TestUpdateVersionKeepsThePin(t *testing.T) {
	checkEdits(t, pinTree(t), []editCase{
		{"app", "m:bracket", "1.1", "pom.xml", "<version>[1.0]</version>", "<version>[1.1]</version>"},
		{"app", "m:prop", "2.1", "pom.xml", "<prop.version>[2.0]</prop.version>", "<prop.version>[2.1]</prop.version>"},
		{"groovy", "g:bang", "1.1", "groovy/build.gradle", "'g:bang:1.0!!'", "'g:bang:1.1!!'"},
		{"groovy", "g:strictly", "1.1", "groovy/build.gradle", "strictly '1.0'", "strictly '1.1'"},
		{"groovy", "g:require", "1.1", "groovy/build.gradle", "require '1.0'", "require '1.1'"},
		{"groovy", "c:strict", "1.1", "gradle/libs.versions.toml", `strict = { strictly = "1.0" }`, `strict = { strictly = "1.1" }`},
		{"groovy", "c:inline", "1.1", "gradle/libs.versions.toml", `version = { strictly = "1.0" }`, `version = { strictly = "1.1" }`},
		{"groovy", "c:dotted", "1.1", "gradle/libs.versions.toml", `version.strictly = "1.0"`, `version.strictly = "1.1"`},
		{"groovy", "c:bang", "1.1", "gradle/libs.versions.toml", `version = "1.0!!"`, `version = "1.1!!"`},
		{"kts", "g:kbang", "1.1", "kts/build.gradle.kts", `"g:kbang:1.0!!"`, `"g:kbang:1.1!!"`},
		{"kts", "g:kstrictly", "1.1", "kts/build.gradle.kts", "            strictly(\"1.0\")", "            strictly(\"1.1\")"},
		{"kts", "g:krequire", "1.1", "kts/build.gradle.kts", `require("1.0")`, `require("1.1")`},
		{"kts", "g:kconstraint", "1.1", "kts/build.gradle.kts", `{ strictly("1.0") }`, `{ strictly("1.1") }`},
	})
}

// A pin's floor is its version, so the shared choice offers u and a from
// it; the model asks before moving it because Pinned is set.
func TestPinFloorIsItsVersion(t *testing.T) {
	for _, spec := range []string{"[1.0]", "1.0!!"} {
		dep := ecosystem.Dependency{EffectiveSpec: spec, Resolved: "1.0", Pinned: true}
		r := ecosystem.Assessment{Versions: publishedVersions([]string{"1.0", "1.1", "2.0"})}
		if got := offeredLatest(dep, r); got != "2.0" {
			t.Errorf("%s: a = %q, want 2.0", spec, got)
		}
	}
}
