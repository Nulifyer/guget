package model_test

import (
	"strings"
	"testing"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/model"
)

// The status sort lists a package an update waits for (a blocker) just
// above the first row that needs it, keeping priority order otherwise;
// cycles and missing rows leave the order alone.
func TestStatusSortListsADependencyBeforeTheRowsThatNeedIt(t *testing.T) {
	type spec struct {
		name       string
		vulnerable bool
		current    bool // up to date: no update
		needs      []string
	}
	tests := []struct {
		name     string
		rows     []spec
		reversed bool
		want     string
	}{
		{name: "no requirements keep priority then name", rows: []spec{{name: "C"}, {name: "B", vulnerable: true}, {name: "A"}, {name: "D", current: true}}, want: "B A C D"},
		{name: "dependency before its dependent", rows: []spec{{name: "A", vulnerable: true, needs: []string{"C"}}, {name: "B"}, {name: "C"}}, want: "C A B"},
		{name: "before the first of several dependents", rows: []spec{{name: "A"}, {name: "B", needs: []string{"z"}}, {name: "C", needs: []string{"Z"}}, {name: "Z"}}, want: "A Z B C"},
		{name: "dependency already above stays", rows: []spec{{name: "A"}, {name: "B", needs: []string{"A"}}, {name: "C"}}, want: "A B C"},
		{name: "chain", rows: []spec{{name: "A", vulnerable: true, needs: []string{"B"}}, {name: "B", needs: []string{"C"}}, {name: "C", needs: []string{"D"}}, {name: "D"}, {name: "E", vulnerable: true}}, want: "D C B A E"},
		{name: "several dependencies in requirement order", rows: []spec{{name: "A", needs: []string{"D", "C"}}, {name: "B"}, {name: "C"}, {name: "D"}}, want: "D C A B"},
		{name: "cycle keeps priority order", rows: []spec{{name: "A", needs: []string{"B"}}, {name: "B", needs: []string{"A"}}, {name: "C"}}, want: "A B C"},
		{name: "longer cycle and self requirement", rows: []spec{{name: "A", needs: []string{"A", "C"}}, {name: "B", needs: []string{"A"}}, {name: "C", needs: []string{"B"}}}, want: "A B C"},
		{name: "cycle members still follow an outside dependency", rows: []spec{{name: "A", needs: []string{"B", "D"}}, {name: "B", needs: []string{"A"}}, {name: "C"}, {name: "D"}}, want: "D A B C"},
		{name: "missing dependency row", rows: []spec{{name: "A", vulnerable: true, needs: []string{"Transitive"}}, {name: "B"}}, want: "A B"},
		{name: "dependency with no update stays", rows: []spec{{name: "A", needs: []string{"C"}}, {name: "B"}, {name: "C", current: true}}, want: "A B C"},
		{name: "reversed keeps the dependency first", rows: []spec{{name: "A", vulnerable: true, needs: []string{"C"}}, {name: "B"}, {name: "C"}, {name: "D", current: true}}, reversed: true, want: "D C B A"},
		{name: "reversed hoists a dependency from below", rows: []spec{{name: "A"}, {name: "B", needs: []string{"A"}}, {name: "C"}}, reversed: true, want: "C A B"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rows := make([]model.Row, len(tt.rows))
			for i, s := range tt.rows {
				r := model.Row{Ecosystem: ecosystem.NuGet, Name: s.name, Current: "1.0.0", Target: "2.0.0", Update: "2.0.0", Dep: ecosystem.Dependency{Source: npmjs}}
				r.Offer.Latest = "2.0.0"
				if s.current {
					r.Target, r.Update, r.Offer.Latest = "1.0.0", "", "1.0.0"
				}
				if s.vulnerable {
					r.Advisories = []ecosystem.Advisory{{ID: "GHSA-1"}}
				}
				for _, id := range s.needs {
					r.Blockers = append(r.Blockers, model.Blocker{Name: id, Minimum: ">=2.0.0"})
				}
				rows[i] = r
			}
			done := make(chan string, 1)
			go func() {
				model.Sort(rows, model.SortStatus, !tt.reversed)
				names := make([]string, len(rows))
				for i, row := range rows {
					names[i] = row.Name
				}
				done <- strings.Join(names, " ")
			}()
			select {
			case got := <-done:
				if got != tt.want {
					t.Fatalf("order = %s, want %s", got, tt.want)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("the sort did not finish")
			}
		})
	}
}
