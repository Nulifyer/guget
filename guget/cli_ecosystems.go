package main

import (
	"context"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/cargo"
	"github.com/nulifyer/guget/internal/ecosystem/gomod"
	"github.com/nulifyer/guget/internal/ecosystem/libman"
	"github.com/nulifyer/guget/internal/ecosystem/maven"
	"github.com/nulifyer/guget/internal/ecosystem/npm"
	"github.com/nulifyer/guget/internal/ecosystem/osv"
	"github.com/nulifyer/guget/internal/ecosystem/pypi"
	"github.com/nulifyer/guget/internal/timing"
)

// Ecosystems other than NuGet are adapters (internal/ecosystem). NuGet keeps
// its own pipeline; these commands present its projects alongside the rest.

// newEcosystemAdapters builds the adapters for one command, in section
// order. They share one OSV client, so an advisory record is fetched once
// per run, and an npm registry cache, which LibMan uses for jsDelivr, unpkg,
// and vendored libraries.
func newEcosystemAdapters() []ecosystem.Adapter {
	advisories := osv.New(osv.Options{})
	npmAdapter := npm.New(npm.Options{OSV: advisories})
	all := []ecosystem.Adapter{
		npmAdapter,
		libman.New(libman.Options{NPM: npmAdapter.Registry()}),
		gomod.New(gomod.Options{OSV: advisories}),
		cargo.New(cargo.Options{OSV: advisories}),
		pypi.New(pypi.Options{OSV: advisories}),
		maven.New(maven.Options{OSV: advisories}),
	}
	var enabled []ecosystem.Adapter
	for _, adapter := range all {
		if ecosystemEnabled(adapter.ID()) {
			enabled = append(enabled, adapter)
		}
	}
	return enabled
}

// ecosystemProbe decides which files the workspace walk collects. Wants is
// stateless, so one set of adapters serves every walk.
var ecosystemProbe = newEcosystemAdapters()

// isEcosystemFile reports whether another ecosystem wants a file the walk
// would not otherwise collect. Project files are collected anyway.
func isEcosystemFile(name string) bool {
	if isProjectFile(name) {
		return false
	}
	for _, adapter := range ecosystemProbe {
		if ecosystemEnabled(adapter.ID()) && adapter.Wants(name) {
			return true
		}
	}
	return false
}

var ecosystemChoices = []string{
	string(ecosystem.NuGet), string(ecosystem.NPM), string(ecosystem.LibMan),
	string(ecosystem.Go), string(ecosystem.Cargo), string(ecosystem.PyPI), string(ecosystem.Maven),
}

var flagEcosystem = cliFlagSpec{Name: "ecosystem", Value: "ID", Repeatable: true, List: true, Kind: valueChoice, Choices: ecosystemChoices,
	Description: "only this ecosystem: nuget, npm, libman, go, cargo, pypi, or maven; a comma list such as npm,go also works"}

func init() {
	registerCLIVerb(cliVerbSpec{
		Name: "detect", Order: 85, Group: verbGroupInspect, Summary: "report the package ecosystems in the workspace",
		Description: "List every project guget recognizes, by ecosystem, without network access or package managers. Editors use it to decide which features to enable.",
		Flags:       joinFlags(workspaceFlags(), outputFlags(), tailFlags()),
		Row:         func(*cliInvocation) any { return detectProject{} },
		Run:         (*cliRuntime).runDetect,
	})
}

// loadEcosystems runs every adapter over the files a walk found, keyed by
// adapter for the commands.
func loadEcosystems(root string, adapters []ecosystem.Adapter, tree *workspaceTree, keepVendored bool) (map[ecosystem.Adapter][]ecosystem.Project, []string) {
	load := loadEcosystemProjects(root, adapters, tree.EcosystemFiles, tree.ProjectFiles, keepVendored)
	out := make(map[ecosystem.Adapter][]ecosystem.Project, len(adapters))
	for i, adapter := range load.adapters {
		out[adapter] = load.projects[i]
	}
	return out, load.warnings
}

type detectEcosystem struct {
	Ecosystem string   `json:"ecosystem"`
	Projects  int      `json:"projects"`
	Tools     []string `json:"tools"`
	// Features are what this guget can do for the ecosystem. Editors enable
	// their commands from it, so a guget release that adds a feature lights
	// it up without an editor update.
	Features []string `json:"features"`
	// Manifests are the file names that hold the ecosystem's projects, as
	// globs where a family of names is accepted ("*.csproj").
	Manifests []string `json:"manifests"`
}

// nugetManifests are the project files NuGet's own pipeline reads.
var nugetManifests = []string{"*.csproj", "*.fsproj", "*.vbproj"}

// ecosystemManifests are each ecosystem's manifest globs, from the
// adapters' Info.
func ecosystemManifests() map[string][]string {
	out := map[string][]string{}
	if ecosystemEnabled(ecosystem.NuGet) {
		out[string(ecosystem.NuGet)] = nugetManifests
	}
	for _, adapter := range ecosystemProbe {
		if ecosystemEnabled(adapter.ID()) {
			out[string(adapter.ID())] = adapter.Info().Manifests
		}
	}
	return out
}

// manifestNames splits every ecosystem's manifest globs into exact file
// names and patterns, each sorted and without duplicates. Editors match a
// file name against the names directly; patterns need glob matching.
func manifestNames() (names, patterns []string) {
	for _, globs := range ecosystemManifests() {
		for _, glob := range globs {
			if strings.ContainsAny(glob, "*?[") {
				patterns = append(patterns, glob)
			} else {
				names = append(names, glob)
			}
		}
	}
	sort.Strings(names)
	sort.Strings(patterns)
	return append([]string{}, slices.Compact(names)...), append([]string{}, slices.Compact(patterns)...)
}

// ecosystemFeatures is what each ecosystem supports: "tui" (the
// interactive view) and the commands that work on its projects. restore
// updates the lockfiles of ecosystems other than NuGet, and runs libman
// restore for LibMan, which has no lockfile.
var ecosystemFeatures = map[string][]string{
	string(ecosystem.NuGet):  {"tui", "list", "show", "search", "sources", "add", "update", "remove", "restore"},
	string(ecosystem.NPM):    {"tui", "list", "show", "search", "sources", "add", "update", "remove", "restore"},
	string(ecosystem.LibMan): {"tui", "list", "show", "search", "sources", "add", "update", "remove", "restore"},
	string(ecosystem.Go):     {"tui", "list", "show", "search", "sources", "add", "update", "remove", "restore"},
	string(ecosystem.Cargo):  {"tui", "list", "show", "search", "sources", "add", "update", "remove", "restore"},
	string(ecosystem.PyPI):   {"tui", "list", "show", "search", "sources", "add", "update", "remove", "restore"},
	string(ecosystem.Maven):  {"tui", "list", "show", "search", "sources", "add", "update", "remove", "restore"},
}

type detectProject struct {
	Ecosystem string `json:"ecosystem"`
	// Project is the project's name, as list and restore name it.
	Project string `json:"project"`
	// ProjectPath is the manifest, relative to the workspace with "/"
	// separators, so editors can match it without knowing the root.
	ProjectPath   string  `json:"projectPath"`
	Tool          string  `json:"tool"`
	Lockfile      *string `json:"lockfile"`
	WorkspaceRoot *string `json:"workspaceRoot"`
	// Packages counts declared packages; null for NuGet, whose
	// declarations need project evaluation.
	Packages *int `json:"packages"`
}

type detectDocument struct {
	cliDocHeader
	Workspace  string            `json:"workspace"`
	Ecosystems []detectEcosystem `json:"ecosystems"`
	// ManifestNames and ManifestPatterns are the manifests of every
	// ecosystem this guget supports, found in the workspace or not: exact
	// file names ("package.json") and globs ("*.csproj", "requirements*.txt").
	ManifestNames    []string        `json:"manifestNames"`
	ManifestPatterns []string        `json:"manifestPatterns"`
	Projects         []detectProject `json:"projects"`
	ElapsedMS        int64           `json:"elapsedMs"`
	Warnings         []string        `json:"warnings"`
}

var detectColumns = []cliColumn{{"ECOSYSTEM", "ecosystem"}, {"TOOL", "tool"}, {"PROJECT", "project"}, {"PATH", "projectPath"}, {"PACKAGES", "packages"}}

func relOrAbs(root, path string) string {
	if rel, err := filepath.Rel(root, path); err == nil && !strings.HasPrefix(rel, "..") {
		return filepath.ToSlash(rel)
	}
	return path
}

func optionalRel(root, path string) *string {
	if path == "" {
		return nil
	}
	return stringPtr(relOrAbs(root, path))
}

// runDetect walks the workspace once and parses manifests locally; it never
// starts MSBuild or a package manager and never uses the network.
func (r *cliRuntime) runDetect(_ context.Context, inv *cliInvocation) ExitCode {
	started := time.Now()
	doc := &detectDocument{cliDocHeader: newDocHeader("detect", "ok"), Ecosystems: []detectEcosystem{}, Projects: []detectProject{}, Warnings: []string{}}
	doc.ManifestNames, doc.ManifestPatterns = manifestNames()
	inv.document = doc
	root, err := workspaceRoot(inv.args)
	if err != nil {
		return inv.fail(ExitWorkspace, "%v", err)
	}
	doc.Workspace = root
	walking := timing.Begin(timing.Phase, "workspace.walk", root)
	tree, err := walkWorkspace(root, cliScanOptions(inv.args))
	walking.End()
	if err != nil {
		return inv.fail(ExitWorkspace, "%v", err)
	}
	if code := inv.guardOutputAgainst(walkedInputs(tree)); code != ExitSuccess {
		return code
	}
	for _, path := range tree.ProjectFiles {
		if !ecosystemEnabled(ecosystem.NuGet) {
			break
		}
		doc.Projects = append(doc.Projects, detectProject{Ecosystem: string(ecosystem.NuGet), Project: strings.TrimSuffix(filepath.Base(path), filepath.Ext(path)), ProjectPath: relOrAbs(root, path), Tool: "dotnet"})
	}
	adapters := newEcosystemAdapters()
	loaded, warnings := loadEcosystems(root, adapters, tree, false)
	for _, adapter := range adapters {
		for _, p := range loaded[adapter] {
			n := len(p.Dependencies)
			doc.Projects = append(doc.Projects, detectProject{
				Ecosystem: string(p.Ecosystem), Project: p.Name, ProjectPath: relOrAbs(root, p.Manifest), Tool: p.Tool,
				Lockfile: optionalRel(root, p.Lockfile), WorkspaceRoot: optionalRel(root, p.WorkspaceRoot), Packages: &n,
			})
		}
	}
	summary := map[string]*detectEcosystem{}
	manifests := ecosystemManifests()
	for _, p := range doc.Projects {
		s := summary[p.Ecosystem]
		if s == nil {
			s = &detectEcosystem{Ecosystem: p.Ecosystem, Tools: []string{}, Features: ecosystemFeatures[p.Ecosystem], Manifests: manifests[p.Ecosystem]}
			summary[p.Ecosystem] = s
		}
		s.Projects++
		if !containsFold(s.Tools, p.Tool) {
			s.Tools = append(s.Tools, p.Tool)
		}
	}
	for _, id := range ecosystemChoices {
		if s := summary[id]; s != nil {
			sort.Strings(s.Tools)
			doc.Ecosystems = append(doc.Ecosystems, *s)
		}
	}
	doc.Warnings = redactAll(warnings)
	r.emitWarnings(warnings)
	doc.ElapsedMS = time.Since(started).Milliseconds()
	return inv.emit(cliResult{Document: doc, Items: doc.Projects, Columns: detectColumns})
}

// walkedInputs are the files an --output path must not replace.
func walkedInputs(tree *workspaceTree) []string {
	inputs := append([]string{}, tree.ProjectFiles...)
	inputs = append(inputs, tree.EcosystemFiles...)
	inputs = append(inputs, tree.WatchedFiles...)
	return append(inputs, tree.SolutionFiles...)
}
