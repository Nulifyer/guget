package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/logging"
	"github.com/nulifyer/guget/internal/msbuildstatic"
	"github.com/nulifyer/guget/internal/set"
	ui "github.com/nulifyer/guget/internal/ui"
)

type workspaceSnapshot struct {
	FileRevisions  map[string]watchedFileState
	InputRevisions map[string][sha256.Size]byte
	ProjectDir     string
	ParsedProjects []*ParsedProject
	PropsProjects  []*ParsedProject
	Sources        []NugetSource
	SourceMapping  *PackageSourceMapping
	NugetServices  []*NugetService
	Unsupported    []unsupportedPackageArtifact
	SolutionFiles  []string
	// EcosystemFiles are the other ecosystems' manifests the walk found.
	EcosystemFiles []string
	// UnreadProjectFiles are .NET project files left unparsed because the
	// ecosystems setting turns NuGet off; LibMan still looks beside them.
	UnreadProjectFiles []string
}

type unsupportedPackageArtifact struct {
	Path   string
	Reason string
}

func loadWorkspace(projectDir string) (*workspaceSnapshot, error) {
	return loadWorkspaceContext(context.Background(), projectDir)
}

func loadWorkspaceContext(ctx context.Context, projectDir string) (*workspaceSnapshot, error) {
	return loadWorkspaceReusingServices(ctx, projectDir, workspaceScanOptions{}, nil)
}

// Saves only change package declarations. Reuse initialized feeds when their
// complete configuration is unchanged, avoiding network discovery per keypress.
// Manual and NuGet.Config reloads pass nil so credentials and failed feeds refresh.
func loadWorkspaceReusingServices(ctx context.Context, projectDir string, opts workspaceScanOptions, previous *workspaceSnapshot) (*workspaceSnapshot, error) {
	snapshot, err := scanWorkspaceWith(projectDir, opts)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if previous != nil && slices.Equal(previous.Sources, snapshot.Sources) {
		snapshot.NugetServices = previous.NugetServices
		return snapshot, nil
	}

	for _, src := range snapshot.Sources {
		svc, err := newDeferredNugetService(src, snapshot.Sources)
		if err != nil {
			logging.Warn("Failed to initialise NuGet source [%s]: %v", src.Name, err)
			continue
		}
		snapshot.NugetServices = append(snapshot.NugetServices, svc)
	}
	if len(snapshot.NugetServices) == 0 {
		logging.Warn("No metadata-capable NuGet sources are available; package inspection remains available")
	}
	DeduplicateADOUpstreams(snapshot.NugetServices)
	// Validate the local disk view before publication. Sources initialize only
	// when metadata/search work needs them, after projects are already visible.
	if err := validateWorkspaceSnapshot(snapshot); err != nil {
		return nil, err
	}
	return snapshot, nil
}

// scanWorkspace reads project and NuGet configuration without contacting any
// package source. Headless inspection commands use this path so listing local
// package declarations never depends on network availability.
func scanWorkspace(projectDir string) (*workspaceSnapshot, error) {
	return scanWorkspaceWith(projectDir, workspaceScanOptions{})
}

func scanWorkspaceWith(projectDir string, opts workspaceScanOptions) (*workspaceSnapshot, error) {
	return scanWorkspaceWithParser(projectDir, opts, newProjectParser())
}

// Validate a whole disk view, including external owners discovered during parsing.
// Generations order requests; these revisions detect changes within one request.
// Each attempt lists the workspace once and reads its known inputs before and
// after parsing. Parsing records the exact bytes it consumed, so an input first
// discovered through an import is validated against that consumed revision
// instead of costing another full scan.
func scanWorkspaceWithParser(projectDir string, opts workspaceScanOptions, parse func(string) (*ParsedProject, error)) (*workspaceSnapshot, error) {
	fullProjectPath, err := filepath.Abs(projectDir)
	if err != nil {
		return nil, fmt.Errorf("getting absolute project directory: %w", err)
	}
	inputs := workspaceInputPaths(fullProjectPath, &workspaceSnapshot{})
	const maxAttempts = 3
	for attempt := 0; attempt < maxAttempts; attempt++ {
		tree, err := walkWorkspace(fullProjectPath, opts)
		if err != nil {
			return nil, fmt.Errorf("finding projects: %w", err)
		}
		before, err := readWatchedFileStates(tree.WatchedFiles, inputs)
		if err != nil {
			return nil, fmt.Errorf("reading workspace input revisions: %w", err)
		}
		snapshot, consumed, err := scanWorkspaceOnce(fullProjectPath, tree, parse, before, opts)
		if errors.Is(err, errWorkspaceInputsChanged) {
			continue
		}
		if err != nil {
			return nil, err
		}
		// Paths a parse found missing are read again too, so one created
		// meanwhile is seen. Missing paths never enter FileRevisions.
		inputs = mergeWorkspaceInputPaths(inputs, workspaceInputPaths(fullProjectPath, snapshot))
		inputs = mergeWorkspaceInputPaths(inputs, consumed.absentPaths())
		after, err := readWatchedFileStates(tree.WatchedFiles, inputs)
		if err != nil {
			return nil, fmt.Errorf("validating workspace input revisions: %w", err)
		}
		if consistentWorkspaceInputRevisions(before, after, consumed) {
			snapshot.FileRevisions = after
			return snapshot, nil
		}
	}
	return nil, fmt.Errorf("workspace inputs changed during %d consecutive scans; wait for saves to finish and reload", maxAttempts)
}

// consistentWorkspaceInputRevisions reports whether the inputs read after
// parsing prove one disk view. Inputs known before parsing must be unchanged.
// An input that parsing discovered, such as an import outside the walked
// tree, must still hold the exact revision parsing consumed, and a path
// parsing found missing must still be missing. A new input that nothing
// consumed has no proven revision, so it needs another attempt.
func consistentWorkspaceInputRevisions(before, after map[string]watchedFileState, consumed map[string][sha256.Size]byte) bool {
	for path, prior := range before {
		current, ok := after[path]
		if !ok || current.Hash != prior.Hash || current.Owner != prior.Owner {
			return false
		}
	}
	for path, current := range after {
		if _, known := before[path]; known {
			continue
		}
		digest, read := consumed[path]
		if !read || digest != current.Hash {
			return false
		}
	}
	for path, digest := range consumed {
		_, known := before[path]
		_, exists := after[path]
		if digest == msbuildstatic.AbsentInput {
			if known || exists {
				return false // missing when parsed, present before or after
			}
			continue
		}
		if !known && !exists {
			return false // consumed, then removed
		}
	}
	return true
}

// workspaceRevisionLedger collects the revisions every project, props view,
// and NuGet configuration consumed in one scan attempt, with
// msbuildstatic.AbsentInput for paths a parse found missing. Two parses that
// read different bytes of the same file, or where one found the file and
// another did not, prove the file changed during the scan.
type workspaceRevisionLedger map[string][sha256.Size]byte

func (l workspaceRevisionLedger) record(path string, digest [sha256.Size]byte) error {
	if prior, seen := l[path]; seen && prior != digest {
		if prior == msbuildstatic.AbsentInput || digest == msbuildstatic.AbsentInput {
			return fmt.Errorf("%w: %s was missing for one parse and present for another", errWorkspaceInputsChanged, path)
		}
		return fmt.Errorf("%w: %s was read at different revisions", errWorkspaceInputsChanged, path)
	}
	l[path] = digest
	return nil
}

// absentPaths lists the paths a parse found missing.
func (l workspaceRevisionLedger) absentPaths() []string {
	var paths []string
	for path, digest := range l {
		if digest == msbuildstatic.AbsentInput {
			paths = append(paths, path)
		}
	}
	slices.Sort(paths)
	return paths
}

func (l workspaceRevisionLedger) recordAll(revisions map[string][sha256.Size]byte) error {
	for path, digest := range revisions {
		if err := l.record(path, digest); err != nil {
			return err
		}
	}
	return nil
}

func validateWorkspaceSnapshot(snapshot *workspaceSnapshot) error {
	if snapshot.FileRevisions == nil {
		return nil
	}
	known := make([]string, 0, len(snapshot.FileRevisions))
	for path := range snapshot.FileRevisions {
		known = append(known, path)
	}
	current, err := readWatchedFileStates(known, workspaceInputPaths(snapshot.ProjectDir, snapshot))
	if err != nil {
		return fmt.Errorf("revalidating workspace before publication: %w", err)
	}
	if !sameWorkspaceInputRevisions(snapshot.FileRevisions, current) {
		return fmt.Errorf("workspace inputs changed while loading package sources; reload to use the current files")
	}
	return nil
}

func mergeWorkspaceInputPaths(first, second []string) []string {
	paths := append(append([]string(nil), first...), second...)
	slices.Sort(paths)
	return slices.Compact(paths)
}

func sameWorkspaceInputRevisions(before, after map[string]watchedFileState) bool {
	if len(before) != len(after) {
		return false
	}
	for path, prior := range before {
		current, ok := after[path]
		if !ok || current.Hash != prior.Hash || current.Owner != prior.Owner {
			return false
		}
	}
	return true
}

var errWorkspaceInputsChanged = errors.New("workspace inputs changed while scanning")

func scanWorkspaceOnce(fullProjectPath string, tree *workspaceTree, parse func(string) (*ParsedProject, error), revisions map[string]watchedFileState, opts workspaceScanOptions) (*workspaceSnapshot, workspaceRevisionLedger, error) {
	logging.Info("Scanning workspace: %s", fullProjectPath)

	projectFiles := tree.ProjectFiles
	var unread []string
	if !ecosystemEnabled(ecosystem.NuGet) {
		if !opts.AllowEcosystemOnly {
			return nil, nil, errors.New(nugetDisabledMessage())
		}
		unread, projectFiles = projectFiles, nil
		logging.Info("NuGet is turned off by the ecosystems setting; skipping %d .NET project(s)", len(unread))
	}
	logging.Info("Found %d project(s)", len(projectFiles))
	if tree.GitIgnored > 0 {
		logging.Info("Skipped %d path(s) excluded by .gitignore; use --%s to search them", tree.GitIgnored, includeIgnoredFlag)
	}

	consumed := make(workspaceRevisionLedger)
	var parsedProjects []*ParsedProject
	for _, file := range projectFiles {
		project, err := parse(file)
		if err != nil {
			return nil, nil, fmt.Errorf("incomplete workspace discovery: project %s could not be parsed: %w", file, err)
		}
		if err := validateConsumedInputRevisions(project, revisions, consumed); err != nil {
			return nil, nil, err
		}
		parsedProjects = append(parsedProjects, project)
	}

	if len(parsedProjects) == 0 && !(opts.AllowEcosystemOnly && len(tree.EcosystemFiles) > 0) {
		if opts.AllowEcosystemOnly {
			// The TUI also opens npm, Go, Cargo, Python, and JVM workspaces.
			what := "no .NET projects or package manifests (package.json, go.mod, Cargo.toml, pyproject.toml, requirements.txt, pom.xml, build.gradle, libman.json) found in: " + fullProjectPath
			if on := enabledEcosystems.Load(); on != nil {
				what = "no projects of the ecosystems turned on (" + effectiveSettings().Ecosystems + ") found in: " + fullProjectPath
			}
			if tree.GitIgnored > 0 {
				what += fmt.Sprintf(" (%d path(s) excluded by .gitignore were not searched; use --%s to search them)", tree.GitIgnored, includeIgnoredFlag)
			}
			return nil, nil, errors.New(what)
		}
		if tree.GitIgnored > 0 {
			return nil, nil, fmt.Errorf("no parseable .csproj, .fsproj, or .vbproj files found in: %s (%d path(s) excluded by .gitignore were not searched; use --%s to search them)", fullProjectPath, tree.GitIgnored, includeIgnoredFlag)
		}
		return nil, nil, fmt.Errorf("no parseable .csproj, .fsproj, or .vbproj files found in: %s", fullProjectPath)
	}

	propsProjects := collectPropsProjects(parsedProjects)
	for _, project := range propsProjects {
		if err := validateConsumedInputRevisions(project, revisions, consumed); err != nil {
			return nil, nil, err
		}
	}
	logging.Info("Found %d .props file(s) with packages", len(propsProjects))
	unsupported := tree.Unsupported
	for _, artifact := range unsupported {
		logging.Warn("Read-only package artifact %s: %s", artifact.Path, artifact.Reason)
	}

	detected, err := resolveWorkspaceSources(parsedProjects)
	for path, actual := range detected.InputRevisions {
		if expected, known := revisions[path]; known && expected.Hash != actual {
			return nil, nil, fmt.Errorf("%w: source configuration %s consumed a different revision", errWorkspaceInputsChanged, path)
		}
		if recordErr := consumed.record(path, actual); recordErr != nil {
			return nil, nil, recordErr
		}
	}
	if err != nil {
		return nil, nil, fmt.Errorf("incomplete source configuration: %w", err)
	}
	sources := detected.Sources
	sourceMapping := detected.Mapping
	logging.Info("Detected %d NuGet source(s)", len(sources))
	if sourceMapping.IsConfigured() {
		logging.Info("Package source mapping is configured")
	}

	snapshot := &workspaceSnapshot{
		ProjectDir:     fullProjectPath,
		InputRevisions: detected.InputRevisions,
		ParsedProjects: parsedProjects,
		PropsProjects:  propsProjects,
		Sources:        sources,
		SourceMapping:  sourceMapping,
		Unsupported:    unsupported,
		SolutionFiles:  tree.SolutionFiles,
		EcosystemFiles: tree.EcosystemFiles,

		UnreadProjectFiles: unread,
	}
	return snapshot, consumed, nil
}

// validateConsumedInputRevisions checks the bytes a scan parse consumed against
// the revisions read before parsing and against every other parse in the same
// attempt. The scan reads all inputs again after parsing, so this does not
// reread files per project.
func validateConsumedInputRevisions(project *ParsedProject, baseline map[string]watchedFileState, consumed workspaceRevisionLedger) error {
	for path, actual := range project.InputRevisions {
		if expected, known := baseline[path]; known && expected.Hash != actual {
			return fmt.Errorf("%w: %s consumed a different revision", errWorkspaceInputsChanged, path)
		}
	}
	for _, path := range project.AbsentInputs {
		if _, known := baseline[path]; known {
			return fmt.Errorf("%w: %s was missing when parsed", errWorkspaceInputsChanged, path)
		}
		if err := consumed.record(path, msbuildstatic.AbsentInput); err != nil {
			return err
		}
	}
	return consumed.recordAll(project.InputRevisions)
}

// Compare the exact bytes consumed and current bytes with the baseline. A later
// restore of the original contents cannot disguise a different parsed revision.
func validateProjectInputRevisions(project *ParsedProject, baseline map[string]watchedFileState) error {
	for path, actual := range project.InputRevisions {
		if expected, known := baseline[path]; known && expected.Hash != actual {
			return fmt.Errorf("%w: %s consumed a different revision", errWorkspaceInputsChanged, path)
		}
	}
	for _, path := range projectInputPaths(project) {
		expected, known := baseline[path]
		if !known {
			continue
		} // Newly discovered external inputs require another attempt.
		current, exists, err := readWatchedFileState(path)
		if err != nil {
			return fmt.Errorf("validate project input %s: %w", path, err)
		}
		if !exists || current.Hash != expected.Hash || current.Owner != expected.Owner {
			return fmt.Errorf("%w: %s", errWorkspaceInputsChanged, path)
		}
	}
	return nil
}

func collectPropsProjects(parsedProjects []*ParsedProject) []*ParsedProject {
	propsSet := make(map[string]bool)
	for _, p := range parsedProjects {
		for _, source := range p.PackageSources {
			if strings.HasSuffix(strings.ToLower(source), ".props") {
				absSource, err := filepath.Abs(source)
				if err == nil {
					propsSet[absSource] = true
				}
			}
		}
	}

	propsPaths := make([]string, 0, len(propsSet))
	for propsPath := range propsSet {
		propsPaths = append(propsPaths, propsPath)
	}
	sort.Strings(propsPaths)

	var propsProjects []*ParsedProject
	for _, propsPath := range propsPaths {
		pp, err := ParsePropsAsProject(propsPath)
		if err != nil {
			logging.Warn("Failed to parse props file %s as project: %v", propsPath, err)
			continue
		}
		if pp.Packages.Len() > 0 {
			propsProjects = append(propsProjects, pp)
		}
	}
	return propsProjects
}

func distinctPackageNames(parsedProjects []*ParsedProject, propsProjects []*ParsedProject) []string {
	set := set.New[string]()
	for _, project := range parsedProjects {
		for pkg := range project.Packages {
			set.Add(pkg.Name)
		}
	}
	for _, project := range propsProjects {
		for pkg := range project.Packages {
			set.Add(pkg.Name)
		}
	}

	names := set.ToSlice()
	sort.Strings(names)
	return names
}

func workspaceSourceSignature(sources []NugetSource, mapping *PackageSourceMapping) string {
	var parts []string
	for _, source := range sources {
		parts = append(parts, strings.ToLower(source.Name)+"="+strings.TrimRight(strings.ToLower(source.URL), "/"))
	}
	sort.Strings(parts)
	return strings.Join(parts, "\n") + "\n" + mapping.signature()
}

// planPackageReload keeps the current metadata of packages still in the
// workspace and lists the rest to fetch. previous, when set, gives the source
// scopes the current metadata was fetched for: a package now referenced from
// other scopes is fetched again, since its usable versions may differ.
func planPackageReload(snapshot *workspaceSnapshot, current map[string]nugetResult, invalidateAll bool, previous func(string) packageScopes) (map[string]nugetResult, []string) {
	names := distinctPackageNames(snapshot.ParsedProjects, snapshot.PropsProjects)
	next := make(map[string]nugetResult, len(names))
	toFetch := make([]string, 0, len(names))
	scopes := snapshot.SourceMapping.packageScopesFor(snapshot.ParsedProjects, snapshot.PropsProjects)

	for _, name := range names {
		if !invalidateAll {
			if res, ok := current[name]; ok && res.pkg != nil && res.err == nil && (previous == nil || previous(name).key == scopes(name).key) {
				next[name] = res
				continue
			}
		}
		toFetch = append(toFetch, name)
	}

	return next, toFetch
}

// fetchPackageMetadataAsync fetches each package for the source scopes that
// reference it (scopes) and sends, per package, only the versions every one
// of those scopes can use, so no project is offered a version its own NuGet
// configuration cannot restore.
func fetchPackageMetadataAsync(ctx context.Context, send func(ui.Event), generation int, nugetServices []*NugetService, sourceMapping *PackageSourceMapping, scopes func(string) packageScopes, packageNames []string) {
	if send == nil || len(packageNames) == 0 {
		return
	}

	go func() {
		workerCount := 8
		if len(packageNames) < workerCount {
			workerCount = len(packageNames)
		}
		jobs := make(chan string)
		var wg sync.WaitGroup
		for range workerCount {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for name := range jobs {
					if ctx.Err() != nil {
						return
					}
					packageScopes := scopes(name)
					byScope := fetchScopedPackageMetadata(ctx, nugetServices, sourceMapping, name, packageScopes.indexes)
					metadata := intersectScopedMetadata(packageScopes.indexes, byScope)
					if ctx.Err() != nil {
						return
					}
					for _, failure := range metadata.Failures {
						if metadata.Info != nil {
							logging.Debug("Source [%s] failed for %s; using the other sources: %v", failure.Source, name, failure.Err)
						}
					}
					send(packageReadyMsg{
						generation: generation,
						name:       name,
						result:     nugetResult{pkg: metadata.Info, source: metadata.Source, err: metadata.Err},
					})
					// Vulnerability data is a download per source that a slow
					// source can hold up, so the package is shown first and
					// its vulnerabilities follow.
					if metadata.Info == nil {
						continue
					}
					auditedByScope := auditScopedMetadata(ctx, sourceMapping, byScope)
					if ctx.Err() != nil {
						return
					}
					changed := false
					for scope, audited := range auditedByScope {
						changed = changed || audited.Info != byScope[scope].Info
					}
					if audited := intersectScopedMetadata(packageScopes.indexes, auditedByScope); changed && audited.Info != nil {
						send(packageAuditedMsg{generation: generation, name: name, base: metadata.Info, info: audited.Info})
					}
				}
			}()
		}
		for _, name := range packageNames {
			select {
			case jobs <- name:
			case <-ctx.Done():
				close(jobs)
				wg.Wait()
				return
			}
		}
		close(jobs)
		wg.Wait()
	}()
}
