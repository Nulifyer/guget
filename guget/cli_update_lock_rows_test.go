package main

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem/nuget"
)

// lockRows are the `update lockfile` rows of doc, sorted.
func lockRows(doc planDocument) []string {
	var rows []string
	for _, row := range doc.Changes {
		if row.Operation == lockfileMoveOperation {
			rows = append(rows, filepath.Base(row.Path)+" "+row.Package+" "+row.Version)
		}
	}
	slices.Sort(rows)
	return rows
}

// update without PACKAGE lists the lockfile rows of update PACKAGE for each
// package it moves, dry run or not, with --restore or not: one for each
// lockfile and version, also when two members of a workspace declare it.
func TestUpdateWithoutPackageListsTheLockfileRowsOfEachUpdate(t *testing.T) {
	workspace := func(t *testing.T) string {
		root, _, _ := stopWorkspace(t)
		member := filepath.Join(root, "packages", "cli", "package.json")
		mustWriteFile(t, member, strings.Replace(readFile(t, member), `"gamma"`, `"alpha": "^1.0.0", "gamma"`, 1))
		return root
	}
	var want []string
	for _, name := range []string{"alpha", "beta", "gamma"} {
		_, stdout, stderr := runHermetic(t, "update", name, "--project", workspace(t), "--dry-run", "--format", "json")
		rows := lockRows(decodePlan(t, stdout))
		if len(rows) != 1 {
			t.Fatalf("update %s: rows %q: %s", name, rows, stderr)
		}
		want = append(want, rows...)
	}
	for _, flags := range [][]string{{"--dry-run"}, {}, {"--dry-run", "--restore"}, {"--restore"}} {
		t.Run(strings.Join(flags, " "), func(t *testing.T) {
			root := workspace(t)
			_, stdout, stderr := runHermetic(t, append([]string{"update", "--project", root, "--format", "json"}, flags...)...)
			doc := decodePlan(t, stdout)
			if got := lockRows(doc); !slices.Equal(got, want) {
				t.Errorf("rows %q, want %q: %s", got, want, stderr)
			}
			seen := map[nuget.PlanRow]bool{}
			for _, row := range doc.Changes {
				if seen[row] {
					t.Errorf("listed twice: %+v", row)
				}
				seen[row] = true
			}
		})
	}
}

// A lockfile left to restore has no row, as in update PACKAGE.
func TestUpdateWithoutPackageListsNoRowForALockfileItLeaves(t *testing.T) {
	root, _, _ := allLockWorkspace(t, true)
	_, stdout, stderr := runHermetic(t, "update", "--project", root, "--dry-run", "--format", "json")
	if doc := decodePlan(t, stdout); len(lockRows(doc)) != 0 || len(doc.LockfilesBehind) != 1 {
		t.Errorf("rows %q, lockfilesBehind %+v: %s", lockRows(doc), doc.LockfilesBehind, stderr)
	}
}
