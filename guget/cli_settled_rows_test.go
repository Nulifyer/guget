package main

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// listedAs are the rows that args print for root.
func listedAs(t *testing.T, root string, args ...string) []cliPackageRow {
	t.Helper()
	code, stdout, stderr := runHermetic(t, append(args, "--project", root, "--format", "json")...)
	var doc listDocument
	if err := json.Unmarshal([]byte(stdout), &doc); err != nil {
		t.Fatalf("%q: exit %d: %v\n%s", args, code, err, stderr)
	}
	return doc.Packages
}

// listedRow is the one row of name in rows, as "target limit latestStable".
func listedRow(t *testing.T, rows []cliPackageRow, name string) string {
	t.Helper()
	var found []string
	for _, row := range rows {
		if row.Package == name {
			found = append(found, strings.Join([]string{deref(row.UpdateTarget), deref(row.UpdateTargetLimit), deref(row.LatestStable)}, " "))
		}
	}
	if len(found) != 1 {
		t.Fatalf("%d rows of %s: %q", len(found), name, found)
	}
	return found[0]
}

// A package another one caps is listed with the lower version update writes,
// and the newer one stays in latestStable.
func TestListTargetsTheLowerVersionUpdateWrites(t *testing.T) {
	tc := bulkCase{files: hostInWeb, npm: hostCapped}
	tc.serve(t)
	root := tc.write(t)
	const want = "1.5.0 dependency 2.0.0"
	for _, args := range [][]string{{"list", "--metadata"}, {"list", "--outdated"}} {
		if got := listedRow(t, listedAs(t, root, args...), "host"); got != want {
			t.Errorf("%q: got %q, want %q", args, got, want)
		}
	}
	if _, stdout, _ := runHermetic(t, "list", "--outdated", "--project", root, "--format", "{{.package}} {{.updateTarget}}"); strings.TrimSpace(stdout) != "host 1.5.0" {
		t.Errorf("the template prints %q", stdout)
	}
}

// A package nothing newer fits has no update target, is not outdated, and
// still says which newer version there is and why it is not taken.
func TestListHasNoTargetWhenNothingFits(t *testing.T) {
	tc := bulkCase{files: hostInWeb, npm: peerDocs{"host": {{"1.0.0", ""}, {"2.0.0", ""}}, "plugin": hostCapped["plugin"]}}
	tc.serve(t)
	root := tc.write(t)
	if got, want := listedRow(t, listedAs(t, root, "list", "--metadata"), "host"), " dependency 2.0.0"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	if rows := listedAs(t, root, "list", "--outdated"); len(rows) > 0 {
		t.Errorf("list --outdated has %s", listedRow(t, rows, "host"))
	}
	if code, _, _ := runHermetic(t, "update", "host", "--project", root); code != ExitRefused {
		t.Errorf("update: exit %d", code)
	}
}

// writtenTo is the version that moves, as singleOutcome has them, give row's
// package in row's project.
func writtenTo(moves []string, row cliPackageRow) string {
	declared := filepath.Base(filepath.Dir(row.ProjectPath)) + " " + row.Package + " "
	waiting := "waits " + row.Package + " "
	for _, move := range moves {
		if version, ok := strings.CutPrefix(move, declared); ok {
			return strings.TrimLeft(version, "~=^")
		}
		if version, ok := strings.CutPrefix(move, waiting); ok {
			return version
		}
	}
	return ""
}

// The updateTarget of every row is what update PACKAGE then writes there,
// and list --outdated has exactly the rows with one.
func TestListTargetsWhatUpdateWrites(t *testing.T) {
	targets := 0
	for _, tc := range singleCases {
		if tc.version != "" {
			continue // the user's pick, not the update target
		}
		tc.file, tc.all = "", false // list covers every project
		t.Run(tc.name, func(t *testing.T) {
			tc.serve(t)
			root := tc.write(t)
			policy := []string{}
			if tc.policy != "" {
				policy = []string{"--update-target", tc.policy}
			}
			of := func(args ...string) []cliPackageRow {
				rows := listedAs(t, root, append(args, policy...)...)
				return slices.DeleteFunc(rows, func(row cliPackageRow) bool {
					return !samePackage(ecosystem.ID(row.Ecosystem), row.Package, tc.pkg)
				})
			}
			rows := of("list", "--metadata")
			if len(rows) == 0 {
				t.Fatalf("no row of %s", tc.pkg)
			}
			// A hold with nothing newer inside has no update target;
			// --include-pinned goes past it.
			if slices.ContainsFunc(rows, func(row cliPackageRow) bool { return row.Held && row.UpdateTarget == nil }) {
				tc.pinned = false
			}
			moves := tc.commanded(t).moves
			var outdated []string
			for _, row := range rows {
				got, want := deref(row.UpdateTarget), writtenTo(moves, row)
				// A read-only row keeps its own target, which update leaves.
				if got != want && row.EditSupported {
					t.Errorf("%s: list says %q, update writes %q (%q)", row.Project, got, want, moves)
				}
				if got != "" {
					targets++
					outdated = append(outdated, row.Project+" "+got)
				} else if newer := deref(row.LatestStable); newer != "" && row.MetadataError == nil && row.UpdateTargetLimit == nil && row.EditSupported {
					t.Errorf("%s: no limit says why %s is not taken", row.Project, newer)
				}
			}
			var got []string
			for _, row := range of("list", "--outdated") {
				got = append(got, row.Project+" "+deref(row.UpdateTarget))
			}
			if !slices.Equal(got, outdated) {
				t.Errorf("list --outdated has %q, want %q", got, outdated)
			}
		})
	}
	if targets == 0 {
		t.Error("no row had an update target")
	}
}

// Logs what the settled update targets cost list in a workspace of 300
// projects of 41 packages, each with an update (go test -v).
func TestListSettledTimes(t *testing.T) {
	if testing.Short() {
		t.Skip("loads 300 projects")
	}
	docs, declared := peerDocs{}, make([]string, 41)
	for i := range declared {
		name := fmt.Sprintf("p%d", i)
		docs[name] = [][2]string{{"1.0.0", ""}, {"1.5.0", ""}, {"2.0.0", ""}}
		declared[i] = fmt.Sprintf("%q:\"^1.0.0\"", name)
	}
	docs["p0"] = [][2]string{{"1.0.0", `"p1":"^1.0.0"`}} // caps p1
	files := map[string]string{}
	for i := range 300 {
		name := fmt.Sprintf("app%d", i)
		files[name+"/package.json"] = packageJSON(name, `"dependencies":{`+strings.Join(declared, ",")+`}`)
	}
	tc := bulkCase{files: files, npm: docs}
	tc.serve(t)
	root := tc.write(t)
	start := time.Now()
	rows := listedAs(t, root, "list", "--metadata")
	total := time.Since(start)
	if len(rows) != 300*41 {
		t.Fatalf("%d rows", len(rows))
	}
	snapshot := &workspaceSnapshot{ProjectDir: root}
	for name := range files {
		snapshot.EcosystemFiles = append(snapshot.EcosystemFiles, filepath.Join(root, filepath.FromSlash(name)))
	}
	projects, _ := loadCLIEcoProjects(snapshot, cliEcosystemScope{}, "")
	assessCLIEcoProjects(t.Context(), projects, nil)
	listed := ecoListRows(projects, "", true)
	start = time.Now()
	settleListed(projects, listed)
	t.Logf("list --metadata %v, of which settling %v", total.Round(time.Millisecond), time.Since(start).Round(time.Millisecond))
}

// The limit names what keeps a row's update target below its own: another
// user of the version, or a source that failed. A read-only row keeps its own
// target, as in the TUI, and the edit reason says why update leaves it.
func TestListSaysWhyTheTargetIsLower(t *testing.T) {
	for _, tc := range []struct {
		bulkCase
		pkg, want string
	}{
		{bulkCase{name: "another package on the definition", files: sharedInOne, answers: lackNewest}, "g:a", "1.1.0 dependency 1.2.0"},
		{bulkCase{name: "a source that failed", files: sharedInOne, answers: map[string]ecosystem.Assessment{"g:a": lackNewest["g:a"], "g:b": {Err: "g:b: connection refused"}}}, "g:a", " unchecked 1.2.0"},
		{bulkCase{name: "read-only", files: map[string]string{"one/pom.xml": pom("", "a 1.0.0")}, answers: lackNewest, readOnly: []string{"one g:a"}}, "g:a", "1.2.0  1.2.0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.serve(t)
			rows := listedAs(t, tc.write(t), "list", "--metadata")
			if got := listedRow(t, rows, tc.pkg); got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
			for _, row := range rows {
				if row.Package == tc.pkg && !row.EditSupported && deref(row.EditReason) == "" {
					t.Error("no edit reason")
				}
			}
		})
	}
}
