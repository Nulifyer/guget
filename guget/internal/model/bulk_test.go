package model

import (
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	nugetversion "github.com/nulifyer/guget/internal/ecosystem/nuget/version"
)

func bulk(pkg, to string, projects []string, needs ...Blocker) BulkMove {
	return BulkMove{Ecosystem: ecosystem.NuGet, Versioning: nugetversion.Versioning{}, Package: pkg, To: to, Projects: projects, Needs: needs}
}

func need(project, name, minimum string) Blocker {
	return Blocker{Project: project, Name: name, Minimum: minimum}
}

func heldNames(moves []BulkMove, held []*Blocker) map[string]string {
	out := map[string]string{}
	for i, h := range held {
		if h != nil {
			out[moves[i].Package+"@"+moves[i].Projects[0]] = h.Name
		}
	}
	return out
}

// A need is met by a move of the same run in the same project, at or past
// the minimum; a shared entry meets it for every project it sets.
func TestSettleBulkCountsTheRunsOwnMoves(t *testing.T) {
	moves := []BulkMove{
		bulk("Core", "3.0.0", []string{"Web"}, need("Web", "cache", ">=3.0.0")),
		bulk("Cache", "3.0.0", []string{"Web"}),
		bulk("Core", "2.0.0", []string{"A6", "B8"}, need("A6", "Cache", ">=2.0.0"), need("B8", "Cache", ">=2.0.0")),
		bulk("Cache", "2.0.0", []string{"A6", "B8"}),
	}
	if held := heldNames(moves, SettleBulk(moves)); len(held) != 0 {
		t.Fatalf("held %v", held)
	}
}

// A move whose need the run does not meet waits, and so does every move
// that needed it, in that project only.
func TestSettleBulkHoldsBackInOneProjectOnly(t *testing.T) {
	moves := []BulkMove{
		// Locked keeps Cache where it is (an exact pin): Core waits, and Rel,
		// which needs Core, waits with it.
		bulk("Rel", "3.0.0", []string{"Locked"}, need("Locked", "Core", ">=3.0.0")),
		bulk("Core", "3.0.0", []string{"Locked"}, need("Locked", "Cache", ">=3.0.0")),
		// Web moves all three.
		bulk("Rel", "3.0.0", []string{"Web"}, need("Web", "Core", ">=3.0.0")),
		bulk("Core", "3.0.0", []string{"Web"}, need("Web", "Cache", ">=3.0.0")),
		bulk("Cache", "3.0.0", []string{"Web"}),
		// Too short a move does not meet a need, nor does a strict bound
		// at the version itself.
		bulk("Core", "2.0.0", []string{"Old"}, need("Old", "Cache", ">=2.5.0")),
		bulk("Cache", "2.0.0", []string{"Old"}),
		bulk("Rel", "2.0.0", []string{"Old"}, need("Old", "Cache", ">2.0.0")),
	}
	held := heldNames(moves, SettleBulk(moves))
	want := map[string]string{"Rel@Locked": "Core", "Core@Locked": "Cache", "Core@Old": "Cache", "Rel@Old": "Cache"}
	if len(held) != len(want) {
		t.Fatalf("held %v, want %v", held, want)
	}
	for k, v := range want {
		if held[k] != v {
			t.Fatalf("held %v, want %v", held, want)
		}
	}
}

// A move held back keeps the projects that reference its project from
// being left below it: Core waits in App for Cache, so Core stays at
// 1.0.0 in App, and Lib, which App references, keeps Core at 1.0.0 too,
// and so in turn does Base, which Lib references. Other, which no held
// project references, moves; so does Lib's move of a package App does not
// hold back.
func TestSettleBulkHoldsTheReferencesOfAHeldMove(t *testing.T) {
	core := func(project string, referencing ...string) BulkMove {
		m := bulk("Core", "2.0.0", []string{project})
		m.At, m.Referencing = "1.0.0", referencing
		return m
	}
	moves := []BulkMove{
		bulk("Core", "2.0.0", []string{"App"}, need("App", "Cache", ">=2.0.0")),
		core("Lib", "App"),
		core("Base", "Lib", "App"),
		core("Other"),
		bulk("Json", "2.0.0", []string{"Lib"}),
	}
	moves[0].At = "1.0.0"
	moves[4].At, moves[4].Referencing = "1.0.0", []string{"App"}
	got := SettleBulk(moves)
	held := heldNames(moves, got)
	if len(held) != 3 || held["Core@App"] != "Cache" || held["Core@Lib"] != "Core" || held["Core@Base"] != "Core" {
		t.Fatalf("held %v", held)
	}
	if b := got[1]; !b.Stays || b.Project != "App" || b.Requested != "1.0.0" {
		t.Fatalf("Lib's reason %+v", *b)
	}
}

// A project does not move past one that references it, also when that one
// moves to an older version, such as its property's, or does not move at all.
func TestSettleBulkHoldsWhatPassesAReferencingProject(t *testing.T) {
	lib := func(name, at string) BulkMove {
		m := bulk(name, "4.0.0", []string{"Lib"})
		m.At, m.Referencing, m.ReferencingAt = "1.0.0", []string{"App"}, []string{at}
		return m
	}
	moves := []BulkMove{lib("Core", "1.0.0"), bulk("Core", "2.0.0", []string{"App"}), lib("Json", "3.0.0"), lib("Log", "4.0.0"), lib("Other", "")}
	got := SettleBulk(moves)
	for i, want := range map[int]string{0: "2.0.0", 2: "3.0.0"} {
		if b := got[i]; b == nil || !b.Stays || b.Project != "App" || b.Requested != want {
			t.Errorf("%s in Lib: %+v, want it to stay for App at %s", moves[i].Package, b, want)
		}
	}
	for _, i := range []int{1, 3, 4} {
		if got[i] != nil {
			t.Errorf("%s in %s stays: %+v", moves[i].Package, moves[i].Projects[0], *got[i])
		}
	}
}

// A move that clashes with one going ahead stays, and what needs it stays
// with it; one that clashes with a move held back goes.
func TestSettleBulkHoldsBackAClash(t *testing.T) {
	clash := func(m BulkMove, with int) BulkMove {
		m.Clashes = append(m.Clashes, Clash{With: with, Why: Blocker{Name: "other", Limit: "limit"}})
		return m
	}
	moves := []BulkMove{
		bulk("Lint", "8.0.0", []string{"A"}),
		clash(bulk("Lang", "7.0.0", []string{"A"}), 0),
		bulk("Tool", "7.0.0", []string{"A"}, need("A", "Lang", ">=7.0.0")),
		clash(bulk("Free", "2.0.0", []string{"A"}), 2),
	}
	held := heldNames(moves, SettleBulk(moves))
	if len(held) != 2 || held["Lang@A"] != "other" || held["Tool@A"] != "Lang" {
		t.Fatalf("held %v", held)
	}
}
