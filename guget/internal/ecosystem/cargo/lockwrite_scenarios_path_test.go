package cargo

// Path packages that are not members of the lockfile's workspace: a fuzz
// or example workspace that depends on the crate above it, a package
// without [workspace], and an excluded folder. Cargo lists them in
// Cargo.lock without a source and resolves them without their
// dev-dependencies.

func init() { lockScenarios = append(lockScenarios, pathLockScenarios...) }

func pathCrates() []lsCrate {
	return []lsCrate{
		crate("log 0.4.0"), crate("log 0.4.5 late"), crate("log 0.4.7 late"),
		crate("itoa 1.0.0"), crate("itoa 1.0.3 late"),
		crate("anyhow 1.0.0"), crate("anyhow 1.0.2 late"),
		crate("serde 1.0.0"), crate("serde 1.0.4 late"),
	}
}

// appToml is a crate with a dev-dependency and an optional one, as the
// crate a fuzz workspace tests.
func appToml(log string) string {
	return pkgToml("app", "0.1.0", "\n[dependencies]\nlog = \""+log+"\"\nserde = { version = \"1\", optional = true }\n\n[dev-dependencies]\nitoa = \"1\"\n")
}

const fuzzToml = "[package]\nname = \"app-fuzz\"\nversion = \"0.0.0\"\nedition = \"2021\"\npublish = false\n\n[workspace]\nmembers = [\".\"]\n\n[dependencies]\napp = { path = \"..\", features = [\"serde\"] }\nanyhow = \"1\"\n"

var pathLockScenarios = []lockScenario{
	{
		name:    "path-outside-precise",
		crates:  pathCrates(),
		files:   map[string]string{"Cargo.toml": appToml("0.4"), "fuzz/Cargo.toml": fuzzToml},
		lockDir: "fuzz",
		moves:   refresh("log", "0.4.7"),
		cargo:   precise("log@0.4.0", "0.4.7"),
	},
	{
		name:    "path-outside-edit",
		crates:  pathCrates(),
		files:   map[string]string{"Cargo.toml": appToml("0.4"), "fuzz/Cargo.toml": fuzzToml},
		edits:   map[string]string{"Cargo.toml": appToml("0.4.5")},
		lockDir: "fuzz",
		moves:   pin("log", "0.4.5"),
	},
	{
		name:   "path-no-workspace",
		crates: pathCrates(),
		files: map[string]string{
			"Cargo.toml":      pkgToml("app", "0.1.0", "\n[dependencies]\nutil = { path = \"util\" }\nanyhow = \"1\"\n"),
			"util/Cargo.toml": pkgToml("util", "0.1.0", "\n[dependencies]\nlog = \"0.4\"\n\n[dev-dependencies]\nitoa = \"1\"\n"),
		},
		edits: map[string]string{"util/Cargo.toml": pkgToml("util", "0.1.0", "\n[dependencies]\nlog = \"0.4\"\nserde = \"1.0.4\"\n\n[dev-dependencies]\nitoa = \"1\"\n")},
		moves: pin("serde", "1.0.4"),
	},
	{
		name:   "path-excluded",
		crates: pathCrates(),
		files: map[string]string{
			"Cargo.toml":            "[workspace]\nmembers = [\"crates/a\"]\nexclude = [\"vendored/b\"]\nresolver = \"2\"\n",
			"crates/a/Cargo.toml":   pkgToml("a", "0.1.0", "\n[dependencies]\nb = { path = \"../../vendored/b\" }\nanyhow = \"1\"\n"),
			"vendored/b/Cargo.toml": pkgToml("b", "0.1.0", "\n[dependencies]\nlog = \"0.4\"\n\n[dev-dependencies]\nitoa = \"1\"\n"),
		},
		moves: refresh("anyhow", "1.0.2"),
		cargo: precise("anyhow@1.0.0", "1.0.2"),
	},
	{
		// The crate the fuzz workspace tests takes its version and a
		// dependency from its own workspace.
		name:   "path-outside-inherits",
		crates: pathCrates(),
		files: map[string]string{
			"Cargo.toml":          "[workspace]\nmembers = [\"app\"]\n\n[workspace.package]\nversion = \"0.3.0\"\n\n[workspace.dependencies]\nlog = \"0.4\"\nserde = { version = \"1\", default-features = false }\n",
			"app/Cargo.toml":      "[package]\nname = \"app\"\nversion.workspace = true\nedition = \"2021\"\n\n[dependencies]\nlog.workspace = true\nserde = { workspace = true, optional = true }\n\n[dev-dependencies]\nitoa = \"1\"\n",
			"app/fuzz/Cargo.toml": "[package]\nname = \"app-fuzz\"\nversion = \"0.0.0\"\nedition = \"2021\"\n\n[workspace]\n\n[dependencies]\napp = { path = \"..\", features = [\"serde\"] }\n",
		},
		lockDir: "app/fuzz",
		moves:   refresh("log", "0.4.7"),
		cargo:   precise("log@0.4.0", "0.4.7"),
	},
}
