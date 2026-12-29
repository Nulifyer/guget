package main

import (
	"fmt"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/model"
)

// A package action never runs a package manager. An edit writes its
// manifests and reloads, and the lockfile stays behind until the user
// restores the project: the row's lock tag says so, from the files. An
// update inside the declared spec writes nothing at all: the package
// manager's own move (npm update react --package-lock-only) waits in
// m.eco.moves, the row and the detail panel say "on r", and r
// or R makes it as part of the project's restore, joined with the other
// moves of its lockfile into as few tool runs as the tool allows. q asks
// before quitting while moves wait, since nothing else keeps them.

// manifestConflict is why a package action on projects (manifest paths)
// must wait, or "": a restore of one of them runs, which may write their
// files, or Ctrl+U, whose edits are one batch. A save or reload
// waits app-wide, briefly (actionBusy).
func (m *App) manifestConflict(manifests []string) string {
	if m.shown != nil {
		return shownUpdateKey + " is running"
	}
	job := m.refreshJob
	if job == nil {
		return ""
	}
	for target, covered := range job.manifests {
		for _, manifest := range manifests {
			if slices.Contains(covered, manifest) {
				return "the restore of " + target + " is running"
			}
		}
	}
	return ""
}

// rowMoves are the moves of row's package that wait for a restore, one per
// declaration that has one.
func (m *App) rowMoves(row packageRow) []pendingMove {
	if row.eco == nil || len(m.eco.moves) == 0 {
		return nil
	}
	id := row.eco.project().project.Ecosystem
	var out []pendingMove
	for _, ref := range row.eco.refs {
		if move := m.eco.moves.of(id, row.name, ref.project.project.Manifest); move != nil && !slices.ContainsFunc(out, func(o pendingMove) bool {
			return o.lockfile == move.lockfile
		}) {
			out = append(out, *move)
		}
	}
	return out
}

// pendingMoveCell is the Available column of a row whose move waits for r:
// "1.4.0 on r", or "" when none waits.
func (m *App) pendingMoveCell(row packageRow) string {
	moves := m.rowMoves(row)
	if len(moves) == 0 {
		return ""
	}
	version := moves[0].version
	for _, move := range moves[1:] {
		if move.version != version {
			version = "new versions"
		}
	}
	return version + " on r"
}

// pendingMovesNote is the footer's word for the moves that wait: "2 moves
// wait", or "".
func (m *App) pendingMovesNote() string {
	switch n := len(m.eco.moves); n {
	case 0:
		return ""
	case 1:
		return "1 move waits"
	default:
		return fmt.Sprintf("%d moves wait", n)
	}
}

// pendingMovesText lists the moves that wait for a restore, for the quit
// question and the log: "react 19.3.1 (package-lock.json), serde 1.0.200
// (Cargo.lock)".
func (m *App) pendingMovesText() string {
	parts := make([]string, len(m.eco.moves))
	for i, move := range m.eco.moves {
		parts[i] = move.name + " " + move.version + " (" + m.relativePath(move.lockfile) + ")"
	}
	return strings.Join(parts, ", ")
}

// keepMoves drops the moves a reload shows are no longer waiting: the
// package is gone from its project, the lockfile already has the version
// or a newer one, or the manifest no longer allows it.
func (m *App) keepMoves() {
	if len(m.eco.moves) == 0 {
		return
	}
	m.eco.moves = slices.DeleteFunc(m.eco.moves, func(move pendingMove) bool {
		for _, p := range m.eco.projects {
			if p.project.Ecosystem != move.eco || !slices.Contains(move.manifests, p.project.Manifest) {
				continue
			}
			if move.transitive {
				return false // no declaration says whether it is made
			}
			v := p.adapter.Versioning()
			for _, dep := range p.project.Dependencies {
				if !model.SamePackage(move.eco, dep.Name, move.name) {
					continue
				}
				if match, ok := v.Matches(dep.EffectiveSpec, move.version); !ok || !match {
					return true
				}
				if c, ok := v.Compare(dep.Resolved, move.version); ok && c >= 0 {
					return true
				}
				return false
			}
		}
		return true
	})
}
