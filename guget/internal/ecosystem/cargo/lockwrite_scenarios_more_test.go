package cargo

import "strings"

func init() { lockScenarios = append(lockScenarios, moreLockScenarios...) }

// featureCrates exercise features: defaults, dep: and weak features,
// optional dependencies a feature turns on, default-features = false.
var featureCrates = []lsCrate{
	crate("serde 1.0.0", "serde_derive =1.0.0 opt").with(map[string][]string{"default": {"std"}, "std": {}, "derive": {"serde_derive"}}),
	crate("serde_derive 1.0.0", "proc 1.0"),
	crate("proc 1.0.0"),
	crate("tokio 1.0.0", "mio ^0.8 opt", "bytes ^1 opt", "slab ^0.4 opt").with(map[string][]string{"full": {"dep:mio", "bytes?/std", "rt"}, "rt": {}, "slab": {"dep:slab"}}),
	crate("mio 0.8.0"),
	crate("bytes 1.0.0", "serde ^1 opt nodef").with(map[string][]string{"std": {}, "serde": {"dep:serde"}}),
	crate("slab 0.4.0"),
	crate("chrono 0.4.0", "time ^0.1 opt", "num ^0.2").with(map[string][]string{"default": {"clock"}, "clock": {"dep:time"}}),
	crate("time 0.1.0"),
	crate("num 0.2.0"),
	crate("regex 1.0.0"),
	crate("log 0.4.0"), crate("log 0.5.0 late"),
}

var moreLockScenarios = []lockScenario{
	{
		name:   "features-edit",
		crates: featureCrates,
		files: map[string]string{"Cargo.toml": pkgToml("app", "0.1.0", `
[dependencies]
serde = { version = "1", features = ["derive"] }
tokio = { version = "1", features = ["full"] }
chrono = { version = "0.4", default-features = false }
regex = { version = "1", optional = true }
log = "0.4"

[features]
extra = ["dep:regex"]
`)},
		edits: map[string]string{"Cargo.toml": pkgToml("app", "0.1.0", `
[dependencies]
serde = { version = "1", features = ["derive"] }
tokio = { version = "1", features = ["full"] }
chrono = { version = "0.4", default-features = false }
regex = { version = "1", optional = true }
log = "0.5.0"

[features]
extra = ["dep:regex"]
`)},
		moves: pin("log", "0.5.0"),
	},
	{
		name: "features-default-elsewhere",
		crates: append(append([]lsCrate{}, featureCrates...),
			crate("date 1.0.0", "chrono ^0.4"), crate("date 1.0.1 late", "chrono ^0.4", "tokio ^1 feat=slab")),
		files: map[string]string{"Cargo.toml": pkgToml("app", "0.1.0", `
[dependencies]
chrono = { version = "0.4", default-features = false }
date = "1"
tokio = "1"
`)},
		moves: refresh("date", "1.0.1"),
		cargo: precise("date@1.0.0", "1.0.1"),
	},
	{
		name: "two-versions",
		crates: []lsCrate{
			crate("rand 0.7.3", "rand_core ^0.5"), crate("rand 0.8.5", "rand_core ^0.6"),
			crate("rand_core 0.5.1"), crate("rand_core 0.6.0"), crate("rand_core 0.6.4 late"),
			crate("getrandom 0.1.0", "rand ^0.7"),
		},
		files: map[string]string{"Cargo.toml": pkgToml("app", "0.1.0", "\n[dependencies]\nrand = \"0.8\"\ngetrandom = \"0.1\"\n")},
		moves: refresh("rand_core", "0.6.4"),
		cargo: precise("rand_core@0.6.0", "0.6.4"),
	},
	{
		name: "kinds-and-targets",
		crates: []lsCrate{
			crate("cc 1.0.0"), crate("cc 1.0.5 late"),
			crate("winapi 0.3.0"), crate("libc 0.2.0"), crate("libc 0.2.9 late"),
			crate("criterion 0.5.0", "libc ^0.2", "plotters ^0.3 dev"),
			crate("plotters 0.3.0"),
			crate("mio 0.8.0", "libc ^0.2 target=cfg(unix)", "winapi ^0.3 target=cfg(windows)", "cc ^1 build"),
		},
		files: map[string]string{"Cargo.toml": pkgToml("app", "0.1.0", `
[dependencies]
mio = "0.8"

[dev-dependencies]
criterion = "0.5"

[build-dependencies]
cc = "1"

[target.'cfg(windows)'.dependencies]
winapi = "0.3"
`)},
		moves: refresh("libc", "0.2.9"),
		cargo: precise("libc@0.2.0", "0.2.9"),
	},
	{
		name: "workspace-inherited-edit",
		crates: []lsCrate{
			crate("serde 1.0.0", "serde_derive =1.0.0 opt").with(map[string][]string{"derive": {"serde_derive"}, "std": {}, "default": {"std"}}),
			crate("serde_derive 1.0.0"),
			crate("serde 2.0.0 late"),
			crate("anyhow 1.0.0"), crate("anyhow 1.0.9 late"),
		},
		files: map[string]string{
			"Cargo.toml":          "[workspace]\nmembers = [\"crates/*\"]\nresolver = \"2\"\n\n[workspace.dependencies]\nserde = { version = \"1\", features = [\"derive\"] }\nanyhow = \"1\"\n",
			"crates/b/Cargo.toml": pkgToml("b", "0.1.0", "\n[dependencies]\nserde = { workspace = true }\n"),
			"crates/a/Cargo.toml": pkgToml("a", "0.1.0", "\n[dependencies]\nb = { path = \"../b\", version = \"0.1\" }\nanyhow.workspace = true\n"),
		},
		edits: map[string]string{
			"Cargo.toml":          "[workspace]\nmembers = [\"crates/*\"]\nresolver = \"2\"\n\n[workspace.dependencies]\nserde = { version = \"2.0.0\" }\nanyhow = \"1\"\n",
			"crates/b/Cargo.toml": pkgToml("b", "0.2.0", "\n[dependencies]\nserde = { workspace = true }\n"),
			"crates/a/Cargo.toml": pkgToml("a", "0.1.0", "\n[dependencies]\nb = { path = \"../b\", version = \"0.2\" }\nanyhow.workspace = true\n"),
		},
		moves: pin("serde", "2.0.0"),
	},
	{
		name:   "workspace-root-package",
		crates: []lsCrate{crate("log 0.4.0"), crate("log 0.4.7 late"), crate("itoa 1.0.0"), crate("itoa 1.0.3 late")},
		files: map[string]string{
			"Cargo.toml":         pkgToml("root", "0.1.0", "\n[workspace]\nmembers = [\"util\"]\n\n[dependencies]\nutil = { path = \"util\" }\nlog = \"0.4\"\n"),
			"util/Cargo.toml":    pkgToml("util", "0.1.0", "\n[dependencies]\nlog = \"0.4\"\nhelper = { path = \"../helper\" }\n\n[dev-dependencies]\nitoa = \"1\"\n"),
			"helper/Cargo.toml":  pkgToml("helper", "0.1.0", "\n[dependencies]\nitoa = \"1\"\n"),
			"excluded/README.md": "",
		},
		moves: refresh("log", "0.4.7"),
		cargo: precise("log@0.4.0", "0.4.7"),
	},
	{
		name: "rust-version-fallback",
		crates: []lsCrate{
			crate("clap 3.0.0 rust=1.54"),
			crate("clap 4.0.0 late rust=1.60"), crate("clap 4.4.0 late rust=1.70"), crate("clap 4.5.0 late rust=1.74"),
			crate("clap_lex 0.5.0 late rust=1.70"),
		},
		files: map[string]string{"Cargo.toml": pkgToml("app", "0.1.0", "rust-version = \"1.70\"\n\n[dependencies]\nclap = \"3\"\n")},
		edits: map[string]string{"Cargo.toml": pkgToml("app", "0.1.0", "rust-version = \"1.70\"\n\n[dependencies]\nclap = \"4.0.0\"\n")},
		moves: pin("clap", "4.4.0"),
		env:   []string{fallbackEnv},
	},
	{
		// A manifest edit's cargo update weighs rust-version as the restore
		// does, though guget's environment does not ask for it.
		name: "rust-version-restore",
		crates: []lsCrate{
			crate("clap 3.0.0 rust=1.54"),
			crate("clap 4.0.0 late rust=1.60"), crate("clap 4.4.0 late rust=1.70"), crate("clap 4.5.0 late rust=1.74"),
			crate("clap_lex 0.5.0 late rust=1.70"),
		},
		files:      map[string]string{"Cargo.toml": pkgToml("app", "0.1.0", "rust-version = \"1.70\"\n\n[dependencies]\nclap = \"3\"\n")},
		edits:      map[string]string{"Cargo.toml": pkgToml("app", "0.1.0", "rust-version = \"1.70\"\n\n[dependencies]\nclap = \"4.0.0\"\n")},
		moves:      pin("clap", "4.4.0"),
		restoreEnv: []string{fallbackEnv},
	},
	{
		// cargo update --precise runs in guget's environment: rust-version
		// is not weighed for the new transitive dependency.
		name: "rust-version-precise-unweighed",
		crates: []lsCrate{
			crate("serde 1.0.1"), crate("serde 1.0.2 late", "itoa ^1"),
			crate("itoa 1.0.0 late rust=1.60"), crate("itoa 1.0.5 late rust=1.80"),
		},
		files: map[string]string{"Cargo.toml": pkgToml("app", "0.1.0", "rust-version = \"1.70\"\n\n[dependencies]\nserde = \"1\"\n")},
		moves: refresh("serde", "1.0.2"),
		cargo: precise("serde@1.0.1", "1.0.2"),
	},
	{
		name: "rust-version-resolver3",
		crates: []lsCrate{
			crate("clap 3.0.0 rust=1.54"),
			crate("clap 4.0.0 late rust=1.60"), crate("clap 4.4.0 late rust=1.80"), crate("clap 4.5.0 late rust=1.88"),
		},
		files: map[string]string{"Cargo.toml": strings.Replace(pkgToml("app", "0.1.0", "rust-version = \"1.85\"\n\n[dependencies]\nclap = \"3\"\n"), "2021", "2024", 1)},
		edits: map[string]string{"Cargo.toml": strings.Replace(pkgToml("app", "0.1.0", "rust-version = \"1.85\"\n\n[dependencies]\nclap = \"4.0.0\"\n"), "2021", "2024", 1)},
		moves: pin("clap", "4.4.0"),
	},
	{
		name: "rust-toolchain-unknown",
		crates: []lsCrate{
			crate("clap 3.0.0 rust=1.54"),
			crate("clap 4.0.0 late rust=1.60"), crate("clap 4.5.0 late rust=1.88"),
		},
		files:  map[string]string{"Cargo.toml": strings.Replace(pkgToml("app", "0.1.0", "\n[dependencies]\nclap = \"3\"\n"), "2021", "2024", 1)},
		edits:  map[string]string{"Cargo.toml": strings.Replace(pkgToml("app", "0.1.0", "\n[dependencies]\nclap = \"4.0.0\"\n"), "2021", "2024", 1)},
		moves:  pin("clap", "4.5.0"),
		refuse: "needs Rust 1.88",
	},
	{
		name:   "rust-toolchain-known-floor",
		crates: []lsCrate{crate("clap 3.0.0 rust=1.54"), crate("clap 4.0.0 late rust=1.60"), crate("clap 4.5.0 late rust=1.80")},
		files:  map[string]string{"Cargo.toml": strings.Replace(pkgToml("app", "0.1.0", "\n[dependencies]\nclap = \"3\"\n"), "2021", "2024", 1)},
		edits:  map[string]string{"Cargo.toml": strings.Replace(pkgToml("app", "0.1.0", "\n[dependencies]\nclap = \"4.0.0\"\n"), "2021", "2024", 1)},
		moves:  pin("clap", "4.5.0"),
	},
	{
		name:   "format-3-bumped",
		crates: []lsCrate{crate("log 0.4.0"), crate("log 0.4.7 late")},
		files:  map[string]string{"Cargo.toml": pkgToml("app", "0.1.0", "\n[dependencies]\nlog = \"0.4\"\n")},
		moves:  refresh("log", "0.4.7"),
		cargo:  precise("log@0.4.0", "0.4.7"),
		lock0:  func(s string) string { return strings.Replace(s, "version = 4", "version = 3", 1) },
	},
	{
		name:   "format-3-rust-version",
		crates: []lsCrate{crate("log 0.4.0"), crate("log 0.4.7 late")},
		files:  map[string]string{"Cargo.toml": pkgToml("app", "0.1.0", "rust-version = \"1.70\"\n\n[dependencies]\nlog = \"0.4\"\n")},
		moves:  refresh("log", "0.4.7"),
		cargo:  precise("log@0.4.0", "0.4.7"),
		env:    []string{fallbackEnv},
	},
	{
		name:   "format-2-bumped",
		crates: []lsCrate{crate("log 0.4.0"), crate("log 0.4.7 late")},
		files:  map[string]string{"Cargo.toml": pkgToml("app", "0.1.0", "\n[dependencies]\nlog = \"0.4\"\n")},
		moves:  refresh("log", "0.4.7"),
		cargo:  precise("log@0.4.0", "0.4.7"),
		lock0:  func(s string) string { return strings.Replace(s, "version = 4\n\n", "", 1) },
	},
	{
		name:   "crlf-rewritten",
		crates: []lsCrate{crate("log 0.4.0"), crate("log 0.4.7 late")},
		files:  map[string]string{"Cargo.toml": pkgToml("app", "0.1.0", "\n[dependencies]\nlog = \"0.4\"\n")},
		moves:  refresh("log", "0.4.7"),
		cargo:  precise("log@0.4.0", "0.4.7"),
		lock0:  func(s string) string { return strings.ReplaceAll(s, "\n", "\r\n") },
	},
	{
		name:   "crlf-unchanged",
		crates: []lsCrate{crate("log 0.4.0"), crate("log 0.4.7 late")},
		files:  map[string]string{"Cargo.toml": pkgToml("app", "0.1.0", "\n[dependencies]\nlog = \"0.4\"\n")},
		edits:  map[string]string{"Cargo.toml": pkgToml("app", "0.1.0", "\n[dependencies]\nlog = \"0.4.0\"\n")},
		moves:  pin("log", "0.4.0"),
		lock0:  func(s string) string { return strings.ReplaceAll(s, "\n", "\r\n") },
	},
	{
		name:   "comments-kept",
		crates: []lsCrate{crate("log 0.4.0"), crate("log 0.4.7 late")},
		files:  map[string]string{"Cargo.toml": pkgToml("app", "0.1.0", "\n[dependencies]\nlog = \"0.4\"\n")},
		moves:  refresh("log", "0.4.7"),
		cargo:  precise("log@0.4.0", "0.4.7"),
		lock0: func(s string) string {
			return strings.Replace(s, "manual editing.\n", "manual editing.\n# Kept by the team.\n", 1)
		},
	},
	{
		name: "yanked-kept",
		crates: []lsCrate{
			crate("serde 1.0.1 yankedlate"), crate("serde 1.0.2 late"),
			crate("log 0.4.0"), crate("log 0.5.0 late", "serde ^1"),
		},
		files: map[string]string{"Cargo.toml": pkgToml("app", "0.1.0", "\n[dependencies]\nserde = \"1\"\nlog = \"0.4\"\n")},
		edits: map[string]string{"Cargo.toml": pkgToml("app", "0.1.0", "\n[dependencies]\nserde = \"1\"\nlog = \"0.5.0\"\n")},
		moves: pin("log", "0.5.0"),
	},
	{
		name: "renamed",
		crates: []lsCrate{
			crate("serde_json 1.0.0"), crate("serde_json 1.0.5 late"),
			crate("wrap 1.0.0", "json ^1 pkg=serde_json"),
		},
		files: map[string]string{"Cargo.toml": pkgToml("app", "0.1.0", "\n[dependencies]\njs = { package = \"serde_json\", version = \"1\" }\nwrap = \"1\"\n")},
		moves: refresh("serde_json", "1.0.5"),
		cargo: precise("serde_json@1.0.0", "1.0.5"),
	},
	{
		name: "build-metadata",
		crates: []lsCrate{
			crate("zstd-sys 2.0.1+zstd.1.5.2 links=zstd"), crate("zstd-sys 2.0.9+zstd.1.5.5 late links=zstd"),
			crate("zstd 0.13.0", "zstd-sys ^2.0.1"),
		},
		files: map[string]string{"Cargo.toml": pkgToml("app", "0.1.0", "\n[dependencies]\nzstd = \"0.13\"\n")},
		moves: refresh("zstd-sys", "2.0.9+zstd.1.5.5"),
		cargo: precise("zstd-sys@2.0.1+zstd.1.5.2", "2.0.9+zstd.1.5.5"),
	},
	{
		name:   "alternate-registry",
		crates: []lsCrate{crate("log 0.4.0"), crate("log 0.4.7 late")},
		alt:    []lsCrate{crate("private 1.0.0", "log ^0.4 reg=crates-io"), crate("private 1.0.1 late", "log ^0.4.7 reg=crates-io")},
		files:  map[string]string{"Cargo.toml": pkgToml("app", "0.1.0", "\n[dependencies]\nprivate = { version = \"1\", registry = \"alt\" }\nlog = \"0.4\"\n")},
		moves:  refresh("private", "1.0.1"),
		cargo:  precise("private@1.0.0", "1.0.1"),
	},
	{
		name: "needs-backtracking",
		crates: []lsCrate{
			crate("a 1.0.0", "d ^1"), crate("b 1.0.0", "c ^1.0"), crate("b 1.1.0 late", "c ^1.1"),
			crate("c 1.0.0"), crate("c 1.1.0 late"), crate("c 1.2.0 late"),
			crate("d 1.0.0", "c =1.0.0"), crate("d 1.1.0 late", "c ^1.1"),
		},
		files:  map[string]string{"Cargo.toml": pkgToml("app", "0.1.0", "\n[dependencies]\na = \"1\"\nb = \"1\"\n")},
		edits:  map[string]string{"Cargo.toml": pkgToml("app", "0.1.0", "\n[dependencies]\na = \"1\"\nb = \"1.1.0\"\n")},
		moves:  pin("b", "1.1.0"),
		refuse: "backtracking",
	},
	{
		name:   "precise-outside-requirement",
		crates: []lsCrate{crate("rand 0.8.0", "rand_core ^0.6.2"), crate("rand_core 0.6.0"), crate("rand_core 0.6.2"), crate("rand_core 0.6.4 late")},
		files:  map[string]string{"Cargo.toml": pkgToml("app", "0.1.0", "\n[dependencies]\nrand = \"0.8\"\n")},
		moves:  refresh("rand_core", "0.6.0"),
		cargo:  precise("rand_core@0.6.2", "0.6.0"),
	},
	{
		name:   "patch-refused",
		crates: []lsCrate{crate("log 0.4.0"), crate("log 0.4.7 late")},
		files: map[string]string{
			"Cargo.toml":     pkgToml("app", "0.1.0", "\n[dependencies]\nlog = \"0.4\"\n\n[patch.crates-io]\nlog = { path = \"log\" }\n"),
			"log/Cargo.toml": pkgToml("log", "0.4.1", ""),
		},
		moves:  refresh("log", "0.4.1"),
		cargo:  []string{"update", "--workspace"},
		refuse: "[patch]",
	},
}
