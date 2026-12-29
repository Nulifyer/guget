package model_test

import (
	"fmt"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/model"
)

// BenchmarkSettle settles 40 catalog entries that 200 projects use, with 300
// versions each: with nothing in the way, and with a package in every project
// that allows only the oldest few versions of one or of all of them. Run it with
//
//	go test ./internal/model -run '^$' -bench Settle -benchtime 3x
func BenchmarkSettle(b *testing.B) {
	const projects, entries, newest = 200, 40, 300
	var versions []string
	for i := newest; i >= 0; i-- {
		versions = append(versions, fmt.Sprintf("1.%d.0", i))
	}
	for _, tc := range []struct {
		name   string
		capped int
	}{{"uncapped", 0}, {"capped", entries}, {"one-capped", 1}} {
		b.Run(tc.name, func(b *testing.B) {
			needs := map[string]string{}
			for e := range tc.capped {
				for i := 5; i <= newest; i++ {
					needs[fmt.Sprintf("p%d 1.%d.0", e, i)] = fmt.Sprintf("host >=2.%d.0", i)
				}
			}
			a := needingAdapter{pastSpec(npmAdapter), needs}
			ws := &model.Workspace{}
			packages := make([][]model.Ref, entries)
			for n := range projects {
				var deps []offering
				for e := range entries {
					name := fmt.Sprintf("p%d", e)
					deps = append(deps, offer(name, "1.0.0", versions...).from("/w/catalog", ecosystem.ViaCatalog, name))
				}
				if tc.capped > 0 {
					deps = append(deps, offer("host", "1.0.0", "1.0.0"))
				}
				p := settleProject(a, fmt.Sprint("n", n), deps...)
				ws.Projects = append(ws.Projects, p)
				for e := range entries {
					packages[e] = append(packages[e], model.Ref{Project: p, Dep: e})
				}
			}
			for b.Loop() {
				model.Settle(ws, model.SettleRequest{EveryProject: true, Packages: packages})
			}
		})
	}
}
