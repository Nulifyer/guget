package main

import (
	"maps"
	"path/filepath"
	"strings"
	"testing"
)

// A version below what another package needs is refused for a Gradle module the
// same way when a constraint for it is already there as when update would add
// one: Gradle installs the higher version either way. v refuses it too.
func TestAGradleConstraintIsNotLoweredBelowWhatAnotherModuleNeeds(t *testing.T) {
	const why = "com.example:lib 1.0.0 needs com.example:leaf 1.2.0, and the highest version asked for wins"
	c := exactCase{name: "gradle", leaf: "com.example:leaf", files: exactJava("build.gradle")}
	for _, versions := range [][]string{{"1.1.0"}, {"2.0.0", "1.1.0"}} {
		code, doc, stderr, before, after := exactRun(t, c, false, versions...)
		if code != ExitRefused || !maps.Equal(before, after) || len(doc.Changes) != 0 || !strings.Contains(stderr, why) {
			t.Errorf("%q: code %d, changes %+v: %s", versions, code, doc.Changes, stderr)
		}
	}
	// One above the need is written.
	if code, _, stderr, _, after := exactRun(t, c, false, "2.0.0", "1.2.0"); code != ExitSuccess || !strings.Contains(after["build.gradle"], "constraints { implementation 'com.example:leaf:1.2.0' }") {
		t.Errorf("code %d: %s\n%s", code, stderr, after["build.gradle"])
	}

	bubble(func(t *testing.T) {
		isolateNuGetUser(t)
		isolateEcosystemHome(t)
		resetEcosystemsAfter(t)
		root := t.TempDir()
		files := exactJava("build.gradle")(t, root, false)
		files["build.gradle"] = strings.Replace(files["build.gradle"], "lib:1.0.0'\n", "lib:1.0.0'\n    constraints { implementation 'com.example:leaf:2.0.0' }\n", 1)
		for name, body := range files {
			mustWriteFile(t, filepath.Join(root, name), body)
		}
		g := newGoldenApp(t, root, 200, 40)
		g.m.focus = focusPackages
		g.selectPackage("com.example:leaf")
		g.run(g.m.applyEcoVersion(selectedRow(g.m), "1.1.0", scopeSelected))
		g.settle()
		if got := g.m.ctx.StatusLine; !strings.Contains(got, why) || readFile(t, filepath.Join(root, "build.gradle")) != files["build.gradle"] {
			t.Errorf("status %q", got)
		}
	})(t)
}
