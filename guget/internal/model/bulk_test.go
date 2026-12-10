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
