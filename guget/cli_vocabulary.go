package main

import (
	"strings"
)

// This file is the vocabulary registry. Guget's own verbs are canonical
// (registered with registerCLIVerb); the words people bring from other
// package managers are aliases of those verbs, never separate commands. The
// CLI router, help, and the TUI's footer labels all read from here, so one
// action has one name, one set of aliases, and one description everywhere.

// cliAlias is a word another package manager uses for one of Guget's verbs.
// Running it runs Verb with Args placed before the user's own arguments.
type cliAlias struct {
	Name string
	Verb string
	Args []string
	// Hint is added to a usage error, for a habit the alias does not carry
	// over (npm install PACKAGE adds a package; guget install restores).
	Hint string
}

var cliAliases = []cliAlias{
	{Name: "ls", Verb: "list"},
	{Name: "outdated", Verb: "list", Args: []string{"--outdated"}},
	{Name: "audit", Verb: "list", Args: []string{"--vulnerable", "--include-transitive"}},
	{Name: "info", Verb: "show"},
	{Name: "upgrade", Verb: "update"},
	{Name: "uninstall", Verb: "remove"},
	{Name: "rm", Verb: "remove"},
	{Name: "install", Verb: "restore",
		Hint: "guget install is guget restore: it makes projects ready to build, as dotnet restore, npm install, or uv sync do. To add a package, run guget add PACKAGE."},
}

func lookupCLIAlias(name string) *cliAlias {
	for i := range cliAliases {
		if strings.EqualFold(cliAliases[i].Name, name) {
			return &cliAliases[i]
		}
	}
	return nil
}

// aliasesOf lists the aliases of verb, in registry order.
func aliasesOf(verb string) []cliAlias {
	var out []cliAlias
	for _, alias := range cliAliases {
		if alias.Verb == verb {
			out = append(out, alias)
		}
	}
	return out
}

// resolveCLIAlias rewrites argv whose first word is an alias into the verb
// it stands for. Other argv is returned unchanged with a nil alias.
func resolveCLIAlias(argv []string) ([]string, *cliAlias) {
	if len(argv) == 0 || lookupCLIVerb(argv[0]) != nil {
		return argv, nil
	}
	alias := lookupCLIAlias(argv[0])
	if alias == nil {
		return argv, nil
	}
	out := make([]string, 0, len(argv)+len(alias.Args))
	out = append(out, alias.Verb)
	out = append(out, alias.Args...)
	out = append(out, argv[1:]...)
	return out, alias
}

// cliVerbAndAliasNames are the canonical verbs, then every alias: what
// guget help COMMAND accepts.
func cliVerbAndAliasNames() []string {
	names := cliVerbNames()
	for _, alias := range cliAliases {
		names = append(names, alias.Name)
	}
	return names
}

// aliasHelp is the Aliases section of a verb's help, or "".
func aliasHelp(verb string) string {
	aliases := aliasesOf(verb)
	parts := make([]string, len(aliases))
	for i, alias := range aliases {
		parts[i] = alias.Name
		if len(alias.Args) > 0 {
			parts[i] += " (" + verb + " " + strings.Join(alias.Args, " ") + ")"
		}
	}
	return strings.Join(parts, ", ")
}

// ecosystemHelpRow says what a verb does in one ecosystem, with the
// commands Guget runs or the native command it stands in for.
type ecosystemHelpRow struct {
	Ecosystem string
	Text      string
}

// verbEcosystemHelp is each verb's per-ecosystem table. The commands named
// for restore are the ones the adapters' Restore methods build; keep them
// in step.
var verbEcosystemHelp = map[string][]ecosystemHelpRow{
	"list": {
		{"NuGet", "PackageReference items of .csproj, .fsproj, and .vbproj projects, with Directory.Packages.props, Directory.Build.props, and the MSBuild SDK packages they use, read without running dotnet; and the packages.config beside a project. Transitive packages come from the project.assets.json restore writes, or guget resolves them. Like dotnet package list."},
		{"npm", "package.json and its lockfile (package-lock.json, pnpm-lock.yaml, yarn.lock, bun.lock). Like npm ls --depth=0."},
		{"LibMan", "libman.json libraries. LibMan has no lockfile and no transitive packages."},
		{"Go", "go.mod require lines; transitive packages from the module graph, which guget builds from go.mod files as go mod graph does. Like go list -m all."},
		{"Cargo", "Cargo.toml and Cargo.lock. Like cargo tree --depth 1."},
		{"Python", "pyproject.toml, requirements files, and uv.lock, poetry.lock, pdm.lock, or a compiled requirements.txt. Like pip list."},
		{"Maven/Gradle", "pom.xml, build.gradle(.kts), and version catalogs; transitive packages from gradle.lockfile, or a graph guget builds from POM files and the build script."},
	},
	"show": {
		{"NuGet", "every PackageReference, PackageVersion, GlobalPackageReference, PackageDownload, and packages.config entry of PACKAGE; --versions asks the project's NuGet sources."},
		{"npm", "every package.json declaration of PACKAGE; --versions asks the registry .npmrc names. Like npm view PACKAGE versions."},
		{"LibMan", "every libman.json library named PACKAGE; --versions asks its provider (cdnjs, jsDelivr, unpkg)."},
		{"Go", "every go.mod require of the module; --versions asks GOPROXY. Like go list -m -versions."},
		{"Cargo", "every Cargo.toml declaration of the crate; --versions asks its registry. Like cargo info."},
		{"Python", "every declaration of the distribution; --versions asks the configured index. Like pip index versions."},
		{"Maven/Gradle", "every declaration of group:artifact; --versions asks the build's repositories."},
	},
	"why": {
		{"NuGet", "the paths to PACKAGE in each project, from the project.assets.json restore writes, or resolved by guget, naming the target frameworks when their paths differ. Like dotnet nuget why."},
		{"npm", "paths from the lockfile. Like npm explain, pnpm why, or yarn why."},
		{"LibMan", "libraries have no dependencies: a library is always direct."},
		{"Go", "paths from the module graph, built from go.mod files. Like go mod why -m."},
		{"Cargo", "paths from Cargo.lock. Like cargo tree --invert."},
		{"Python", "paths from uv.lock, poetry.lock, pdm.lock, or a compiled requirements.txt. Like uv tree --invert."},
		{"Maven/Gradle", "paths from POM files, or from gradle.lockfile and the build script. Like mvn dependency:tree -Dincludes=."},
	},
	"search": {
		{"NuGet", "the search service of each HTTP source in NuGet.Config. Like dotnet package search."},
		{"npm", "the search API of the registry .npmrc names. Like npm search."},
		{"LibMan", "cdnjs's search, or the npm registry's search for jsDelivr and unpkg."},
		{"Go", "pkg.go.dev; a private module path (GOPRIVATE, GONOPROXY, GONOSUMDB) is looked up only through GOPROXY."},
		{"Cargo", "the search API of crates.io or the configured registry. Like cargo search."},
		{"Python", "PyPI has no search: QUERY is looked up as an exact name on the configured index."},
		{"Maven/Gradle", "Maven Central search, or group:artifact looked up in the build's repositories."},
	},
	"add": {
		{"NuGet", "a PackageReference in the project; under central package management, a PackageVersion in Directory.Packages.props too. Like dotnet package add. In a packages.config project, what update writes there, like Install-Package in Visual Studio."},
		{"npm", "a package.json entry with npm's ^ save prefix, and the lockfile where guget can write it. Like npm install PACKAGE, without installing it."},
		{"LibMan", "a libman.json library. Like libman install."},
		{"Go", "a go.mod require line, and go.sum where guget can write it; for a module no code imports yet, only --restore does. Like go get MODULE@VERSION."},
		{"Cargo", "a Cargo.toml dependency, and Cargo.lock where guget can write it. Like cargo add."},
		{"Python", "a pyproject.toml or requirements entry in the project's style, and the lockfile where guget can write it. Like uv add --no-sync."},
		{"Maven/Gradle", "a pom.xml dependency, or a build.gradle line and version catalog entry, and gradle.lockfile where guget can write it."},
	},
	"update": {
		{"NuGet", "the Version where it is owned: the project file, Directory.Packages.props, or the MSBuild property that holds it. Like dotnet package update. In a packages.config project, that file, the project's References and Imports, and the package's content files, like nuget.exe update."},
		{"npm", "the package.json range, keeping its style (^1.2.3 becomes ^2.0.0), or the pnpm catalog entry. Like npm install PACKAGE@VERSION."},
		{"LibMan", "the library@version in libman.json."},
		{"Go", "the go.mod require line. Like go get MODULE@VERSION."},
		{"Cargo", "the Cargo.toml requirement, or the workspace dependency it inherits. Like cargo add CRATE@VERSION."},
		{"Python", "the specifier in pyproject.toml or the requirements file."},
		{"Maven/Gradle", "the version in pom.xml or the property it uses, build.gradle, or the version catalog, and gradle.lockfile where guget can write it."},
	},
	"remove": {
		{"NuGet", "the PackageReference; a central PackageVersion other projects still use stays. Like dotnet package remove. In a packages.config project, what add and update wrote there, like Uninstall-Package in Visual Studio."},
		{"npm", "the package.json entry, and the lockfile where guget can write it. Like npm uninstall, without touching node_modules."},
		{"LibMan", "the libman.json library. Like libman uninstall."},
		{"Go", "the go.mod require line, and go.sum where guget can write it. Like go get MODULE@none."},
		{"Cargo", "the Cargo.toml dependency, and Cargo.lock where guget can write it. Like cargo remove."},
		{"Python", "the pyproject.toml or requirements entry, and the lockfile where guget can write it. Like uv remove --no-sync."},
		{"Maven/Gradle", "the pom.xml dependency or build.gradle line; a catalog entry or property other declarations use stays."},
	},
	"restore": {
		{"NuGet", "dotnet restore for each project, with --force-evaluate when a locked packages.lock.json must be regenerated. It does not restore packages.config."},
		{"npm", "npm install --no-audit --no-fund, pnpm install, yarn install, or bun install, once at a workspace root: it fills node_modules, updates the lockfile when the manifests changed, and runs the packages' install scripts. A Deno project has no restore."},
		{"LibMan", "libman restore, which downloads the library files; LibMan keeps no lockfile."},
		{"Go", "go mod tidy, go get for a newly added module the code does not import yet, then go mod download, which fills the module cache; go mod vendor or go work vendor instead when the module vendors. No code runs."},
		{"Cargo", "cargo update --workspace, then cargo fetch, which downloads the crates without building them: no build script runs."},
		{"Python", "uv sync (--all-packages in a workspace), poetry lock then poetry install (--no-root when Poetry finds no package for the project), or pdm install: each locks if needed and syncs the project's environment, building packages and running their build scripts. A project with requirements files only gets its lockfile update: pip-compile or uv pip compile for requirements.in, with the options in the compiled file's header."},
		{"Maven/Gradle", "gradle dependencies --write-locks, or --update-locks for the changed packages, when the build keeps lockfiles. Maven keeps no lockfile, so nothing runs."},
	},
	"sources": {
		{"NuGet", "packageSources and packageSourceMapping from every NuGet.Config that applies. Like dotnet nuget list source."},
		{"npm", "registries and @scope registries from .npmrc. Like npm config get registry."},
		{"LibMan", "the providers libman.json names: cdnjs, jsDelivr, unpkg."},
		{"Go", "GOPROXY, with GOPRIVATE, GONOPROXY, and GONOSUMDB scopes. Like go env GOPROXY."},
		{"Cargo", "crates.io and the registries in .cargo/config.toml."},
		{"Python", "the index and extra indexes from pip.conf, uv, Poetry, or PDM configuration."},
		{"Maven/Gradle", "the repositories in pom.xml, settings.xml, and the Gradle build."},
	},
}

// ecosystemHelp is verb's per-ecosystem table.
func ecosystemHelp(verb string) []helpRow {
	var rows []helpRow
	for _, row := range verbEcosystemHelp[verb] {
		rows = append(rows, helpRow{Term: row.Ecosystem, Text: row.Text})
	}
	return rows
}

// tuiAction is a TUI key pair that does what a CLI verb does. The footers
// show Keys and Label; the verb's help names the keys.
type tuiAction struct {
	Keys  string
	Label string
	Verb  string
	Means string
}

// tuiActions are the TUI keys with a CLI verb, in the order verb help
// lists them.
var tuiActions = []tuiAction{
	{Keys: "u/U", Label: "update/all", Verb: "update", Means: "update to the update target (selected project / the selected package in all projects)"},
	{Keys: "^u", Label: "all packages", Verb: "update", Means: "update every outdated package shown, after one confirmation, to the update target"},
	{Keys: "d", Label: "remove", Verb: "remove", Means: "remove the selected reference"},
	{Keys: "r/R", Label: "restore/all", Verb: "restore", Means: "restore the selected project / every project with its package manager, as the restore help table says"},
	{Keys: "/", Label: "add", Verb: "add", Means: "search the sources and add a package"},
	{Keys: "s", Label: "sources", Verb: "sources", Means: "show every source"},
	{Keys: "T", Label: "deps", Verb: "graph", Means: "show the package graph: the selected project's, or every project's on All Projects"},
}

// tuiActionKey is the footer entry of the action with these keys.
func tuiActionKey(keys string) kv {
	for _, action := range tuiActions {
		if action.Keys == keys {
			return kv{action.Keys, action.Label}
		}
	}
	panic("no TUI action for keys " + keys)
}

// tuiHelp is the "In the TUI" table of verb's help: the keys that do
// what the verb does.
func tuiHelp(verb string) []helpRow {
	var rows []helpRow
	for _, action := range tuiActions {
		if action.Verb == verb {
			rows = append(rows, helpRow{Term: action.Keys, Text: action.Means})
		}
	}
	return rows
}
