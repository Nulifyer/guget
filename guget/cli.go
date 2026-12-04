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

	"github.com/nulifyer/guget/internal/atomicfile"
	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/nuget"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/projectedit"
	"github.com/nulifyer/guget/internal/logging"
	"github.com/nulifyer/guget/internal/model"
	"github.com/nulifyer/guget/internal/selfupdate"
	"github.com/nulifyer/guget/internal/toolrun"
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
		Name: "list", Order: 10, Summary: "list the packages every project in the workspace uses",
		Description: "List the packages of every discovered project in each ecosystem the ecosystems setting turns on: NuGet (one row per project, package, and target framework), npm (npm, bun, pnpm, yarn), LibMan, Go, Cargo, Python (uv, Poetry, PDM, pip), and Maven/Gradle. Other ecosystems are read from manifests and lockfiles directly, without their package managers.",
		Flags: joinFlags(workspaceFlags(), []cliFlagSpec{
			flagEcosystem,
			{Name: "framework", Value: "TFM", Repeatable: true, Description: "only NuGet rows for this target framework; other ecosystems have none, so their rows are left out"},
			{Name: "direct", Description: "only direct references"},
			{Name: "include-transitive", Description: "add transitive packages: NuGet's from restore, other ecosystems' from their lockfiles or the package manager's graph"},
			{Name: "outdated", Description: "only rows with an update target under the update-target policy; fetches metadata"},
			{Name: "vulnerable", Description: "only rows whose version has known vulnerabilities; fetches metadata"},
			{Name: "deprecated", Description: "only rows whose version is deprecated; fetches metadata"},
			{Name: "metadata", Description: "fetch package metadata from the sources to fill the update, vulnerability, and deprecation fields of every row"},
			flagUpdateTarget,
			flagInteractiveSignIn,
		}, outputFlags(), []cliFlagSpec{timeoutFlag("")}, tailFlags()),
		Notes: []string{
			"--outdated, --vulnerable, and --deprecated combine as any of: a row is listed when it has any selected problem. --outdated lists rows with an update target: for NuGet the newest version the update-target policy allows for the project's frameworks; for other ecosystems the version u writes in the TUI, the newest the declared range allows, or the latest under the stable policy. Without --timeout, fetching metadata stops after 30s and the command exits 124.",
			"Vulnerabilities follow NuGet audit: each NuGet project's NuGetAudit, NuGetAuditLevel, and NuGetAuditSuppress apply, and the vulnerability data of the <auditSources> in NuGet.Config (or of the package sources when there are none) adds to what the sources' package metadata reports.",
			"Exit status 7 means some data could not be produced, for example when MSBuild evaluation, restore metadata, or some package metadata or vulnerability data is missing; warnings say what. 3 means every source failed.",
		},
		Row: func(*cliInvocation) any { return cliPackageRow{} },
		Run: (*cliRuntime).runList,
	})
	registerCLIVerb(cliVerbSpec{
		Name: "show", Order: 20, Summary: "show one package across projects",
		Description: "Show every reference to PACKAGE in the workspace, in every ecosystem that declares it. An unreferenced package is not an error: the result is empty and a warning says so.",
		Positionals: []cliPositionalSpec{{Name: "PACKAGE"}},
		Flags: joinFlags(workspaceFlags(), []cliFlagSpec{
			flagEcosystem,
			{Name: "framework", Value: "TFM", Repeatable: true, Description: "only NuGet rows for this target framework; other ecosystems have none, so their rows are left out"},
			{Name: "direct", Description: "only direct references"},
			{Name: "include-transitive", Description: "add transitive packages: NuGet's from restore, other ecosystems' from their lockfiles or the package manager's graph"},
			{Name: "versions", Description: "also list the versions the sources of the declaring projects publish, newest first; fetches metadata"},
			flagInteractiveSignIn,
		}, outputFlags(), []cliFlagSpec{timeoutFlag("")}, tailFlags()),
		Notes: []string{"With --versions, table, TSV, jsonl, and templates print one row per published version instead of one per reference; the JSON document has both, in packages and versions."},
		Row: func(inv *cliInvocation) any {
			if inv.args.bools["versions"] {
				return versionRow{}
			}
			return cliPackageRow{}
		},
		Run: (*cliRuntime).runList,
	})
	registerCLIVerb(cliVerbSpec{
		Name: "sources", Order: 30, Summary: "show the package sources and registries the workspace uses",
		Description: "Show the NuGet sources and package source mapping patterns that apply to the workspace, and the registries the projects of other ecosystems use, with the scope each serves (an npm scope, GOPRIVATE, a Cargo registry). Credentials are never shown: URLs are redacted, and authenticated says only whether Guget found credentials.",
		Flags:       joinFlags(workspaceFlags(), []cliFlagSpec{flagEcosystem}, outputFlags(), []cliFlagSpec{timeoutFlag("")}, tailFlags()),
		Row:         func(*cliInvocation) any { return sourceRow{} },
		Run:         (*cliRuntime).runSources,
	})
	registerCLIVerb(cliVerbSpec{
		Name: "search", Order: 40, Summary: "search the workspace's package sources",
		Description: "Search the workspace's HTTP NuGet sources for QUERY, or the registries the projects of another ecosystem use. Without --ecosystem, search covers NuGet when the workspace has .NET projects, or else the one ecosystem it has; a workspace with several other ecosystems needs --ecosystem. Local and UNC NuGet sources support restore only and are skipped with a warning.",
		Positionals: []cliPositionalSpec{{Name: "QUERY"}},
		Flags: joinFlags(workspaceFlags(), []cliFlagSpec{
			flagEcosystem,
			{Name: "source", Value: "NAME", Repeatable: true, Description: "search only this configured NuGet source, or this source of an ecosystem whose manifest names one (a LibMan provider such as unpkg, a Cargo registry such as crates-io); see guget sources"},
			{Name: "prerelease", Description: "include NuGet prerelease versions; on by default when the update-target setting is compatible"},
			flagInteractiveSignIn,
		}, outputFlags(), []cliFlagSpec{timeoutFlag("30s")}, tailFlags()),
		Notes: []string{
			"For NuGet, version is the newest stable version, or the newest version with --prerelease; downloads and verified are what the source reports (nuget.org reports both) and null when it reports nothing.",
			"PyPI has no search service: for Python, QUERY is looked up as an exact package name, and the result is that package or nothing.",
			"Go searches pkg.go.dev, except that a QUERY matching GOPRIVATE, GONOSUMDB, or GONOPROXY is looked up as an exact module path through the configured proxies and never sent to pkg.go.dev.",
			"Exit status 7 means some sources failed and the results come from the rest; 3 means every searched source failed; 4 means the workspace has several ecosystems and --ecosystem does not choose.",
		},
		Row: func(*cliInvocation) any { return searchRow{} },
		Run: (*cliRuntime).runSearch,
	})
	registerCLIVerb(mutationVerbSpec("add", 50))
	registerCLIVerb(mutationVerbSpec("update", 60))
	registerCLIVerb(mutationVerbSpec("remove", 70))
	registerCLIVerb(cliVerbSpec{
		Name: "restore", Order: 80, Summary: "restore .NET projects and update lockfiles",
		Description: "Run dotnet restore for each target .NET project, and bring each other project's lockfile up to date with its package manager (npm install --package-lock-only, cargo update --workspace, uv lock, and so on), and run libman restore for each LibMan project, which has no lockfile, as r and R do in the TUI. Workspace members share their root's lockfile, which is updated once. A failure does not stop the others; the command exits 6 if any failed.",
		Flags: joinFlags(workspaceFlags(), []cliFlagSpec{
			flagEcosystem,
			{Name: "file", Value: "PROJECT", Kind: valueFile, Repeatable: true, Description: "restore this discovered project, or update this manifest's lockfile (restore a libman.json's libraries), relative to --project"},
			{Name: "all", Description: "restore every .NET project and LibMan project, and update every lockfile guget can"},
			{Name: "interactive", Description: "let dotnet prompt for package-source authentication"},
		}, outputFlags(), []cliFlagSpec{timeoutFlag("")}, tailFlags()),
		Validate: func(inv *cliInvocation) error {
			if inv.args.bools["all"] == (len(inv.args.values["file"]) > 0) {
				return errors.New("choose exactly one restore scope: repeatable --file or --all")
			}
			return nil
		},
		Row: func(*cliInvocation) any { return restoreRow{} },
		Run: (*cliRuntime).runRestore,
	})
	registerCLIVerb(cliVerbSpec{
		Name: "completion", Order: 90, Summary: "emit completion for bash, zsh, or fish",
		Description: "Print a shell completion script. Completion covers commands, each command's flags, and flag values with fixed choices.\n\n  bash: source <(guget completion bash)\n  zsh:  source <(guget completion zsh)\n  fish: guget completion fish | source",
		Positionals: []cliPositionalSpec{{Name: "SHELL", Kind: valueChoice, Choices: completionShells}},
		Flags:       tailFlags(),
		Run:         (*cliRuntime).runCompletion,
	})
	registerCLIVerb(cliVerbSpec{
		Name: "self-update", Order: 100, Summary: "update the Guget executable (--check to inspect only)",
		Description: "Replace this Guget executable with the latest stable release.",
		Flags:       joinFlags([]cliFlagSpec{{Name: "check", Description: "report whether a newer release exists without installing it"}}, tailFlags()),
		Run: func(r *cliRuntime, ctx context.Context, inv *cliInvocation) ExitCode {
			return r.runSelfUpdateWith(ctx, inv, selfupdate.New(version, nil), os.Executable)
		},
	})
	registerCLIVerb(cliVerbSpec{
		Name: "version", Order: 110, Summary: "print the Guget version",
		Flags: tailFlags(),
		Run: func(r *cliRuntime, _ context.Context, _ *cliInvocation) ExitCode {
			fmt.Fprintln(r.stdout, versionString())
			return ExitSuccess
		},
	})
	registerCLIVerb(cliVerbSpec{
		Name: "help", Order: 120, Summary: "show help for Guget or one command",
		Positionals: []cliPositionalSpec{{Name: "COMMAND", Optional: true, Kind: valueChoice, ChoicesFunc: cliVerbAndAliasNames}},
		Flags:       tailFlags(),
		Run:         (*cliRuntime).runHelp,
	})
}

func mutationVerbSpec(verb string, order int) cliVerbSpec {
	spec := cliVerbSpec{Name: verb, Order: order, Positionals: []cliPositionalSpec{{Name: "PACKAGE"}}}
	scope := []cliFlagSpec{{Name: "file", Value: "PROJECT", Kind: valueFile, Repeatable: true, Description: "edit this discovered project, relative to --project"}}
	if verb == "update" {
		scope[0].Description = "edit this discovered project or manifest (package.json, Cargo.toml, ...), relative to --project"
	}
	selectors := []cliFlagSpec{
		{Name: "version", Value: "VERSION", Description: "the version to write; a NuGet version range also works for .NET projects"},
	}
	var extra []cliFlagSpec
	switch verb {
	case "add":
		spec.Summary = "add a package to explicit --file targets"
		spec.Description = "Add PACKAGE to each --file target: a .NET project, or a manifest of another ecosystem (package.json, Cargo.toml, go.mod, pyproject.toml, pom.xml, build.gradle, libman.json, ...). In a central package management workspace the version goes to Directory.Packages.props. Other ecosystems write the declaration the way their package manager does, such as npm's ^ prefix. One add writes to one ecosystem."
		scope[0].Description = "add to this discovered project or manifest, relative to --project"
		selectors = append(selectors, versionSelectorFlags("add")...)
		extra = append(extra, flagEcosystem, cliFlagSpec{Name: "source", Value: "NAME", Description: "take PACKAGE from this source of another ecosystem's manifest: a LibMan provider (cdnjs, jsdelivr, unpkg) or a Cargo registry; default: the manifest's default source. .NET projects and ecosystems that pick the source from configuration take none"}, cliFlagSpec{Name: "kind", Value: "KIND", Description: "the section of another ecosystem's manifest to add to, in its own words (devDependencies, dev-dependencies, testImplementation, ...); default: the first section the manifest offers, its regular dependencies"})
		spec.Notes = append(spec.Notes,
			"Without --version, add writes the update target: the newest version the update-target policy allows for the targets (under compatible-stable, the newest stable version every target's frameworks or platforms can use). --latest writes the latest stable version instead. In a central package management workspace the version must be available from the NuGet sources of every project that takes its version from Directory.Packages.props.",
			"For other ecosystems the version is checked against the registries the manifest uses: exit status 3 means no registry answered, and 4 means the version is not published or PACKAGE is already declared in that section. guget edits manifests only; --restore then updates their lockfiles with the package manager, or runs libman restore.",
			"--source chooses where another ecosystem's manifest takes PACKAGE from, for ecosystems whose manifest names it: LibMan's providers and Cargo's registries (crates-io for crates.io). The version is checked in that source. A name the manifest cannot use exits 1 and lists the ones it can; other ecosystems pick the source from their configuration and exit 1 for any --source.")
	case "update":
		spec.Summary = "update one package, or every outdated package, in --file targets or --all"
		spec.Positionals[0].Optional = true
		spec.Description = "Update the version of PACKAGE where it is owned, in whichever ecosystem declares it: NuGet, or npm, LibMan, Go, Cargo, Python, and Maven/Gradle. Without a version selector each declaration moves to its update target under the update-target policy, as u does in the TUI; one with nothing newer is left unchanged. --latest moves it to the latest stable version, as a does. --all covers only projects that reference PACKAGE. When more than one ecosystem declares PACKAGE, choose one with --ecosystem. NuGet exact pins such as [1.2.3] are skipped by --all and refused for --file unless --include-pinned is given.\n\nWithout PACKAGE, update moves every outdated direct package of the targets (--file) or of the workspace (--all) to its update target, or with --latest to the latest stable version: the packages guget list --outdated --direct reports. Exact pins are skipped unless --include-pinned is given. Each package is planned and written on its own; with --restore, one restore of the edited ecosystems runs at the end."
		selectors = append(selectors, versionSelectorFlags("update")...)
		spec.Notes = append(spec.Notes,
			"Other ecosystems keep the declaration's style: ^1.2.3 updated to 2.0.0 becomes ^2.0.0. guget edits their manifests only; --restore then updates their lockfiles with the package manager, as guget restore does.",
			"Without --timeout, fetching package metadata stops after 30s and the command exits 124. Exit status 3 means no source supplied PACKAGE, or a source failed while checking a version for a shared file; 7 means some sources failed and the version was chosen from the rest, or, without PACKAGE, that some packages were updated and others failed. 4 means the edit was refused, for example when PACKAGE is declared in more than one ecosystem, or only where guget cannot edit its version.")
		scope = append(scope, cliFlagSpec{Name: "all", Description: "every discovered project that references PACKAGE; without PACKAGE, every project"})
		extra = append(extra, flagEcosystem, cliFlagSpec{Name: "include-pinned", Description: "also update exact NuGet [x.y.z] pins"})
	case "remove":
		spec.Summary = "remove a package from --file targets or --all"
		spec.Description = "Remove PACKAGE from each target, in whichever ecosystem declares it: the reference in a .NET project, or the declaration in another ecosystem's manifest. A shared central version, catalog entry, or version property that other declarations still use stays in place. When more than one ecosystem declares PACKAGE, choose one with --ecosystem."
		spec.Notes = append(spec.Notes,
			"Exit status 4 means the removal was refused: PACKAGE is declared in more than one ecosystem, or a declaration is inherited or vendored and cannot be removed by editing the target's own files. For other ecosystems --restore then updates the lockfiles with the package manager.")
		extra = append(extra, flagEcosystem)
		scope[0].Description = "remove from this discovered project or manifest, relative to --project"
		scope = append(scope, cliFlagSpec{Name: "all", Description: "every discovered project that references PACKAGE"})
		selectors = nil
	}
	spec.Flags = joinFlags(workspaceFlags(), scope, selectors, extra, []cliFlagSpec{
		{Name: "dry-run", Description: "print the planned changes without writing files"},
		{Name: "restore", Description: "after a successful edit, run dotnet restore for the targets and every project the edit affects, or update the lockfiles of other ecosystems' projects (libman restore for LibMan)"},
		interactiveMutationFlag(verb),
	}, outputFlags(), []cliFlagSpec{timeoutFlag("")}, tailFlags())
	spec.Notes = append([]string{"A dry run prints one row per planned file change. Applying prints the same rows as a table or TSV, and one result document for json, jsonl, and templates."}, spec.Notes...)
	spec.Validate = func(inv *cliInvocation) error { return validateMutation(verb, inv) }
	spec.Row = func(inv *cliInvocation) any {
		if inv.args.bools["dry-run"] {
			return planRow{}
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
		{Name: "latest", Description: "give " + what + " the latest stable version, whatever the frameworks or the declared range allow (a in the TUI); the version dotnet package update chooses"},
		{Name: "latest-stable", Description: "the same as --latest"},
		{Name: "latest-compatible", Description: "give " + what + " the update target under the compatible-stable policy, the same as --update-target compatible-stable"},
		{Name: "update-target", Value: "TARGET", Kind: valueChoice, Choices: updateTargets,
			Description: "the update-target policy for the version written when no other selector is given: compatible-stable, compatible, or stable", Default: "the update-target setting"},
	}
}

func validateMutation(verb string, inv *cliInvocation) error {
	args := inv.args
	files := args.values["file"]
	if verb == "add" && len(files) == 0 {
		return errors.New("guget add requires one or more explicit --file targets")
	}
	if args.bools["all"] == (len(files) > 0) {
		return errors.New("choose exactly one mutation scope: repeatable --file or --all")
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
	for _, set := range []bool{args.value("version", "") != "", args.bools["latest"], args.bools["latest-compatible"], args.bools["latest-stable"]} {
		if set {
			selectors++
		}
	}
	if selectors > 1 {
		return errors.New("choose at most one version selector: --version, --latest (or --latest-stable), or --latest-compatible; without one, the update target is written")
	}
	if args.value("update-target", "") != "" && selectors > 0 {
		return errors.New("--update-target chooses the update target, which is written when no version selector is given; --version, --latest, --latest-stable, and --latest-compatible name their own version")
	}
	if len(args.positionals) == 0 && args.value("version", "") != "" {
		return errors.New("--version needs a PACKAGE; without one, update moves every outdated package to its update target or, with --latest, to the latest stable version")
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
	newService func(context.Context, NugetSource) (*NugetService, error)
	runCommand func(context.Context, string, []string, io.Reader, io.Writer, io.Writer) error
	// runner runs dotnet for MSBuild evaluation and package graphs; nil runs
	// the real SDK. Tests inject a fake.
	runner msbuild.ProcessRunner
	// refresh runs one lockfile update; nil runs the package manager.
	// Tests inject a fake.
	refresh func(context.Context, lockfileRefresh, io.Writer) error
	// settingWarnings report invalid ecosystems or update-target values,
	// which are ignored.
	settingWarnings []string
	// toolTimeout is the tool-timeout setting, the time limit of each
	// restore and lockfile command.
	toolTimeout time.Duration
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
	// Tools an adapter starts (go mod graph, mvn) take the same limit.
	ctx = toolrun.WithLimit(ctx, r.toolTimeout)
	if r.newService == nil {
		r.newService = NewNugetServiceContext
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

	if len(argv) == 0 {
		fmt.Fprint(r.stderr, cliUsage())
		return ExitUsage
	}
	argv, alias := resolveCLIAlias(argv)
	spec := lookupCLIVerb(argv[0])
	if spec == nil {
		fmt.Fprintf(r.stderr, "guget: unknown command %q\n\n%s", argv[0], cliUsage())
		return ExitUsage
	}
	if wantsHelp(argv[1:]) {
		fmt.Fprint(r.stdout, verbHelp(spec))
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
		defer setInteractiveCredentials(true, r.stderr)()
		if inv.args.value("timeout", "") == "" {
			inv.timeout = 0
		}
	}
	runCtx, cancel := ctx, context.CancelFunc(func() {})
	if inv.timeout > 0 {
		runCtx, cancel = context.WithTimeout(ctx, inv.timeout)
	}
	defer cancel()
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
	inv.addSettingWarnings(document)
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

// addSettingWarnings puts the warnings about ignored settings first in a
// result document's warnings, once.
func (inv *cliInvocation) addSettingWarnings(document any) {
	if len(inv.settingWarnings) == 0 || document == nil {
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
	field.Set(reflect.ValueOf(append(add, current...)))
}

// emit renders a result in the selected format and writes it.
func (inv *cliInvocation) emit(result cliResult) ExitCode {
	inv.addSettingWarnings(result.Document)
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
	inv.addSettingWarnings(result.Document)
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

func (r *cliRuntime) emitWarnings(warnings []string) {
	for _, warning := range warnings {
		fmt.Fprintf(r.stderr, "guget: warning: %s\n", logging.RedactCredentials(warning))
	}
}

func (r *cliRuntime) runHelp(_ context.Context, inv *cliInvocation) ExitCode {
	if len(inv.args.positionals) == 0 {
		fmt.Fprint(r.stdout, cliUsage())
		return ExitSuccess
	}
	name, _ := resolveCLIAlias(inv.args.positionals[:1])
	spec := lookupCLIVerb(name[0])
	if spec == nil {
		fmt.Fprintf(r.stderr, "guget: unknown command %q\n", inv.args.positionals[0])
		return ExitUsage
	}
	fmt.Fprint(r.stdout, verbHelp(spec))
	return ExitSuccess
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

// loadCLIWorkspace resolves --project, scans it, and guards --output. A failed
// step has already been reported when the returned code is not success.
func (r *cliRuntime) loadCLIWorkspace(ctx context.Context, inv *cliInvocation, setWorkspace func(string)) (*workspaceSnapshot, ExitCode) {
	return r.loadCLIWorkspaceWith(ctx, inv, false, setWorkspace)
}

// loadCLIWorkspaceWith is loadCLIWorkspace for a command that also covers
// other ecosystems (others): a workspace without .NET projects, or with
// NuGet turned off, is then not an error.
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
		identity := outputPathIdentity(abs)
		if _, ok := display[identity]; !ok {
			display[identity] = abs
		}
	}
	for _, project := range snapshot.ParsedProjects {
		add(project.FilePath)
	}
	for _, project := range append(append([]*ParsedProject(nil), snapshot.ParsedProjects...), snapshot.PropsProjects...) {
		for _, path := range projectInputPaths(project) {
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

func (d pathDisplay) showAll(paths []string) []string {
	result := make([]string, 0, len(paths))
	for _, path := range paths {
		result = append(result, d.show(path))
	}
	return result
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
	Direct           bool     `json:"direct"`
	Implicit         bool     `json:"implicit"`
	EditSupported    bool     `json:"editSupported"`
	EditReason       *string  `json:"editReason"`
	Locked           bool     `json:"locked"`
	// Global marks a GlobalPackageReference, which NuGet references with
	// PrivateAssets=All in every project importing its file.
	Global        bool    `json:"global"`
	PrivateAssets *string `json:"privateAssets"`
	// Download marks a restore-only PackageDownload, which is not a
	// dependency and which guget does not edit.
	Download bool `json:"download"`
	// Kind is the section that declares the dependency in its ecosystem's
	// own words (devDependencies, dev-dependencies, testImplementation);
	// null for NuGet.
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
	// Assessment fields (update_target.go). They are null (or []) until
	// package metadata is fetched (--metadata, --outdated, --vulnerable,
	// --deprecated), and stay so for PackageDownload rows and packages whose
	// metadata could not be fetched.
	UpdateTarget              *string       `json:"updateTarget"`
	UpdateTargetCompatibility *string       `json:"updateTargetCompatibility"`
	LatestStable              *string       `json:"latestStable"`
	LatestVersion             *string       `json:"latestVersion"`
	Vulnerable                *bool         `json:"vulnerable"`
	Advisories                []cliAdvisory `json:"advisories"`
	Deprecated                *bool         `json:"deprecated"`
	DeprecationReasons        []string      `json:"deprecationReasons"`
	AlternatePackage          *string       `json:"alternatePackage"`
	// MetadataError says the registry could not answer for this row;
	// AdvisoryError says advisories could not be checked (vulnerable is
	// then null). Other ecosystems only; NuGet reports failed sources in
	// warnings.
	MetadataError *string `json:"metadataError"`
	AdvisoryError *string `json:"advisoryError"`
	// LockfileBehind says the lockfile resolves an older version than the
	// manifest asks for. The assessment fields then describe the requested
	// version, as the TUI's row does. Always false for NuGet.
	LockfileBehind bool `json:"lockfileBehind"`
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

var versionColumns = []cliColumn{{"ECOSYSTEM", "ecosystem"}, {"VERSION", "version"}, {"PUBLISHED", "published"}, {"DEPRECATED", "deprecated"}, {"SOURCE", "source"}}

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

func newPackageRow(project *ParsedProject, packageID, framework string) cliPackageRow {
	frameworks := []string{}
	if framework != "" {
		frameworks = []string{framework}
	}
	return cliPackageRow{
		Ecosystem: string(ecosystem.NuGet), Project: project.FileName, ProjectPath: project.FilePath, Package: packageID,
		TargetFramework: stringPtr(framework), TargetFrameworks: frameworks,
		Advisories: []cliAdvisory{}, DeprecationReasons: []string{},
	}
}

func (row *cliPackageRow) setOwners(reference, version string) {
	row.ReferenceOwner = stringPtr(reference)
	row.VersionOwner = stringPtr(version)
	row.OwnerPath = row.VersionOwner
}

// restoreCommand is the guget command that restores one project of the
// workspace at root.
func restoreCommand(root, project string) string {
	file := project
	if rel, err := filepath.Rel(root, project); err == nil {
		file = rel
	}
	return "guget restore --project " + quoteShellArg(root) + " --file " + quoteShellArg(file)
}

// packageRows inspects each project with MSBuild and the restored package
// graph, falling back to declared references when evaluation is unavailable.
// partial reports that some requested data could not be produced.
func (r *cliRuntime) packageRows(ctx context.Context, snapshot *workspaceSnapshot, onlyPackage string, includeTransitive bool) (rows []cliPackageRow, warnings []string, partial bool) {
	rows = make([]cliPackageRow, 0)
	warnings = make([]string, 0)
	paths := newPathDisplay(snapshot)
	inspector := msbuild.MSBuildInspector{Runner: r.runner}
	graph := nuget.NuGetGraphInspector{Runner: r.runner}
	matches := func(id string) bool { return onlyPackage == "" || strings.EqualFold(id, onlyPackage) }
	for _, project := range snapshot.ParsedProjects {
		if ctx.Err() != nil {
			return rows, warnings, true
		}
		before := len(rows)
		evaluated, evalErr := inspector.InspectProject(ctx, project.FilePath)
		resolved, graphErr := graph.ResolveProject(ctx, project.FilePath, includeTransitive)
		resolvedByKey := make(map[string]msbuild.PackageUse)
		for _, use := range resolved {
			resolvedByKey[packageUseKey(use.PackageID, use.TargetFramework, use.Direct)] = use
		}
		if evalErr == nil {
			for _, use := range evaluated.PackageUses {
				if !matches(use.PackageID) {
					continue
				}
				resolvedVersion := ""
				if graphUse, ok := resolvedByKey[packageUseKey(use.PackageID, use.TargetFramework, true)]; ok {
					resolvedVersion = graphUse.ResolvedVersion
				}
				if graphErr == nil && resolvedVersion == "" && !use.Implicit {
					partial = true
					warnings = append(warnings, fmt.Sprintf("%s: resolved version for %s (%s) is missing; restore metadata is incomplete", project.FileName, use.PackageID, use.TargetFramework))
				}
				row := newPackageRow(project, use.PackageID, use.TargetFramework)
				row.RequestedExpression = stringPtr(use.EvaluatedExpression)
				row.ResolvedVersion = stringPtr(resolvedVersion)
				row.setOwners(paths.show(use.ReferenceOwner), paths.show(use.VersionOwner))
				row.Direct, row.Implicit = true, use.Implicit
				row.EditSupported, row.EditReason = use.Edit.Supported, stringPtr(use.Edit.Reason)
				row.Locked = isExactLock(use.EvaluatedExpression)
				row.Global, row.PrivateAssets = use.Global, stringPtr(use.PrivateAssets)
				rows = append(rows, row)
			}
			for _, download := range evaluated.PackageDownloads {
				if !matches(download.PackageID) {
					continue
				}
				row := newPackageRow(project, download.PackageID, download.TargetFramework)
				row.RequestedExpression = stringPtr(download.Version)
				row.setOwners(paths.show(download.Owner), paths.show(download.Owner))
				row.EditReason = stringPtr(downloadEditReason)
				row.Locked, row.Download = isExactLock(download.Version), true
				rows = append(rows, row)
			}
		} else {
			frameworks := make([]string, 0, project.TargetFrameworks.Len())
			for framework := range project.TargetFrameworks {
				frameworks = append(frameworks, framework.String())
			}
			sort.Strings(frameworks)
			if len(frameworks) == 0 {
				frameworks = []string{""}
			}
			declared := 0
			for ref := range project.Packages {
				if !matches(ref.Name) {
					continue
				}
				declared++
				requested := ref.Requested
				if requested == "" {
					requested = ref.Version.String()
				}
				owner := paths.show(project.SourceFileForPackage(ref.Name))
				referenceOwner := paths.show(project.ReferenceFileForPackage(ref.Name))
				for _, framework := range frameworks {
					row := newPackageRow(project, ref.Name, framework)
					row.RequestedExpression = stringPtr(requested)
					if graphUse, ok := resolvedByKey[packageUseKey(ref.Name, framework, true)]; ok {
						row.ResolvedVersion = stringPtr(graphUse.ResolvedVersion)
					}
					row.setOwners(referenceOwner, owner)
					row.Direct = true
					row.EditReason = stringPtr("MSBuild evaluation unavailable")
					row.Locked = ref.Locked
					row.Global, row.PrivateAssets = ref.Global, stringPtr(ref.PrivateAssets)
					rows = append(rows, row)
				}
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
					row.Locked, row.Download = isExactLock(download.Requested), true
					rows = append(rows, row)
				}
			}
			if onlyPackage == "" || declared > 0 {
				partial = true
				warnings = append(warnings, fmt.Sprintf("%s: MSBuild evaluation unavailable; showing declared fallback: %v", project.FileName, evalErr))
			}
		}
		if graphErr != nil && (len(rows) > before || includeTransitive && onlyPackage == "") {
			partial = true
			warning := fmt.Sprintf("%s: resolved versions unavailable: %v", project.FileName, graphErr)
			var notRestored *nuget.NotRestoredError
			if errors.As(graphErr, &notRestored) {
				if !strings.HasSuffix(warning, ".") {
					warning += "."
				}
				warning += " Restore it with: " + restoreCommand(snapshot.ProjectDir, project.FilePath)
			}
			warnings = append(warnings, warning)
		}
		if includeTransitive && graphErr == nil {
			for _, use := range resolved {
				if use.Direct || !matches(use.PackageID) {
					continue
				}
				row := newPackageRow(project, use.PackageID, use.TargetFramework)
				row.ResolvedVersion = stringPtr(use.ResolvedVersion)
				row.EditReason = stringPtr("transitive packages are resolved, not directly editable")
				rows = append(rows, row)
			}
		}
	}
	sortPackageRows(rows)
	return rows, warnings, partial
}

// sortPackageRows orders rows by package ID (case-folded), project path, and
// target framework, with direct references before transitive ones.
func sortPackageRows(rows []cliPackageRow) {
	text := func(value *string) string {
		if value == nil {
			return ""
		}
		return *value
	}
	sort.SliceStable(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		if !strings.EqualFold(a.Package, b.Package) {
			return strings.ToLower(a.Package) < strings.ToLower(b.Package)
		}
		if a.ProjectPath != b.ProjectPath {
			return a.ProjectPath < b.ProjectPath
		}
		if fa, fb := strings.ToLower(text(a.TargetFramework)), strings.ToLower(text(b.TargetFramework)); fa != fb {
			return fa < fb
		}
		if a.Direct != b.Direct {
			return a.Direct
		}
		return a.Package < b.Package
	})
}

func packageUseKey(packageID, framework string, direct bool) string {
	return strings.ToLower(packageID) + "\x00" + strings.ToLower(framework) + fmt.Sprintf("\x00%t", direct)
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
	partial := false
	if scope.wants(ecosystem.NuGet) && len(snapshot.ParsedProjects) > 0 {
		var nugetWarnings []string
		rows, nugetWarnings, partial = r.packageRows(ctx, snapshot, only, args.bools["include-transitive"])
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
		warnings = append(warnings, missingEcosystemWarnings(scope, snapshot, ecoProjects)...)
	}
	assess := filter.Active() || args.bools["metadata"]
	if assess {
		doc.UpdateTarget = stringPtr(string(policy))
		metaCtx, cancel := metadataContext(ctx, inv)
		// The other ecosystems' registries answer while NuGet's sources do.
		var ecoDone sync.WaitGroup
		if len(ecoProjects) > 0 {
			ecoDone.Add(1)
			go func() {
				defer ecoDone.Done()
				var keep func(ecosystem.ID, ecosystem.Dependency) bool
				if only != "" {
					keep = func(id ecosystem.ID, dep ecosystem.Dependency) bool { return samePackage(id, dep.Name, only) }
				}
				assessCLIEcoProjects(metaCtx, ecoProjects, keep)
			}()
		}
		var requests []metadataRequest
		index := make(map[string]int)
		for _, row := range rows {
			if !assessableRow(row) {
				continue
			}
			key := strings.ToLower(row.Package)
			i, seen := index[key]
			if !seen {
				i = len(requests)
				index[key] = i
				requests = append(requests, metadataRequest{ID: row.Package})
			}
			if !slices.Contains(requests[i].Projects, row.ProjectPath) {
				requests[i].Projects = append(requests[i].Projects, row.ProjectPath)
			}
		}
		metadata := r.fetchCLIMetadata(metaCtx, snapshot, requests)
		ecoDone.Wait()
		timedOut := metadataTimedOut(ctx, metaCtx)
		cancel()
		if ctx.Err() != nil {
			return ExitInterrupted
		}
		if timedOut {
			return inv.fail(ExitTimeout, "timed out after %s fetching package metadata; pass --timeout to allow longer", defaultMetadataTimeout)
		}
		warnings = append(warnings, metadata.warnings...)
		if metadata.allSourcesFailed() && len(ecoProjects) == 0 {
			doc.Warnings = redactAll(warnings)
			r.emitWarnings(warnings)
			return inv.fail(ExitSource, "every source failed to supply package metadata")
		}
		partial = partial || metadata.failed > 0 || metadata.incomplete
		assessListRows(rows, snapshot, metadata, policy)
		if filter.Active() {
			filtered := rows[:0]
			for _, row := range rows {
				if nugetRowMatches(filter, row) {
					filtered = append(filtered, row)
				}
			}
			rows = filtered
		}
	}
	listed := ecoListRows(ecoProjects, only, assess)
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
		problems, ecoPartial := ecoAssessmentProblems(ecoProjects, listedRows(listed))
		warnings = append(warnings, problems...)
		partial = partial || ecoPartial
	}
	for _, l := range listed {
		if l.matches(filter) {
			rows = append(rows, l.row)
		}
	}
	if args.bools["include-transitive"] && !args.bools["direct"] && len(ecoProjects) > 0 {
		transitive, graphWarnings, graphPartial := ecoTransitiveRows(ctx, ecoProjects, only)
		if !filter.Active() {
			// Transitive rows carry no assessment, so a filter keeps none.
			rows = append(rows, transitive...)
		}
		warnings = append(warnings, graphWarnings...)
		partial = partial || graphPartial
	}
	sortListRows(rows)
	if verb == "show" && len(rows) == 0 && !filter.Active() {
		warnings = append(warnings, fmt.Sprintf("package %s is not referenced in this workspace", only))
	}
	if verb == "show" && args.bools["versions"] {
		metaCtx, cancel := metadataContext(ctx, inv)
		versions, versionWarnings, _, failed := r.publishedVersions(metaCtx, snapshot, rows, ecoProjects, only)
		timedOut := metadataTimedOut(ctx, metaCtx)
		cancel()
		if ctx.Err() != nil {
			return ExitInterrupted
		}
		if timedOut {
			return inv.fail(ExitTimeout, "timed out after %s fetching package metadata; pass --timeout to allow longer", defaultMetadataTimeout)
		}
		doc.Versions = versions
		warnings = append(warnings, versionWarnings...)
		partial = partial || failed > 0
	}
	for _, artifact := range snapshot.Unsupported {
		warnings = append(warnings, fmt.Sprintf("%s: %s", artifact.Path, artifact.Reason))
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
	// Public marks an ecosystem's public registry; null for NuGet.
	Public *bool `json:"public"`
	// Authenticated says Guget found credentials for the source; the
	// credentials are never shown.
	Authenticated bool `json:"authenticated"`
	// ConfiguredIn is the file or environment variable naming another
	// ecosystem's registry, or null for a built-in default and for NuGet.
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
			row := sourceRow{Ecosystem: string(ecosystem.NuGet), Name: source.Name, URL: logging.RedactURL(source.URL), Capability: capability, Patterns: []string{}, Authenticated: source.Username != "" || source.Password != ""}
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
}

var searchColumns = []cliColumn{{"PACKAGE", "package"}, {"VERSION", "version"}, {"SOURCE", "source"}, {"DESCRIPTION", "description"}}

// searchEcosystems decides what search covers: the ecosystems --ecosystem
// names that have projects here, or else NuGet when it has projects, or
// else the one ecosystem that does. Several without NuGet is ambiguous.
func searchEcosystems(scope cliEcosystemScope, snapshot *workspaceSnapshot, projects []*ecoProject) (nuget bool, others []ecosystem.ID, err error) {
	present := []ecosystem.ID{}
	if scope.wants(ecosystem.NuGet) && len(snapshot.ParsedProjects) > 0 {
		present = append(present, ecosystem.NuGet)
	}
	for _, p := range projects {
		if !slices.Contains(present, p.project.Ecosystem) {
			present = append(present, p.project.Ecosystem)
		}
	}
	switch {
	case len(scope.selected) > 0:
		for _, id := range ecosystemChoices {
			eco := ecosystem.ID(id)
			if !scope.wants(eco) {
				continue
			}
			if eco == ecosystem.NuGet {
				nuget = true
			} else if slices.Contains(present, eco) {
				others = append(others, eco)
			}
		}
	case len(present) == 0 || present[0] == ecosystem.NuGet:
		nuget = ecosystemEnabled(ecosystem.NuGet)
	case len(present) == 1:
		others = present
	default:
		names := make([]string, len(present))
		for i, id := range present {
			names[i] = string(id)
		}
		sort.Slice(names, func(i, j int) bool { return ecosystemRank(names[i]) < ecosystemRank(names[j]) })
		return false, nil, fmt.Errorf("this workspace has projects in more than one ecosystem (%s); choose which to search with --ecosystem", strings.Join(names, ", "))
	}
	return nuget, others, nil
}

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
	searchNuGet, others, err := searchEcosystems(scope, snapshot, ecoProjects)
	if err != nil {
		return inv.fail(ExitRefused, "%v", err)
	}
	if len(scope.selected) == 0 && searchNuGet {
		var also []string
		for _, p := range ecoProjects {
			if id := string(p.project.Ecosystem); !slices.Contains(also, id) {
				also = append(also, id)
			}
		}
		if len(also) > 0 {
			warnings = append(warnings, fmt.Sprintf("searched NuGet; pass --ecosystem %s to search the registries of the other projects here", strings.Join(also, ",")))
		}
	}
	// --source names a NuGet source when NuGet is searched, and otherwise
	// one source of the ecosystem searched.
	sourceNames := inv.args.values["source"]
	if len(sourceNames) > 0 && (searchNuGet && len(others) > 0 || len(others) > 1) {
		return inv.fail(ExitUsage, "--source names a source of one ecosystem; choose that ecosystem with --ecosystem")
	}
	if !searchNuGet && len(sourceNames) > 1 {
		return inv.fail(ExitUsage, "--source can name one %s source at a time", others[0])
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
	if searchNuGet {
		rows, nugetWarnings, searched, nugetFailed := r.searchNuGet(ctx, inv, snapshot, query)
		nugetAttempted = searched
		doc.Results = append(doc.Results, rows...)
		warnings = append(warnings, nugetWarnings...)
		attempted, failed = searched, nugetFailed
	}
	for _, id := range others {
		var projects []*ecoProject
		for _, p := range ecoProjects {
			if p.project.Ecosystem == id {
				projects = append(projects, p)
			}
		}
		source := ""
		if len(sourceNames) > 0 {
			// Search from the projects that offer the source.
			var offering []*ecoProject
			var problem error
			for _, p := range projects {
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
			projects = offering
		}
		metaCtx, cancel := metadataContext(ctx, inv)
		results, failures, searched := ecoSearchFrom(metaCtx, projects, source, query, 50)
		timedOut := metadataTimedOut(ctx, metaCtx)
		cancel()
		if ctx.Err() != nil {
			return ExitInterrupted
		}
		if timedOut {
			return inv.fail(ExitTimeout, "timed out after %s searching registries; pass --timeout to allow longer", defaultMetadataTimeout)
		}
		attempted += searched
		failed += len(failures)
		for _, err := range failures {
			warnings = append(warnings, fmt.Sprintf("%s search failed: %v", id, err))
		}
		for _, result := range results {
			row := searchRow{
				Ecosystem: string(id), Package: result.Name, Version: result.Latest, Description: result.Description, Authors: []string{},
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
	}
	doc.Warnings = redactAll(warnings)
	r.emitWarnings(warnings)
	if searchNuGet && len(inv.args.values["source"]) > 0 && nugetAttempted == 0 {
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

// searchableSource lets nuget.SearchServices choose among configured
// sources.
type searchableSource struct{ NugetSource }

func (s searchableSource) SourceName() string { return s.Name }
func (s searchableSource) SourceURL() string  { return s.URL }

func searchableSources(sources []NugetSource) []searchableSource {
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
			sources = append(sources, s.NugetSource)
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
		results, err := service.SearchOptionsContext(ctx, query, 50, prerelease)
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

type planDocument struct {
	cliDocHeader
	Workspace string `json:"workspace"`
	DryRun    bool   `json:"dryRun"`
	// UpdateTarget is the update-target policy --latest used, or null.
	UpdateTarget *string   `json:"updateTarget"`
	Changes      []planRow `json:"changes"`
	Skipped      int       `json:"skipped"`
	Changed      []string  `json:"changed"`
	Restore      string    `json:"restore"`
	RolledBack   []string  `json:"rolledBack"`
	Conflicting  []string  `json:"conflicting"`
	Unrecovered  []string  `json:"unrecovered"`
	Warnings     []string  `json:"warnings"`
}

var planColumns = []cliColumn{{"OPERATION", "operation"}, {"PACKAGE", "package"}, {"VERSION", "version"}, {"PATH", "path"}}

func (r *cliRuntime) runMutation(ctx context.Context, verb string, inv *cliInvocation) ExitCode {
	args := inv.args
	dryRun := args.bools["dry-run"]
	doc := &planDocument{
		cliDocHeader: newDocHeader(verb, "dry-run"), DryRun: dryRun,
		Changes: []planRow{}, Changed: []string{}, Restore: "not-requested",
		RolledBack: []string{}, Conflicting: []string{}, Unrecovered: []string{}, Warnings: []string{},
	}
	if !dryRun {
		doc.Status = "unchanged"
	}
	inv.document = doc
	if verb == "update" && len(args.positionals) == 0 {
		return r.runUpdateOutdated(ctx, inv, doc)
	}
	// latest: update chooses each declaration's version from the package
	// metadata (the update target, or the latest stable version).
	latest := verb == "update" && args.value("version", "") == ""
	scope := newCLIEcosystemScope(args)
	if verb != "update" && !ecosystemEnabled(ecosystem.NuGet) && !scope.wantsOthers() {
		return inv.fail(ExitRefused, "%s", nugetDisabledMessage())
	}
	if code := inv.refuseWhenScopeOff(scope); code != ExitSuccess {
		return code
	}
	snapshot, code := r.loadCLIWorkspaceWith(ctx, inv, true, func(root string) { doc.Workspace = root })
	if code != ExitSuccess {
		return code
	}
	packageID := args.positionals[0]
	nugetFiles, code := r.routeMutation(ctx, verb, inv, doc, snapshot, scope)
	if code != ExitSuccess || nugetFiles == nil {
		return code
	}
	if version := args.value("version", ""); version != "" {
		if err := projectedit.ValidateVersion(version); err != nil {
			return inv.fail(ExitUsage, "invalid --version: %v", err)
		}
	}
	targets, err := mutationTargets(snapshot, doc.Workspace, *nugetFiles, args.bools["all"], packageID)
	if err != nil {
		return inv.fail(ExitUsage, "%v", err)
	}
	options := mutationOptions{ctx: ctx, runner: r.runner}
	if verb == "update" && !args.bools["include-pinned"] {
		options.skipLocked = args.bools["all"]
		options.refuseLocked = !args.bools["all"]
	}
	partialMetadata := false
	// A version written to a file other projects take it from too must be
	// available from the sources of each of them, not only the targets.
	var owners []sharedOwner
	switch verb {
	case "update":
		owners = sharedOwnersFor(snapshot.SourceMapping, snapshot.ParsedProjects, targets, packageID)
	case "add":
		owners = sharedAddOwners(snapshot.SourceMapping, targets, packageID)
	}
	explicitVersion := args.value("version", "")
	// add without --version writes the version the policy chooses for a new
	// reference, then checks it like an explicit one.
	chooseForAdd := verb == "add" && explicitVersion == ""
	checkShared := !latest && len(owners) > 0 && (chooseForAdd || projectedit.ValidateVersion(explicitVersion) == nil)
	var metadata cliMetadata
	if latest || checkShared || chooseForAdd {
		metaCtx, cancel := metadataContext(ctx, inv)
		request := metadataRequest{ID: packageID}
		for _, target := range targets {
			request.Projects = append(request.Projects, target.FilePath)
		}
		for _, owner := range owners {
			for _, path := range owner.ConsumerPaths() {
				if !slices.Contains(request.Projects, path) {
					request.Projects = append(request.Projects, path)
				}
			}
		}
		metadata = r.fetchCLIMetadata(metaCtx, snapshot, []metadataRequest{request})
		timedOut := metadataTimedOut(ctx, metaCtx)
		cancel()
		if ctx.Err() != nil {
			return ExitInterrupted
		}
		if timedOut {
			return inv.fail(ExitTimeout, "timed out after %s fetching package metadata; pass --timeout to allow longer", defaultMetadataTimeout)
		}
		doc.Warnings = redactAll(metadata.warnings)
		r.emitWarnings(metadata.warnings)
	}
	if chooseForAdd {
		policy := cliUpdateTarget(args)
		doc.UpdateTarget = stringPtr(string(policy))
		version, code := chooseAddVersion(inv, snapshot, metadata, packageID, targets, owners, policy)
		if code != ExitSuccess {
			return code
		}
		explicitVersion = version
		partialMetadata = metadata.incomplete
	}
	if checkShared {
		for _, owner := range owners {
			problem, missing := sharedOwnerVersionProblem(owner, packageID, explicitVersion, func(project *ParsedProject) packageMetadata {
				return metadata.forProject(packageID, project.FilePath)
			})
			switch {
			case problem == "":
			case missing:
				return inv.fail(ExitSource, "%s", problem)
			default:
				return inv.fail(ExitRefused, "edit refused: %s", problem)
			}
		}
	}
	var sharedWarnings []string
	if latest {
		policy := cliUpdateTarget(args)
		doc.UpdateTarget = stringPtr(string(policy))
		// Each project updates from what its own NuGet configuration allows,
		// as restore and dotnet package update resolve each project alone.
		infos := make(map[*ParsedProject]*PackageInfo, len(targets))
		for _, target := range targets {
			info := metadata.forProject(packageID, target.FilePath).Info
			if info == nil && referencesPackage(target, packageID) {
				if len(targets) == 1 {
					return inv.fail(ExitSource, "no source supplied metadata for %s", packageID)
				}
				return inv.fail(ExitSource, "no source that %s may use supplied metadata for %s", target.FileName, packageID)
			}
			infos[target] = info
		}
		partialMetadata = metadata.incomplete
		own := latestVersionSelector(snapshot, func(project *ParsedProject) *PackageInfo {
			if info, ok := infos[project]; ok {
				return info
			}
			return metadata.forProject(packageID, project.FilePath).Info
		}, policy)
		shared := make(map[string]sharedOwner, len(owners))
		for _, owner := range owners {
			shared[snapshotPackageOwner(owner.Consumers[0], packageID)] = owner
		}
		warn := func(format string, args ...any) {
			if warning := fmt.Sprintf(format, args...); !slices.Contains(sharedWarnings, warning) {
				sharedWarnings = append(sharedWarnings, warning)
			}
		}
		// A shared owner gets the target of the versions every project taking
		// its version from it can use; otherwise it is left unchanged.
		options.selectVersion = func(project *ParsedProject, installed PackageReference) (string, bool) {
			owner, isShared := shared[snapshotPackageOwner(project, packageID)]
			if !isShared {
				return own(project, installed)
			}
			name := filepath.Base(owner.Path)
			combined := intersectScopedMetadata(owner.Scopes, metadata.packages[strings.ToLower(packageID)])
			if combined.Info == nil {
				var unknown []string
				for _, consumer := range owner.Consumers {
					if !metadataAnswered(metadata.forProject(packageID, consumer.FilePath)) {
						unknown = append(unknown, consumer.FileName)
					}
				}
				if len(unknown) > 0 {
					partialMetadata = true
					warn("%s in %s left unchanged: %s takes its version from there too, and no source supplied its metadata", packageID, name, strings.Join(unknown, ", "))
				} else {
					warn("%s in %s left unchanged: no version is available from the NuGet sources of every project sharing it (%s)", packageID, name, owner.ConsumerNames())
				}
				return "", false
			}
			version, ok := latestVersionSelector(snapshot, func(*ParsedProject) *PackageInfo { return combined.Info }, policy)(project, installed)
			if !ok {
				if _, newer := own(project, installed); newer {
					warn("%s in %s left unchanged: no newer version is available from the NuGet sources of every project sharing it (%s)", packageID, name, owner.ConsumerNames())
				}
			}
			return version, ok
		}
	}
	plan, rows, skipped, err := planPackageMutation(verb, packageID, explicitVersion, mutationTargetsFor(targets), options)
	if err != nil {
		var evaluation evaluationError
		var pinned pinnedPackageError
		switch {
		case ctx.Err() != nil:
			return ExitInterrupted
		case errors.As(err, &evaluation):
			return inv.fail(ExitWorkspace, "%v", err)
		case errors.As(err, &pinned):
			return inv.fail(ExitRefused, "edit refused: %v; pass --include-pinned to update it", err)
		default:
			return inv.fail(ExitRefused, "edit refused: %v", err)
		}
	}
	if len(sharedWarnings) > 0 {
		doc.Warnings = append(doc.Warnings, redactAll(sharedWarnings)...)
		r.emitWarnings(sharedWarnings)
	}
	paths := newPathDisplay(snapshot)
	for i := range rows {
		rows[i].Path = paths.show(rows[i].Path)
	}
	doc.Changes, doc.Skipped = rows, skipped
	if dryRun {
		if args.bools["restore"] {
			doc.Restore = "skipped-dry-run"
		}
		code := inv.emit(cliResult{Document: doc, Items: doc.Changes, Columns: planColumns})
		if code == ExitSuccess && partialMetadata {
			return ExitPartial
		}
		return code
	}
	if ctx.Err() != nil {
		return ExitInterrupted
	}
	applyResult := cliResult{Document: doc, Items: []*planDocument{doc}, Rows: &doc.Changes, Columns: planColumns}
	result, err := plan.ApplyContext(ctx)
	if err != nil {
		doc.Status = "failed"
		doc.Changed = append(doc.Changed, paths.showAll(result.Changed)...)
		doc.RolledBack = append(doc.RolledBack, paths.showAll(result.RolledBack)...)
		doc.Conflicting = append(doc.Conflicting, paths.showAll(result.Conflicting)...)
		doc.Unrecovered = append(doc.Unrecovered, paths.showAll(result.Unrecovered)...)
		code := inv.fail(ExitWrite, "apply failed: %v", err)
		message := logging.RedactCredentials(inv.failure)
		doc.Error = &message
		if len(result.Unrecovered) > 0 {
			fmt.Fprintf(r.stderr, "guget: inspect and recover these files before retrying: %s\n", strings.Join(doc.Unrecovered, ", "))
		}
		if len(result.Conflicting) > 0 {
			fmt.Fprintf(r.stderr, "guget: external edits were preserved; inspect these conflicts before retrying: %s\n", strings.Join(doc.Conflicting, ", "))
		}
		inv.emitAfterWrite(applyResult)
		if ctx.Err() != nil {
			return ExitInterrupted
		}
		return code
	}
	doc.Changed = append(doc.Changed, paths.showAll(result.Changed)...)
	for _, path := range doc.Changed {
		fmt.Fprintf(r.stderr, "%s: changed %s\n", verb, path)
	}
	if len(doc.Changed) == 0 {
		fmt.Fprintln(r.stderr, "no changes needed")
	} else {
		doc.Status = "changed"
	}
	code = ExitSuccess
	if args.bools["restore"] {
		doc.Restore = "skipped"
		if len(doc.Changed) > 0 {
			var restoreRows []restoreRow
			steps := planRestore(snapshot.ParsedProjects, targets, result.Changed)
			describeRestorePlan(r.stderr, steps)
			restoreRows, code = r.restoreProjects(ctx, steps, args.bools["interactive"])
			doc.Restore = "succeeded"
			if code != ExitSuccess {
				doc.Restore = "failed"
				inv.failure = restoreFailure(restoreRows)
				message := inv.failure
				doc.Error = &message
			}
		}
	}
	if outputCode := inv.emitAfterWrite(applyResult); outputCode != ExitSuccess {
		fmt.Fprintln(r.stderr, "guget: package changes were applied; result output failed, inspect files before retrying")
		return outputCode
	}
	if code == ExitSuccess && partialMetadata {
		return ExitPartial
	}
	return code
}

// referencesPackage reports whether the project declares packageID.
func referencesPackage(project *ParsedProject, packageID string) bool {
	return nuget.ReferencesPackage(project, packageID)
}

func mutationTargetsFor(projects []*ParsedProject) []mutationTarget {
	targets := make([]mutationTarget, 0, len(projects))
	for _, project := range projects {
		targets = append(targets, mutationTarget{project: project})
	}
	return targets
}

// mutationTargets resolves --file paths to discovered projects. With --all it
// returns only the projects that reference packageID, as the TUI does, so an
// unrelated project that needs MSBuild evaluation cannot abort the plan. An
// empty packageID selects every project.
func mutationTargets(snapshot *workspaceSnapshot, root string, files []string, all bool, packageID string) ([]*ParsedProject, error) {
	if all {
		if packageID == "" {
			return append([]*ParsedProject(nil), snapshot.ParsedProjects...), nil
		}
		var targets []*ParsedProject
		for _, target := range declaredPackageTargets(snapshot.ParsedProjects, packageID) {
			targets = append(targets, target.project)
		}
		return targets, nil
	}
	byPath := make(map[string]*ParsedProject, len(snapshot.ParsedProjects))
	for _, project := range snapshot.ParsedProjects {
		abs, err := filepath.Abs(project.FilePath)
		if err != nil {
			return nil, err
		}
		byPath[filepath.Clean(abs)] = project
	}
	var targets []*ParsedProject
	seen := make(map[string]bool)
	for _, raw := range files {
		path := raw
		if !filepath.IsAbs(path) {
			path = filepath.Join(root, path)
		}
		abs, err := filepath.Abs(path)
		if err != nil {
			return nil, err
		}
		abs = filepath.Clean(abs)
		project, ok := byPath[abs]
		if !ok {
			return nil, fmt.Errorf("--file target is not a discovered project in this workspace: %s", raw)
		}
		if !seen[abs] {
			targets = append(targets, project)
			seen[abs] = true
		}
	}
	return targets, nil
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
	warnings := append(scope.turnedOff(), loadWarnings...)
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
	var targets []*ParsedProject
	if scope.wants(ecosystem.NuGet) && (all || len(rest) > 0) {
		var err error
		if targets, err = mutationTargets(snapshot, doc.Workspace, rest, all, ""); err != nil {
			return inv.fail(ExitUsage, "%v", err)
		}
	} else if len(rest) > 0 {
		return inv.fail(ExitUsage, "--file target is not a project of the selected ecosystems: %s", rest[0])
	}
	steps := lockfileRefreshes(ecoTargets, nil)
	if len(targets) == 0 && len(steps) == 0 {
		return inv.fail(ExitRefused, "nothing to restore: this workspace has no .NET projects and no lockfiles guget can update")
	}
	doc.Warnings = redactAll(warnings)
	r.emitWarnings(warnings)
	rows, code := r.restoreProjects(ctx, planRestore(snapshot.ParsedProjects, targets, nil), inv.args.bools["interactive"])
	if code != ExitInterrupted && ctx.Err() == nil && len(steps) > 0 {
		refreshed, refreshCode := r.refreshLockfiles(ctx, steps, projects)
		rows = append(rows, refreshed...)
		if refreshCode != ExitSuccess {
			code = refreshCode
		}
	}
	doc.Projects = rows
	if code == ExitInterrupted || ctx.Err() != nil {
		return ExitInterrupted
	}
	if code != ExitSuccess {
		doc.Status = "failed"
		inv.failure = restoreFailure(rows)
		message := inv.failure
		doc.Error = &message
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

// restoreProjects restores every project in order. A failing project does not
// stop the rest; the result is ExitRestore when any failed. An interrupt or
// timeout stops at the current project.
// The steps come from planRestore, which adds projects an edit affects and
// --force-evaluate for locked lock files.
func (r *cliRuntime) restoreProjects(ctx context.Context, steps []restoreStep, interactive bool) ([]restoreRow, ExitCode) {
	runCommand := r.runCommand
	if runCommand == nil {
		runCommand = r.runTool
	}
	// Only an interactive sign-in reads the terminal; otherwise a prompt
	// fails at once instead of waiting.
	var stdin io.Reader
	if interactive {
		stdin = r.stdin
	}
	rows := make([]restoreRow, 0, len(steps))
	code := ExitSuccess
	for _, step := range steps {
		if ctx.Err() != nil {
			return rows, ExitInterrupted
		}
		if current := step.WithCurrentLockFile(); current.ForceEvaluate != step.ForceEvaluate {
			step = current
			fmt.Fprintf(r.stderr, "guget: restore %s: locked-mode lock file is regenerated with --force-evaluate\n", step.Project.FilePath)
		}
		project := step.Project
		row := restoreRow{Ecosystem: string(ecosystem.NuGet), Project: project.FileName, ProjectPath: project.FilePath, Status: "succeeded"}
		if row.Project == "" {
			row.Project = filepath.Base(project.FilePath)
		}
		args := append([]string(nil), step.Args...)
		if interactive {
			args = append(args, "--interactive")
		}
		row.Command = "dotnet " + strings.Join(args, " ")
		if err := runCommand(ctx, "dotnet", args, stdin, r.stderr, r.stderr); err != nil {
			row.Status = "failed"
			row.Error = stringPtr(logging.RedactCredentials(err.Error()))
			rows = append(rows, row)
			if ctx.Err() != nil {
				return rows, ExitInterrupted
			}
			fmt.Fprintf(r.stderr, "guget: restore %s: %v\n", project.FilePath, logging.RedactCredentials(err.Error()))
			code = ExitRestore
			continue
		}
		rows = append(rows, row)
	}
	return rows, code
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
