package arbor

import "fmt"

func init() {
	scenarios = append(scenarios, strictScenarios...)
	for _, seed := range strictSeeds {
		sc := randomScenario(seed)
		sc.name, sc.strict = fmt.Sprintf("strict-%s", sc.name), true
		scenarios = append(scenarios, sc)
	}
}

// strictSeeds are random changes that npm installs without strict-peer-deps:
// with it the first twelve fail, and the others do not.
var strictSeeds = []uint64{5255, 5293, 5341, 5357, 5516, 5833, 6004, 6109, 6211, 6256, 6265, 6310, 5239, 5479, 5720, 5950}

// strictScenarios are changes under strict-peer-deps, with which npm fails
// over the peer of a package the project does not declare. Without it npm
// installs the first with a warning.
var strictScenarios = []scenario{
	{
		name: "strict-peer-of-an-undeclared-package",
		registry: []fakePackage{
			pkg("host", v("1.0.0", 0), v("2.0.0", 0)),
			pkg("framework", v("1.0.0", 0).with("plugin", "^1.0.0").peers("host", ">=1")),
			pkg("plugin", v("1.0.0", 0).peers("host", "^1.0.0")),
		},
		pkg:    `{"name":"app","version":"1.0.0","dependencies":{"framework":"^1.0.0","host":"^1.0.0"}}`,
		after:  `{"name":"app","version":"1.0.0","dependencies":{"framework":"^1.0.0","host":"^2.0.0"}}`,
		strict: true,
	},
	{
		name: "strict-peer-below-its-dependent",
		registry: []fakePackage{
			pkg("host", v("1.0.0", 0), v("2.0.0", 0)),
			pkg("framework", v("1.0.0", 0).with("plugin", "^1.0.0")),
			pkg("plugin", v("1.0.0", 0).peers("host", "^1.0.0")),
		},
		pkg:    `{"name":"app","version":"1.0.0","dependencies":{"framework":"^1.0.0","host":"^1.0.0"}}`,
		after:  `{"name":"app","version":"1.0.0","dependencies":{"framework":"^1.0.0","host":"^2.0.0"}}`,
		strict: true,
	},
	{
		name: "strict-peer-met-by-a-newer-version",
		registry: []fakePackage{
			pkg("host", v("1.0.0", 0), v("2.0.0", 0)),
			pkg("framework", v("1.0.0", 0).with("plugin", "^1.0.0").peers("host", ">=1")),
			pkg("plugin", v("1.0.0", 0).peers("host", "^1.0.0"), v("1.1.0", 1).peers("host", "^1.0.0 || ^2.0.0")),
		},
		pkg:    `{"name":"app","version":"1.0.0","dependencies":{"framework":"^1.0.0","host":"^1.0.0"}}`,
		after:  `{"name":"app","version":"1.0.0","dependencies":{"framework":"^1.0.0","host":"^2.0.0"}}`,
		strict: true,
	},
}
