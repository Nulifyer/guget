package pnpmlock

// The scenarios real pnpm is recorded on (oracle_integration_test.go) and
// the writer is compared with (scenarios_compare_test.go).

func app(deps string) string {
	return `{"name":"app","version":"1.0.0","dependencies":{` + deps + `}}` + "\n"
}

var baseRegistry = []fakePackage{
	pkg("a", ver("1.0.0", "b", "^1.0.0"), ver("1.1.0", "b", "^1.1.0"), ver("1.2.0", "b", "^1.1.0", "d", "^1.0.0").at(1),
		ver("2.0.0", "c", "^1.0.0").at(1)),
	pkg("b", ver("1.0.0"), ver("1.1.0"), ver("1.2.0").at(1)),
	pkg("c", ver("1.0.0", "d", "^1.0.0"), ver("1.1.0", "d", "^1.0.0").at(1)),
	pkg("d", ver("1.0.0"), ver("1.0.1").at(1)),
	pkg("e", ver("1.0.0", "b", "^1.0.0")),
}

var scenarios = []scenario{
	{
		name:     "in-range-pin",
		registry: baseRegistry,
		files:    map[string]string{"package.json": app(`"a":"^1.0.0","e":"^1.0.0"`)},
		command:  []string{"add", "a@1.2.0"},
		pins:     map[string]string{"a": "1.2.0"},
	},
	{
		name:     "past-range-pin",
		registry: baseRegistry,
		files:    map[string]string{"package.json": app(`"a":"^1.0.0","e":"^1.0.0"`)},
		command:  []string{"add", "a@2.0.0"},
		pins:     map[string]string{"a": "2.0.0"},
	},
	{
		name:     "past-range-install",
		registry: baseRegistry,
		files:    map[string]string{"package.json": app(`"a":"^1.0.0","e":"^1.0.0"`)},
		after:    map[string]string{"package.json": app(`"a":"^2.0.0","e":"^1.0.0"`)},
		pins:     map[string]string{"a": "2.0.0"},
	},
	{
		name:     "add",
		registry: baseRegistry,
		files:    map[string]string{"package.json": app(`"a":"^1.0.0"`)},
		command:  []string{"add", "c@1.1.0"},
		pins:     map[string]string{"c": "1.1.0"},
	},
	{
		name:     "add-reuses-locked",
		registry: baseRegistry,
		files:    map[string]string{"package.json": app(`"a":"^1.0.0"`)},
		command:  []string{"add", "e@1.0.0"},
		pins:     map[string]string{"e": "1.0.0"},
	},
	{
		name:     "remove",
		registry: baseRegistry,
		files:    map[string]string{"package.json": app(`"a":"^1.0.0","c":"^1.0.0","e":"^1.0.0"`)},
		after:    map[string]string{"package.json": app(`"a":"^1.0.0","e":"^1.0.0"`)},
	},
	{
		name:     "remove-shared",
		registry: baseRegistry,
		files:    map[string]string{"package.json": app(`"a":"^1.0.0","b":"^1.0.0","e":"^1.0.0"`)},
		after:    map[string]string{"package.json": app(`"a":"^1.0.0","e":"^1.0.0"`)},
	},
	{
		name:     "dedupe-to-direct",
		registry: baseRegistry,
		files:    map[string]string{"package.json": app(`"b":"^1.0.0","e":"^1.0.0"`)},
		command:  []string{"add", "b@1.2.0"},
		pins:     map[string]string{"b": "1.2.0"},
	},
	{
		name:     "dev-and-optional",
		registry: baseRegistry,
		files: map[string]string{"package.json": `{"name":"app","version":"1.0.0","dependencies":{"e":"^1.0.0"},` +
			`"devDependencies":{"a":"^1.0.0"},"optionalDependencies":{"c":"^1.0.0"}}` + "\n"},
		command: []string{"add", "-D", "a@2.0.0"},
		pins:    map[string]string{"a": "2.0.0"},
	},
}
