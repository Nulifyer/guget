package main

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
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

// addTarget is the manifest add writes to without --file: the one in the
// workspace directory itself, or else the only one below it. When that does
// not leave one, it refuses and lists them. LibMan's is taken only when no
// other ecosystem has one, since a web project has a libman.json beside its
// own project file.
func addTarget(inv *cliInvocation, scope cliEcosystemScope, projects []*ecoProject, dotnet []*msbuild.ParsedProject, workspace string) (string, ExitCode) {
	var manifests, libman []string
	take := func(list *[]string, path string) {
		if path = filepath.Clean(path); !slices.Contains(*list, path) {
			*list = append(*list, path)
		}
	}
	if scope.wants(ecosystem.NuGet) {
		for _, p := range dotnet {
			take(&manifests, p.FilePath)
		}
	}
	for _, p := range projects {
		manifest := p.project.Manifest
		if p.project.Ecosystem == ecosystem.LibMan {
			if isProjectFile(filepath.Base(manifest)) {
				manifest = filepath.Join(filepath.Dir(manifest), "libman.json")
			}
			take(&libman, manifest)
			continue
		}
		// A file that takes no dependencies, such as a virtual Cargo
		// workspace, is not where the package goes.
		if pm, err := packageManagerOf(p.adapter); err != nil || p.project.Imported || len(pm.AddPlaces(p.project)) == 0 {
			continue
		}
		take(&manifests, manifest)
	}
	if len(manifests) == 0 {
		manifests = libman
	}
	here := slices.DeleteFunc(slices.Clone(manifests), func(path string) bool { return !sameOwnerFile(filepath.Dir(path), workspace) })
	if len(here) > 0 {
		manifests = here
	}
	// Of the requirements files in one directory, requirements.txt is the
	// project's own and the rest are for development or an extra.
	if plain := filepath.Join(workspace, "requirements.txt"); slices.Contains(here, plain) && !slices.ContainsFunc(here, func(path string) bool { return filepath.Ext(path) != ".txt" }) {
		manifests = []string{plain}
	}
	name := inv.args.positionals[0]
	switch len(manifests) {
	case 0:
		return "", inv.fail(ExitRefused, "no project here takes %s", name)
	case 1:
		return manifests[0], ExitSuccess
	}
	slices.Sort(manifests)
	return "", inv.fail(ExitUsage, "%d projects here could take %s; choose with --file: %s", len(manifests), name, shownPaths(workspace, manifests, 10))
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

// confirmRemoval asks before remove PACKAGE, given no --file or --all,
// removes it from several projects, as d does in the TUI. --all says yes in
// advance; a dry run says what would be asked. Like confirmNeeded, it asks
// only when someone can answer, and refuses otherwise.
func (r *cliRuntime) confirmRemoval(ctx context.Context, inv *cliInvocation, doc *planDocument, snapshot *workspaceSnapshot, route mutationRoute) ExitCode {
	if !inv.impliedAll {
		return ExitSuccess
	}
	name := inv.args.positionals[0]
	var files []string
	take := func(path string) {
		if path = relOrAbs(doc.Workspace, path); !slices.Contains(files, path) {
			files = append(files, path)
		}
	}
	for _, ref := range route.refs {
		take(ref.project.project.Manifest)
	}
	if route.nugetFiles != nil {
		for _, project := range snapshot.ParsedProjects {
			if referencesPackage(project, name) {
				take(project.FilePath)
			}
		}
	}
	if len(files) < 2 {
		return ExitSuccess
	}
	slices.Sort(files)
	doc.RemovesFrom = files
	if inv.args.bools["dry-run"] {
		note := fmt.Sprintf("%s is in %d projects; pass --all to remove it from all of them, or --file to choose", name, len(files))
		doc.Notes = append(doc.Notes, note)
		fmt.Fprintln(r.stderr, "guget: "+note)
		return ExitSuccess
	}
	if !r.canAsk(inv) {
		return inv.fail(ExitRefused, "edit refused: %s is in %d projects (%s); pass --all to remove it from all of them, or --file to choose", name, len(files), shownPaths(doc.Workspace, files, 10))
	}
	fmt.Fprintf(r.stderr, "%s is in %d projects:\n", name, len(files))
	for _, file := range files {
		fmt.Fprintln(r.stderr, "  "+file)
	}
	fmt.Fprintf(r.stderr, "Remove it from all %d? [y/N] ", len(files))
	return r.answered(ctx, inv, fmt.Sprintf("nothing changed: %s is in %d projects", name, len(files)))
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
