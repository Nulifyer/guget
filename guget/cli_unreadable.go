package main

import (
	"path/filepath"
	"slices"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// What a command does about a manifest Guget cannot read. When what it was
// asked for can only be in that manifest, it exits 2 with why. Beside
// projects it can work on, the manifest is a warning, and the result is
// partial only when the command was asked about the manifest too.

// unreadManifest is a manifest of the workspace that no adapter could read.
type unreadManifest struct {
	path    string
	warning string // ecosystem.UnreadableWarning
	// readers are the ecosystems that read a file of its name.
	readers []ecosystem.ID
}

// unreadableWarnings are the warnings about files an adapter could not
// read (ecosystem.UnreadableWarning).
func unreadableWarnings(warnings []string) []string {
	var out []string
	for _, warning := range warnings {
		if _, _, ok := ecosystem.UnreadableFile(warning); ok {
			out = append(out, warning)
		}
	}
	return out
}

// unreadManifests are the manifests that warnings, of loading projects, say
// could not be read. A settings file, or a loaded project's lockfile, is
// none: what the project declares is known without it.
func unreadManifests(snapshot *workspaceSnapshot, projects []*ecoProject, warnings []string) []unreadManifest {
	var out []unreadManifest
	for _, warning := range unreadableWarnings(warnings) {
		path, _, _ := ecosystem.UnreadableFile(warning)
		if !slices.ContainsFunc(snapshot.EcosystemFiles, func(file string) bool { return samePath(file, path) }) ||
			slices.ContainsFunc(projects, func(p *ecoProject) bool { return p.project.Lockfile != "" && samePath(p.project.Lockfile, path) }) {
			continue
		}
		m := unreadManifest{path: path, warning: warning}
		for _, adapter := range cliEcosystemAdapters() {
			if adapter.Wants(filepath.Base(path)) {
				m.readers = append(m.readers, adapter.ID())
			}
		}
		out = append(out, m)
	}
	return out
}

// thatTake are the manifests of unread that can have a package of id; any
// can when the package's name does not say its ecosystem.
func thatTake(unread []unreadManifest, id ecosystem.ID) []unreadManifest {
	return slices.DeleteFunc(slices.Clone(unread), func(m unreadManifest) bool {
		return id != "" && !slices.Contains(m.readers, id) &&
			(id != ecosystem.NPM || !slices.Contains(m.readers, ecosystem.LibMan)) // LibMan's have npm's packages
	})
}

// unreadAt are the manifests of unread at path, a file or a folder.
func unreadAt(unread []unreadManifest, path string) []unreadManifest {
	return slices.DeleteFunc(slices.Clone(unread), func(m unreadManifest) bool {
		return !sameOwnerFile(m.path, path) && !sameOwnerFile(filepath.Dir(m.path), path)
	})
}

// unreadAsked are the manifests of unread the command is asked about: all of
// them, or those its --file values name, themselves or by their folder. Call
// it before resolveFileTargets, which rewrites the values.
func unreadAsked(inv *cliInvocation, workspace string, unread []unreadManifest) []unreadManifest {
	if inv.args.bools["all"] {
		return unread
	}
	var out []unreadManifest
	for _, raw := range inv.args.values["file"] {
		path := raw
		if !filepath.IsAbs(path) {
			path = filepath.Join(workspace, path)
		}
		out = append(out, unreadAt(unread, path)...)
	}
	return out
}

// unreadConcerns reports whether one of the files warnings say could not be
// read concerns an update of targets, among projects: any but a manifest of
// unread that is not among asked, and another project's lockfile.
func unreadConcerns(warnings []string, unread, asked []unreadManifest, projects, targets []*ecoProject) bool {
	return slices.ContainsFunc(unreadableWarnings(warnings), func(warning string) bool {
		is := func(m unreadManifest) bool { return m.warning == warning }
		if slices.ContainsFunc(unread, is) {
			return slices.ContainsFunc(asked, is)
		}
		path, _, _ := ecosystem.UnreadableFile(warning)
		locks := func(p *ecoProject) bool { return p.project.Lockfile != "" && samePath(p.project.Lockfile, path) }
		return !slices.ContainsFunc(projects, locks) || slices.ContainsFunc(targets, locks)
	})
}

// failUnread fails the command with unread, one of warnings, and puts the
// others in documentWarnings.
func (r *cliRuntime) failUnread(inv *cliInvocation, documentWarnings *[]string, warnings []string, unread string) ExitCode {
	rest := slices.DeleteFunc(slices.Clone(warnings), func(w string) bool { return w == unread })
	*documentWarnings = append(*documentWarnings, redactAll(rest)...)
	r.emitWarnings(rest)
	return inv.fail(ExitWorkspace, "%s", unread)
}
