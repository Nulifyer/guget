package pypi

import (
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// pdmGroupScenario is a lockScenario whose first lock takes lockArgs
// (pdm lock --prod, -G dev): a pdm.lock of some of the project's groups.
type pdmGroupScenario struct {
	lockScenario
	lockArgs []string
}

func pdmGroupScenarios() []pdmGroupScenario {
	b := lockBase()
	// A name PDM sorts between requests and requests[socks].
	b["requests-leaf"] = []lockRelease{{version: "1.0"}}
	newer := stage1(b, map[string][]lockRelease{
		"idna":      {{version: "3.8", day: 70}},
		"certifi":   {{version: "2024.6.2", day: 72}},
		"packaging": {{version: "24.1"}},
	})
	two := []map[string][]lockRelease{b, newer}
	groups := func(deps []string, dev, lint, web string) string {
		s := pdmDeps(deps...)
		if web != "" {
			s += "\n[project.optional-dependencies]\nweb = [" + web + "]\n"
		}
		s += "\n[dependency-groups]\ndev = [" + dev + "]\n"
		if lint != "" {
			s += "lint = [" + lint + "]\n"
		}
		return s
	}
	prod := []string{"--prod"}
	pin := func(name, v string) []ecosystem.LockMove { return []ecosystem.LockMove{{Name: name, Version: v}} }
	sc := func(name string, args []string, manifest, after string, moves []ecosystem.LockMove, refuse string) pdmGroupScenario {
		return pdmGroupScenario{lockScenario{name: name, stages: two, manifest: manifest, after: after, moves: moves, refuse: refuse}, args}
	}
	return []pdmGroupScenario{
		sc("prod lock move inside range", prod, groups([]string{"certifi>=2024,<2025", "rich>=13"}, `"pytest>=8"`, "", ""), "",
			[]ecosystem.LockMove{{Name: "certifi", Version: "2024.6.2", Refresh: true}}, ""),
		sc("prod lock edit past range", prod, groups([]string{"idna>=3.6,<3.8", "rich>=13"}, `"pytest>=8"`, "", ""),
			groups([]string{"idna>=3.8,<4", "rich>=13"}, `"pytest>=8"`, "", ""), pin("idna", "3.8"), ""),
		sc("prod lock add a leaf", prod, groups([]string{"rich>=13"}, `"pytest>=8"`, "", ""),
			groups([]string{"rich>=13", "certifi>=2024"}, `"pytest>=8"`, "", ""), pin("certifi", "2024.6.2"), ""),
		sc("prod lock add to a dev group", prod, groups([]string{"rich>=13"}, `"mdurl>=0.1"`, "", ""),
			groups([]string{"rich>=13"}, `"mdurl>=0.1", "packaging>=23"`, "", ""), pin("packaging", "24.1"), ""),
		sc("prod lock edit a dev group", prod, groups([]string{"rich>=13"}, `"pytest>=8,<9"`, "", ""),
			groups([]string{"rich>=13"}, `"pytest>=8.0.0,<9"`, "", ""), nil, ""),
		sc("prod lock remove a dependency", prod, groups([]string{"click", "rich>=13"}, `"pytest>=8"`, "", ""),
			groups([]string{"rich>=13"}, `"pytest>=8"`, "", ""), nil, ""),
		sc("one dev group locked add to another", []string{"-G", "dev"}, groups([]string{"rich>=13"}, `"mdurl>=0.1"`, `"click"`, ""),
			groups([]string{"rich>=13"}, `"mdurl>=0.1"`, `"click", "packaging>=23"`, ""), pin("packaging", "24.1"), ""),
		sc("one dev group locked add to it", []string{"-G", "dev"}, groups([]string{"rich>=13"}, `"mdurl>=0.1"`, `"click"`, ""),
			groups([]string{"rich>=13"}, `"mdurl>=0.1", "packaging>=23"`, `"click"`, ""), pin("packaging", "24.1"), ""),
		sc("add between a package and its extras", nil, groups([]string{"requests[socks]>=2"}, `"mdurl>=0.1"`, "", ""),
			groups([]string{"requests[socks]>=2", "requests-leaf>=1"}, `"mdurl>=0.1"`, "", ""), pin("requests-leaf", "1.0"), ""),
		sc("extras not locked edit one", nil, groups([]string{"rich>=13"}, `"mdurl>=0.1"`, "", `"requests>=2"`),
			groups([]string{"rich>=13"}, `"mdurl>=0.1"`, "", `"requests>=2.31"`), nil, ""),
		sc("extras not locked edit a dependency", nil, groups([]string{"idna>=3.6,<3.8"}, `"mdurl>=0.1"`, "", `"requests>=2"`),
			groups([]string{"idna>=3.8,<4"}, `"mdurl>=0.1"`, "", `"requests>=2"`), pin("idna", "3.8"), ""),
		sc("locked group removed", []string{"-G", "lint"}, groups([]string{"rich>=13"}, `"mdurl>=0.1"`, `"click"`, ""),
			groups([]string{"rich>=13"}, `"mdurl>=0.1"`, "", ""), nil, "pdm.lock needs a full resolution: its groups change"),
	}
}

// TestPDMGroupLockScenarios replays each recorded PDM run on a lockfile
// of some groups.
func TestPDMGroupLockScenarios(t *testing.T) {
	for _, sc := range pdmGroupScenarios() {
		t.Run(sc.name, func(t *testing.T) { replayFixedScenario(t, "pdm", "pdm.lock", sc.lockScenario) })
	}
}
