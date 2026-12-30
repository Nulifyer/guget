package cargo

// The scenarios of a version picked by hand (v, update --version): the
// manifest edit's own resolution, then cargo update --precise.
func init() { lockScenarios = append(lockScenarios, pickedScenarios...) }

var pickedLogs = []lsCrate{crate("log 0.3.5"), crate("log 0.3.9"), crate("log 0.4.17"), crate("log 0.4.20"), crate("log 0.4.35")}

func logToml(name, version, extra string) string {
	return pkgToml(name, "0.1.0", "\n[dependencies]\nlog = \""+version+"\"\n"+extra)
}

var pickedScenarios = []lockScenario{
	{
		name:    "picked-lower-in-range",
		crates:  pickedLogs,
		files:   map[string]string{"Cargo.toml": logToml("app", "0.4", "")},
		edits:   map[string]string{"Cargo.toml": logToml("app", "0.4.20", "")},
		moves:   picked("log", "0.4.20"),
		precise: precise("log", "0.4.20"),
	},
	{
		name:    "picked-lower-below-range",
		crates:  pickedLogs,
		files:   map[string]string{"Cargo.toml": logToml("app", "0.4.20", "")},
		edits:   map[string]string{"Cargo.toml": logToml("app", "0.4.17", "")},
		moves:   picked("log", "0.4.17"),
		precise: precise("log", "0.4.17"),
	},
	{
		name:    "picked-lower-series",
		crates:  pickedLogs,
		files:   map[string]string{"Cargo.toml": logToml("app", "0.4.20", "")},
		edits:   map[string]string{"Cargo.toml": logToml("app", "0.3.5", "")},
		moves:   picked("log", "0.3.5"),
		precise: precise("log", "0.3.5"),
	},
	{
		name:    "picked-higher-not-the-newest",
		crates:  pickedLogs,
		files:   map[string]string{"Cargo.toml": logToml("app", "0.3.5", "")},
		edits:   map[string]string{"Cargo.toml": logToml("app", "0.4.20", "")},
		moves:   picked("log", "0.4.20"),
		precise: precise("log", "0.4.20"),
	},
	{
		name:    "picked-the-version-the-edit-locks",
		crates:  pickedLogs,
		files:   map[string]string{"Cargo.toml": logToml("app", "0.3.5", "")},
		edits:   map[string]string{"Cargo.toml": logToml("app", "0.4.35", "")},
		moves:   picked("log", "0.4.35"),
		precise: precise("log", "0.4.35"),
	},
	{
		name: "picked-lower-moves-transitive",
		crates: []lsCrate{
			crate("a 1.1.0", "b ~1.0", "old ^1"), crate("a 1.5.0", "b ^1.2", "new ^1"),
			crate("b 1.0.0"), crate("b 1.0.7"), crate("b 1.3.0"), crate("old 1.0.0"), crate("new 1.0.0", "b ^1"),
		},
		files:   map[string]string{"Cargo.toml": pkgToml("app", "0.1.0", "\n[dependencies]\na = \"1.2\"\n")},
		edits:   map[string]string{"Cargo.toml": pkgToml("app", "0.1.0", "\n[dependencies]\na = \"1.1.0\"\n")},
		moves:   picked("a", "1.1.0"),
		precise: precise("a", "1.1.0"),
	},
	{
		name:   "picked-lower-in-one-member",
		crates: pickedLogs,
		files: map[string]string{
			"Cargo.toml":   "[workspace]\nmembers = [\"a\", \"b\"]\nresolver = \"2\"\n",
			"a/Cargo.toml": logToml("a", "0.4.20", ""),
			"b/Cargo.toml": logToml("b", "0.4", ""),
		},
		edits:   map[string]string{"a/Cargo.toml": logToml("a", "0.4.17", "")},
		moves:   picked("log", "0.4.17"),
		precise: precise("log", "0.4.17"),
	},
	{
		name:   "picked-lower-another-member-needs-newer",
		crates: pickedLogs,
		files: map[string]string{
			"Cargo.toml":   "[workspace]\nmembers = [\"a\", \"b\"]\nresolver = \"2\"\n",
			"a/Cargo.toml": logToml("a", "0.4.20", ""),
			"b/Cargo.toml": logToml("b", "0.4.20", ""),
		},
		edits:   map[string]string{"a/Cargo.toml": logToml("a", "0.4.17", "")},
		moves:   picked("log", "0.4.17"),
		precise: precise("log", "0.4.17"),
		held:    "log stays at 0.4.35 in Cargo.lock: b needs 0.4.20",
	},
	{
		name:    "picked-lower-another-crate-needs-newer",
		crates:  append([]lsCrate{crate("lib 1.0.0", "log ^0.4.20")}, pickedLogs...),
		files:   map[string]string{"Cargo.toml": logToml("app", "0.4.20", "lib = \"1\"\n")},
		edits:   map[string]string{"Cargo.toml": logToml("app", "0.4.17", "lib = \"1\"\n")},
		moves:   picked("log", "0.4.17"),
		precise: precise("log", "0.4.17"),
		held:    "log stays at 0.4.35 in Cargo.lock: lib needs ^0.4.20",
	},
	{
		name:    "picked-higher-another-crate-needs-lower",
		crates:  append([]lsCrate{crate("lib 1.0.0", "log =0.4.17")}, pickedLogs...),
		files:   map[string]string{"Cargo.toml": logToml("app", "0.4.17", "lib = \"1\"\n")},
		edits:   map[string]string{"Cargo.toml": logToml("app", "0.4.20", "lib = \"1\"\n")},
		moves:   picked("log", "0.4.20"),
		precise: precise("log", "0.4.20"),
		refuse:  "no versions fit together",
	},
	{
		name:    "picked-lower-two-series",
		crates:  append([]lsCrate{crate("lib 1.0.0", "log ^0.3")}, pickedLogs...),
		files:   map[string]string{"Cargo.toml": logToml("app", "0.4.20", "lib = \"1\"\n")},
		edits:   map[string]string{"Cargo.toml": logToml("app", "0.4.17", "lib = \"1\"\n")},
		moves:   picked("log", "0.4.17"),
		precise: precise("log@0.4.35", "0.4.17"),
	},
}
