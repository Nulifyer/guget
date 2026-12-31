package main

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"

	"golang.org/x/mod/module"
)

// This file is what update, add, remove, and restore work on when neither
// --file nor --all says so. The workspace is the directory the command runs
// in, so running it in a project's directory already names that project.

// defaultScope gives a command without --file and --all the scope of --all,
// and remembers that nobody asked for it. It is an error to give both.
func (inv *cliInvocation) defaultScope() error {
	all, files := inv.args.bools["all"], len(inv.args.values["file"]) > 0
	if all && files {
		return fmt.Errorf("choose --file or --all, not both")
	}
	if !all && !files {
		inv.args.bools["all"] = true
		inv.impliedAll = true
	}
	return nil
}

// addTargets are the manifests add writes to without --file: the one in the
// workspace directory itself, or else the only one below it. Only those of
// the ecosystem that name's form or package source mapping gives it count, or
// else those whose ecosystem can have the name (cannotHave).
// A package.json or the like at the root of a repository with projects of
// other ecosystems does not say which is meant: the name may be another
// registry's, or private to one. A .NET project file does, as it is never
// there only for a repository's tools. A name of npm's form is LibMan's too
// where no npm project is. When that does not leave one manifest, it asks
// which, as the TUI does, or refuses and lists them in doc when nobody can
// answer. A manifest it cannot read, of unread, in the workspace
// directory or with no other to choose, is the one meant, and fails add.
func (r *cliRuntime) addTargets(ctx context.Context, inv *cliInvocation, doc *planDocument, scope cliEcosystemScope, projects []*ecoProject, snapshot *workspaceSnapshot, unread []unreadManifest, warnings []string) ([]string, ExitCode) {
	workspace := doc.Workspace
	manifests := addManifests(scope, projects, snapshot.ParsedProjects)
	name := inv.args.positionals[0]
	ecosystemOf := func(path string) ecosystem.ID {
		for _, p := range projects {
			if sameOwnerFile(ownManifest(p), path) {
				return p.project.Ecosystem
			}
		}
		return ecosystem.NuGet
	}
	of := func(id ecosystem.ID) []string {
		return slices.DeleteFunc(slices.Clone(manifests), func(path string) bool { return ecosystemOf(path) != id })
	}
	only := queryEcosystem(name)
	private := privateNuGetQuery(snapshot, name)
	if private {
		only = ecosystem.NuGet
	}
	unread = thatTake(unread, only)
	if only == "" && len(scope.selected) == 0 {
		manifests = slices.DeleteFunc(manifests, func(path string) bool { return cannotHave(ecosystemOf(path), name) })
	}
	fits := of(only)
	if only == ecosystem.NPM && len(fits) == 0 && len(unread) == 0 {
		// LibMan's CDNs serve npm's packages, so a libman.json takes the
		// name. Copies without one do not say that LibMan is meant, and a
		// manifest nobody could read may be npm's.
		fits = slices.DeleteFunc(of(ecosystem.LibMan), func(path string) bool {
			return slices.ContainsFunc(projects, func(p *ecoProject) bool { return vendoredOnly(p.project) && sameOwnerFile(ownManifest(p), path) })
		})
	}
	if len(fits) > 0 {
		manifests = fits
	} else if len(scope.selected) == 0 && only != "" {
		// The other registries cannot have it, and it may be private.
		if len(unread) > 0 {
			return nil, r.failUnread(inv, &doc.Warnings, warnings, unread[0].warning)
		}
		return nil, inv.fail(ExitRefused, "no %s project here takes %s", only, name)
	}
	all := mainManifests(manifests)
	here := slices.DeleteFunc(slices.Clone(all), func(path string) bool { return !sameOwnerFile(filepath.Dir(path), workspace) })
	mixed := slices.ContainsFunc(all, func(path string) bool { return ecosystemOf(path) != ecosystemOf(all[0]) })
	if len(here) > 0 && (!mixed || slices.ContainsFunc(here, func(path string) bool { return ecosystemOf(path) == ecosystem.NuGet })) {
		all = mainManifests(here)
		mixed = slices.ContainsFunc(all, func(path string) bool { return ecosystemOf(path) != ecosystemOf(all[0]) })
	}
	if meant := unreadAt(unread, workspace); len(here) == 0 && len(meant) > 0 {
		return nil, r.failUnread(inv, &doc.Warnings, warnings, meant[0].warning)
	}
	switch len(all) {
	case 0:
		if len(unread) > 0 {
			return nil, r.failUnread(inv, &doc.Warnings, warnings, unread[0].warning)
		}
		return nil, inv.fail(ExitRefused, "no project here takes %s", name)
	case 1:
		return all, ExitSuccess
	}
	slices.Sort(all)
	if r.canAsk(inv) {
		chosen, code := r.askAddTargets(ctx, inv, projects, snapshot, workspace, all)
		if i := slices.IndexFunc(chosen, func(path string) bool { return ecosystemOf(path) != ecosystemOf(chosen[0]) }); i > 0 {
			return nil, inv.fail(ExitUsage, "nothing changed: %s and %s are of different ecosystems; add to one at a time", relOrAbs(workspace, chosen[0]), relOrAbs(workspace, chosen[i]))
		}
		return chosen, code
	}
	choose := "--file"
	if mixed {
		choose = "--ecosystem or --file"
	}
	for _, path := range all {
		doc.CouldTake = append(doc.CouldTake, relOrAbs(workspace, path))
	}
	return nil, inv.fail(ExitRefused, "%d projects here could take %s; choose with %s: %s", len(all), name, choose, shownPaths(workspace, all, 10))
}

// cannotHave reports whether no package of id is named name: Maven's have a
// group, and Go's start with a host.
func cannotHave(id ecosystem.ID, name string) bool {
	switch id {
	case ecosystem.Maven:
		return !strings.Contains(name, ":")
	case ecosystem.Go:
		return module.CheckPath(name) != nil
	}
	return false
}

// askAddTargets asks which of manifests add writes to. It marks those that already have the package.
func (r *cliRuntime) askAddTargets(ctx context.Context, inv *cliInvocation, projects []*ecoProject, snapshot *workspaceSnapshot, workspace string, manifests []string) ([]string, ExitCode) {
	name := inv.args.positionals[0]
	has := func(path string) bool {
		return slices.ContainsFunc(projects, func(p *ecoProject) bool { return sameOwnerFile(ownManifest(p), path) && declares(p, name) }) ||
			slices.ContainsFunc(snapshot.ParsedProjects, func(p *msbuild.ParsedProject) bool {
				return sameOwnerFile(p.FilePath, path) && referencesPackage(p, name)
			})
	}
	rows := make([]string, len(manifests))
	for i, path := range manifests {
		if rows[i] = relOrAbs(workspace, path); has(path) {
			rows[i] += "  has it"
		}
	}
	chosen, code := r.askNumbers(ctx, inv, fmt.Sprintf("Add %s to which project?", name), rows, true)
	if code != ExitSuccess {
		return nil, code
	}
	out := make([]string, len(chosen))
	for i, n := range chosen {
		out[i] = manifests[n]
	}
	return out, ExitSuccess
}

// askNumbers asks question and reads which of rows are meant, by number: one
// of them, or with several any. It returns their indexes. Anything but
// numbers of the list is an error, and nothing is done.
func (r *cliRuntime) askNumbers(ctx context.Context, inv *cliInvocation, question string, rows []string, several bool) ([]int, ExitCode) {
	fmt.Fprintln(r.stderr, question)
	for i, row := range rows {
		fmt.Fprintf(r.stderr, "  %*d  %s\n", len(strconv.Itoa(len(rows))), i+1, row)
	}
	prompt := "Number: "
	if several {
		prompt = "Number, or several such as 1,2: "
	}
	fmt.Fprint(r.stderr, prompt)
	line, ok := readAnswer(ctx, r.stdin)
	if !ok {
		fmt.Fprintln(r.stderr)
		return nil, ExitInterrupted
	}
	var chosen []int
	for _, answer := range strings.FieldsFunc(line, func(c rune) bool { return c == ',' || c == ' ' || c == '\t' }) {
		n, err := strconv.Atoi(answer)
		if err != nil || n < 1 || n > len(rows) {
			return nil, inv.fail(ExitUsage, "nothing done: %s is not a number from 1 to %d", answer, len(rows))
		}
		if !slices.Contains(chosen, n-1) {
			chosen = append(chosen, n-1)
		}
	}
	switch {
	case len(chosen) == 0:
		return nil, inv.fail(ExitRefused, "nothing done: no number given")
	case len(chosen) > 1 && !several:
		return nil, inv.fail(ExitUsage, "nothing done: give one number")
	}
	return chosen, ExitSuccess
}

// addManifests are the manifests that take a new package.
func addManifests(scope cliEcosystemScope, projects []*ecoProject, dotnet []*msbuild.ParsedProject) []string {
	var manifests []string
	take := func(path string) {
		if path = filepath.Clean(path); !slices.Contains(manifests, path) {
			manifests = append(manifests, path)
		}
	}
	if scope.wants(ecosystem.NuGet) {
		for _, p := range dotnet {
			take(p.FilePath)
		}
	}
	for _, p := range projects {
		// A file that takes no dependencies, such as a virtual Cargo
		// workspace, is not where the package goes.
		if pm, err := packageManagerOf(p.adapter); err == nil && !p.project.Imported && len(pm.AddPlaces(p.project)) > 0 {
			take(ownManifest(p))
		}
	}
	return manifests
}

// ownManifest is the manifest of p. A LibMan project of copies in
// wwwroot/lib has only the project file until add creates its libman.json.
func ownManifest(p *ecoProject) string {
	if p.project.Ecosystem == ecosystem.LibMan && isProjectFile(filepath.Base(p.project.Manifest)) {
		return filepath.Join(filepath.Dir(p.project.Manifest), "libman.json")
	}
	return p.project.Manifest
}

// mainManifests leaves out the manifests that are beside the one a package
// is added to: a web project's libman.json, and the requirements files next
// to requirements.txt, which are for development or an extra.
func mainManifests(manifests []string) []string {
	isLibMan := func(path string) bool { return strings.EqualFold(filepath.Base(path), "libman.json") }
	if slices.ContainsFunc(manifests, func(path string) bool { return !isLibMan(path) }) {
		manifests = slices.DeleteFunc(slices.Clone(manifests), isLibMan)
	}
	if len(manifests) > 1 {
		plain := filepath.Join(filepath.Dir(manifests[0]), "requirements.txt")
		if slices.Contains(manifests, plain) && !slices.ContainsFunc(manifests, func(path string) bool {
			return filepath.Ext(path) != ".txt" || filepath.Dir(path) != filepath.Dir(plain)
		}) {
			return []string{plain}
		}
	}
	return manifests
}

// resolveFileTargets rewrites each --file value that is no file into the
// manifests it stands for: those in the folder it names, or those of the
// project it names as guget shows it ("Api", "Api.csproj", "@acme/web"). A
// folder can hold several projects; narrow then chooses among them. A name
// that projects in different folders have is refused, listing them. A value
// that stands for nothing stays as it is, for its command to refuse, but for
// one that stands for a manifest of unread, which fails with why.
func resolveFileTargets(inv *cliInvocation, scope cliEcosystemScope, projects []*ecoProject, dotnet []*msbuild.ParsedProject, workspace string, unread []unreadManifest, narrow func([]string) []string) ExitCode {
	var out []string
	for _, raw := range inv.args.values["file"] {
		path := raw
		if !filepath.IsAbs(path) {
			path = filepath.Join(workspace, path)
		}
		found := []string{raw}
		var manifests []string
		info, err := os.Stat(path)
		if err != nil || info.IsDir() {
			manifests = manifestsNamed(raw, path, scope, projects, dotnet)
		}
		if meant := unreadAt(unread, path); len(meant) > 0 && len(narrow(manifests)) == 0 {
			return inv.fail(ExitWorkspace, "%s", meant[0].warning)
		}
		if err != nil || info.IsDir() {
			if slices.ContainsFunc(manifests, func(m string) bool { return !sameOwnerFile(filepath.Dir(m), filepath.Dir(manifests[0])) }) {
				return inv.fail(ExitUsage, "%d projects are named %s; choose one by its path: %s", len(manifests), raw, shownPaths(workspace, manifests, 10))
			}
			if len(manifests) > 1 {
				if chosen := narrow(manifests); len(chosen) > 0 {
					manifests = chosen
				}
			}
			if len(manifests) > 0 {
				found = found[:0]
				for _, manifest := range manifests {
					found = append(found, relOrAbs(workspace, manifest))
				}
			}
		}
		for _, file := range found {
			if !slices.Contains(out, file) {
				out = append(out, file)
			}
		}
	}
	if len(out) > 0 {
		inv.args.values["file"] = out
	}
	return ExitSuccess
}

// manifestsNamed are the manifests a --file value stands for: those in the
// folder path, else those of the projects named raw, a name in the same
// letter case before others.
func manifestsNamed(raw, path string, scope cliEcosystemScope, projects []*ecoProject, dotnet []*msbuild.ParsedProject) []string {
	var folder, named, folded []string
	take := func(manifest string, names ...string) {
		manifest = filepath.Clean(manifest)
		add := func(list *[]string) {
			if !slices.Contains(*list, manifest) {
				*list = append(*list, manifest)
			}
		}
		if sameOwnerFile(manifest, path) || sameOwnerFile(filepath.Dir(manifest), path) {
			add(&folder)
		}
		if slices.Contains(names, raw) {
			add(&named)
		}
		if slices.ContainsFunc(names, func(name string) bool { return strings.EqualFold(name, raw) }) {
			add(&folded)
		}
	}
	if scope.wants(ecosystem.NuGet) {
		for _, p := range dotnet {
			file := filepath.Base(p.FilePath)
			take(p.FilePath, file, strings.TrimSuffix(file, filepath.Ext(file)))
		}
	}
	for _, p := range projects {
		if !p.project.Imported && p.project.Ecosystem != ecosystem.NuGet {
			take(ownManifest(p), ecoProjectName(p))
		}
	}
	for _, list := range [][]string{folder, named, folded} {
		if len(list) > 0 {
			slices.Sort(list)
			return list
		}
	}
	return nil
}

// everyManifest narrows a folder's projects to all of them.
func everyManifest(manifests []string) []string { return manifests }

// those keeps the members of list that are in wanted.
func those(list, wanted []string) []string {
	return slices.DeleteFunc(slices.Clone(list), func(path string) bool {
		return !slices.ContainsFunc(wanted, func(want string) bool { return sameOwnerFile(path, want) })
	})
}

// shownPaths lists the first most of paths relative to workspace.
func shownPaths(workspace string, paths []string, most int) string {
	shown := make([]string, 0, most)
	for _, path := range paths[:min(most, len(paths))] {
		shown = append(shown, relOrAbs(workspace, path))
	}
	list := strings.Join(shown, ", ")
	if more := len(paths) - most; more > 0 {
		list += fmt.Sprintf(" (+%d more)", more)
	}
	return list
}

// confirmRemoval asks before remove PACKAGE removes it from several projects,
// as d does in the TUI, given no --file or --all, or from several sections of
// one, given no --kind or --all. --all says yes in advance; a dry run says
// what would be asked. Like confirmUpdate, it asks only when someone can
// answer, and refuses otherwise.
func (r *cliRuntime) confirmRemoval(ctx context.Context, inv *cliInvocation, doc *planDocument, route mutationRoute) ExitCode {
	if inv.args.bools["all"] && !inv.impliedAll {
		return ExitSuccess
	}
	name := inv.args.positionals[0]
	byFile := map[string][]ecoRef{}
	for _, ref := range route.refs {
		if !ref.project.project.Imported {
			file := relOrAbs(doc.Workspace, ref.project.project.Manifest)
			byFile[file] = append(byFile[file], ref)
		}
	}
	files := slices.Sorted(maps.Keys(byFile))
	var lines []string
	for _, file := range files {
		// A declaration remove cannot take is not asked about.
		sections := sectionsOf(slices.DeleteFunc(byFile[file], func(ref ecoRef) bool { return ecoRemoveRefusal([]ecoRef{ref}) != "" }))
		if len(sections) < 2 {
			lines = append(lines, file)
			continue
		}
		lines = append(lines, file+": "+strings.Join(sections, ", "))
		if len(inv.args.values["kind"]) == 0 {
			doc.RemovesFromSections = append(doc.RemovesFromSections, sectionsRow{file, sections})
		}
	}
	several := inv.impliedAll && len(files) > 1
	if several {
		doc.RemovesFrom = files
	}
	rows := doc.RemovesFromSections
	if !several && len(rows) == 0 {
		return ExitSuccess
	}
	choose, comma := "--file", ", "
	where := fmt.Sprintf("%s is in %d projects", name, len(files))
	switch {
	case len(files) == 1:
		choose, lines = "--kind", rows[0].Sections
		where = fmt.Sprintf("%s is in %d sections of %s", name, len(lines), files[0])
	case len(rows) > 0:
		choose, comma = "--file or --kind", "; "
	}
	how := "--all to remove it from all of them, or " + choose + " to choose"
	if !inv.impliedAll {
		how = "--kind for each one to remove it from"
	}
	shown := strings.Join(lines[:min(10, len(lines))], comma)
	if len(lines) > 10 {
		shown += fmt.Sprintf(" (+%d more)", len(lines)-10)
	}
	refusal := fmt.Sprintf("%s (%s); pass %s", where, shown, how)
	if inv.args.bools["dry-run"] {
		doc.Notes = append(doc.Notes, refusal)
		fmt.Fprintln(r.stderr, "guget: "+refusal)
		return ExitSuccess
	}
	if !r.canAsk(inv) {
		return inv.fail(ExitRefused, "edit refused: %s", refusal)
	}
	fmt.Fprintln(r.stderr, where+":")
	for _, line := range lines {
		fmt.Fprintln(r.stderr, "  "+line)
	}
	fmt.Fprintf(r.stderr, "Remove it from all %d? [y/N] ", len(lines))
	return r.answered(ctx, inv, "nothing changed: "+where)
}

// canAsk reports whether a question reaches someone: on a terminal, and not
// for JSON output, which a program reads.
func (r *cliRuntime) canAsk(inv *cliInvocation) bool {
	json := inv.format.kind == formatJSON || inv.format.kind == formatJSONL
	return !json && isTerminalReader(r.stdin) && isTerminalWriter(r.stderr)
}

// answered reads the answer to a question just printed. A no refuses with
// refusal.
func (r *cliRuntime) answered(ctx context.Context, inv *cliInvocation, refusal string) ExitCode {
	yes, ok := readYes(ctx, r.stdin)
	switch {
	case !ok:
		fmt.Fprintln(r.stderr)
		return ExitInterrupted
	case !yes:
		return inv.fail(ExitRefused, "%s", refusal)
	}
	return ExitSuccess
}
