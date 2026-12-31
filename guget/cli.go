package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/nulifyer/guget/internal/atomicfile"
	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/fetch"
	"github.com/nulifyer/guget/internal/ecosystem/nuget"
	nugetconfig "github.com/nulifyer/guget/internal/ecosystem/nuget/config"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/feed"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/projectedit"
	nugetversion "github.com/nulifyer/guget/internal/ecosystem/nuget/version"
	"github.com/nulifyer/guget/internal/logging"
	"github.com/nulifyer/guget/internal/model"
	"github.com/nulifyer/guget/internal/selfupdate"
	"github.com/nulifyer/guget/internal/timing"
	"github.com/nulifyer/guget/internal/toolrun"
	"github.com/nulifyer/guget/internal/updates"
)

type ExitCode int

const (
	ExitSuccess     ExitCode = 0
	ExitUsage       ExitCode = 1
	ExitWorkspace   ExitCode = 2
	ExitSource      ExitCode = 3
	ExitRefused     ExitCode = 4
	ExitWrite       ExitCode = 5
	ExitRestore     ExitCode = 6
	ExitPartial     ExitCode = 7
	ExitTimeout     ExitCode = 124
	ExitInterrupted ExitCode = 130
)

// Built-in verbs. Each spec is the single owner of its command's contract.
func init() {
	registerCLIVerb(cliVerbSpec{
		Name: "list", Order: 10, Group: verbGroupInspect, Summary: "list the packages every project in the workspace uses",
		Description: "List the packages of every discovered project in each ecosystem the ecosystems setting turns on: NuGet (one row per project, package, and target framework), npm (npm, bun, pnpm, yarn), LibMan, Go, Cargo, Python (uv, Poetry, PDM, pip), and Maven/Gradle. Other ecosystems are read from manifests and lockfiles directly, without their package managers.",
		Flags: joinFlags(workspaceFlags(), []cliFlagSpec{
			flagEcosystem,
			{Name: "framework", Value: "TFM", Repeatable: true, Description: "only NuGet rows for this target framework; other ecosystems have none, so their rows are left out"},
			{Name: "direct", Description: "only direct references"},
			{Name: "include-transitive", Description: "add transitive packages: from the restore or lockfile, or resolved by guget when that is missing or out of date"},
			{Name: "outdated", Description: "only rows with an update target under the update-target policy; fetches metadata"},
			{Name: "vulnerable", Description: "only rows whose version has known vulnerabilities; fetches metadata"},
			{Name: "deprecated", Description: "only rows whose version is deprecated; fetches metadata"},
			{Name: "metadata", Description: "fetch package metadata from the sources to fill the update, vulnerability, and deprecation fields of every row"},
			flagUpdateTarget,
			flagInteractiveSignIn,
		}, outputFlags(), []cliFlagSpec{timeoutFlag("")}, tailFlags()),
		Topics: []helpTopic{
			{"Combining filters", "--outdated, --vulnerable, and --deprecated combine as any of: a row is listed when it has any selected problem."},
			{"Outdated rows", "--outdated lists rows with an update target.\n" +
				"  NuGet\tthe newest version the update-target policy allows for the project's frameworks\n" +
				"  other ecosystems\tthe version u writes in the TUI: the newest the project's platform can use (engines.node, rust-version, requires-python, go line, Java release), past the declared range if need be (Go stays on the module's major), or the latest under the stable policy"},
			{"Vulnerabilities", "Vulnerabilities follow NuGet audit: each NuGet project's NuGetAudit, NuGetAuditLevel, and NuGetAuditSuppress apply. The vulnerability data of the <auditSources> in NuGet.Config (or of the package sources when there are none) adds to what the sources' package metadata reports."},
		},
		Exits: []helpRow{
			{Term: "3", Text: "every source failed"},
			{Term: "7", Text: "some data could not be produced, for example when MSBuild evaluation, restore metadata, or some package metadata or vulnerability data is missing; warnings say what"},
			exitTimeout("fetching metadata"),
		},
		Row: func(*cliInvocation) any { return cliPackageRow{} },
		Run: (*cliRuntime).runList,
	})
	registerCLIVerb(cliVerbSpec{
		Name: "show", Order: 20, Group: verbGroupInspect, Summary: "show one package across projects",
		Description: "Show every reference to PACKAGE in the workspace, in every ecosystem that declares it. An unreferenced package is not an error: the result is empty and a warning says so.",
		Positionals: []cliPositionalSpec{{Name: "PACKAGE"}},
		Flags: joinFlags(workspaceFlags(), []cliFlagSpec{
			flagEcosystem,
			{Name: "framework", Value: "TFM", Repeatable: true, Description: "only NuGet rows for this target framework; other ecosystems have none, so their rows are left out"},
			{Name: "direct", Description: "only direct references"},
			{Name: "include-transitive", Description: "add transitive packages: from the restore or lockfile, or resolved by guget when that is missing or out of date"},
			{Name: "versions", Description: "also list the versions the sources of the declaring projects publish, newest first; fetches metadata"},
			flagInteractiveSignIn,
		}, outputFlags(), []cliFlagSpec{timeoutFlag("")}, tailFlags()),
		Topics: []helpTopic{{"Output", "With --versions, table, TSV, jsonl, and templates print one row per published version instead of one per reference. The JSON document has both, in packages and versions."}},
		Row: func(inv *cliInvocation) any {
			if inv.args.bools["versions"] {
				return versionRow{}
			}
			return cliPackageRow{}
		},
		Run: (*cliRuntime).runList,
	})
	registerCLIVerb(cliVerbSpec{
		Name: "sources", Order: 30, Group: verbGroupInspect, Summary: "show the package sources and registries the workspace uses",
		Description: "Show the NuGet sources and package source mapping patterns that apply to the workspace, and the registries the projects of other ecosystems use, with the scope each serves (an npm scope, GOPRIVATE, a Cargo registry).",
		Flags:       joinFlags(workspaceFlags(), []cliFlagSpec{flagEcosystem}, outputFlags(), []cliFlagSpec{timeoutFlag("")}, tailFlags()),
		Topics:      []helpTopic{{"Credentials", "Credentials are never shown: URLs are redacted, and authenticated says only whether Guget found credentials."}},
		Row:         func(*cliInvocation) any { return sourceRow{} },
		Run:         (*cliRuntime).runSources,
	})
	registerCLIVerb(cliVerbSpec{
		Name: "search", Order: 40, Group: verbGroupInspect, Summary: "search the workspace's package sources",
		Description: "Search for QUERY in the registries of one ecosystem: the workspace's HTTP NuGet sources, or those its projects of another ecosystem use. --ecosystem chooses it.",
		Positionals: []cliPositionalSpec{{Name: "QUERY"}},
		Flags: joinFlags(workspaceFlags(), []cliFlagSpec{
			flagEcosystem,
			{Name: "source", Value: "NAME", Repeatable: true, Description: "search only this configured NuGet source, or this source of an ecosystem whose manifest names one (a LibMan provider such as unpkg, a Cargo registry such as crates-io); see guget sources"},
			{Name: "prerelease", Description: "include NuGet prerelease versions; on by default when the update-target setting is compatible"},
			flagInteractiveSignIn,
		}, outputFlags(), []cliFlagSpec{timeoutFlag("30s")}, tailFlags()),
		Topics: []helpTopic{
			{"Which ecosystem is searched", "--ecosystem names it. Without it, search covers the ecosystem the workspace has projects of, and NuGet when there are no projects. With a .NET project in the workspace directory itself, only the projects in that directory count. A QUERY that can only be one ecosystem's package goes to that one: @scope/name to npm, or to LibMan where a libman.json and no npm project is here, packageid:NAME and what package source mapping makes a private NuGet package to NuGet, group:artifact to Maven, and a module path such as example.com/mod to Go. With no project here for it, it is refused. When that leaves several ecosystems, search asks which on a terminal. Otherwise, or with --format json or jsonl, it exits 4 and lists them, in the JSON document's couldSearch too. --source without --ecosystem names a source of the ecosystem QUERY goes to by its form, and otherwise a NuGet source when there are .NET projects."},
			{"Results", "  NuGet\tversion is the newest stable version, or the newest version with --prerelease. downloads and verified are what the source reports (nuget.org reports both) and null when it reports nothing. Local and UNC NuGet sources support restore only and are skipped with a warning.\n" +
				"  Python\tPyPI has no search service: QUERY is looked up as an exact package name, and the result is that package or nothing.\n" +
				"  Go\tGo searches pkg.go.dev, except that a QUERY matching GOPRIVATE, GONOSUMDB, or GONOPROXY is looked up as an exact module path through the configured proxies and never sent to pkg.go.dev."},
		},
		Exits: []helpRow{
			{Term: "3", Text: "every searched source failed"},
			{Term: "4", Text: "the workspace has projects of several ecosystems and neither --ecosystem nor an answer chose one; or QUERY is a name of an ecosystem with no project here, or a private NuGet package's, and --ecosystem searches anyway"},
			{Term: "7", Text: "some sources failed and the results come from the rest"},
		},
		Row: func(*cliInvocation) any { return searchRow{} },
		Run: (*cliRuntime).runSearch,
	})
	registerCLIVerb(mutationVerbSpec("add", 50))
	registerCLIVerb(mutationVerbSpec("update", 60))
	registerCLIVerb(mutationVerbSpec("remove", 70))
	registerCLIVerb(cliVerbSpec{
		Name: "restore", Order: 80, Group: verbGroupChange, Summary: "make projects ready to build, as dotnet restore and npm install do",
		Description: "Make every project ready to build with its own package manager, as r and R do in the TUI. Workspace members share one run at their root. A failure does not stop the others. --file restores some projects only.",
		Topics: []helpTopic{{"What runs", "  .NET\tdotnet restore\n" +
			"  npm, Python\tnpm, pnpm, Yarn, or Bun install, and uv sync, poetry install, or pdm install, which also run the packages' install scripts and builds\n" +
			"  Cargo, Go\tcargo fetch and go mod download, after the lockfile update\n" +
			"  LibMan\tlibman restore\n" +
			"The table under \"In each ecosystem\" lists each ecosystem's commands in full."}},
		Exits: []helpRow{{Term: "6", Text: "a restore failed"}, {Term: "7", Text: "a manifest to restore could not be read; the other projects were restored"}},
		Flags: joinFlags(workspaceFlags(), []cliFlagSpec{
			flagEcosystem,
			{Name: "file", Value: "PROJECT", Kind: valueFile, Repeatable: true, Description: "restore this project: its name, folder, or manifest, relative to --project"},
			{Name: "all", Description: "restore every project guget can (the default)"},
			{Name: "interactive", Description: "let dotnet prompt for package-source authentication"},
		}, outputFlags(), []cliFlagSpec{timeoutFlag("")}, tailFlags()),
		Validate: func(inv *cliInvocation) error {
			return inv.defaultScope()
		},
		Row: func(*cliInvocation) any { return restoreRow{} },
		Run: (*cliRuntime).runRestore,
	})
	registerCLIVerb(cliVerbSpec{
		Name: "completion", Order: 90, Group: verbGroupOther, Summary: "emit completion for bash, zsh, or fish",
		Description: "Print a shell completion script. Completion covers commands, each command's flags, and flag values with fixed choices.",
		Positionals: []cliPositionalSpec{{Name: "SHELL", Kind: valueChoice, Choices: completionShells}},
		Flags:       tailFlags(),
		Topics:      []helpTopic{{"Loading it", "  bash\tsource <(guget completion bash)\n  zsh\tsource <(guget completion zsh)\n  fish\tguget completion fish | source"}},
		Run:         (*cliRuntime).runCompletion,
	})
	registerCLIVerb(cliVerbSpec{
		Name: "self-update", Order: 100, Group: verbGroupOther, Summary: "update the Guget executable (--check to inspect only)",
		Description: "Replace this Guget executable with the latest stable release. A pre-release build, such as 2.0.0-rc.1, follows pre-releases until it reaches a stable release; --prerelease makes a stable build follow them too.",
		Flags: joinFlags([]cliFlagSpec{
			{Name: "check", Description: "report whether a newer release exists without installing it"},
			{Name: "prerelease", Description: "move to the newest release, pre-releases included (a pre-release build does already)"},
		}, tailFlags()),
		Run: func(r *cliRuntime, ctx context.Context, inv *cliInvocation) ExitCode {
			return r.runSelfUpdateWith(ctx, inv, selfupdate.New(version, nil), os.Executable)
		},
	})
	registerCLIVerb(cliVerbSpec{
		Name: "version", Order: 110, Group: verbGroupOther, Summary: "print the Guget version",
		Flags: tailFlags(),
		Run: func(r *cliRuntime, _ context.Context, _ *cliInvocation) ExitCode {
			fmt.Fprintln(r.stdout, versionString())
			return ExitSuccess
		},
	})
	registerCLIVerb(cliVerbSpec{
		Name: "help", Order: 120, Group: verbGroupOther, Summary: "show help for Guget or one command",
		Positionals: []cliPositionalSpec{{Name: "COMMAND", Optional: true, Kind: valueChoice, ChoicesFunc: cliVerbAndAliasNames}},
		Flags:       tailFlags(),
		Run:         (*cliRuntime).runHelp,
	})
}

// mutationLockfileNote is what add, update, and remove do to lockfiles,
// as the TUI's edits do.
var mutationLockfileTopic = helpTopic{"Lockfiles", "Without --restore, guget runs no package manager: it edits manifests and writes each edited project's existing lockfile as the tool would, and never creates one. A lockfile it cannot write that way is left to restore, with a warning that says why; it stays behind until a restore, and the JSON's lockfilesBehind lists it. In such a lockfile, an update inside the declared range (npm update, cargo update --precise, uv lock --upgrade-package) is the tool's own move, so without --restore it writes nothing and exits 0, and lockfilesBehind names the command that makes it. --version writes the version named into the declaration too; one the declaration says already, which only such a lockfile could hold, is refused with exit 4.\n" +
	"With --restore, guget runs each edited project's restore once, which updates its lockfile and makes those moves: npm install (or one npm update naming the moved packages), uv sync, poetry lock and poetry install, cargo update --workspace and cargo fetch, and so on. A .NET project restores with dotnet restore."}

// mutationOutputTopic is what add, update, and remove print.
var mutationOutputTopic = helpTopic{"Output", "A dry run prints one row per planned file change. Applying prints the same rows as a table or TSV, and one result document for json, jsonl, and templates."}

// exitTimeout is the Exit status row of a command that stops what (such
// as fetching metadata) after 30s when no --timeout is given.
func exitTimeout(what string) helpRow {
	return helpRow{Term: "124", Text: "--timeout ran out; without --timeout, " + what + " stops after 30s"}
}

func mutationVerbSpec(verb string, order int) cliVerbSpec {
	spec := cliVerbSpec{Name: verb, Order: order, Group: verbGroupChange, Positionals: []cliPositionalSpec{{Name: "PACKAGE"}}}
	scope := []cliFlagSpec{{Name: "file", Value: "PROJECT", Kind: valueFile, Repeatable: true, Description: "edit this project: its name, folder, or project file, relative to --project"}}
	if verb == "update" {
		scope[0].Description = "edit this project: its name, folder, or manifest (package.json, Cargo.toml, ...), relative to --project"
	}
	selectors := []cliFlagSpec{
		{Name: "version", Value: "VERSION", Description: "the version to write; a NuGet version range also works for .NET projects"},
	}
	var extra []cliFlagSpec
	switch verb {
	case "add":
		spec.Summary = "add a package to a project"
		spec.Description = "Add PACKAGE to the project in the workspace directory, to the only project below it, or to each --file target. At the root of a repository with projects of several ecosystems, --ecosystem or --file says which is meant. When several could take it, add asks on a terminal. Otherwise, or with --format json or jsonl, it exits 4 and lists them, in the JSON document's couldTake too. A target is a .NET project, or a manifest of another ecosystem (package.json, Cargo.toml, go.mod, pyproject.toml, pom.xml, build.gradle, libman.json, ...). One add writes to one ecosystem.\nIn a central package management workspace the version goes to Directory.Packages.props. Other ecosystems write the declaration the way their package manager does, such as npm's ^ prefix."
		scope[0].Description = "add to this project: its name, folder, or manifest, relative to --project; needed only when several could take PACKAGE"
		selectors = append(selectors, versionSelectorFlags("add")...)
		extra = append(extra, flagEcosystem, cliFlagSpec{Name: "source", Value: "NAME", Group: groupTarget, Description: "take PACKAGE from this source of another ecosystem's manifest: a LibMan provider (cdnjs, jsdelivr, unpkg) or a Cargo registry; default: the manifest's default source. .NET projects and ecosystems that pick the source from configuration take none"}, cliFlagSpec{Name: "kind", Value: "KIND", Description: "the section of another ecosystem's manifest to add to, in its own words (devDependencies, dev-dependencies, testImplementation, ...); default: the first section the manifest offers, its regular dependencies. .NET: PackageReference, or an imported .props file such as Directory.Build.props"})
		spec.Topics = append(spec.Topics,
			helpTopic{"The version written", "Without --version, add writes the update target: the newest version the update-target policy allows for the targets (under compatible-stable, the newest stable version every target's frameworks or platforms can use). --latest writes the same.\n" +
				"In a central package management workspace the version must be available from the NuGet sources of every project that takes its version from Directory.Packages.props. For other ecosystems the version is checked against the registries the manifest uses."},
			helpTopic{"Sources", "--source chooses where another ecosystem's manifest takes PACKAGE from, for ecosystems whose manifest names it: LibMan's providers and Cargo's registries (crates-io for crates.io). The version is checked in that source.\n" +
				"A name the manifest cannot use exits 1 and lists the ones it can. Other ecosystems pick the source from their configuration and exit 1 for any --source."})
		spec.Exits = []helpRow{
			{Term: "1", Text: "--source names a source the manifest cannot use, or the ecosystem takes none"},
			{Term: "3", Text: "other ecosystems: no registry answered"},
			{Term: "4", Text: "no project here takes PACKAGE, or several could and neither --file nor an answer chose one; other ecosystems: the version is not published, or PACKAGE is already declared in that section"},
		}
	case "update":
		spec.Summary = "update one package, or every outdated package"
		spec.Positionals[0].Optional = true
		spec.Description = "Update the version of PACKAGE where it is owned, in whichever ecosystem declares it: NuGet, or npm, LibMan, Go, Cargo, Python, and Maven/Gradle. Without PACKAGE, update every outdated package the projects declare, as Ctrl+U does in the TUI. Every project of the workspace is covered unless --file names some.\nWithout a version selector each declaration moves to its update target under the update-target policy, as u does in the TUI. One with nothing newer is left unchanged."
		selectors = append(selectors, versionSelectorFlags("update")...)
		spec.Topics = append(spec.Topics,
			helpTopic{"The version written", "--latest does the same as no selector, as in earlier releases. --version writes the version you name, even when the project's frameworks or platform cannot use it, as v does in the TUI. A version that a project's registries do not have is refused, and nothing is written.\n" +
				"Other ecosystems keep the declaration's style: ^1.2.3 updated to 2.0.0 becomes ^2.0.0."},
			helpTopic{"Packages that must move too", "When the new version needs another declared package newer, as @vitest packages need vitest, update asks once, listing every one, and writes them all in one edit or none.\n" +
				"It asks only on a terminal and never with --format json or jsonl: there it exits 4 and lists them in alsoUpdates. --include-needed says yes in advance, with --include-pinned when one is pinned. --dry-run lists them without asking.\n" +
				"It asks the same way before it moves a pin of PACKAGE, and on a terminal when one of the package's sources failed.\n" +
				"--version writes PACKAGE alone, and warns when the project's own tool would refuse the result."},
			helpTopic{"Scope", "Without --file, update covers every project that references PACKAGE, as U does in the TUI. The workspace is the current directory or --project, so running it in one project's directory covers that project. --all says the same. When more than one ecosystem declares PACKAGE, choose one with --ecosystem."},
			helpTopic{"Without PACKAGE", "update moves every outdated package the projects of the workspace, or the --file targets, declare to its update target: the packages guget list --outdated reports, Go // indirect requirements included.\n" +
				"Exact pins are skipped, and a pinned range moves only inside itself and is skipped when nothing newer is inside it, unless --include-pinned is given.\n" +
				"Each package is planned and written on its own; with --restore, one restore runs at the end: of every project of the edited ecosystems, or of the --file targets and the projects their edits affect."},
			helpTopic{"Exact pins", "Without PACKAGE, exact pins are skipped. update PACKAGE asks before it moves one, and exits 4 and lists it in alsoUpdates where nobody can answer. --dry-run plans the move and lists it too. --include-pinned moves it, keeping its form.\n" +
				"  NuGet, Maven\t[1.2.3]\n" +
				"  Gradle\tstrictly or 1.2.3!!\n" +
				"  Cargo\t=1.2.3\n" +
				"  Python\t===1.2.3\n" +
				"An exact version a tool writes by default, such as npm's 1.2.3 or Python's ==1.2.3, is not a pin and moves like any other."},
			helpTopic{"Pinned ranges", "A range narrowed on purpose is pinned by its range (held).\n" +
				"  npm\t~1.2.3, 1.2.x, or 1.2\n" +
				"  \tany range in peerDependencies, which does not move inside itself either\n" +
				"  Cargo\t~1.2.3 or 1.2.*\n" +
				"  Python\t~=1.4, ==1.4.*, or an upper bound\n" +
				"  NuGet\t1.2.* or a range with an upper bound\n" +
				"  Gradle\t1.2.+\n" +
				"Each moves only inside its range, keeping its form. A version past it, from --version or nothing newer inside, takes the same answer as an exact pin, and the range is rewritten in its own form (~5.4.2 to ~7.0.2). --include-pinned moves every pinned range in scope that way, with or without PACKAGE.\n" +
				"A range with an explicit upper bound cannot be rewritten past it: edit it by hand."},
			helpTopic{"Packages no project declares", "A PACKAGE that no project in scope declares but one resolves gets a fix plan instead, in every ecosystem but LibMan: every way to move it past its known vulnerabilities, best first.\n" +
				"  1.\ta lockfile move\n" +
				"  2.\tan update of the package requiring it (inside its range, then past it, labelled major)\n" +
				"  3.\tan override (for NuGet a direct PackageReference, or a PackageVersion with central transitive pinning)\n" +
				"update applies the first one the package manager can make; --dry-run shows the plan in the document's fixes. " +
				"--version writes exactly the version you name, higher or lower, as a lockfile move or else an override, or exits 4. " +
				"A package an override sets already gets that override moved. " +
				"A package with no known vulnerability is left alone; one whose every fix is refused exits 4."})
		spec.Exits = []helpRow{
			{Term: "3", Text: "no source supplied PACKAGE, or a source failed while checking a version for a shared file"},
			{Term: "4", Text: "the edit was refused, for example when PACKAGE is declared in more than one ecosystem, only where guget cannot edit its version, or when no registry has the --version you name"},
			{Term: "7", Text: "some sources failed and the version was chosen from the rest or written unchecked, or, without PACKAGE, some packages were updated and others failed"},
			exitTimeout("fetching package metadata"),
		}
		scope = append(scope, cliFlagSpec{Name: "all", Description: "every discovered project that references PACKAGE; without PACKAGE, every project (the default)"})
		extra = append(extra, flagEcosystem, cliFlagSpec{Name: "include-pinned", Description: "also update exact pins, such as NuGet [x.y.z], Cargo =x.y.z, or Python ===x.y.z, and move pinned ranges, such as npm ~x.y.z or Python ~=x.y, past themselves"},
			cliFlagSpec{Name: includeNeededFlag, Description: "also update the other packages the new version of PACKAGE needs newer, without asking"})
		extra = append(extra, kindFlag("update PACKAGE in this section of the manifest only"))
	case "remove":
		spec.Summary = "remove a package"
		spec.Description = "Remove PACKAGE from the project that declares it, in whichever ecosystem that is: the reference in a .NET project, or the declaration in another ecosystem's manifest. A shared central version, catalog entry, or version property that other declarations still use stays in place. When more than one ecosystem declares PACKAGE, choose one with --ecosystem."
		spec.Exits = []helpRow{{Term: "4", Text: "the removal was refused: PACKAGE is declared in several projects, or in several sections of one, and nobody could be asked, or in more than one ecosystem, or a declaration is inherited or vendored and cannot be removed by editing the target's own files"}}
		spec.Topics = append(spec.Topics, helpTopic{"Several projects", "When several projects declare PACKAGE, remove lists them and asks once before removing it from all of them. It asks only on a terminal and never with --format json or jsonl: there it exits 4 and lists them in removesFrom. --all says yes in advance, and --file chooses. --dry-run lists them without asking.\n" +
			"A package in several sections of one project, such as dependencies and devDependencies, is asked about the same way and listed in removesFromSections; --kind chooses."})
		extra = append(extra, flagEcosystem, kindFlag("remove PACKAGE from this section of the manifest only"))
		scope[0].Description = "remove from this project: its name, folder, or manifest, relative to --project"
		scope = append(scope, cliFlagSpec{Name: "all", Description: "every discovered project that references PACKAGE, without asking"})
		selectors = nil
	}
	spec.Flags = joinFlags(workspaceFlags(), scope, selectors, extra, []cliFlagSpec{
		{Name: "dry-run", Description: "print the planned changes without writing files"},
		{Name: "restore", Description: "after a successful edit, restore the targets as guget restore does, in place of the lockfile update: dotnet restore for the targets and every project the edit affects, or another ecosystem's install (npm install, uv sync, cargo fetch, libman restore)"},
		interactiveMutationFlag(verb),
	}, outputFlags(), []cliFlagSpec{timeoutFlag("")}, tailFlags())
	spec.Topics = append(spec.Topics, mutationOutputTopic, mutationLockfileTopic)
	spec.Validate = func(inv *cliInvocation) error { return validateMutation(verb, inv) }
	spec.Row = func(inv *cliInvocation) any {
		if inv.args.bools["dry-run"] {
			return nuget.PlanRow{}
		}
		return planDocument{}
	}
	spec.Run = func(r *cliRuntime, ctx context.Context, inv *cliInvocation) ExitCode {
		return r.runMutation(ctx, verb, inv)
	}
	return spec
}

// versionSelectorFlags are the flags beside --version that choose what add
// and update write. Without any of them both write the update target, as u
// does in the TUI.
func versionSelectorFlags(verb string) []cliFlagSpec {
	what := "each declaration"
	if verb == "add" {
		what = "the new reference"
	}
	return []cliFlagSpec{
		{Name: "latest", Description: "give " + what + " its update target under the update-target policy: by default the newest stable version the project's frameworks or other platform can use (u in the TUI); the same as no selector, and not the same as --update-target latest, which is stable"},
		{Name: "latest-compatible", Description: "give " + what + " the update target under the compatible-stable policy, the same as --update-target compatible-stable"},
		{Name: "update-target", Value: "TARGET", Kind: valueChoice, Choices: updates.PolicyNames(), Aliases: updates.PolicyAliases(),
			Description: "the update-target policy for the version written when no other selector is given. " + updates.PolicyDefinitions(), Default: "the update-target setting"},
	}
}

// kindFlag is --kind of update and remove, which does what.
func kindFlag(what string) cliFlagSpec {
	return cliFlagSpec{Name: "kind", Value: "KIND", Repeatable: true, Description: what + ", in the ecosystem's own words, as add takes it (devDependencies, dev-dependencies, testImplementation, ...); default: every section that has it"}
}

func validateMutation(verb string, inv *cliInvocation) error {
	args := inv.args
	if verb != "add" { // add has no --all: without --file it finds its one target
		if err := inv.defaultScope(); err != nil {
			return err
		}
	}
	// add and update read package metadata, so a credential provider may
	// prompt even without --restore; remove contacts no source.
	if verb == "remove" && args.bools["interactive"] && !args.bools["restore"] {
		return errors.New("--interactive requires --restore for remove")
	}
	if verb == "remove" {
		return nil
	}
	selectors := 0
	for _, set := range []bool{args.value("version", "") != "", args.bools["latest"], args.bools["latest-compatible"]} {
		if set {
			selectors++
		}
	}
	if selectors > 1 {
		return errors.New("choose at most one version selector: --version, --latest, or --latest-compatible; without one, the update target is written, as with --latest")
	}
	if args.value("update-target", "") != "" && selectors > 0 && !args.bools["latest"] {
		return errors.New("--update-target chooses the update target, which is written with --latest or no version selector; --version and --latest-compatible name their own version")
	}
	if len(args.positionals) == 0 && args.value("version", "") != "" {
		return errors.New("--version needs a PACKAGE; without one, update moves every outdated package to its update target")
	}
	if verb == "update" && len(args.positionals) == 0 && len(args.values["kind"]) > 0 {
		return errors.New("--kind needs a PACKAGE; without one, update moves every outdated package")
	}
	if args.bools[includeNeededFlag] {
		if len(args.positionals) == 0 {
			return errors.New("--include-needed needs a PACKAGE; without one, update moves every outdated package that can move")
		}
		if args.value("version", "") != "" {
			return errors.New("--include-needed goes with the update target; --version writes PACKAGE alone")
		}
	}
	// Other ecosystems write their own version syntax (^1.2.3 is not a
	// NuGet version); the version is checked once the ecosystem is known.
	if version := args.value("version", ""); version != "" && onlyNuGet(args) {
		if err := projectedit.ValidateVersion(version); err != nil {
			return fmt.Errorf("invalid --version: %v", err)
		}
	}
	return nil
}

func cliScanOptions(args cliArgs) workspaceScanOptions {
	return workspaceScanOptions{IncludeIgnored: args.bools[includeIgnoredFlag]}
}

type cliRuntime struct {
	stdin      io.Reader
	stdout     io.Writer
	stderr     io.Writer
	newService func(context.Context, nugetconfig.Source) (*feed.NugetService, error)
	runCommand func(context.Context, string, []string, io.Reader, io.Writer, io.Writer) error
	// refresh runs one lockfile update; nil runs the package manager.
	// Tests inject a fake.
	refresh func(context.Context, lockfileRefresh, io.Writer) error
	// settings are the effective settings of the run; help reads its color
	// and theme from them.
	settings Settings
	// settingWarnings report invalid ecosystems or update-target values,
	// which are ignored.
	settingWarnings []string
	// toolTimeout is the tool-timeout setting, the time limit of each
	// restore and lockfile command.
	toolTimeout time.Duration
	// restoreChanged are the files an update without PACKAGE wrote before
	// its nested restore, so NuGet also restores the projects they affect
	// and regenerates their locked-mode lock files.
	restoreChanged []string
	// restoreMoves are the moves inside declared specs that update left
	// waiting, which its nested restore makes.
	restoreMoves pendingMoves
	// restored, when set, gathers the manifests of the projects each
	// restore brought up to date, so the run knows them when another
	// project's restore failed.
	restored *[]string
	// restoreNotices gathers what successful restores of the command hide
	// (lockfileRefresh.noticeOf); every document of the command lists them
	// in its warnings (addRunWarnings). Nested runs share it.
	restoreNotices *[]string
}

// runTool runs a tool for the CLI through toolrun: logged, stopped with
// every process it started at the tool-timeout limit or an interrupt, and
// its output shown on stderr as it arrives. Every caller sends the tool's
// stdout to stderr too, so the result document owns stdout. A nil stdin
// gives the tool no input.
func (r *cliRuntime) runTool(ctx context.Context, name string, args []string, stdin io.Reader, _, stderr io.Writer) error {
	command := toolrun.Command{Argv: append([]string{name}, args...)}
	return toolrun.Run(ctx, command, toolrun.Options{Timeout: r.toolTimeout, Output: stderr, Stdin: stdin}).Err
}

func dispatchCLI(ctx context.Context, argv []string, stdin io.Reader, stdout, stderr io.Writer) ExitCode {
	runtime := &cliRuntime{stdin: stdin, stdout: stdout, stderr: stderr}
	return runtime.dispatch(ctx, argv)
}

// dispatch runs one verb: help, argument validation, the verb itself, then the
// shared exit mapping for timeouts and interrupts and the JSON error document.
func (r *cliRuntime) dispatch(ctx context.Context, argv []string) ExitCode {
	settings := effectiveSettings()
	setEnabledEcosystems(settings.Ecosystems)
	r.settingWarnings = settingWarnings(settings.Values)
	r.toolTimeout = settings.ToolTimeout
	r.restoreNotices = new([]string)
	// Tools an adapter starts (mvn, gradle) take the same limit.
	ctx = toolrun.WithLimit(ctx, r.toolTimeout)
	if r.newService == nil {
		r.newService = feed.NewNugetServiceContext
	}
	if r.runCommand == nil {
		r.runCommand = r.runTool
	}
	if r.stdin == nil {
		r.stdin = strings.NewReader("")
	}
	logging.SetOutput(r.stderr)
	logging.SetLevel(logging.LevelNone)
	logging.SetColor(false)

	r.settings = settings
	if len(argv) == 0 {
		writeHelp(r.stderr, settings, false, cliUsageWith)
		return ExitUsage
	}
	argv, alias := resolveCLIAlias(argv)
	spec := lookupCLIVerb(argv[0])
	if spec == nil {
		fmt.Fprintf(r.stderr, "guget: unknown command %q\n\n", argv[0])
		writeHelp(r.stderr, settings, argsDisableColor(argv[1:]), cliUsageWith)
		return ExitUsage
	}
	ctx, sp := timing.Start(ctx, timing.Command, spec.Name, "")
	defer sp.End()
	if fetch.MemoFrom(ctx) == nil {
		// What the registries answered, and the hosts that could not be
		// reached, stay for the command.
		ctx = fetch.WithMemo(ctx, fetch.NewMemo())
	}
	if wantsHelp(argv[1:]) {
		r.writeVerbHelp(spec, argsDisableColor(argv[1:]))
		return ExitSuccess
	}
	inv, err := r.prepareInvocation(spec, argv[1:])
	if err != nil {
		code := r.usageError(spec, err)
		if alias != nil && alias.Hint != "" {
			fmt.Fprintln(r.stderr, alias.Hint)
		}
		return code
	}
	// Workspace commands read the ecosystems and update-target settings;
	// say when one was ignored. config reports every setting itself.
	if spec.hasFlag("project") {
		inv.settingWarnings = r.settingWarnings
		r.emitWarnings(inv.settingWarnings)
	}
	if spec.hasFlag("interactive") && inv.args.bools["interactive"] {
		// Credential providers may prompt; a sign-in can outlast the
		// default timeouts, so only an explicit --timeout bounds it.
		defer feed.SetInteractiveCredentials(true, r.stderr)()
		if inv.args.value("timeout", "") == "" {
			inv.timeout = 0
		}
	}
	runCtx, cancel := ctx, context.CancelFunc(func() {})
	if inv.timeout > 0 {
		runCtx, cancel = context.WithTimeout(ctx, inv.timeout)
	}
	defer cancel()
	// The tools a restore runs print on stderr: without color when the user
	// wants none, or when that is no terminal.
	if plain := inv.args.bools["no-color"] || !settings.Color; plain || !isTerminalWriter(r.stderr) {
		runCtx = toolrun.WithNoColor(runCtx, plain)
	}
	code := ExitInterrupted
	if ctx.Err() == nil {
		code = spec.Run(r, runCtx, inv)
	}
	return r.finish(ctx, runCtx, inv, code)
}

func (r *cliRuntime) usageError(spec *cliVerbSpec, err error) ExitCode {
	fmt.Fprintf(r.stderr, "guget %s: %v\nRun \"guget %s --help\" for usage.\n", spec.Name, err, spec.Name)
	return ExitUsage
}

// finish maps an aborted run to 130 (interrupt) or 124 (--timeout), then makes
// sure a JSON caller receives a document for every failure.
func (r *cliRuntime) finish(parent, runCtx context.Context, inv *cliInvocation, code ExitCode) ExitCode {
	if code != ExitSuccess && code != ExitUsage {
		switch {
		case parent.Err() != nil:
			code = ExitInterrupted
			inv.failure = "interrupted"
			fmt.Fprintln(r.stderr, "guget: interrupted")
		case errors.Is(runCtx.Err(), context.DeadlineExceeded):
			code = ExitTimeout
			inv.failure = "timed out after " + inv.timeout.String()
			fmt.Fprintf(r.stderr, "guget: %s\n", inv.failure)
		}
	}
	if code != ExitSuccess && inv.format.kind == formatJSON && inv.spec.hasFlag("format") && !inv.written {
		inv.writeErrorDocument(code)
	}
	return code
}

// cliDocHeader starts every JSON document, so schemaVersion is always first.
type cliDocHeader struct {
	SchemaVersion int     `json:"schemaVersion"`
	Command       string  `json:"command"`
	Status        string  `json:"status"`
	Error         *string `json:"error"`
}

func newDocHeader(command, status string) cliDocHeader {
	return cliDocHeader{SchemaVersion: 1, Command: command, Status: status}
}

func (h *cliDocHeader) header() *cliDocHeader { return h }

type cliDocument interface{ header() *cliDocHeader }

// cliErrorDocument is the result when a command fails before it has a result
// document of its own.
type cliErrorDocument struct {
	cliDocHeader
	Warnings []string `json:"warnings"`
}

func failureStatus(code ExitCode) string {
	switch code {
	case ExitUsage:
		return "invalid"
	case ExitRefused:
		return "refused"
	case ExitPartial:
		return "partial"
	case ExitTimeout:
		return "timed-out"
	case ExitInterrupted:
		return "interrupted"
	default:
		return "failed"
	}
}

func stringPtr(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}

// fail records a failure for the JSON error document and reports it on stderr.
func (inv *cliInvocation) fail(code ExitCode, format string, args ...any) ExitCode {
	inv.failure = fmt.Sprintf(format, args...)
	fmt.Fprintf(inv.runtime.stderr, "guget: %s\n", logging.RedactCredentials(inv.failure))
	return code
}

func (inv *cliInvocation) writeErrorDocument(code ExitCode) {
	document := inv.document
	if document == nil {
		document = &cliErrorDocument{cliDocHeader: newDocHeader(inv.spec.Name, ""), Warnings: []string{}}
	}
	inv.addRunWarnings(document)
	header := document.header()
	header.Status = failureStatus(code)
	message := inv.failure
	if message == "" {
		message = fmt.Sprintf("guget %s failed with exit code %d", inv.spec.Name, code)
	}
	message = logging.RedactCredentials(message)
	header.Error = &message
	data, err := renderCLIResult(cliFormat{kind: formatJSON}, false, cliResult{Document: document})
	if err != nil {
		return
	}
	if inv.blocked {
		// The requested output was refused; report the failure on stdout.
		inv.outputPath = ""
	}
	inv.write(data)
}

// addRunWarnings puts the warnings about ignored settings first in a
// result document's warnings, and what restores hid last, each once.
func (inv *cliInvocation) addRunWarnings(document any) {
	var notices []string
	if inv.runtime.restoreNotices != nil {
		notices = *inv.runtime.restoreNotices
	}
	if len(inv.settingWarnings)+len(notices) == 0 || document == nil {
		return
	}
	v := reflect.ValueOf(document)
	if v.Kind() != reflect.Pointer || v.Elem().Kind() != reflect.Struct {
		return
	}
	field := v.Elem().FieldByName("Warnings")
	if !field.IsValid() || !field.CanSet() || field.Type() != reflect.TypeOf([]string(nil)) {
		return
	}
	current := field.Interface().([]string)
	var add []string
	for _, warning := range redactAll(inv.settingWarnings) {
		if !slices.Contains(current, warning) {
			add = append(add, warning)
		}
	}
	current = append(add, current...)
	for _, notice := range redactAll(notices) {
		if !slices.Contains(current, notice) {
			current = append(current, notice)
		}
	}
	field.Set(reflect.ValueOf(current))
}

// emit renders a result in the selected format and writes it.
func (inv *cliInvocation) emit(result cliResult) ExitCode {
	inv.addRunWarnings(result.Document)
	if result.Base == "" {
		result.Base = documentWorkspace(result.Document)
	}
	data, err := renderCLIResult(inv.format, inv.noHeaders, result)
	if err != nil {
		return inv.fail(ExitUsage, "%v", err)
	}
	return inv.write(data)
}

// emitAfterWrite renders the result of a command that has already changed
// files, such as an applied edit or a restore. A render failure is then an
// output failure (exit 5), not a usage error: the change is in place.
func (inv *cliInvocation) emitAfterWrite(result cliResult) ExitCode {
	inv.addRunWarnings(result.Document)
	if result.Base == "" {
		result.Base = documentWorkspace(result.Document)
	}
	data, err := renderCLIResult(inv.format, inv.noHeaders, result)
	if err != nil {
		return inv.fail(ExitWrite, "render output: %v", err)
	}
	return inv.write(data)
}

// documentWorkspace is a result document's Workspace field, or "".
func documentWorkspace(document any) string {
	value := reflect.ValueOf(document)
	for value.Kind() == reflect.Pointer || value.Kind() == reflect.Interface {
		if value.IsNil() {
			return ""
		}
		value = value.Elem()
	}
	if value.Kind() != reflect.Struct {
		return ""
	}
	if field := value.FieldByName("Workspace"); field.IsValid() && field.Kind() == reflect.String {
		return field.String()
	}
	return ""
}

func (inv *cliInvocation) write(data []byte) ExitCode {
	inv.written = true
	path := inv.outputPath
	if path == "" || path == "-" {
		if _, err := inv.runtime.stdout.Write(data); err != nil {
			return inv.fail(ExitWrite, "write output: %v", err)
		}
		return ExitSuccess
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return inv.fail(ExitWrite, "output path: %v", err)
	}
	if err := atomicfile.WriteFile(abs, data, 0o644); err != nil {
		return inv.fail(ExitWrite, "write %s: %v", abs, err)
	}
	return ExitSuccess
}

// guardOutput refuses an --output file that would overwrite a workspace input
// or cannot be created. It runs before evaluation, network access, or edits.
func (inv *cliInvocation) guardOutput(snapshot *workspaceSnapshot) ExitCode {
	return inv.guardOutputAgainst(workspaceOutputInputs(snapshot))
}

// guardOutputAgainst refuses an --output file that is one of inputs.
func (inv *cliInvocation) guardOutputAgainst(inputs []string) ExitCode {
	if err := preflightOutputPath(inv.outputPath, inputs); err != nil {
		inv.blocked = true
		return inv.fail(ExitWrite, "output unavailable: %v", err)
	}
	return ExitSuccess
}

// emitNotes adds notes to doc's and prints each on stderr.
func (r *cliRuntime) emitNotes(doc *planDocument, notes []string) {
	for _, note := range notes {
		doc.Notes = append(doc.Notes, note)
		fmt.Fprintln(r.stderr, "guget: "+note)
	}
}

// emitRebuilt is emitNotes for the old entries rebuilt in lockfiles, each
// named by its path (lockNotesAt).
func (r *cliRuntime) emitRebuilt(doc *planDocument, notes []lockNote) {
	for _, note := range notes {
		r.emitNotes(doc, lockNotesAt(doc.Workspace, []string{note.text}, []string{note.lockfile}))
	}
}

func (r *cliRuntime) emitWarnings(warnings []string) {
	for _, warning := range warnings {
		fmt.Fprintf(r.stderr, "guget: warning: %s\n", logging.RedactCredentials(warning))
	}
}

func (r *cliRuntime) runHelp(_ context.Context, inv *cliInvocation) ExitCode {
	noColor := inv.args.bools["no-color"]
	if len(inv.args.positionals) == 0 {
		writeHelp(r.stdout, r.settings, noColor, cliUsageWith)
		return ExitSuccess
	}
	name, _ := resolveCLIAlias(inv.args.positionals[:1])
	spec := lookupCLIVerb(name[0])
	if spec == nil {
		fmt.Fprintf(r.stderr, "guget: unknown command %q\n", inv.args.positionals[0])
		return ExitUsage
	}
	r.writeVerbHelp(spec, noColor)
	return ExitSuccess
}

// writeVerbHelp prints spec's help on stdout.
func (r *cliRuntime) writeVerbHelp(spec *cliVerbSpec, noColor bool) {
	writeHelp(r.stdout, r.settings, noColor, func(pen helpPen) string { return verbHelpWith(pen, spec) })
}

func (r *cliRuntime) runCompletion(_ context.Context, inv *cliInvocation) ExitCode {
	script, ok := completionScript(inv.args.positionals[0])
	if !ok {
		return r.usageError(inv.spec, fmt.Errorf("unsupported shell %q", inv.args.positionals[0]))
	}
	fmt.Fprint(r.stdout, script)
	return ExitSuccess
}

func workspaceRoot(args cliArgs) (string, error) {
	root := args.value("project", "")
	if root == "" {
		var err error
		root, err = os.Getwd()
		if err != nil {
			return "", err
		}
	}
	return filepath.Abs(root)
}

// loadCLIWorkspaceWith resolves --project, scans it, and guards --output.
// A failed step has already been reported when the returned code is not
// success. With others, for a command that also covers other ecosystems,
// a workspace without .NET projects, or with NuGet turned off, is not an
// error.
func (r *cliRuntime) loadCLIWorkspaceWith(ctx context.Context, inv *cliInvocation, others bool, setWorkspace func(string)) (*workspaceSnapshot, ExitCode) {
	root, err := workspaceRoot(inv.args)
	if err != nil {
		return nil, inv.fail(ExitWorkspace, "%v", err)
	}
	setWorkspace(root)
	options := cliScanOptions(inv.args)
	options.AllowEcosystemOnly = others
	snapshot, err := scanWorkspaceWith(root, options)
	if ctx.Err() != nil {
		return nil, ExitInterrupted
	}
	if err != nil {
		return nil, inv.fail(ExitWorkspace, "%v", err)
	}
	setWorkspace(snapshot.ProjectDir)
	if code := inv.guardOutput(snapshot); code != ExitSuccess {
		return nil, code
	}
	return snapshot, ExitSuccess
}

// pathDisplay maps canonical file identities to the absolute path form the
// workspace scan used, so one file is reported the same way by every command.
// Symlinks stay unresolved in output; canonical identities stay internal.
type pathDisplay map[string]string

func newPathDisplay(snapshot *workspaceSnapshot) pathDisplay {
	display := make(pathDisplay)
	add := func(path string) {
		if path == "" {
			return
		}
		abs, err := filepath.Abs(path)
		if err != nil {
			return
		}
		abs = filepath.Clean(abs)
		id := outputPathIdentity(abs)
		if _, ok := display[id]; !ok {
			display[id] = abs
		}
	}
	for _, project := range snapshot.ParsedProjects {
		add(project.FilePath)
	}
	for _, project := range append(append([]*msbuild.ParsedProject(nil), snapshot.ParsedProjects...), snapshot.PropsProjects...) {
		for _, path := range msbuild.ProjectInputPaths(project) {
			add(path)
		}
	}
	for path := range snapshot.InputRevisions {
		add(path)
	}
	return display
}

func (d pathDisplay) show(path string) string {
	if path == "" {
		return ""
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return path
	}
	abs = filepath.Clean(abs)
	if display, ok := d[outputPathIdentity(abs)]; ok {
		return display
	}
	return abs
}

// cliPackageRow is one (project, package, target framework) reference. Every
// key is always present; unknown values are null.
type cliPackageRow struct {
	// Ecosystem is the package ecosystem: nuget, npm, libman, go, cargo,
	// pypi, or maven.
	Ecosystem           string  `json:"ecosystem"`
	Project             string  `json:"project"`
	ProjectPath         string  `json:"projectPath"`
	Package             string  `json:"package"`
	RequestedExpression *string `json:"requestedExpression"`
	ResolvedVersion     *string `json:"resolvedVersion"`
	// OwnerPath is a documented alias of VersionOwner kept for schema 1.
	OwnerPath        *string  `json:"ownerPath"`
	ReferenceOwner   *string  `json:"referenceOwner"`
	VersionOwner     *string  `json:"versionOwner"`
	TargetFramework  *string  `json:"targetFramework"`
	TargetFrameworks []string `json:"targetFrameworks"`
	// Platform is what the project declares it runs on, against which
	// updateTarget is judged, named the same way in every ecosystem
	// (model.PlatformLabel): NuGet's target frameworks ("net8.0", or every
	// framework the reference applies to once assessed), "node >=18",
	// "python >=3.8", "rust 1.70", "go 1.20", "java 17". Null when the
	// project declares none, or its ecosystem has no such check.
	Platform      *string `json:"platform"`
	Direct        bool    `json:"direct"`
	Implicit      bool    `json:"implicit"`
	EditSupported bool    `json:"editSupported"`
	EditReason    *string `json:"editReason"`
	Locked        bool    `json:"locked"`
	// Locked marks an exact pin (ecosystem.Dependency.Pinned) in every
	// ecosystem: NuGet and Maven "[1.2.3]", Cargo "=1.2.3", Python
	// "===1.2.3", Gradle strictly or "1.2.3!!". update --all skips it.
	// Held marks a range narrowed on purpose (ecosystem.Dependency.Held):
	// u stays inside it, update --all keeps it, and going past it takes
	// --include-pinned.
	Held bool `json:"held"`
	// Global marks a GlobalPackageReference, which NuGet references with
	// PrivateAssets=All in every project importing its file.
	Global        bool    `json:"global"`
	PrivateAssets *string `json:"privateAssets"`
	// Download marks a restore-only PackageDownload, which is not a
	// dependency and which guget does not edit.
	Download bool `json:"download"`
	// Kind is the section that declares the dependency in its ecosystem's
	// own words (devDependencies, dev-dependencies, testImplementation);
	// null for NuGet, but for an entry of a packages.config.
	Kind *string `json:"kind"`
	// Role is what the dependency is for (dev, build, peer, ...), or null
	// for a runtime dependency. Via and VersionRef say where a version from
	// a catalog, property, or the workspace is defined.
	Role       *string `json:"role"`
	Via        *string `json:"via"`
	VersionRef *string `json:"versionRef"`
	// Source is the registry a dependency of another ecosystem comes from;
	// null for NuGet, whose sources depend on each project's configuration.
	Source *string `json:"source"`
	// Assessment fields (ecoListRowOf, nugetAssessed). They are null (or []) until
	// package metadata is fetched (--metadata, --outdated, --vulnerable,
	// --deprecated), and stay so for PackageDownload rows and packages whose
	// metadata could not be fetched.
	UpdateTarget              *string `json:"updateTarget"`
	UpdateTargetCompatibility *string `json:"updateTargetCompatibility"`
	// UpdateTargetLimit says why updateTarget is older than latestStable,
	// or why there is none while latestStable is newer, in every
	// ecosystem (updates.Limit): platform, unchecked, hold, constraints,
	// or range; dependency also stands for another user of a shared version
	// (ecoListed.settle). Null when nothing holds the update back, and under
	// the stable update target unless settling lowered it.
	UpdateTargetLimit  *string       `json:"updateTargetLimit"`
	LatestStable       *string       `json:"latestStable"`
	LatestVersion      *string       `json:"latestVersion"`
	Vulnerable         *bool         `json:"vulnerable"`
	Advisories         []cliAdvisory `json:"advisories"`
	Deprecated         *bool         `json:"deprecated"`
	DeprecationReasons []string      `json:"deprecationReasons"`
	AlternatePackage   *string       `json:"alternatePackage"`
	// MetadataError says the registry could not answer for this row, or which
	// source failed while another answered (metadataPartial);
	// AdvisoryError says advisories could not be checked (vulnerable is
	// then null).
	MetadataError *string `json:"metadataError"`
	AdvisoryError *string `json:"advisoryError"`
	// metadataPartial says MetadataError is of a source that failed while
	// another answered: the row has that one's versions.
	metadataPartial bool
	// AdvisoryVersion is the version advisories and vulnerable are of when
	// no lockfile has the package: the newest its declaration allows, as an
	// install would take. Left out otherwise.
	AdvisoryVersion string `json:"advisoryVersion,omitempty"`
	// LockfileBehind says the lockfile resolves an older version than the
	// manifest asks for. The assessment fields then describe the requested
	// version, as the TUI's row does. Always false for NuGet.
	LockfileBehind bool `json:"lockfileBehind"`
	// Paths are, for a transitive row, the shortest chains from the
	// project's declarations to it, as "a 1.0 > b 2.0 > c 3.0", at most
	// three; left out of other rows, and of a NuGet transitive row whose
	// project has no current project.assets.json (dotnet package list
	// gives no paths).
	Paths []string `json:"paths,omitempty"`
	// Approximate marks a row whose resolved version, and paths, come from
	// a graph Guget resolved itself: the project's lockfile is missing or
	// out of date, or the project is not restored. Only with
	// --include-transitive; left out otherwise.
	Approximate bool `json:"approximate,omitempty"`
}

// cliAdvisory is one known advisory of the row's version. ID, title, the
// vulnerable range, and the fixed version are null when the advisory source
// does not give them (NuGet gives none). Informational names the kind of an
// advisory that is not a vulnerability, such as unmaintained; it is null for
// a vulnerability.
type cliAdvisory struct {
	ID            *string  `json:"id"`
	Aliases       []string `json:"aliases"`
	Title         *string  `json:"title"`
	Severity      string   `json:"severity"`
	URL           string   `json:"url"`
	Range         *string  `json:"range"`
	Fixed         *string  `json:"fixed"`
	Informational *string  `json:"informational"`
}

const downloadEditReason = "PackageDownload is restore-only and is not a dependency; guget does not edit it"

type listDocument struct {
	cliDocHeader
	Workspace string `json:"workspace"`
	// UpdateTarget is the update-target policy the assessment fields use, or
	// null when package metadata was not fetched.
	UpdateTarget *string         `json:"updateTarget"`
	Packages     []cliPackageRow `json:"packages"`
	// Versions are the published versions of the package show --versions
	// names; absent otherwise.
	Versions []versionRow `json:"versions,omitempty"`
	Warnings []string     `json:"warnings"`
}

var versionColumns = []cliColumn{
	{"ECOSYSTEM", "ecosystem"}, {"VERSION", "version"}, {"PUBLISHED", "published"}, {"DEPRECATED", "deprecated"},
	{"SOURCE", "source"}, {"WITHDRAWN", "withdrawn"},
}

// assessedPackageColumns are the table and TSV columns once metadata is fetched.
var assessedPackageColumns = []cliColumn{
	{"PROJECT", "project"}, {"PACKAGE", "package"}, {"REQUESTED", "requestedExpression"},
	{"RESOLVED", "resolvedVersion"}, {"UPDATE TARGET", "updateTarget"}, {"LATEST STABLE", "latestStable"},
	{"LATEST", "latestVersion"}, {"VULNERABLE", "vulnerable"}, {"DEPRECATED", "deprecated"},
}

var packageColumns = []cliColumn{
	{"PROJECT", "project"}, {"PACKAGE", "package"}, {"REQUESTED", "requestedExpression"},
	{"RESOLVED", "resolvedVersion"}, {"VERSION OWNER", "versionOwner"}, {"FRAMEWORKS", "targetFrameworks"},
}

func newPackageRow(project *msbuild.ParsedProject, packageID, framework string) cliPackageRow {
	frameworks := []string{}
	if framework != "" {
		frameworks = []string{framework}
	}
	return cliPackageRow{
		Ecosystem: string(ecosystem.NuGet), Project: project.FileName, ProjectPath: project.FilePath, Package: packageID,
		TargetFramework: stringPtr(framework), TargetFrameworks: frameworks, Platform: stringPtr(framework),
		Advisories: []cliAdvisory{}, DeprecationReasons: []string{},
	}
}

func (row *cliPackageRow) setOwners(reference, version string) {
	row.ReferenceOwner = stringPtr(reference)
	row.VersionOwner = stringPtr(version)
	row.OwnerPath = row.VersionOwner
}

// restoreCommand is the guget command that restores one project of the
// workspace at root, which it names only when it is not the directory the
// command runs in.
func restoreCommand(root, project string) string {
	file := project
	if rel, err := filepath.Rel(root, project); err == nil {
		// Relative paths use forward slashes, as relOrAbs writes them.
		file = filepath.ToSlash(rel)
	}
	command := "guget restore"
	if here, err := os.Getwd(); err != nil || !sameOwnerFile(here, root) {
		command += " --project " + nuget.QuoteShellArg(root)
	}
	return command + " --file " + nuget.QuoteShellArg(file)
}

// nugetTransitiveEditReason says why a NuGet transitive row cannot be
// edited.
const nugetTransitiveEditReason = "transitive packages are resolved, not directly editable"

// nugetGraphs are the graphs of projects, by project file, and for each
// project without one, why. They are the restored ones, from the
// project.assets.json files the last restore wrote: a project whose file is
// missing or out of date has none (nuget.NotRestoredError). With resolve,
// guget resolves such a project's graph itself, as T and why do.
func nugetGraphs(ctx context.Context, projects []*ecoProject, resolve bool) (map[string]ecosystem.Graph, map[string]error) {
	graphs := make(map[string]ecosystem.Graph)
	failures := make(map[string]error)
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, p := range projects {
		adapter, ok := p.adapter.(*nuget.Adapter)
		if !ok || p.project.Imported {
			continue
		}
		read := adapter.RestoredGraph
		if resolve {
			read = adapter.Graph
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			g, err := read(ctx, p.project)
			mu.Lock()
			defer mu.Unlock()
			if err == nil {
				graphs[p.project.Manifest] = g
			} else {
				failures[p.project.Manifest] = err
			}
		}()
	}
	wg.Wait()
	return graphs, failures
}

// nugetTransitiveRows are the rows of the packages project gets only
// transitively in its restored graph g, one for each target framework that
// resolves the package, each with the paths that bring it in, as other
// ecosystems' transitive rows have.
func nugetTransitiveRows(project *msbuild.ParsedProject, g ecosystem.Graph, matches func(string) bool) []cliPackageRow {
	var rows []cliPackageRow
	frameworks := g.Frameworks()
	views := make([]ecosystem.Graph, len(frameworks))
	for i, framework := range frameworks {
		views[i] = g.ForFramework(framework)
	}
	if len(frameworks) == 0 {
		// One resolution: the project's one framework names it.
		frameworks, views = []string{""}, []ecosystem.Graph{g}
		for framework := range project.TargetFrameworks {
			frameworks[0] = framework.String()
		}
	}
	for i, view := range views {
		for n, node := range view.Nodes {
			if node.Direct || node.Local || node.Name == "" || node.Version == "" || !matches(node.Name) {
				continue
			}
			row := newPackageRow(project, node.Name, frameworks[i])
			row.ResolvedVersion = stringPtr(node.Version)
			row.EditReason = stringPtr(nugetTransitiveEditReason)
			row.Approximate = g.Approximate
			row.Paths, _ = graphPaths(view, n, transitivePathLimit)
			if row.Paths == nil {
				row.Paths = []string{}
			}
			rows = append(rows, row)
		}
	}
	return rows
}

// packageRows lists each project's packages from its files: one row for
// each package and target framework, as static evaluation reads them for
// each evaluation restore makes (msbuild.ParsedProject.Uses), with the
// version each one resolved to in the project.assets.json the last restore
// wrote. A project that was never restored, or whose restore is out of
// date, has no resolved versions, or with includeTransitive those of the
// graph guget resolves itself. It runs no process. partial reports that
// some requested data could not be produced. projects are the snapshot's, as
// loadCLINuGetFiles loads them.
func (r *cliRuntime) packageRows(ctx context.Context, snapshot *workspaceSnapshot, projects []*ecoProject, onlyPackage string, includeTransitive bool) (rows []cliPackageRow, warnings []string, partial bool) {
	rows = make([]cliPackageRow, 0)
	warnings = make([]string, 0)
	paths := newPathDisplay(snapshot)
	matches := func(id string) bool { return onlyPackage == "" || strings.EqualFold(id, onlyPackage) }
	graphs, graphErrs := nugetGraphs(ctx, projects, includeTransitive)
	var resolved []*ecoProject
	var resolvedGraphs []ecosystem.Graph
	for _, project := range snapshot.ParsedProjects {
		if ctx.Err() != nil {
			return rows, warnings, true
		}
		before := len(rows)
		g, restored := graphs[project.FilePath]
		estimated := g.Approximate
		// Restore did not resolve the packages as an estimate or an
		// outdated graph has them.
		restored = restored && !estimated && g.Outdated == ""
		frameworks := make([]string, 0, project.TargetFrameworks.Len())
		for framework := range project.TargetFrameworks {
			frameworks = append(frameworks, framework.String())
		}
		sort.Strings(frameworks)
		if len(frameworks) == 0 {
			frameworks = []string{""}
		}
		resolvedIn := func(id, framework string) (string, bool) {
			for _, node := range g.ForFramework(framework).Nodes {
				if node.Direct && strings.EqualFold(node.Name, id) {
					return node.Version, true
				}
			}
			return "", false
		}
		for _, use := range project.Uses {
			if !matches(use.ID) {
				continue
			}
			uses := []string{use.Framework}
			if use.Framework == "" {
				// One evaluation for every framework of the project.
				uses = frameworks
			}
			key := strings.ToLower(use.ID)
			versionOwner := cmp.Or(use.VersionOwner, use.ReferenceOwner)
			if versions := project.Versions[key]; versions.Unwritten == "" {
				// The file an update writes: a property's, when the
				// version comes from one, and for a framework with a
				// declaration of its own, that declaration's.
				var files []string
				for _, site := range versions.Sites {
					if use.Framework == "" || site.Frameworks == nil || slices.Contains(site.Frameworks, use.Framework) {
						files = append(files, site.File)
					}
				}
				if files = slices.Compact(files); len(files) == 1 {
					versionOwner = files[0]
				}
			}
			support := nuget.UpdateSupport(project, use.ID)
			if use.Implicit {
				// The .NET SDK's own reference, such as NETStandard.Library.
				support = ecosystem.EditSupport{Reason: implicitEditReason}
			}
			for _, framework := range uses {
				row := newPackageRow(project, use.ID, framework)
				row.RequestedExpression = stringPtr(use.Version)
				resolved := ""
				if restored || estimated {
					version, found := resolvedIn(use.ID, framework)
					row.Approximate = estimated && version != ""
					if !found && !use.Implicit && restored {
						partial = true
						warnings = append(warnings, fmt.Sprintf("%s: resolved version for %s (%s) is missing; restore metadata is incomplete", project.FileName, use.ID, framework))
					}
					resolved = version
				}
				row.ResolvedVersion = stringPtr(resolved)
				row.setOwners(paths.show(use.ReferenceOwner), paths.show(versionOwner))
				row.Direct, row.Implicit = true, use.Implicit
				row.EditSupported, row.EditReason = support.Supported, stringPtr(support.Reason)
				row.Locked = msbuild.IsExactLock(use.Version)
				row.Held = !row.Locked && nugetversion.Held(use.Version)
				row.Global, row.PrivateAssets = use.Global, stringPtr(use.PrivateAssets)
				rows = append(rows, row)
			}
		}
		for _, dep := range nuget.ConfigDependencies(project) {
			if !matches(dep.Name) {
				continue
			}
			for _, framework := range frameworks {
				row := newPackageRow(project, dep.Name, framework)
				row.RequestedExpression, row.ResolvedVersion = stringPtr(dep.Spec), stringPtr(dep.Resolved)
				row.setOwners(paths.show(dep.ReferenceOwner), paths.show(dep.VersionOwner))
				row.Direct, row.EditSupported, row.EditReason = true, dep.Edit.Supported, stringPtr(dep.Edit.Reason)
				row.Locked, row.Held = dep.Pinned, dep.Held
				row.Kind, row.Role = stringPtr(dep.Kind), stringPtr(string(dep.Role))
				rows = append(rows, row)
			}
		}
		if restored {
			rows = append(rows, restoredOnlyRows(project, g, frameworks, matches)...)
		}
		if project.FrameworksUnknown != "" && len(rows) > before {
			partial = true
			warnings = append(warnings, frameworkUnknownWarning(project))
		}
		if config := project.PackagesConfig; config != nil && config.Problem != "" {
			partial = true // the workspace's warning says what
		}
		for _, download := range project.Downloads {
			if !matches(download.Name) {
				continue
			}
			for _, framework := range frameworks {
				row := newPackageRow(project, download.Name, framework)
				row.RequestedExpression = stringPtr(download.Requested)
				row.setOwners(paths.show(download.Owner), paths.show(download.Owner))
				row.EditReason = stringPtr(downloadEditReason)
				row.Locked, row.Download = msbuild.IsExactLock(download.Requested), true
				rows = append(rows, row)
			}
		}
		if err := graphErrs[project.FilePath]; err != nil && (len(rows) > before || includeTransitive && onlyPackage == "") {
			partial = true
			warning := fmt.Sprintf("%s: resolved versions unavailable: %v", project.FileName, err)
			var notRestored *nuget.NotRestoredError
			if errors.As(err, &notRestored) {
				if !strings.HasSuffix(warning, ".") {
					warning += "."
				}
				warning += " Restore it with: " + restoreCommand(snapshot.ProjectDir, project.FilePath)
			}
			warnings = append(warnings, warning)
		}
		if includeTransitive {
			rows = append(rows, nugetTransitiveRows(project, g, matches)...)
			owner := &ecoProject{project: ecosystem.Project{Ecosystem: ecosystem.NuGet, Name: project.FileName, Manifest: project.FilePath}}
			if warning := graphWarning(owner, g); warning != "" && (len(rows) > before || onlyPackage == "") {
				partial = true
				warnings = append(warnings, warning)
			}
			if estimated && len(rows) > before {
				resolved, resolvedGraphs = append(resolved, owner), append(resolvedGraphs, g)
			}
		}
	}
	sortPackageRows(rows)
	return rows, append(warnings, estimateNotes(resolved, resolvedGraphs)...), partial
}

// restoredOnlyReason says why a reference only the restore records cannot
// be edited.
// implicitEditReason is why a reference the .NET SDK adds itself, such as
// NETStandard.Library for .NET Standard 2.0, is read-only.
const implicitEditReason = "implicit SDK reference is read-only"

const restoredOnlyReason = "not declared in the project's files: something outside them, such as an MSBuild SDK package, adds it"

// restoredOnlyRows are the packages the last restore of project, whose
// restored graph is g, referenced directly that the project's files do not
// declare, such as those an MSBuild SDK package's targets add: one
// read-only row for each target framework, with the version requested and
// the version restore resolved. Implicit SDK references are left out, as
// they are for declared ones.
func restoredOnlyRows(project *msbuild.ParsedProject, g ecosystem.Graph, frameworks []string, matches func(string) bool) []cliPackageRow {
	restored, err := nuget.RestoredReferences(project)
	if err != nil || len(restored) == 0 {
		return nil
	}
	declared := make(map[string]bool)
	for _, use := range project.Uses {
		uses := []string{use.Framework}
		if use.Framework == "" {
			uses = frameworks
		}
		for _, framework := range uses {
			declared[strings.ToLower(use.ID)+"\x00"+framework] = true
		}
	}
	var rows []cliPackageRow
	for _, framework := range frameworks {
		for _, ref := range restored[framework] {
			if ref.AutoReferenced || !matches(ref.Name) || declared[strings.ToLower(ref.Name)+"\x00"+framework] {
				continue
			}
			requested := ref.Requested
			// Restore records a bare version as its range "[1.0.0, )".
			if minimum, ok := strings.CutSuffix(strings.TrimPrefix(requested, "["), ", )"); ok && strings.HasPrefix(requested, "[") {
				requested = minimum
			}
			resolved := ""
			for _, node := range g.ForFramework(framework).Nodes {
				if node.Direct && !node.Local && strings.EqualFold(node.Name, ref.Name) {
					resolved = node.Version
				}
			}
			row := newPackageRow(project, ref.Name, framework)
			row.RequestedExpression = stringPtr(requested)
			row.ResolvedVersion = stringPtr(resolved)
			row.Direct = true
			row.EditReason = stringPtr(restoredOnlyReason)
			row.Locked = msbuild.IsExactLock(requested)
			row.Held = !row.Locked && nugetversion.Held(requested)
			rows = append(rows, row)
		}
	}
	return rows
}

// deref is what s points to, or "" for none, as a row's fields have it.
func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// sortPackageRows orders rows by package ID (case-folded), project path, and
// target framework, with direct references before transitive ones.
func sortPackageRows(rows []cliPackageRow) {
	sort.SliceStable(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		if !strings.EqualFold(a.Package, b.Package) {
			return strings.ToLower(a.Package) < strings.ToLower(b.Package)
		}
		if a.ProjectPath != b.ProjectPath {
			return a.ProjectPath < b.ProjectPath
		}
		if fa, fb := strings.ToLower(deref(a.TargetFramework)), strings.ToLower(deref(b.TargetFramework)); fa != fb {
			return fa < fb
		}
		if a.Direct != b.Direct {
			return a.Direct
		}
		return a.Package < b.Package
	})
}

func (r *cliRuntime) runList(ctx context.Context, inv *cliInvocation) ExitCode {
	verb := inv.spec.Name
	args := inv.args
	doc := &listDocument{cliDocHeader: newDocHeader(verb, "ok"), Packages: []cliPackageRow{}, Warnings: []string{}}
	inv.document = doc
	filter := model.Filter{Outdated: args.bools["outdated"], Vulnerable: args.bools["vulnerable"], Deprecated: args.bools["deprecated"]}
	scope := newCLIEcosystemScope(args)
	if code := inv.refuseWhenScopeOff(scope); code != ExitSuccess {
		return code
	}
	snapshot, code := r.loadCLIWorkspaceWith(ctx, inv, scope.wantsOthers(), func(root string) { doc.Workspace = root })
	if code != ExitSuccess {
		return code
	}
	only := ""
	if verb == "show" {
		only = args.positionals[0]
	}
	policy := cliUpdateTarget(args)
	warnings := scope.turnedOff()
	var rows []cliPackageRow
	var dotnet []*ecoProject // with the files they import
	partial := false
	if scope.wants(ecosystem.NuGet) && len(snapshot.ParsedProjects) > 0 {
		dotnet = r.loadCLINuGetFiles(snapshot, policy)
		var nugetWarnings []string
		rows, nugetWarnings, partial = r.packageRows(ctx, snapshot, dotnet, only, args.bools["include-transitive"])
		// The packages an SDK adds are missing until the SDK is fetched.
		if gaps := nuget.SDKGapWarnings(snapshot.ParsedProjects); len(gaps) > 0 {
			warnings, partial = append(warnings, gaps...), true
		}
		warnings = append(warnings, nugetWarnings...)
	}
	frameworks := args.values["framework"]
	if len(frameworks) > 0 {
		filtered := rows[:0]
		for _, row := range rows {
			for _, framework := range frameworks {
				if containsFold(row.TargetFrameworks, framework) {
					filtered = append(filtered, row)
					break
				}
			}
		}
		rows = filtered
	}
	if args.bools["direct"] {
		filtered := rows[:0]
		for _, row := range rows {
			if row.Direct {
				filtered = append(filtered, row)
			}
		}
		rows = filtered
	}
	// Other ecosystems have no target frameworks, so --framework leaves
	// them out.
	var ecoProjects []*ecoProject
	if len(frameworks) == 0 {
		var ecoWarnings []string
		ecoProjects, ecoWarnings = loadCLIEcoProjects(snapshot, scope, policy)
		warnings = append(warnings, ecoWarnings...)
		// A manifest Guget cannot read leaves its packages out: the
		// listing is incomplete, or fails when nothing else was read.
		if unreadable := unreadableWarnings(ecoWarnings); len(unreadable) > 0 {
			if len(snapshot.ParsedProjects) == 0 && len(ecoProjects) == 0 {
				return r.failUnread(inv, &doc.Warnings, warnings, unreadable[0])
			}
			partial = true
		}
		warnings = append(warnings, missingEcosystemWarnings(scope, snapshot, ecoProjects)...)
	}
	// The other ecosystems' transitive packages come from each project's
	// resolved graph, and are assessed with the declared ones.
	var transitive []*ecoProject
	var sets []*transitiveSet
	if args.bools["include-transitive"] && !args.bools["direct"] && len(ecoProjects) > 0 {
		var graphWarnings []string
		var graphPartial bool
		sets, graphWarnings, graphPartial = ecoTransitiveSets(ctx, ecoProjects, only)
		warnings = append(warnings, graphWarnings...)
		partial = partial || graphPartial
		for _, set := range sets {
			transitive = append(transitive, set.project)
		}
	}
	assess := filter.Active() || args.bools["metadata"]
	loaded := slices.Concat(ecoProjects, dotnet)
	asked := loaded
	var listed, dotnetRows []ecoListed
	declaredRows := func() []ecoListed {
		return slices.DeleteFunc(ecoListRows(loaded, only, assess), func(l ecoListed) bool { return !ownsRow(l.declared) })
	}
	if assess {
		doc.UpdateTarget = stringPtr(string(policy))
		placed := placeNuGetRows(rows, dotnet, policy)
		asked = slices.Concat(loaded, transitive, placed.undeclared)
		metaCtx, cancel := metadataContext(ctx, inv)
		assessCLIEcoProjects(metaCtx, asked, func(_ ecosystem.ID, dep ecosystem.Dependency) bool {
			return dep.Role != ecosystem.RoleDownload // not a dependency: its row has no assessment
		})
		listed = declaredRows()
		var unread []ecosystem.ReadFailure
		if metaCtx.Err() == nil {
			unread = readListNeeds(metaCtx, loaded, listed, policy)
		}
		timedOut := metadataTimedOut(ctx, metaCtx)
		cancel()
		if ctx.Err() != nil {
			return ExitInterrupted
		}
		if timedOut {
			return metadataTimeout(inv, metaCtx, ecoWaiting(asked)...)
		}
		for _, failure := range unread {
			warnings, partial = append(warnings, unreadNeedWarning(ecosystem.NuGet, failure.Name, failure.Err)), true
		}
		settleListed(loaded, listed)
		dotnetRows = placed.assessed(rows, listed)
		warnings = append(warnings, nugetNotes(dotnetRows)...)
	} else {
		listed = declaredRows()
		for _, row := range rows {
			dotnetRows = append(dotnetRows, ecoListed{row: row})
		}
	}
	// A .NET project's own rows are those of packageRows, one for each target
	// framework. The central versions that pin a package for projects that do
	// not reference it are no framework's.
	listed = slices.DeleteFunc(listed, func(l ecoListed) bool {
		p := l.declared.project.project
		return p.Ecosystem == ecosystem.NuGet && (!p.Imported || len(frameworks) > 0)
	})
	rows, listed = nil, append(slices.Clip(dotnetRows), listed...)
	if args.bools["direct"] {
		filtered := listed[:0]
		for _, l := range listed {
			if l.row.Direct {
				filtered = append(filtered, l)
			}
		}
		listed = filtered
	}
	if assess {
		// Every row's registry problems are reported, filtered out or not.
		problems, ecoPartial := ecoAssessmentProblems(asked, listedRows(listed))
		warnings = append(warnings, problems...)
		if len(ecoProjects) == 0 && everySourceFailed(dotnetRows, !slices.ContainsFunc(snapshot.Sources, nugetconfig.Source.IsHTTP)) {
			doc.Warnings = redactAll(warnings)
			r.emitWarnings(warnings)
			return inv.fail(ExitSource, "every source failed to supply package metadata")
		}
		partial = partial || ecoPartial
		warnings = append(warnings, unlockedNotes(doc.Workspace, ecoProjects, listedRows(listed))...)
		if filter.Vulnerable {
			// A listing of vulnerable packages that left some unchecked
			// is not a clean one: count them, filtered out or not.
			if unchecked := vulnerabilitiesNotChecked(listedRows(listed)); unchecked != "" {
				warnings = append(warnings, unchecked)
			}
		}
	}
	for _, l := range listed {
		if l.matches(filter) {
			rows = append(rows, l.row)
		}
	}
	if len(sets) > 0 {
		transitiveRows := ecoTransitiveRows(sets, only, assess)
		if assess {
			problems, transitivePartial := ecoAssessmentProblems(nil, listedRows(transitiveRows))
			warnings = append(warnings, problems...)
			partial = partial || transitivePartial
		}
		for _, l := range transitiveRows {
			if l.matches(filter) {
				rows = append(rows, l.row)
			}
		}
	}
	sortListRows(rows)
	if verb == "show" && len(rows) == 0 && !filter.Active() {
		warnings = append(warnings, fmt.Sprintf("package %s is not referenced in this workspace", only))
	}
	if verb == "show" && args.bools["versions"] {
		metaCtx, cancel := metadataContext(ctx, inv)
		versions, versionWarnings, asked, failed, incomplete := showVersions(metaCtx, versionProjects(ecoProjects, dotnet, rows, only), only)
		timedOut := metadataTimedOut(ctx, metaCtx)
		cancel()
		if ctx.Err() != nil {
			return ExitInterrupted
		}
		if timedOut {
			return metadataTimeout(inv, metaCtx)
		}
		doc.Versions = versions
		warnings = append(warnings, versionWarnings...)
		partial = partial || failed > 0 || incomplete
		if asked > 0 && failed == asked {
			// No source supplied a version, as list and update exit 3
			// when no source supplies metadata.
			doc.Versions, doc.Warnings = []versionRow{}, redactAll(warnings)
			r.emitWarnings(warnings)
			return inv.fail(ExitSource, "no source supplied versions of %s", only)
		}
	}
	for _, artifact := range snapshot.Unsupported {
		warnings = append(warnings, fmt.Sprintf("%s: %s", artifact.Path, artifact.Reason))
	}
	if rows == nil {
		// A filter that leaves nothing is an empty list, not null.
		rows = []cliPackageRow{}
	}
	doc.Packages, doc.Warnings = rows, redactAll(warnings)
	if partial {
		doc.Status = "partial"
	}
	if ctx.Err() != nil {
		return ExitInterrupted
	}
	r.emitWarnings(warnings)
	columns := packageColumns
	if doc.UpdateTarget != nil {
		columns = assessedPackageColumns
	}
	result := cliResult{Document: doc, Items: doc.Packages, Columns: withEcosystemColumn(columns, rows)}
	if doc.Versions != nil {
		result.Items, result.Columns = doc.Versions, versionColumns
	}
	code = inv.emit(result)
	if code == ExitSuccess && partial {
		return ExitPartial
	}
	return code
}

// frameworkUnknownWarning says that Guget could not tell which target
// framework project builds for, and why.
func frameworkUnknownWarning(project *msbuild.ParsedProject) string {
	return fmt.Sprintf("%s: framework unknown: %s; Guget cannot check which versions it can use", project.FileName, project.FrameworksUnknown)
}

// unlockedNotes say, once per project, which of its packages in rows no
// lockfile has, so that their vulnerabilities are those of the newest
// version each declaration allows (cliPackageRow.AdvisoryVersion), and the
// command that locks them, if guget restore does.
func unlockedNotes(root string, projects []*ecoProject, rows []cliPackageRow) []string {
	var notes []string
	for _, p := range projects {
		var names []string
		for _, row := range rows {
			if row.ProjectPath == p.project.Manifest && row.Ecosystem == string(p.project.Ecosystem) && row.AdvisoryVersion != "" && !slices.Contains(names, row.Package) {
				names = append(names, row.Package)
			}
		}
		if len(names) == 0 {
			continue
		}
		where := "no lockfile has "
		if p.project.Lockfile != "" {
			where = filepath.Base(p.project.Lockfile) + " lacks "
		}
		note := fmt.Sprintf("%s: %s%s; vulnerabilities are those of the newest version the project allows", ecoProjectName(p), where, nameList(names))
		notes = append(notes, restoreHint(note, root, p))
	}
	return notes
}

func redactAll(values []string) []string {
	result := make([]string, len(values))
	for i, value := range values {
		result[i] = logging.RedactCredentials(value)
	}
	return result
}

type sourceRow struct {
	// Ecosystem is nuget for a NuGet source, or the ecosystem whose
	// projects use the registry.
	Ecosystem  string   `json:"ecosystem"`
	Name       string   `json:"name"`
	URL        string   `json:"url"`
	Capability string   `json:"capability"`
	Mapped     bool     `json:"mapped"`
	Patterns   []string `json:"patterns"`
	// Public marks an ecosystem's public registry: nuget.org for NuGet.
	Public *bool `json:"public"`
	// Authenticated says Guget found credentials for the source; the
	// credentials are never shown.
	Authenticated bool `json:"authenticated"`
	// ConfiguredIn is the file or environment variable naming the source,
	// relative to the workspace when inside it, or null for a built-in
	// default (NuGet's nuget.org before NuGet creates the user
	// NuGet.Config).
	ConfiguredIn *string `json:"configuredIn"`
}

type sourcesDocument struct {
	cliDocHeader
	Workspace string      `json:"workspace"`
	Sources   []sourceRow `json:"sources"`
	Warnings  []string    `json:"warnings"`
}

var sourceColumns = []cliColumn{{"NAME", "name"}, {"URL", "url"}, {"CAPABILITY", "capability"}, {"MAPPED PATTERNS", "patterns"}}

func (r *cliRuntime) runSources(ctx context.Context, inv *cliInvocation) ExitCode {
	doc := &sourcesDocument{cliDocHeader: newDocHeader("sources", "ok"), Sources: []sourceRow{}, Warnings: []string{}}
	inv.document = doc
	scope := newCLIEcosystemScope(inv.args)
	if code := inv.refuseWhenScopeOff(scope); code != ExitSuccess {
		return code
	}
	if !ecosystemEnabled(ecosystem.NuGet) && !scope.wantsOthers() {
		return inv.fail(ExitRefused, "%s", nugetDisabledMessage())
	}
	snapshot, code := r.loadCLIWorkspaceWith(ctx, inv, scope.wantsOthers(), func(root string) { doc.Workspace = root })
	if code != ExitSuccess {
		return code
	}
	ecoProjects, warnings := loadCLIEcoProjects(snapshot, scope, cliUpdateTarget(inv.args))
	warnings = append(scope.turnedOff(), warnings...)
	warnings = append(warnings, missingEcosystemWarnings(scope, snapshot, ecoProjects)...)
	// NuGet's sources come from nuget.config whether or not a project uses
	// them; they are listed when NuGet has projects here, or nothing else
	// does.
	if scope.wants(ecosystem.NuGet) && (len(snapshot.ParsedProjects) > 0 || len(ecoProjects) == 0) {
		var rows []sourceRow
		for _, source := range snapshot.Sources {
			capability := "metadata"
			if !source.IsHTTP() {
				capability = "restore-only"
			}
			public := nuget.PublicSource(source.URL)
			row := sourceRow{Ecosystem: string(ecosystem.NuGet), Name: source.Name, URL: logging.RedactURL(source.URL), Capability: capability, Patterns: []string{},
				Public: &public, Authenticated: source.Username != "" || source.Password != "", ConfiguredIn: optionalRel(doc.Workspace, source.ConfiguredIn)}
			if patterns := snapshot.SourceMapping.Patterns(source); len(patterns) > 0 {
				row.Patterns = patterns
			}
			row.Mapped = len(row.Patterns) > 0
			rows = append(rows, row)
		}
		sort.SliceStable(rows, func(i, j int) bool {
			return strings.ToLower(rows[i].Name) < strings.ToLower(rows[j].Name)
		})
		doc.Sources = append(doc.Sources, rows...)
	}
	for _, registry := range ecoRegistries(ecoProjects) {
		public := registry.Public
		row := sourceRow{
			Ecosystem: string(registry.ecosystem), Name: registryName(registry.Registry), URL: registryURL(registry.URL),
			Capability: "metadata", Patterns: []string{}, Public: &public, Authenticated: registry.Authenticated,
			ConfiguredIn: stringPtr(relOrAbs(doc.Workspace, registry.ConfiguredIn)),
		}
		if registry.ConfiguredIn == "" || !filepath.IsAbs(registry.ConfiguredIn) {
			row.ConfiguredIn = stringPtr(registry.ConfiguredIn)
		}
		if registry.Scope != "" && registry.Scope != "all" {
			row.Patterns = []string{registry.Scope}
			row.Mapped = true
		}
		doc.Sources = append(doc.Sources, row)
	}
	sort.SliceStable(doc.Sources, func(i, j int) bool {
		return ecosystemRank(doc.Sources[i].Ecosystem) < ecosystemRank(doc.Sources[j].Ecosystem)
	})
	doc.Warnings = redactAll(warnings)
	r.emitWarnings(warnings)
	columns := sourceColumns
	for _, row := range doc.Sources {
		if row.Ecosystem != string(ecosystem.NuGet) {
			columns = append([]cliColumn{{"ECOSYSTEM", "ecosystem"}}, sourceColumns...)
			break
		}
	}
	return inv.emit(cliResult{Document: doc, Items: doc.Sources, Columns: columns})
}

type searchRow struct {
	// Ecosystem is the ecosystem whose registry found the package.
	Ecosystem   string   `json:"ecosystem"`
	Package     string   `json:"package"`
	Version     string   `json:"version"`
	Description string   `json:"description"`
	Authors     []string `json:"authors"`
	Source      string   `json:"source"`
	// Deprecated is the registry's deprecation of the whole package, or
	// null.
	Deprecated *string `json:"deprecated"`
	// Downloads and Verified are what a NuGet source reports for the
	// package (total downloads, and whether nuget.org verified the owner's
	// ID prefix), or null.
	Downloads *int64 `json:"downloads"`
	Verified  *bool  `json:"verified"`
}

type searchDocument struct {
	cliDocHeader
	Workspace string      `json:"workspace"`
	Query     string      `json:"query"`
	Results   []searchRow `json:"results"`
	Warnings  []string    `json:"warnings"`
	// CouldSearch are the ecosystems search was refused for, as it covers
	// one and nobody could say which: what --ecosystem takes. Left out
	// otherwise.
	CouldSearch []string `json:"couldSearch,omitempty"`
}

var searchColumns = []cliColumn{{"PACKAGE", "package"}, {"VERSION", "version"}, {"SOURCE", "source"}, {"DESCRIPTION", "description"}}

// searchEcosystem is the one ecosystem search covers, whose registries then
// hear query. --ecosystem names it, or else, in this order: what query can
// only be a package of (queryEcosystem, or a private NuGet package by source
// mapping), where npm's name is LibMan's too when a libman.json and no npm
// project is here and every manifest that could be npm's was read (unread),
// and --source is then a source of that ecosystem;
// --source, a NuGet source where NuGet has projects, before a query of an
// ecosystem with no project here is refused;
// the only ecosystem with projects here, where a libman.json counts only by
// itself, and with a .NET project in the workspace directory itself only
// the projects there count, as for add (addTargets). A workspace of no
// projects searches NuGet. When that leaves several, it asks which, or
// refuses and lists them in doc when nobody can answer. It is "" for one
// that --ecosystem names and nothing here uses.
func (r *cliRuntime) searchEcosystem(ctx context.Context, inv *cliInvocation, doc *searchDocument, scope cliEcosystemScope, snapshot *workspaceSnapshot, projects []*ecoProject, unread []unreadManifest) (ecosystem.ID, ExitCode) {
	query := inv.args.positionals[0]
	var present []ecosystem.ID
	for _, choice := range ecosystemChoices {
		id := ecosystem.ID(choice)
		if !scope.wants(id) {
			continue
		}
		if id == ecosystem.NuGet && (len(snapshot.ParsedProjects) > 0 || scope.named(id)) || slices.ContainsFunc(projects, func(p *ecoProject) bool { return p.project.Ecosystem == id }) {
			present = append(present, id)
		}
	}
	dotnet := slices.Contains(present, ecosystem.NuGet)
	if len(scope.selected) == 0 {
		only, refusal := queryEcosystem(query), "%s is a name for %s, which has no project here; choose where to search with --ecosystem"
		if privateNuGetQuery(snapshot, query) {
			only, refusal = ecosystem.NuGet, "%s is a private %s package by its source mapping, and no project here is one; choose where to search with --ecosystem"
		}
		if only == ecosystem.NPM && !slices.Contains(present, only) && slices.Contains(present, ecosystem.LibMan) && len(thatTake(unread, only)) == 0 &&
			slices.ContainsFunc(projects, func(p *ecoProject) bool { return p.project.Ecosystem == ecosystem.LibMan && !vendoredOnly(p.project) }) {
			// LibMan's CDNs serve npm's packages, so a libman.json takes
			// the name. Copies without one do not say that LibMan is
			// meant, and a manifest nobody could read may be npm's.
			only = ecosystem.LibMan
		}
		switch {
		case slices.Contains(present, only):
			return only, ExitSuccess
		case len(inv.args.values["source"]) > 0 && dotnet:
			return ecosystem.NuGet, ExitSuccess
		case only != "" && (len(present) > 0 || only != ecosystem.NuGet):
			return "", inv.fail(ExitRefused, refusal, query, only)
		case len(present) == 0 && !scope.wants(ecosystem.NuGet):
			return "", ExitSuccess
		case len(present) == 0:
			return ecosystem.NuGet, ExitSuccess
		}
		here := func(path string) bool { return sameOwnerFile(filepath.Dir(path), snapshot.ProjectDir) }
		if dotnet && slices.ContainsFunc(snapshot.ParsedProjects, func(p *msbuild.ParsedProject) bool { return here(p.FilePath) }) {
			present = slices.DeleteFunc(present, func(id ecosystem.ID) bool {
				return id != ecosystem.NuGet && !slices.ContainsFunc(projects, func(p *ecoProject) bool { return p.project.Ecosystem == id && here(ownManifest(p)) })
			})
		}
		if len(present) > 1 {
			present = slices.DeleteFunc(present, func(id ecosystem.ID) bool { return id == ecosystem.LibMan })
		}
	}
	switch len(present) {
	case 0:
		return "", ExitSuccess
	case 1:
		return present[0], ExitSuccess
	}
	names := make([]string, len(present))
	for i, id := range present {
		names[i] = string(id)
	}
	if !r.canAsk(inv) {
		doc.CouldSearch = names
		return "", inv.fail(ExitRefused, "search covers one ecosystem at a time; choose with --ecosystem: %s", strings.Join(names, ", "))
	}
	chosen, code := r.askNumbers(ctx, inv, fmt.Sprintf("Search for %s in which ecosystem?", query), names, false)
	if code != ExitSuccess {
		return "", code
	}
	return present[chosen[0]], ExitSuccess
}

// queryEcosystem is the ecosystem query can only be a package of, by its
// form: npm's @scope/name, NuGet's packageid:NAME, Maven's group:artifact,
// and a Go module path.
// The other registries have no such package, and a private one's name is
// not for them. "" for any other query.
func queryEcosystem(query string) ecosystem.ID {
	for _, word := range strings.Fields(query) {
		first, _, slash := strings.Cut(word, "/")
		field, _, colon := strings.Cut(word, ":")
		switch {
		case strings.HasPrefix(word, "@"):
			return ecosystem.NPM
		case colon && slices.Contains(nugetSearchFields, strings.ToLower(field)):
			return ecosystem.NuGet
		case colon:
			return ecosystem.Maven
		case slash && strings.Contains(first, "."):
			return ecosystem.Go
		}
	}
	return ""
}

// nugetSearchFields are the fields nuget.org's search syntax can filter by,
// as in packageid:Newtonsoft.Json.
var nugetSearchFields = []string{"packageid", "id", "version", "title", "tag", "tags", "author", "authors", "description", "summary", "owner", "owners"}

func (r *cliRuntime) runSearch(ctx context.Context, inv *cliInvocation) ExitCode {
	query := inv.args.positionals[0]
	doc := &searchDocument{cliDocHeader: newDocHeader("search", "ok"), Query: query, Results: []searchRow{}, Warnings: []string{}}
	inv.document = doc
	scope := newCLIEcosystemScope(inv.args)
	if code := inv.refuseWhenScopeOff(scope); code != ExitSuccess {
		return code
	}
	if !ecosystemEnabled(ecosystem.NuGet) && !scope.wantsOthers() {
		return inv.fail(ExitRefused, "%s", nugetDisabledMessage())
	}
	snapshot, code := r.loadCLIWorkspaceWith(ctx, inv, scope.wantsOthers(), func(root string) { doc.Workspace = root })
	if code != ExitSuccess {
		return code
	}
	ecoProjects, warnings := loadCLIEcoProjects(snapshot, scope, cliUpdateTarget(inv.args))
	warnings = append(scope.turnedOff(), warnings...)
	warnings = append(warnings, missingEcosystemWarnings(scope, snapshot, ecoProjects)...)
	// --source names a source of the ecosystem searched.
	sourceNames := inv.args.values["source"]
	searched, code := r.searchEcosystem(ctx, inv, doc, scope, snapshot, ecoProjects, unreadManifests(snapshot, ecoProjects, warnings))
	if code != ExitSuccess {
		return code
	}
	searchNuGet := searched == ecosystem.NuGet
	if searched != "" && !searchNuGet && len(sourceNames) > 1 {
		return inv.fail(ExitUsage, "--source can name one %s source at a time", searched)
	}
	if searchNuGet {
		for _, name := range inv.args.values["source"] {
			found := false
			for _, source := range snapshot.Sources {
				if strings.EqualFold(source.Name, name) {
					found = true
					break
				}
			}
			if !found {
				return inv.fail(ExitUsage, "unknown --source %q; run guget sources to list configured names", name)
			}
		}
	}
	attempted, failed, nugetAttempted := 0, 0, 0
	switch {
	case searchNuGet:
		rows, nugetWarnings, asked, nugetFailed := r.searchNuGet(ctx, inv, snapshot, query)
		attempted, failed, nugetAttempted = asked, nugetFailed, asked
		doc.Results = append(doc.Results, rows...)
		warnings = append(warnings, nugetWarnings...)
	case searched != "":
		from := slices.DeleteFunc(slices.Clone(ecoProjects), func(p *ecoProject) bool { return p.project.Ecosystem != searched })
		source := ""
		if len(sourceNames) > 0 {
			// Search from the projects that offer the source.
			var offering []*ecoProject
			var problem error
			for _, p := range from {
				chosen, err := chooseSource(p, sourceNames[0])
				if err != nil {
					problem = cmp.Or(problem, err)
					continue
				}
				source = chosen
				offering = append(offering, p)
			}
			if len(offering) == 0 {
				return inv.fail(ExitUsage, "invalid --source: %v", problem)
			}
			from = offering
		}
		metaCtx, cancel := metadataContext(ctx, inv)
		results, failures, asked := ecoSearchFrom(metaCtx, from, source, query, 50)
		timedOut := metadataTimedOut(ctx, metaCtx)
		cancel()
		if ctx.Err() != nil {
			return ExitInterrupted
		}
		if timedOut {
			return inv.fail(ExitTimeout, "timed out after %s searching registries; pass --timeout to allow longer", defaultMetadataTimeout)
		}
		attempted, failed = asked, len(failures)
		for _, err := range failures {
			warnings = append(warnings, fmt.Sprintf("%s search failed: %v", searched, err))
		}
		warnings = append(warnings, searchNotes(from, query)...)
		for _, result := range results {
			row := searchRow{
				Ecosystem: string(searched), Package: result.Name, Version: result.Latest, Description: result.Description, Authors: []string{},
				Source: model.SourceLabel(result.project.adapter, ecosystem.Dependency{Source: result.Source}),
			}
			if result.Source == "" {
				row.Source = ""
			}
			if result.Deprecated != "" {
				row.Deprecated = stringPtr(result.Deprecated)
			}
			doc.Results = append(doc.Results, row)
		}
		// A package of the exact name comes first.
		slices.SortStableFunc(doc.Results, func(a, b searchRow) int {
			return cmp.Compare(boolRank(strings.EqualFold(b.Package, query)), boolRank(strings.EqualFold(a.Package, query)))
		})
	}
	doc.Warnings = redactAll(warnings)
	r.emitWarnings(warnings)
	if searchNuGet && len(sourceNames) > 0 && nugetAttempted == 0 {
		return inv.fail(ExitUsage, "none of the requested --source names are HTTP sources that support search")
	}
	if ctx.Err() != nil {
		return ExitInterrupted
	}
	if attempted > 0 && failed == attempted {
		return inv.fail(ExitSource, "every searched source failed")
	}
	partial := failed > 0
	if partial {
		doc.Status = "partial"
	}
	columns := searchColumns
	for _, row := range doc.Results {
		if row.Ecosystem != string(ecosystem.NuGet) {
			columns = append([]cliColumn{{"ECOSYSTEM", "ecosystem"}}, searchColumns...)
			break
		}
	}
	code = inv.emit(cliResult{Document: doc, Items: doc.Results, Columns: columns})
	if code == ExitSuccess && partial {
		return ExitPartial
	}
	return code
}

// boolRank orders false before true.
func boolRank(b bool) int {
	if b {
		return 1
	}
	return 0
}

// privateNuGetQuery reports whether package source mapping names query, or
// a word of it, as a package that nuget.org does not supply. Without a .NET
// project here it goes by the NuGet.Config files one here would use: the
// directory can be a crate's in a repository that has .NET projects.
func privateNuGetQuery(snapshot *workspaceSnapshot, query string) bool {
	sources, mapping := snapshot.Sources, snapshot.SourceMapping
	if len(snapshot.ParsedProjects) == 0 {
		if config, err := nugetconfig.ResolveWorkspace([]nugetconfig.Project{{Path: filepath.Join(snapshot.ProjectDir, "_.csproj")}}); err == nil {
			sources, mapping = config.Sources, config.Mapping
		}
	}
	words := strings.FieldsFunc(query, func(r rune) bool { // at what no package ID has
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !strings.ContainsRune("._-", r)
	})
	return slices.ContainsFunc(words, func(name string) bool {
		name = strings.Trim(name, ".-")
		return mapping.Names(nugetconfig.WorkspaceScope, name) &&
			!slices.ContainsFunc(sources, func(s nugetconfig.Source) bool {
				return nuget.PublicSearchSource(s.Name, s.URL) && mapping.Allows(s.Name, s.URL, name)
			})
	})
}

// searchableSource lets nuget.SearchServices choose among configured
// sources.
type searchableSource struct{ nugetconfig.Source }

func (s searchableSource) SourceName() string { return s.Name }
func (s searchableSource) SourceURL() string  { return s.URL }

func searchableSources(sources []nugetconfig.Source) []searchableSource {
	out := make([]searchableSource, len(sources))
	for i, s := range sources {
		out[i] = searchableSource{s}
	}
	return out
}

// searchNuGet searches the workspace's HTTP NuGet sources, or the --source
// ones, exact matches first.
func (r *cliRuntime) searchNuGet(ctx context.Context, inv *cliInvocation, snapshot *workspaceSnapshot, query string) (rows []searchRow, warnings []string, attempted, failed int) {
	prerelease := inv.args.bools["prerelease"] || cliUpdateTarget(inv.args).AlwaysPrerelease()
	wantedSources := make(map[string]bool)
	for _, name := range inv.args.values["source"] {
		wantedSources[strings.ToLower(name)] = true
	}
	seen := make(map[string]bool)
	sources := snapshot.Sources
	if len(wantedSources) == 0 {
		// A query that names a privately mapped package is not sent to
		// nuget.org; --source nuget.org still asks it on request.
		sources = nil
		for _, s := range nuget.SearchServices(searchableSources(snapshot.Sources), query, func(s searchableSource, id string) bool {
			return snapshot.SourceMapping.Allows(s.Name, s.URL, id)
		}) {
			sources = append(sources, s.Source)
		}
		if privateNuGetQuery(snapshot, query) { // also as packageid:NAME, or one word of several
			sources = slices.DeleteFunc(sources, func(s nugetconfig.Source) bool { return nuget.PublicSearchSource(s.Name, s.URL) })
		}
	}
	for _, source := range sources {
		if len(wantedSources) > 0 && !wantedSources[strings.ToLower(source.Name)] {
			continue
		}
		if !source.IsHTTP() {
			warnings = append(warnings, fmt.Sprintf("source %s is restore-only and cannot be searched", source.Name))
			continue
		}
		attempted++
		service, err := r.newService(ctx, source)
		if err != nil {
			failed++
			warnings = append(warnings, fmt.Sprintf("source %s unavailable: %v", source.Name, err))
			continue
		}
		results, err := service.SearchProgressContext(ctx, query, feed.SearchOptions{
			Take:         50,
			Prerelease:   prerelease,
			PrivateQuery: snapshot.SourceMapping.Names(nugetconfig.WorkspaceScope, query),
		}, nil)
		if err != nil {
			failed++
			warnings = append(warnings, fmt.Sprintf("source %s search failed: %v", source.Name, err))
			continue
		}
		for _, result := range results {
			if !snapshot.SourceMapping.Allows(source.Name, source.URL, result.ID) {
				continue
			}
			key := strings.ToLower(result.ID)
			if seen[key] {
				continue
			}
			seen[key] = true
			authors := append([]string{}, result.Authors...)
			rows = append(rows, searchRow{Ecosystem: string(ecosystem.NuGet), Package: result.ID, Version: result.Version, Description: result.Description, Authors: authors, Source: source.Name, Downloads: result.TotalDownloads, Verified: result.Verified})
		}
	}
	sort.SliceStable(rows, func(i, j int) bool {
		iExact := strings.EqualFold(rows[i].Package, query)
		jExact := strings.EqualFold(rows[j].Package, query)
		if iExact != jExact {
			return iExact
		}
		return strings.ToLower(rows[i].Package) < strings.ToLower(rows[j].Package)
	})
	return rows, warnings, attempted, failed
}

func containsFold(values []string, target string) bool {
	for _, value := range values {
		if strings.EqualFold(value, target) {
			return true
		}
	}
	return false
}

type restoreRow struct {
	// Ecosystem is nuget for dotnet restore, or the ecosystem whose
	// lockfile the row updates.
	Ecosystem   string `json:"ecosystem"`
	Project     string `json:"project"`
	ProjectPath string `json:"projectPath"`
	// Command is what ran: dotnet restore, or the package manager's
	// lockfile update, such as cargo update --workspace.
	Command string `json:"command"`
	// Lockfile is the lockfile a package manager updated; null for NuGet.
	Lockfile *string `json:"lockfile"`
	Status   string  `json:"status"`
	Error    *string `json:"error"`
}

type restoreDocument struct {
	cliDocHeader
	Workspace string       `json:"workspace"`
	Projects  []restoreRow `json:"projects"`
	Warnings  []string     `json:"warnings"`
}

var restoreColumns = []cliColumn{{"PROJECT", "project"}, {"STATUS", "status"}, {"PATH", "projectPath"}, {"ERROR", "error"}}

func (r *cliRuntime) runRestore(ctx context.Context, inv *cliInvocation) ExitCode {
	doc := &restoreDocument{cliDocHeader: newDocHeader("restore", "ok"), Projects: []restoreRow{}, Warnings: []string{}}
	inv.document = doc
	scope := newCLIEcosystemScope(inv.args)
	if code := inv.refuseWhenScopeOff(scope); code != ExitSuccess {
		return code
	}
	snapshot, code := r.loadCLIWorkspaceWith(ctx, inv, scope.wantsOthers(), func(root string) { doc.Workspace = root })
	if code != ExitSuccess {
		return code
	}
	all := inv.args.bools["all"]
	projects, loadWarnings := loadCLIEcoProjects(snapshot, scope, UpdateTargetCompatibleStable)
	unread := unreadManifests(snapshot, projects, loadWarnings)
	warnings := append(scope.turnedOff(), loadWarnings...)
	asked := unreadAsked(inv, doc.Workspace, unread)
	restorable := func(manifests []string) []string {
		return slices.DeleteFunc(slices.Clone(manifests), func(path string) bool {
			return slices.ContainsFunc(projects, func(p *ecoProject) bool {
				return sameOwnerFile(ownManifest(p), path) && !canRestore(p)
			})
		})
	}
	if code := resolveFileTargets(inv, scope, projects, snapshot.ParsedProjects, doc.Workspace, unread, restorable); code != ExitSuccess {
		return code
	}
	matched, rest := ecoFileTargets(projects, doc.Workspace, inv.args.values["file"])
	var ecoTargets []*ecoProject
	if all {
		ecoTargets = projects
	} else {
		for _, raw := range inv.args.values["file"] {
			for _, p := range matched[raw] {
				if refusal := ecoRefreshRefusal(p); refusal != "" {
					return inv.fail(ExitRefused, "%s", refusal)
				}
				ecoTargets = append(ecoTargets, p)
			}
		}
	}
	var targets []*msbuild.ParsedProject
	if scope.wants(ecosystem.NuGet) && (all || len(rest) > 0) {
		var err error
		if targets, err = mutationTargets(snapshot, doc.Workspace, rest, all, ""); err != nil {
			return inv.fail(ExitUsage, "%v", err)
		}
	} else if len(rest) > 0 {
		return inv.fail(ExitUsage, "--file target is not a project of the selected ecosystems: %s", rest[0])
	}
	refusal := ""
	targets = slices.DeleteFunc(targets, func(p *msbuild.ParsedProject) bool {
		if !p.UsesPackagesConfig() {
			return false
		}
		refusal = cmp.Or(refusal, p.FileName+": "+nuget.PackagesConfigRestore)
		warnings = append(warnings, p.FileName+": "+nuget.PackagesConfigRestore)
		return true
	})
	if refusal != "" && !all {
		return inv.fail(ExitRefused, "%s", refusal)
	}
	// NuGet's steps run first, then the other ecosystems' in the order of
	// their targets.
	steps := planNuGetRestore(snapshot, targets, r.restoreChanged)
	steps = append(steps, planEcoRestoreEdited(projects, ecoTargets, r.restoreChanged, nil, r.restoreMoves)...)
	if len(steps) == 0 {
		if all && len(unread) > 0 && r.restored == nil {
			return r.failUnread(inv, &doc.Warnings, warnings, unread[0].warning)
		}
		if refusal != "" {
			return inv.fail(ExitRefused, "nothing to restore: %s", refusal)
		}
		return inv.fail(ExitRefused, "nothing to restore: this workspace has no project guget can restore")
	}
	doc.Warnings = redactAll(warnings)
	if r.restored == nil {
		// An update without PACKAGE, whose restore this is, said them.
		r.emitWarnings(warnings)
	}
	rows, code := r.runRestorePlan(ctx, steps, inv.args.bools["interactive"])
	doc.Projects = rows
	if code == ExitInterrupted || ctx.Err() != nil {
		return ExitInterrupted
	}
	if code != ExitSuccess {
		doc.Status = "failed"
		inv.failure = restoreFailure(rows)
		message := inv.failure
		doc.Error = &message
	} else if len(asked) > 0 && r.restored == nil {
		code, doc.Status = ExitPartial, "partial"
	}
	columns := restoreColumns
	for _, row := range rows {
		if row.Ecosystem != string(ecosystem.NuGet) {
			columns = append([]cliColumn{{"ECOSYSTEM", "ecosystem"}}, restoreColumns...)
			break
		}
	}
	if outputCode := inv.emitAfterWrite(cliResult{Document: doc, Items: doc.Projects, Columns: columns}); outputCode != ExitSuccess {
		return outputCode
	}
	return code
}

func restoreFailure(rows []restoreRow) string {
	failed := 0
	for _, row := range rows {
		if row.Status == "failed" {
			failed++
		}
	}
	return fmt.Sprintf("restore failed for %d of %d project(s) or lockfile(s)", failed, len(rows))
}

// workspaceOutputInputs lists the files an --output file must not replace:
// the workspace inputs, each project's lock file under any name NuGet may
// use, the solution files found, and global.json in the workspace or project
// directories or above them. Paths need not exist.
func workspaceOutputInputs(snapshot *workspaceSnapshot) []string {
	inputs := workspaceInputPaths(snapshot.ProjectDir, snapshot)
	inputs = append(inputs, snapshot.SolutionFiles...)
	inputs = append(inputs, snapshot.EcosystemFiles...)
	inputs = append(inputs, snapshot.UnreadProjectFiles...)
	dirs := []string{snapshot.ProjectDir}
	for _, project := range snapshot.ParsedProjects {
		inputs = append(inputs, project.FilePath)
		dir := filepath.Dir(project.FilePath)
		dirs = append(dirs, dir)
		if project.LockFile.Path != "" {
			inputs = append(inputs, project.LockFile.Path)
		}
		name := strings.TrimSuffix(filepath.Base(project.FilePath), filepath.Ext(project.FilePath))
		inputs = append(inputs,
			filepath.Join(dir, "packages.lock.json"),
			filepath.Join(dir, "packages."+name+".lock.json"),
			filepath.Join(dir, "packages."+strings.ReplaceAll(name, " ", "_")+".lock.json"))
	}
	seen := make(map[string]bool)
	for _, start := range dirs {
		for dir := start; dir != "" && !seen[dir]; dir = filepath.Dir(dir) {
			seen[dir] = true
			inputs = append(inputs, filepath.Join(dir, "global.json"))
			if filepath.Dir(dir) == dir {
				break
			}
		}
	}
	return inputs
}

// preflightOutputPath refuses an --output path that is one of inputs, is not a
// regular file, or sits in a directory where Guget cannot create files.
func preflightOutputPath(path string, inputs []string) error {
	if path == "" || path == "-" {
		return nil
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	existing, statErr := os.Stat(abs)
	if statErr == nil && !existing.Mode().IsRegular() {
		return fmt.Errorf("output is not a regular file: %s", abs)
	}
	if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
		return statErr
	}
	for _, source := range inputs {
		if source == "" {
			continue
		}
		sourceAbs, _ := filepath.Abs(source)
		info, err := os.Stat(sourceAbs)
		if outputPathIdentity(sourceAbs) == outputPathIdentity(abs) || existing != nil && err == nil && os.SameFile(existing, info) {
			return fmt.Errorf("output would overwrite a workspace input: %s", abs)
		}
	}
	temporary, err := os.CreateTemp(filepath.Dir(abs), ".guget-output-check-*")
	if err != nil {
		return err
	}
	name := temporary.Name()
	closeErr := temporary.Close()
	removeErr := os.Remove(name)
	if closeErr != nil {
		return closeErr
	}
	return removeErr
}

func outputPathIdentity(path string) string {
	if canonical, err := filepath.EvalSymlinks(path); err == nil {
		return canonical
	}
	if parent, err := filepath.EvalSymlinks(filepath.Dir(path)); err == nil {
		return filepath.Join(parent, filepath.Base(path))
	}
	return filepath.Clean(path)
}
