package cargo

import "strings"

// A separate workspace (fuzz/) that depends on the crate above it by path,
// after an edit of that crate's own Cargo.toml: guget writes fuzz/Cargo.lock
// as the restore's cargo update --workspace there leaves it, with nothing
// moved (Project.LockIncludes).

func init() { lockScenarios = append(lockScenarios, dependentLockScenarios...) }

func dependentCrates() []lsCrate {
	return []lsCrate{
		crate("log 0.3.0"), crate("log 0.3.9 late"), crate("log 0.4.0"), crate("log 0.4.5 late"),
		crate("itoa 1.0.0"), crate("itoa 1.0.3 late"),
		crate("anyhow 1.0.0"), crate("anyhow 1.0.2 late"),
		crate("clap 3.0.0 rust=1.54"), crate("clap 4.0.0 late rust=1.60"), crate("clap 4.5.0 late rust=1.88"),
	}
}

// parentToml is the crate fuzz/ tests, with deps as its [dependencies].
func parentToml(deps string) string {
	return pkgToml("app", "0.1.0", "\n[dependencies]\n"+deps+"\n[dev-dependencies]\nitoa = \"1\"\n")
}

const dependentFuzz = "[package]\nname = \"app-fuzz\"\nversion = \"0.0.0\"\nedition = \"2021\"\npublish = false\n\n[workspace]\nmembers = [\".\"]\n\n[dependencies]\napp = { path = \"..\" }\nanyhow = \"1\"\n"

var dependentLockScenarios = []lockScenario{
	{
		// The parent's requirement moves past what fuzz/Cargo.lock has.
		name:    "dependent-version",
		crates:  dependentCrates(),
		files:   map[string]string{"Cargo.toml": parentToml("log = \"0.3\"\n"), "fuzz/Cargo.toml": dependentFuzz},
		edits:   map[string]string{"Cargo.toml": parentToml("log = \"0.4\"\n")},
		lockDir: "fuzz",
	},
	{
		name:    "dependent-add",
		crates:  dependentCrates(),
		files:   map[string]string{"Cargo.toml": parentToml("log = \"0.3\"\n"), "fuzz/Cargo.toml": dependentFuzz},
		edits:   map[string]string{"Cargo.toml": parentToml("log = \"0.3\"\nitoa = \"1\"\n")},
		lockDir: "fuzz",
	},
	{
		name:    "dependent-remove",
		crates:  dependentCrates(),
		files:   map[string]string{"Cargo.toml": parentToml("log = \"0.3\"\nitoa = \"1\"\n"), "fuzz/Cargo.toml": dependentFuzz},
		edits:   map[string]string{"Cargo.toml": parentToml("itoa = \"1\"\n")},
		lockDir: "fuzz",
	},
	{
		// fuzz/ depends on a second path crate, which keeps its log 0.3
		// while the parent's moves to 0.4.
		name:   "dependent-two-path",
		crates: dependentCrates(),
		files: map[string]string{
			"Cargo.toml":      parentToml("log = \"0.3\"\n"),
			"util/Cargo.toml": pkgToml("util", "0.1.0", "\n[dependencies]\nlog = \"0.3\"\n"),
			"fuzz/Cargo.toml": strings.Replace(dependentFuzz, "anyhow = \"1\"\n", "anyhow = \"1\"\nutil = { path = \"../util\" }\n", 1),
		},
		edits:   map[string]string{"Cargo.toml": parentToml("log = \"0.4\"\n")},
		lockDir: "fuzz",
	},
	{
		// fuzz/ is edition 2024 with no rust-version: Cargo weighs its own
		// toolchain's Rust, which guget does not know.
		name:   "dependent-toolchain-unknown",
		crates: dependentCrates(),
		files: map[string]string{
			"Cargo.toml":      parentToml("clap = \"3\"\n"),
			"fuzz/Cargo.toml": strings.Replace(dependentFuzz, "2021", "2024", 1),
		},
		edits:   map[string]string{"Cargo.toml": parentToml("clap = \"4.0.0\"\n")},
		lockDir: "fuzz",
		refuse:  "clap 4.5.0 needs Rust 1.88; set rust-version so guget knows the toolchain",
	},
}
