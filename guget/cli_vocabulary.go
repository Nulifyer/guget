package main

import (
	"fmt"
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
	{Name: "audit", Verb: "list", Args: []string{"--vulnerable"}},
	{Name: "info", Verb: "show"},
	{Name: "upgrade", Verb: "update"},
	{Name: "uninstall", Verb: "remove"},
	{Name: "rm", Verb: "remove"},
	{Name: "install", Verb: "restore",
		Hint: "guget install is guget restore: it makes projects ready to build, as dotnet restore, npm install, or uv sync do. To add a package, run guget add PACKAGE --file MANIFEST."},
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

// aliasSummary is the aliases paragraph of guget help.
func aliasSummary() string {
	parts := make([]string, len(cliAliases))
	for i, alias := range cliAliases {
		parts[i] = alias.Name + " = " + strings.Join(append([]string{alias.Verb}, alias.Args...), " ")
	}
	return "Aliases for words from other package managers: " + strings.Join(parts, ", ") + "."
}

// aliasHelp is the Aliases line of a verb's help, or "".
func aliasHelp(verb string) string {
	aliases := aliasesOf(verb)
	if len(aliases) == 0 {
		return ""
	}
	parts := make([]string, len(aliases))
	for i, alias := range aliases {
		parts[i] = alias.Name
		if len(alias.Args) > 0 {
			parts[i] += " (" + verb + " " + strings.Join(alias.Args, " ") + ")"
		}
	}
	return "Aliases: " + strings.Join(parts, ", ") + "."
}

// ecosystemHelpRow says what a verb does in one ecosystem, with the
// commands Guget runs or the native command it stands in for.
type ecosystemHelpRow struct {
	Ecosystem string
	Text      string
}

// ecosystemHelpWidth is the ecosystem column of help tables.
const ecosystemHelpWidth = 12

// verbEcosystemHelp is each verb's per-ecosystem table. The commands named
// for restore are the ones the adapters' Restore methods build; keep them
// in step.
var verbEcosystemHelp = map[string][]ecosystemHelpRow{
	"list": {
		{"NuGet", "PackageReference items of .csproj, .fsproj, and .vbproj projects, with Directory.Packages.props and Directory.Build.props; MSBuild evaluation through dotnet when a value needs it. Transitive packages, T and why read the project.assets.json restore writes, and list falls back to dotnet package list --include-transitive without it (both need a restore). Like dotnet package list."},
		{"npm", "package.json and its lockfile (package-lock.json, pnpm-lock.yaml, yarn.lock, bun.lock). Like npm ls --depth=0."},
		{"LibMan", "libman.json libraries. LibMan has no lockfile and no transitive packages."},
		{"Go", "go.mod require lines; transitive packages from go mod graph. Like go list -m all."},
		{"Cargo", "Cargo.toml and Cargo.lock. Like cargo tree --depth 1."},
		{"Python", "pyproject.toml, requirements files, and uv.lock, poetry.lock, pdm.lock, or a compiled requirements.txt. Like pip list."},
		{"Maven/Gradle", "pom.xml, build.gradle(.kts), and version catalogs; transitive packages from gradle.lockfile, mvn dependency:tree, or gradle dependencies."},
	},
	"show": {
		{"NuGet", "every PackageReference, PackageVersion, GlobalPackageReference, and PackageDownload of PACKAGE; --versions asks the project's NuGet sources."},
		{"npm", "every package.json declaration of PACKAGE; --versions asks the registry .npmrc names. Like npm view PACKAGE versions."},
		{"LibMan", "every libman.json library named PACKAGE; --versions asks its provider (cdnjs, jsDelivr, unpkg)."},
		{"Go", "every go.mod require of the module; --versions asks GOPROXY. Like go list -m -versions."},
		{"Cargo", "every Cargo.toml declaration of the crate; --versions asks its registry. Like cargo info."},
		{"Python", "every declaration of the distribution; --versions asks the configured index. Like pip index versions."},
		{"Maven/Gradle", "every declaration of group:artifact; --versions asks the build's repositories."},
	},
	"why": {
		{"NuGet", "the paths to PACKAGE in each project, from the project.assets.json restore writes (needs a restore), naming the target frameworks when their paths differ. Like dotnet nuget why."},
		{"npm", "paths from the lockfile. Like npm explain, pnpm why, or yarn why."},
		{"LibMan", "libraries have no dependencies: a library is always direct."},
		{"Go", "paths from go mod graph. Like go mod why -m."},
		{"Cargo", "paths from Cargo.lock. Like cargo tree --invert."},
		{"Python", "paths from uv.lock, poetry.lock, pdm.lock, or a compiled requirements.txt. Without a lockfile there is no path. Like uv tree --invert."},
		{"Maven/Gradle", "paths from gradle.lockfile, mvn dependency:tree, or gradle dependencies. Like mvn dependency:tree -Dincludes=."},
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
		{"NuGet", "a PackageReference in the project; under central package management, a PackageVersion in Directory.Packages.props too. Like dotnet package add."},
		{"npm", "a package.json entry with npm's ^ save prefix, then the lockfile-only update: npm install --package-lock-only --ignore-scripts --no-audit --no-fund, pnpm install --lockfile-only, yarn install --mode=update-lockfile, or bun install --lockfile-only. Like npm install PACKAGE, without installing it."},
		{"LibMan", "a libman.json library. Like libman install."},
		{"Go", "a go.mod require line, then go mod tidy and go get MODULE@VERSION for go.sum. Like go get MODULE@VERSION."},
		{"Cargo", "a Cargo.toml dependency, then cargo update --workspace for Cargo.lock. Like cargo add."},
		{"Python", "a pyproject.toml or requirements entry in the project's style, then uv lock, poetry lock, pdm lock --update-reuse, or the recorded pip-compile command. Like uv add --no-sync or poetry add --lock."},
		{"Maven/Gradle", "a pom.xml dependency, or a build.gradle line and version catalog entry. gradle.lockfile waits for restore."},
	},
	"update": {
		{"NuGet", "the Version where it is owned: the project file, Directory.Packages.props, or the MSBuild property that holds it. Like dotnet package update."},
		{"npm", "the package.json range, keeping its style (^1.2.3 becomes ^2.0.0), or the pnpm catalog entry. Like npm install PACKAGE@VERSION."},
		{"LibMan", "the library@version in libman.json."},
		{"Go", "the go.mod require line. Like go get MODULE@VERSION."},
		{"Cargo", "the Cargo.toml requirement, or the workspace dependency it inherits. Like cargo add CRATE@VERSION."},
		{"Python", "the specifier in pyproject.toml or the requirements file."},
		{"Maven/Gradle", "the version in pom.xml or the property it uses, build.gradle, or the version catalog. gradle.lockfile waits for restore."},
	},
	"remove": {
		{"NuGet", "the PackageReference; a central PackageVersion other projects still use stays. Like dotnet package remove."},
		{"npm", "the package.json entry, then the lockfile-only update that add names. Like npm uninstall, without touching node_modules."},
		{"LibMan", "the libman.json library. Like libman uninstall."},
		{"Go", "the go.mod require line, then go mod tidy for go.sum. Like go get MODULE@none."},
		{"Cargo", "the Cargo.toml dependency, then cargo update --workspace. Like cargo remove."},
		{"Python", "the pyproject.toml or requirements entry, then the lock command add names. Like uv remove --no-sync or poetry remove --lock."},
		{"Maven/Gradle", "the pom.xml dependency or build.gradle line; a catalog entry or property other declarations use stays."},
	},
	"restore": {
		{"NuGet", "dotnet restore for each project, with --force-evaluate when a locked packages.lock.json must be regenerated."},
		{"npm", "npm install --no-audit --no-fund, pnpm install, yarn install, or bun install, once at a workspace root: it fills node_modules, updates the lockfile when the manifests changed, and runs the packages' install scripts. A Deno project has no restore."},
		{"LibMan", "libman restore, which downloads the library files; LibMan keeps no lockfile."},
		{"Go", "go mod tidy, go get for a newly added module the code does not import yet, then go mod download, which fills the module cache; go mod vendor or go work vendor instead when the module vendors. No code runs."},
		{"Cargo", "cargo update --workspace, then cargo fetch, which downloads the crates without building them: no build script runs."},
		{"Python", "uv sync (--all-packages in a workspace), poetry install (--no-root when Poetry finds no package for the project), or pdm install: each locks if needed and syncs the project's environment, building packages and running their build scripts. A project with requirements files only gets its lockfile update: pip-compile or uv pip compile for requirements.in, with the options in the compiled file's header."},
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

// ecosystemHelp renders verb's per-ecosystem table, or "".
func ecosystemHelp(verb string) string {
	rows := verbEcosystemHelp[verb]
	if len(rows) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("In each ecosystem:\n")
	indent := 2 + ecosystemHelpWidth + 2
	for _, row := range rows {
		lines := wrapText(row.Text, 78-indent)
		for i, line := range lines {
			label := ""
			if i == 0 {
				label = row.Ecosystem
			}
			fmt.Fprintf(&b, "  %-*s  %s\n", ecosystemHelpWidth, label, line)
		}
	}
	return b.String()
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
	{Keys: "u/U", Label: "update/all projects", Verb: "update", Means: "update to the update target (selected project / the selected package in all projects)"},
	{Keys: "a/A", Label: "stable/all projects", Verb: "update", Means: "update to the latest stable version (selected project / the selected package in all projects)"},
	{Keys: "^u/^a", Label: "update shown", Verb: "update", Means: "update every outdated package shown, after one confirmation, to the update target / the latest stable version"},
	{Keys: "d", Label: "remove", Verb: "remove", Means: "removes the selected reference"},
	{Keys: "r/R", Label: "restore/all", Verb: "restore", Means: "restore the selected project / every project with its package manager, as the restore help table says"},
	{Keys: "/", Label: "add", Verb: "add", Means: "searches the sources and adds a package"},
	{Keys: "s", Label: "sources", Verb: "sources", Means: "shows every source"},
	{Keys: "T", Label: "deps", Verb: "why", Means: "shows the project's transitive packages"},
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

// tuiHelp is the "In the TUI" line of verb's help, or "".
func tuiHelp(verb string) string {
	var parts []string
	for _, action := range tuiActions {
		if action.Verb == verb {
			parts = append(parts, action.Keys+" "+action.Means)
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return "In the TUI: " + strings.Join(parts, "; ") + "."
}
