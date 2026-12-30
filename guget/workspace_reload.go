package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	nugetconfig "github.com/nulifyer/guget/internal/ecosystem/nuget/config"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/feed"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
	"github.com/nulifyer/guget/internal/logging"
	"github.com/nulifyer/guget/internal/parallel"
	"github.com/nulifyer/guget/internal/timing"
)

type workspaceSnapshot struct {
	FileRevisions  map[string]watchedFileState
	InputRevisions map[string][sha256.Size]byte
	ProjectDir     string
	ParsedProjects []*msbuild.ParsedProject
	PropsProjects  []*msbuild.ParsedProject
	Sources        []nugetconfig.Source
	SourceMapping  *nugetconfig.PackageSourceMapping
	NugetServices  []*feed.NugetService
	Unsupported    []unsupportedPackageArtifact
	SolutionFiles  []string
	// EcosystemFiles are the other ecosystems' manifests the walk found.
	EcosystemFiles []string
	// UnreadProjectFiles are .NET project files left unparsed because the
	// ecosystems setting turns NuGet off; LibMan still looks beside them.
	UnreadProjectFiles []string
	// GitIgnored counts the paths the scan skipped for .gitignore.
	GitIgnored int
	// walk is the directory walk the snapshot was read from, which a
	// reload after guget's own save may reuse (scanWorkspaceReusingWalk).
	walk *workspaceTree
}

type unsupportedPackageArtifact struct {
	Path   string
	Reason string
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
		svc, err := feed.NewDeferredNugetService(src, snapshot.Sources)
		if err != nil {
			logging.Warn("Failed to initialise NuGet source [%s]: %v", src.Name, err)
			continue
		}
		snapshot.NugetServices = append(snapshot.NugetServices, svc)
	}
	if len(snapshot.NugetServices) == 0 {
		logging.Warn("No metadata-capable NuGet sources are available; package inspection remains available")
	}
	feed.DeduplicateADOUpstreams(snapshot.NugetServices)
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

// workspaceParses keeps the parsed project files of every scan, so a
// reload parses only the files whose bytes changed. A tree is reused only
// for the same path and identical bytes, and trees are never modified.
var workspaceParses = msbuild.NewParseCache()

// forEachProjectParse runs a scan's project parses. Tests that change files
// between two parses replace it with a loop in order.
var forEachProjectParse = parallel.For

func scanWorkspaceWith(projectDir string, opts workspaceScanOptions) (*workspaceSnapshot, error) {
	return scanWorkspaceReusingWalk(projectDir, opts, nil)
}

// scanWorkspaceReusingWalk is scanWorkspaceWith, with walk standing in
// for the first attempt's directory walk. The caller passes one only when
// the tree cannot have gained or lost a file the walk lists since walk was
// made: after guget's own save of files walk already lists. If the scan
// fails on it, perhaps for a project removed since, it scans again with a
// walk of its own; an attempt after the first always walks.
func scanWorkspaceReusingWalk(projectDir string, opts workspaceScanOptions, walk *workspaceTree) (*workspaceSnapshot, error) {
	parserFor := func(reads *scanFileReads) func(string) (*msbuild.ParsedProject, error) {
		return msbuild.NewProjectParserReading(workspaceParses, reads.readFile)
	}
	if walk != nil {
		snapshot, err := scanWorkspaceAttempts(projectDir, opts, walk, parserFor)
		if err == nil {
			return snapshot, nil
		}
		logging.Debug("Scan on the previous walk failed; walking the workspace again: %v", err)
	}
	return scanWorkspaceAttempts(projectDir, opts, nil, parserFor)
}

// scanWorkspaceWithParser scans with parse for every attempt. parse reads
// the file system itself; tests use it to change files between parses.
func scanWorkspaceWithParser(projectDir string, opts workspaceScanOptions, parse func(string) (*msbuild.ParsedProject, error)) (*workspaceSnapshot, error) {
	return scanWorkspaceAttempts(projectDir, opts, nil, func(*scanFileReads) func(string) (*msbuild.ParsedProject, error) { return parse })
}

// Validate a whole disk view, including external owners discovered during parsing.
// Generations order requests; these revisions detect changes within one request.
// Each attempt lists the workspace once and reads its known inputs before and
// after parsing. Parsing records the exact bytes it consumed, so an input first
// discovered through an import is validated against that consumed revision
// instead of costing another full scan. parserFor makes each attempt's parser
// from the attempt's reads, which the reads before parsing fill. walk, when
// set, is the first attempt's walk (scanWorkspaceReusingWalk).
func scanWorkspaceAttempts(projectDir string, opts workspaceScanOptions, walk *workspaceTree, parserFor func(*scanFileReads) func(string) (*msbuild.ParsedProject, error)) (*workspaceSnapshot, error) {
	sp := timing.Begin(timing.Phase, "workspace.scan", projectDir)
	defer sp.End()
	fullProjectPath, err := filepath.Abs(projectDir)
	if err != nil {
		return nil, fmt.Errorf("getting absolute project directory: %w", err)
	}
	inputs := workspaceInputPaths(fullProjectPath, &workspaceSnapshot{})
	const maxAttempts = 3
	for attempt := 0; attempt < maxAttempts; attempt++ {
		tree := walk
		walk = nil
		if tree == nil {
			walking := sp.Child(timing.Phase, "workspace.walk", "")
			tree, err = walkWorkspace(fullProjectPath, opts)
			walking.End()
			if err != nil {
				return nil, plainPathError(err, true)
			}
		}
		reads := newScanFileReads()
		// The other ecosystems' manifests are inputs of the snapshot
		// too. Read them now, or the check below finds them new and
		// unconsumed and scans the workspace a second time.
		before, err := reads.states(tree.WatchedFiles, mergeWorkspaceInputPaths(inputs, tree.EcosystemFiles))
		if err != nil {
			return nil, plainPathError(err, false)
		}
		parsing := sp.Child(timing.Phase, "workspace.parse", "")
		snapshot, consumed, err := scanWorkspaceOnce(fullProjectPath, tree, parserFor(reads), reads, before, opts)
		parsing.End()
		if errors.Is(err, errWorkspaceInputsChanged) {
			continue
		}
		if err != nil {
			return nil, err
		}
		// Paths a parse found missing are read again too, so one created
		// meanwhile is seen. Missing paths never enter FileRevisions.
		// This read is from disk, not the attempt's reads: it is what
		// proves that nothing changed since they were made.
		inputs = mergeWorkspaceInputPaths(inputs, workspaceInputPaths(fullProjectPath, snapshot))
		inputs = mergeWorkspaceInputPaths(inputs, consumed.absentPaths())
		after, err := readWatchedFileStates(tree.WatchedFiles, inputs)
		if err != nil {
			return nil, plainPathError(err, false)
		}
		if consistentWorkspaceInputRevisions(before, after, consumed) {
			snapshot.FileRevisions = after
			snapshot.walk = tree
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
		if digest == msbuild.AbsentInput {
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
// msbuild.AbsentInput for paths a parse found missing. Two parses that
// read different bytes of the same file, or where one found the file and
// another did not, prove the file changed during the scan.
type workspaceRevisionLedger map[string][sha256.Size]byte

func (l workspaceRevisionLedger) record(path string, digest [sha256.Size]byte) error {
	if prior, seen := l[path]; seen && prior != digest {
		if prior == msbuild.AbsentInput || digest == msbuild.AbsentInput {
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
		if digest == msbuild.AbsentInput {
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

var errWorkspaceInputsChanged = msbuild.ErrInputsChanged

// projectReadError is a project file the scan could not read, which stops
// the scan: Guget lists no workspace it read only part of.
type projectReadError struct {
	Path string
	Err  error
}

// Error is "cannot read PATH: REASON", the cause first and the path once.
func (e *projectReadError) Error() string { return "cannot read " + e.Path + ": " + e.Reason() }

// Reason is why the project could not be read, without its path.
func (e *projectReadError) Reason() string { return ecosystem.ReadProblem(e.Path, e.Err) }

func (e *projectReadError) Unwrap() error { return e.Err }

// plainPathError words a file system error of the scan for people:
// "cannot read PATH: permission denied", or "PATH: no such folder" for a
// workspace folder that is not there (root).
func plainPathError(err error, root bool) error {
	var pathErr *fs.PathError
	if !errors.As(err, &pathErr) {
		return err
	}
	if root && errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%s: no such folder", pathErr.Path)
	}
	return &projectReadError{Path: pathErr.Path, Err: err}
}

// scanWorkspaceOnce parses the projects of tree. reads, when set, is the
// attempt's reads that the props views and the source configuration read
// through too.
func scanWorkspaceOnce(fullProjectPath string, tree *workspaceTree, parse func(string) (*msbuild.ParsedProject, error), reads *scanFileReads, revisions map[string]watchedFileState, opts workspaceScanOptions) (*workspaceSnapshot, workspaceRevisionLedger, error) {
	logging.Debug("Scanning workspace: %s", fullProjectPath)

	projectFiles := tree.ProjectFiles
	var unread []string
	if !ecosystemEnabled(ecosystem.NuGet) {
		if !opts.AllowEcosystemOnly {
			return nil, nil, errors.New(nugetDisabledMessage())
		}
		unread, projectFiles = projectFiles, nil
		logging.Debug("NuGet is turned off by the ecosystems setting; skipping %d .NET project(s)", len(unread))
	}
	logging.Debug("Found %d .NET project(s) and %d other package manifest(s)", len(projectFiles), len(tree.EcosystemFiles))
	if tree.GitIgnored > 0 {
		logging.Debug("Skipped %d path(s) excluded by .gitignore; use --%s to search them", tree.GitIgnored, includeIgnoredFlag)
	}

	// The projects are read at the same time: a reload is mostly waiting on
	// files, which on Windows costs far more than the evaluation. The
	// checks below then run in order, so the first project in the list
	// that failed is the one reported.
	parsedAll := make([]*msbuild.ParsedProject, len(projectFiles))
	parseErrs := make([]error, len(projectFiles))
	forEachProjectParse(len(projectFiles), func(i int) {
		parsedAll[i], parseErrs[i] = parse(projectFiles[i])
	})
	consumed := make(workspaceRevisionLedger)
	var parsedProjects []*msbuild.ParsedProject
	for i, file := range projectFiles {
		project, err := parsedAll[i], parseErrs[i]
		if err != nil {
			return nil, nil, &projectReadError{Path: file, Err: err}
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

	propsProjects := collectPropsProjects(parsedProjects, reads.fileReader())
	for _, project := range propsProjects {
		if err := validateConsumedInputRevisions(project, revisions, consumed); err != nil {
			return nil, nil, err
		}
	}
	logging.Debug("Found %d .props file(s) with packages", len(propsProjects))
	unsupported := unreadArtifacts(tree.Unsupported, parsedProjects)
	for _, artifact := range unsupported {
		logging.Warn("Skipped package file %s: %s", artifact.Path, artifact.Reason)
	}

	detected, err := resolveWorkspaceSourcesReading(parsedProjects, reads.fileReader())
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
	logging.Debug("Detected %d NuGet source(s)", len(sources))
	if sourceMapping.IsConfigured() {
		logging.Debug("Package source mapping is configured")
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
		GitIgnored:         tree.GitIgnored,
	}
	return snapshot, consumed, nil
}

// unreadArtifacts are those of artifacts that guget did not read all of: a
// packages.config that one of projects uses is not among them, unless it has
// something guget cannot read. One that NuGet ignores is, with why. With NuGet off, every packages.config is out
// of scope as the projects are.
func unreadArtifacts(artifacts []unsupportedPackageArtifact, projects []*msbuild.ParsedProject) []unsupportedPackageArtifact {
	var out []unsupportedPackageArtifact
	for _, artifact := range artifacts {
		if isPackagesConfig(artifact.Path) {
			if !ecosystemEnabled(ecosystem.NuGet) {
				continue
			}
			at := slices.IndexFunc(projects, func(p *msbuild.ParsedProject) bool {
				return p.PackagesConfig != nil && samePath(p.PackagesConfig.Path, artifact.Path)
			})
			if at >= 0 && projects[at].PackagesConfig.Problem == "" {
				continue
			}
			if at >= 0 {
				artifact.Reason = "not all read: " + projects[at].PackagesConfig.Problem
			} else if at = slices.IndexFunc(projects, func(p *msbuild.ParsedProject) bool {
				return p.UsesPackageReference && slices.ContainsFunc(msbuild.PackagesConfigPaths(p.FilePath), func(path string) bool { return samePath(path, artifact.Path) })
			}); at >= 0 {
				artifact.Reason = "not read because " + projects[at].FileName + " uses PackageReference"
			}
		}
		out = append(out, artifact)
	}
	return out
}

// validateConsumedInputRevisions checks the bytes a scan parse consumed against
// the revisions read before parsing and against every other parse in the same
// attempt. The scan reads all inputs again after parsing, so this does not
// reread files per project.
func validateConsumedInputRevisions(project *msbuild.ParsedProject, baseline map[string]watchedFileState, consumed workspaceRevisionLedger) error {
	for path, actual := range project.InputRevisions {
		if expected, known := baseline[path]; known && expected.Hash != actual {
			return fmt.Errorf("%w: %s consumed a different revision", errWorkspaceInputsChanged, path)
		}
	}
	for _, path := range project.AbsentInputs {
		if _, known := baseline[path]; known {
			return fmt.Errorf("%w: %s was missing when parsed", errWorkspaceInputsChanged, path)
		}
		if err := consumed.record(path, msbuild.AbsentInput); err != nil {
			return err
		}
	}
	return consumed.recordAll(project.InputRevisions)
}

// collectPropsProjects reads the props files that own the projects'
// packages, through read when set.
func collectPropsProjects(parsedProjects []*msbuild.ParsedProject, read func(string) ([]byte, error)) []*msbuild.ParsedProject {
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

	var propsProjects []*msbuild.ParsedProject
	for _, propsPath := range propsPaths {
		pp, err := msbuild.ParsePropsAsProjectReading(propsPath, read)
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
