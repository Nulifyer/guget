package main

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
)

// The graph's hint for a declared package names what u does on its row: it
// asks to move a pin, or to go past a range with nothing newer inside it.
func TestGraphHintNamesWhatUDoesOnTheRow(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	resetEcosystemsAfter(t)
	const all = `{"dist-tags":{"latest":"7.8.6"},"versions":{"7.3.8":{},"7.8.6":{}}}`
	vulnerable := map[string]string{}
	specs := map[string]string{"tilde": "~7.3.0", "caret": "^7.3.0", "bounded": ">=7.3.0 <7.4.0"}
	var advisories []string
	for name := range specs {
		vulnerable[name] = all
		advisories = append(advisories, fmt.Sprintf(`%q:[{"title":"t","url":"https://github.com/advisories/GHSA-%s","severity":"high","vulnerable_versions":"<7.5.0"}]`, name, name))
	}
	srv, _ := transitiveRegistry(t, vulnerable, "{"+strings.Join(advisories, ",")+"}")
	var declared, locked []string
	for _, name := range slices.Sorted(maps.Keys(specs)) {
		declared = append(declared, fmt.Sprintf("%q:%q", name, specs[name]))
		locked = append(locked, fmt.Sprintf(`"node_modules/%s":{"version":"7.3.8","resolved":"%s/%s/-/%s-7.3.8.tgz"}`, name, srv.URL, name, name))
	}
	deps := `"dependencies":{` + strings.Join(declared, ",") + `}`
	root := bulkCase{files: map[string]string{
		"web/.npmrc":            "registry=" + srv.URL + "/\n",
		"web/package.json":      packageJSON("web", deps),
		"web/package-lock.json": packageJSON("web", `"lockfileVersion":3,"requires":true,"packages":{"":`+packageJSON("web", deps)+`,`+strings.Join(locked, ",")+`}`),
	}}.write(t)
	g := newGoldenApp(t, root, 160, 40)
	for _, project := range []string{"web", "All Projects"} {
		g.selectProject(project)
		for name, want := range map[string]string{
			"tilde":   "u in the package list asks to move its pin",
			"caret":   "u in the package list updates it",
			"bounded": "edit its range by hand",
		} {
			g.press("T", "/", "text:"+name, "enter", "u")
			if status := g.statusRow(); g.m.confirmUpdate.active || !strings.Contains(status, "Not fixed: "+name+" is declared: "+want) {
				t.Errorf("%s, %s: status %q, want %q", project, name, status, want)
			}
			g.press("esc")
		}
	}
}
