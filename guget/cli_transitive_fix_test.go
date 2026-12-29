package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	text "github.com/nulifyer/guget/internal/ui/text"
)

// transitiveRegistry serves abbreviated packuments and npm's bulk advisory
// endpoint, and records every package name it was asked about.
func transitiveRegistry(t *testing.T, packuments map[string]string, advisories string) (*httptest.Server, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var asked []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/-/npm/v1/security/advisories/bulk" {
			body, _ := io.ReadAll(r.Body)
			var names map[string][]string
			_ = json.Unmarshal(body, &names)
			mu.Lock()
			for name := range names {
				asked = append(asked, "advisory:"+name)
			}
			mu.Unlock()
			io.WriteString(w, advisories)
			return
		}
		name := strings.Replace(strings.TrimPrefix(r.URL.EscapedPath(), "/"), "%2F", "/", 1)
		mu.Lock()
		asked = append(asked, name)
		mu.Unlock()
		doc, ok := packuments[name]
		if !ok {
			http.NotFound(w, r)
			return
		}
		io.WriteString(w, doc)
	}))
	t.Cleanup(srv.Close)
	return srv, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), asked...)
	}
}

// transitiveWorkspace is an npm project declaring express, whose lockfile
// resolves qs 6.7.0 under it, with the registry in .npmrc.
func transitiveWorkspace(t *testing.T, registry, expressSpec, qsSpec string) string {
	t.Helper()
	root := t.TempDir()
	mustWriteFile(t, filepath.Join(root, "web", ".npmrc"), "registry="+registry+"/\n")
	mustWriteFile(t, filepath.Join(root, "web", "package.json"), `{
  "name": "web",
  "dependencies": {
    "express": "`+expressSpec+`"
  }
}
`)
	mustWriteFile(t, filepath.Join(root, "web", "package-lock.json"), `{
  "name": "web",
  "lockfileVersion": 3,
  "requires": true,
  "packages": {
    "": {"name": "web", "dependencies": {"express": "`+expressSpec+`"}},
    "node_modules/express": {"version": "4.17.1", "resolved": "`+registry+`/express/-/express-4.17.1.tgz", "dependencies": {"qs": "`+qsSpec+`"}},
    "node_modules/qs": {"version": "6.7.0", "resolved": "`+registry+`/qs/-/qs-6.7.0.tgz"}
  }
}
`)
	return root
}

const qsAdvisory = `{"qs":[{"title":"qs vulnerable to Prototype Pollution","url":"https://github.com/advisories/GHSA-hrpp-h998-j3pp","severity":"high","vulnerable_versions":"<6.7.3"}]}`

func TestTransitiveVulnerabilityListsPathsAndPlansALockfileMove(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	resetEcosystemsAfter(t)
	srv, _ := transitiveRegistry(t, map[string]string{
		"express": `{"dist-tags":{"latest":"4.17.1"},"versions":{"4.17.1":{"dependencies":{"qs":"^6.7.0"}}}}`,
		"qs":      `{"dist-tags":{"latest":"6.13.0"},"versions":{"6.7.0":{},"6.7.3":{},"6.13.0":{}}}`,
	}, qsAdvisory)
	root := transitiveWorkspace(t, srv.URL, "^4.17.0", "^6.7.0")

	code, stdout, stderr := runHermetic(t, "list", "--project", root, "--ecosystem", "npm", "--include-transitive", "--vulnerable", "--format", "json")
	if code != ExitSuccess {
		t.Fatalf("list: code %d: %s", code, stderr)
	}
	doc := decodeList(t, stdout)
	if len(doc.Packages) != 1 {
		t.Fatalf("rows = %s", rowSummary(doc.Packages))
	}
	row := doc.Packages[0]
	if row.Package != "qs" || row.Direct || row.Vulnerable == nil || !*row.Vulnerable || len(row.Paths) != 1 || row.Paths[0] != "express 4.17.1 > qs 6.7.0" {
		t.Errorf("qs row = %+v", row)
	}

	code, stdout, stderr = runHermetic(t, "update", "qs", "--project", root, "--all", "--dry-run", "--format", "json")
	if code != ExitSuccess {
		t.Fatalf("update --dry-run: code %d: %s", code, stderr)
	}
	plan := decodePlan(t, stdout)
	if len(plan.Fixes) == 0 || plan.Fixes[0].Kind != "lock-move" || plan.Fixes[0].To != "6.13.0" || !plan.Fixes[0].Chosen {
		t.Fatalf("fixes = %+v", plan.Fixes)
	}
	if last := plan.Fixes[len(plan.Fixes)-1]; last.Kind != "override" || last.Chosen {
		t.Errorf("last fix = %+v, want the override, not chosen", last)
	}
	// Without --restore the move waits, and the plan says how to make it.
	if len(plan.Changes) != 0 {
		t.Errorf("changes = %+v", plan.Changes)
	}
	if behind := plan.LockfilesBehind; len(behind) != 1 || len(behind[0].PendingMoves) != 1 ||
		behind[0].PendingMoves[0] != (pendingMoveRow{Package: "qs", Version: "6.13.0", Command: "guget update qs --version 6.13.0 --file web/package.json --restore"}) {
		t.Errorf("lockfilesBehind = %+v", behind)
	}
	code, stdout, stderr = runHermetic(t, "update", "qs", "--project", root, "--all", "--dry-run", "--restore", "--format", "json")
	if plan := decodePlan(t, stdout); code != ExitSuccess || len(plan.Changes) != 1 || plan.Changes[0].Operation != lockMoveOperation || plan.Changes[0].Path != filepath.Join(root, "web", "package-lock.json") {
		t.Errorf("--restore: code %d, changes %+v: %s", code, plan.Changes, stderr)
	}
	// The table lists the plan, not only what changes.
	code, stdout, _ = runHermetic(t, "update", "qs", "--project", root, "--all", "--dry-run", "--format", "table")
	if code != ExitSuccess || !strings.Contains(stdout, "move qs 6.7.0 → 6.13.0 in the lockfile") || !strings.Contains(stdout, "override qs") {
		t.Errorf("table:\n%s", stdout)
	}
}

func TestTransitiveFixBumpsTheParentWhenItsSpecBlocks(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	resetEcosystemsAfter(t)
	srv, _ := transitiveRegistry(t, map[string]string{
		"express": `{"dist-tags":{"latest":"5.1.0"},"versions":{"4.17.1":{"dependencies":{"qs":"6.7.0"}},"4.21.2":{"dependencies":{"qs":"6.13.0"}},"5.1.0":{"dependencies":{"qs":"^6.14.0"}}}}`,
		"qs":      `{"dist-tags":{"latest":"6.14.0"},"versions":{"6.7.0":{},"6.7.3":{},"6.13.0":{},"6.14.0":{}}}`,
	}, qsAdvisory)
	root := transitiveWorkspace(t, srv.URL, "^4.17.0", "6.7.0")

	code, stdout, stderr := runHermetic(t, "update", "qs", "--project", root, "--all", "--dry-run", "--format", "json")
	if code != ExitSuccess {
		t.Fatalf("update --dry-run: code %d: %s", code, stderr)
	}
	plan := decodePlan(t, stdout)
	var kinds []string
	for _, f := range plan.Fixes {
		kinds = append(kinds, f.Kind+" "+f.Moves+" "+f.To)
	}
	want := "bump-parent express 4.21.2|bump-parent express 5.1.0|override qs 6.7.3"
	if strings.Join(kinds, "|") != want {
		t.Fatalf("fixes = %q, want %q", kinds, want)
	}
	if !plan.Fixes[0].Chosen || plan.Fixes[0].Major || !plan.Fixes[1].Major {
		t.Errorf("fixes = %+v; the update inside ^4.17.0 is chosen and the one to 5 is labelled major", plan.Fixes)
	}
	// Applying it edits package.json only; package-lock.json is behind
	// until a restore, as after any manifest edit, and the plan says so.
	if len(plan.Changes) != 1 || plan.Changes[0].Operation != bumpParentOperation || plan.Changes[0].Package != "express" {
		t.Errorf("changes = %+v", plan.Changes)
	}
	if len(plan.LockfilesBehind) != 1 || !plan.LockfilesBehind[0].Edited || filepath.Base(plan.LockfilesBehind[0].Lockfile) != "package-lock.json" {
		t.Errorf("lockfilesBehind = %+v", plan.LockfilesBehind)
	}
}

func TestTransitiveOverrideWritesPackageJSON(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	resetEcosystemsAfter(t)
	srv, _ := transitiveRegistry(t, map[string]string{
		"express": `{"dist-tags":{"latest":"4.17.1"},"versions":{"4.17.1":{"dependencies":{"qs":"6.7.0"}}}}`,
		"qs":      `{"dist-tags":{"latest":"6.7.3"},"versions":{"6.7.0":{},"6.7.3":{}}}`,
	}, qsAdvisory)
	root := transitiveWorkspace(t, srv.URL, "^4.17.0", "6.7.0")
	code, stdout, stderr := runHermetic(t, "update", "qs", "--project", root, "--all", "--format", "json")
	if code != ExitSuccess {
		t.Fatalf("update: code %d: %s", code, stderr)
	}
	plan := decodePlan(t, stdout)
	if len(plan.Fixes) != 1 || plan.Fixes[0].Kind != "override" || !plan.Fixes[0].Chosen {
		t.Fatalf("fixes = %+v", plan.Fixes)
	}
	data, err := os.ReadFile(filepath.Join(root, "web", "package.json"))
	if err != nil {
		t.Fatal(err)
	}
	want := `{
  "name": "web",
  "dependencies": {
    "express": "^4.17.0"
  },
  "overrides": {
    "qs": "6.7.3"
  }
}
`
	if string(data) != want {
		t.Errorf("package.json =\n%s\nwant\n%s", data, want)
	}
	if !strings.Contains(stderr, "to bring web/package-lock.json up to date, pass --restore") {
		t.Errorf("no restore hint: %s", stderr)
	}
	if slices.Contains(plan.Changed, filepath.Join(root, "web", "package-lock.json")) {
		t.Errorf("changed = %q; package-lock.json waits for a restore", plan.Changed)
	}
}

func TestTransitiveUpdateWithoutAVulnerabilityChangesNothing(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	resetEcosystemsAfter(t)
	srv, _ := transitiveRegistry(t, map[string]string{
		"express": `{"dist-tags":{"latest":"4.17.1"},"versions":{"4.17.1":{"dependencies":{"qs":"^6.7.0"}}}}`,
		"qs":      `{"dist-tags":{"latest":"6.7.0"},"versions":{"6.7.0":{}}}`,
	}, `{}`)
	root := transitiveWorkspace(t, srv.URL, "^4.17.0", "^6.7.0")
	code, stdout, stderr := runHermetic(t, "update", "qs", "--project", root, "--all", "--format", "json")
	if code != ExitSuccess || !strings.Contains(stderr, "no known vulnerability; pass --version to move it anyway") {
		t.Fatalf("code %d: %s", code, stderr)
	}
	if plan := decodePlan(t, stdout); len(plan.Changed) != 0 {
		t.Errorf("changed %v", plan.Changed)
	}
	// An undeclared package that no graph has is still refused.
	if code, _, stderr := runHermetic(t, "update", "nothing-here", "--project", root, "--all"); code != ExitRefused || !strings.Contains(stderr, "nor in their resolved graphs") {
		t.Errorf("unknown package: code %d: %s", code, stderr)
	}
}

// T assesses the transitive packages once the tree shows: a vulnerable one
// is marked in the tree and listed above it with its fix plan, the first
// fix marked with the update that makes it.
func TestTransitiveTreeShowsTheFixPlan(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	resetEcosystemsAfter(t)
	srv, _ := transitiveRegistry(t, map[string]string{
		"express": `{"dist-tags":{"latest":"5.1.0"},"versions":{"4.17.1":{"dependencies":{"qs":"6.7.0"}},"4.21.2":{"dependencies":{"qs":"6.13.0"}},"5.1.0":{"dependencies":{"qs":"^6.14.0"}}}}`,
		"qs":      `{"dist-tags":{"latest":"6.14.0"},"versions":{"6.7.0":{},"6.7.3":{},"6.13.0":{},"6.14.0":{}}}`,
	}, qsAdvisory)
	root := transitiveWorkspace(t, srv.URL, "^4.17.0", "6.7.0")
	g := newGoldenApp(t, root, 140, 40)
	g.selectProject("web")
	g.selectPackage("express")
	g.press("T")
	// The graph marks the vulnerable package; n goes to it and shows its
	// fix plan.
	if frame := text.Strip(g.frame()); !strings.Contains(frame, "qs 6.7.0 ▲") || !strings.Contains(frame, "1 vulnerable") {
		t.Errorf("graph does not mark qs:\n%s", frame)
	}
	g.press("n")
	frame := text.Strip(g.frame())
	for _, want := range []string{
		"▲ qs 6.7.0 high",
		"via express 4.17.1 > qs 6.7.0",
		"1. update express 4.17.1 → 4.21.2  ← u fixes · guget update qs --file web/package.json",
		"2. update express 4.17.1 → 5.1.0 (major)",
		"3. override qs 6.7.0 → 6.7.3",
	} {
		if !strings.Contains(frame, want) {
			t.Errorf("no %q in\n%s", want, frame)
		}
	}
}

// With tarballs in the registry, the lockfile move is written to
// package-lock.json at once, and nothing waits for a restore.
func TestTransitiveLockMoveWritesPackageLock(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	resetEcosystemsAfter(t)
	dist := func(name, v string) string {
		return `{"name":"` + name + `","version":"` + v + `","dist":{"tarball":"http://registry.test/` + name + `/-/` + name + `-` + v + `.tgz","integrity":"sha512-` + v + `"}`
	}
	srv, _ := transitiveRegistry(t, map[string]string{
		"express": `{"dist-tags":{"latest":"4.17.1"},"versions":{"4.17.1":` + dist("express", "4.17.1") + `,"dependencies":{"qs":"^6.7.0"}}}}`,
		"qs":      `{"dist-tags":{"latest":"6.13.0"},"versions":{"6.7.0":` + dist("qs", "6.7.0") + `},"6.7.3":` + dist("qs", "6.7.3") + `},"6.13.0":` + dist("qs", "6.13.0") + `}}}`,
	}, qsAdvisory)
	root := transitiveWorkspace(t, srv.URL, "^4.17.0", "^6.7.0")
	code, stdout, stderr := runHermetic(t, "update", "qs", "--project", root, "--all", "--format", "json")
	if code != ExitSuccess {
		t.Fatalf("update: code %d: %s", code, stderr)
	}
	plan := decodePlan(t, stdout)
	if len(plan.Changes) != 1 || plan.Changes[0].Operation != lockMoveOperation || plan.Changes[0].Version != "6.13.0" {
		t.Errorf("changes = %+v", plan.Changes)
	}
	if len(plan.LockfilesBehind) != 0 {
		t.Errorf("lockfilesBehind = %+v", plan.LockfilesBehind)
	}
	lock, _ := os.ReadFile(filepath.Join(root, "web", "package-lock.json"))
	if !strings.Contains(string(lock), "qs-6.13.0.tgz") {
		t.Errorf("package-lock.json:\n%s", lock)
	}
}

// A package installed at two versions gets a fix for each, and both land in
// one package.json in one run: two parents' updates, or one override that
// moves both.
func TestTransitiveFixesOfOneFileAreWrittenInOneRun(t *testing.T) {
	const qs = `{"dist-tags":{"latest":"6.7.3"},"versions":{"6.5.2":{},"6.7.0":{},"6.7.3":{}}}`
	for _, c := range []struct {
		name       string
		packuments map[string]string
		want       string
		rows       int
	}{
		{"parents", map[string]string{
			"express":     `{"dist-tags":{"latest":"4.17.2"},"versions":{"4.17.1":{"dependencies":{"qs":"6.7.0"}},"4.17.2":{"dependencies":{"qs":"6.7.3"}}}}`,
			"body-parser": `{"dist-tags":{"latest":"1.19.2"},"versions":{"1.19.0":{"dependencies":{"qs":"6.5.2"}},"1.19.2":{"dependencies":{"qs":"6.7.3"}}}}`,
			"qs":          qs,
		}, `{
  "name": "web",
  "dependencies": {
    "body-parser": "1.19.2",
    "express": "4.17.2"
  }
}
`, 2},
		{"override", map[string]string{
			"express":     `{"dist-tags":{"latest":"4.17.1"},"versions":{"4.17.1":{"dependencies":{"qs":"6.7.0"}}}}`,
			"body-parser": `{"dist-tags":{"latest":"1.19.0"},"versions":{"1.19.0":{"dependencies":{"qs":"6.5.2"}}}}`,
			"qs":          qs,
		}, `{
  "name": "web",
  "dependencies": {
    "body-parser": "1.19.0",
    "express": "4.17.1"
  },
  "overrides": {
    "qs": "6.7.3"
  }
}
`, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			resetEcosystemsAfter(t)
			srv, _ := transitiveRegistry(t, c.packuments, qsAdvisory)
			root := t.TempDir()
			manifest := filepath.Join(root, "web", "package.json")
			mustWriteFile(t, filepath.Join(root, "web", ".npmrc"), "registry="+srv.URL+"/\n")
			mustWriteFile(t, manifest, `{
  "name": "web",
  "dependencies": {
    "body-parser": "1.19.0",
    "express": "4.17.1"
  }
}
`)
			mustWriteFile(t, filepath.Join(root, "web", "package-lock.json"), `{
  "name": "web",
  "lockfileVersion": 3,
  "requires": true,
  "packages": {
    "": {"name": "web", "dependencies": {"body-parser": "1.19.0", "express": "4.17.1"}},
    "node_modules/body-parser": {"version": "1.19.0", "resolved": "`+srv.URL+`/body-parser/-/body-parser-1.19.0.tgz", "dependencies": {"qs": "6.5.2"}},
    "node_modules/body-parser/node_modules/qs": {"version": "6.5.2", "resolved": "`+srv.URL+`/qs/-/qs-6.5.2.tgz"},
    "node_modules/express": {"version": "4.17.1", "resolved": "`+srv.URL+`/express/-/express-4.17.1.tgz", "dependencies": {"qs": "6.7.0"}},
    "node_modules/qs": {"version": "6.7.0", "resolved": "`+srv.URL+`/qs/-/qs-6.7.0.tgz"}
  }
}
`)
			code, stdout, stderr := runHermetic(t, "update", "qs", "--project", root, "--all", "--format", "json")
			if code != ExitSuccess {
				t.Fatalf("update: code %d: %s", code, stderr)
			}
			if got := readText(t, manifest); got != c.want {
				t.Errorf("package.json =\n%s\nwant\n%s", got, c.want)
			}
			if strings.Contains(stderr, "again") {
				t.Errorf("asks for another run: %s", stderr)
			}
			plan := decodePlan(t, stdout)
			rows, chosen := 0, 0
			for _, row := range plan.Changes {
				if row.Path == manifest {
					rows++
				}
			}
			for _, fix := range plan.Fixes {
				if fix.Chosen {
					chosen++
				}
			}
			if rows != c.rows || chosen != 2 {
				t.Errorf("%d rows for package.json and %d fixes chosen, want %d and 2: %+v", rows, chosen, c.rows, plan)
			}
		})
	}
}

// Two workspace packages whose fixes need different versions of one
// override: the first is written, and the second is refused with its reason.
func TestTransitiveFixThatConflictsWithAnotherIsRefused(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	resetEcosystemsAfter(t)
	srv, _ := transitiveRegistry(t, map[string]string{
		"express":     `{"dist-tags":{"latest":"4.17.1"},"versions":{"4.17.1":{"dependencies":{"qs":"6.7.0"}}}}`,
		"body-parser": `{"dist-tags":{"latest":"1.19.0"},"versions":{"1.19.0":{"dependencies":{"qs":"6.5.2"}}}}`,
		"qs":          `{"dist-tags":{"latest":"6.7.3"},"versions":{"6.5.2":{},"6.5.3":{},"6.7.0":{},"6.7.3":{}}}`,
	}, strings.ReplaceAll(qsAdvisory, "<6.7.3", "<6.5.3 || >=6.7.0 <6.7.3"))
	root := t.TempDir()
	mustWriteFile(t, filepath.Join(root, ".npmrc"), "registry="+srv.URL+"/\n")
	mustWriteFile(t, filepath.Join(root, "package.json"), "{\n  \"name\": \"root\",\n  \"private\": true,\n  \"workspaces\": [\"a\", \"b\"]\n}\n")
	mustWriteFile(t, filepath.Join(root, "a", "package.json"), "{\n  \"name\": \"a\",\n  \"dependencies\": {\"body-parser\": \"1.19.0\"}\n}\n")
	mustWriteFile(t, filepath.Join(root, "b", "package.json"), "{\n  \"name\": \"b\",\n  \"dependencies\": {\"express\": \"4.17.1\"}\n}\n")
	mustWriteFile(t, filepath.Join(root, "package-lock.json"), `{
  "name": "root",
  "lockfileVersion": 3,
  "requires": true,
  "packages": {
    "": {"name": "root", "workspaces": ["a", "b"]},
    "a": {"version": "1.0.0", "dependencies": {"body-parser": "1.19.0"}},
    "b": {"version": "1.0.0", "dependencies": {"express": "4.17.1"}},
    "node_modules/a": {"resolved": "a", "link": true},
    "node_modules/b": {"resolved": "b", "link": true},
    "node_modules/body-parser": {"version": "1.19.0", "resolved": "`+srv.URL+`/body-parser/-/body-parser-1.19.0.tgz", "dependencies": {"qs": "6.5.2"}},
    "node_modules/body-parser/node_modules/qs": {"version": "6.5.2", "resolved": "`+srv.URL+`/qs/-/qs-6.5.2.tgz"},
    "node_modules/express": {"version": "4.17.1", "resolved": "`+srv.URL+`/express/-/express-4.17.1.tgz", "dependencies": {"qs": "6.7.0"}},
    "node_modules/qs": {"version": "6.7.0", "resolved": "`+srv.URL+`/qs/-/qs-6.7.0.tgz"}
  }
}
`)
	code, stdout, stderr := runHermetic(t, "update", "qs", "--project", root, "--file", "a/package.json", "--file", "b/package.json", "--format", "json")
	if code != ExitSuccess {
		t.Fatalf("update: code %d: %s", code, stderr)
	}
	if got := readText(t, filepath.Join(root, "package.json")); !strings.Contains(got, `"qs": "6.5.3"`) {
		t.Errorf("package.json:\n%s", got)
	}
	const reason = "overrides.qs in package.json is already being set to 6.5.3 and cannot also be set to 6.7.3"
	if !strings.Contains(stderr, "qs 6.7.0 in b: "+reason) {
		t.Errorf("no refusal: %s", stderr)
	}
	plan := decodePlan(t, stdout)
	if last := plan.Fixes[len(plan.Fixes)-1]; last.Chosen || last.Refused == nil || *last.Refused != reason {
		t.Errorf("fixes = %+v", plan.Fixes)
	}
}
