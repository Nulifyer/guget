package nuget

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/projectedit"
	nugetversion "github.com/nulifyer/guget/internal/ecosystem/nuget/version"
	editplan "github.com/nulifyer/guget/internal/edit"
	"github.com/nulifyer/guget/internal/logging"
	"github.com/nulifyer/guget/internal/set"
)

// MutationTarget records an explicit add location when the TUI location picker
// supplies one. CLI additions use the project's central version owner by default.
type MutationTarget struct {
	Project   *msbuild.ParsedProject
	AddTarget *msbuild.AddTarget
}

// MutationOptions are the front end's choices for PlanPackageMutation.
type MutationOptions struct {
	Context         context.Context
	SkipLocked      bool // bulk updates leave exact [x.y.z] pins alone
	RefuseLocked    bool // explicit updates of an exact pin are refused
	RemoveInherited bool
	// StaticOwnership lets an update or removal use the owner static
	// evaluation found (CanEditLiteralDeclaration) instead of MSBuild
	// evaluation. Only the TUI sets it, after validating the loaded input
	// revisions; the CLI keeps MSBuild evaluation as the authority. It is
	// ignored while an MSBuild import outside the workspace is configured
	// (msbuild.UnmodeledMSBuildImports).
	StaticOwnership bool
	Runner          msbuild.ProcessRunner // MSBuild runner; nil runs dotnet
	// SelectVersion, when set, chooses each update target's version instead
	// of the plan's single version, from the project and its installed
	// reference. ok=false leaves the reference unchanged (nothing newer).
	SelectVersion func(project *msbuild.ParsedProject, installed msbuild.PackageReference) (version string, ok bool)
}

// PlanRow is one file change in a mutation plan, as the CLI reports it.
type PlanRow struct {
	Operation string `json:"operation"`
	Package   string `json:"package"`
	Version   string `json:"version"`
	Path      string `json:"path"`
}

// PinnedSkipOperation marks a plan row for an exact pin that a bulk update left
// unchanged. Such rows have no file operation.
const PinnedSkipOperation = "skip (pinned)"

// UnchangedOperation marks a plan row for a reference that a latest-version
// update leaves alone because nothing newer qualifies. It has no file
// operation.
const UnchangedOperation = "unchanged"

// EvaluationError reports that MSBuild evaluation, required to establish
// ownership, was unavailable or failed. It is a workspace failure rather than
// an edit-policy refusal.
type EvaluationError struct{ err error }

func (e EvaluationError) Error() string { return e.err.Error() }
func (e EvaluationError) Unwrap() error { return e.err }

// PinnedPackageError refuses an explicit update of an exact version pin.
type PinnedPackageError struct {
	Package, Version, Owner string
}

func (e PinnedPackageError) Error() string {
	return fmt.Sprintf("%q is pinned to %s in %s", e.Package, e.Version, e.Owner)
}

// BuildMutationPlan plans verb for packageID in every project with default
// options, as the CLI's add and remove do.
func BuildMutationPlan(verb, packageID, version string, projects []*msbuild.ParsedProject) (editplan.Plan, []PlanRow, error) {
	return buildMutationPlanContext(context.Background(), verb, packageID, version, projects)
}

func buildMutationPlanContext(ctx context.Context, verb, packageID, version string, projects []*msbuild.ParsedProject) (editplan.Plan, []PlanRow, error) {
	targets := make([]MutationTarget, 0, len(projects))
	for _, project := range projects {
		targets = append(targets, MutationTarget{Project: project})
	}
	plan, rows, _, err := PlanPackageMutation(verb, packageID, version, targets, MutationOptions{Context: ctx})
	return plan, rows, err
}

// PlanPackageMutation is the shared scope and ownership policy for both front
// ends. Every file edit is prepared before the resulting transaction can apply.
func PlanPackageMutation(verb, packageID, version string, targets []MutationTarget, options MutationOptions) (editplan.Plan, []PlanRow, int, error) {
	if verb != "remove" && !(verb == "update" && options.SelectVersion != nil) {
		if err := projectedit.ValidateVersion(version); err != nil {
			return editplan.Plan{}, nil, 0, err
		}
	}
	// The imports outside the workspace are checked once per plan, off the
	// TUI event loop, and only when a project would otherwise need MSBuild.
	staticOwnership, checkedImports := options.StaticOwnership && (verb == "update" || verb == "remove"), false
	staticOwner := func(project *msbuild.ParsedProject) bool {
		if !staticOwnership {
			return false
		}
		if !checkedImports {
			checkedImports = true
			if reason := msbuild.UnmodeledMSBuildImports(); reason != "" {
				msbuild.ReportUnmodeledImports(reason)
				logging.Debug("%s %s uses MSBuild evaluation: %s", verb, packageID, reason)
				staticOwnership = false
				return false
			}
		}
		if blocker := LiteralEditBlocker(project, packageID); blocker != "" {
			logging.Debug("%s %s in %s uses MSBuild evaluation: %s", verb, packageID, project.FileName, blocker)
			return false
		}
		return true
	}
	var operations []projectedit.Operation
	var rows []PlanRow
	var skippedRows []PlanRow
	skipped := 0
	packageSeen := false
	appendOperation := func(kind projectedit.Kind, path, operation, targetVersion string) {
		operations = append(operations, projectedit.Operation{Kind: kind, Path: path, Package: packageID, Version: targetVersion})
		rows = append(rows, PlanRow{Operation: operation, Package: packageID, Version: targetVersion, Path: path})
	}
	ctx := options.Context
	if ctx == nil {
		ctx = context.Background()
	}
	evaluate := make([]bool, len(targets))
	var evaluations []*msbuild.ParsedProject
	for i, target := range targets {
		if evaluate[i] = target.Project.RequiresEvaluation && !staticOwner(target.Project); evaluate[i] {
			evaluations = appendProject(evaluations, target.Project)
		}
	}
	if len(evaluations) > 1 {
		// Each project's evaluation is its own dotnet process; run them
		// side by side rather than one after another.
		ctx = ecosystem.WithPlanCache(ctx)
		prepareEvaluations(ctx, evaluations, options.Runner)
	}
	for i, target := range targets {
		project := target.Project
		if verb == "update" {
			if err := declarationProblem(project, packageID); err != nil {
				return editplan.Plan{}, nil, skipped, err
			}
		}
		if evaluate[i] {
			evaluated, err := evaluatedMutationProject(ctx, project, packageID, verb, options.Runner)
			if err != nil {
				return editplan.Plan{}, nil, skipped, err
			}
			project = evaluated
		}
		var installed *msbuild.PackageReference
		for ref := range project.Packages {
			if strings.EqualFold(ref.Name, packageID) {
				copy := ref
				installed = &copy
				packageSeen = true
				break
			}
		}
		switch verb {
		case "add":
			if installed != nil {
				continue
			}
			location := msbuild.AddTarget{Kind: msbuild.AddTargetProject, FilePath: project.FilePath}
			if target.AddTarget != nil {
				location = *target.AddTarget
			} else if central := ProjectCPMTarget(project); central != "" {
				location = msbuild.AddTarget{Kind: msbuild.AddTargetCPM, FilePath: central}
			}
			if central := ProjectCPMTarget(project); central != "" && location.Kind != msbuild.AddTargetCPM {
				return editplan.Plan{}, nil, skipped, fmt.Errorf("%s uses central package management; choose %s as the add location", project.FileName, central)
			}
			if !supportedMutationOwner(location.FilePath) {
				return editplan.Plan{}, nil, skipped, fmt.Errorf("unsupported add target %s; choose a project or .props file", location.FilePath)
			}
			if location.Kind == msbuild.AddTargetCPM {
				addCentral, err := planCentralAdd(project, location.FilePath, packageID, version)
				if err != nil {
					return editplan.Plan{}, nil, skipped, err
				}
				if addCentral {
					appendOperation(projectedit.AddVersion, location.FilePath, "add central version", version)
				}
				appendOperation(projectedit.AddReference, project.FilePath, "add reference", "")
			} else {
				appendOperation(projectedit.AddReference, location.FilePath, "add reference", version)
			}
		case "update":
			if installed == nil {
				continue
			}
			owner := project.SourceFileForPackage(packageID)
			if installed.Locked && options.RefuseLocked {
				return editplan.Plan{}, nil, skipped, PinnedPackageError{Package: packageID, Version: installed.Requested, Owner: owner}
			}
			if options.SkipLocked && installed.Locked {
				skipped++
				skippedRows = append(skippedRows, PlanRow{Operation: PinnedSkipOperation, Package: packageID, Version: installed.Requested, Path: owner})
				continue
			}
			if !supportedMutationOwner(owner) {
				return editplan.Plan{}, nil, skipped, fmt.Errorf("unsupported package owner %s; supported owners are project and .props files", owner)
			}
			targetVersion := version
			if options.SelectVersion != nil {
				selected, ok := options.SelectVersion(project, *installed)
				if !ok {
					current := installed.Requested
					if current == "" {
						current = installed.Version.String()
					}
					skippedRows = append(skippedRows, PlanRow{Operation: UnchangedOperation, Package: packageID, Version: current, Path: owner})
					continue
				}
				targetVersion = selected
			}
			if !installed.Locked && nugetversion.Held(installed.Requested) {
				// A float or bounded range narrowed on purpose: a version
				// inside it a float takes at restore, and a bounded range,
				// whose lowest version restore takes, raises its lower
				// bound to; one past it is a choice made on purpose,
				// written in the hold's own form.
				hold := nugetversion.Versioning{}
				next, rewritten := hold.Rewrite(installed.Requested, targetVersion)
				if inside, ok := hold.Matches(installed.Requested, targetVersion); ok && inside {
					if !rewritten || next == installed.Requested {
						skippedRows = append(skippedRows, PlanRow{Operation: UnchangedOperation, Package: packageID, Version: installed.Requested, Path: owner})
						continue
					}
				} else {
					if options.RefuseLocked {
						return editplan.Plan{}, nil, skipped, PinnedPackageError{Package: packageID, Version: installed.Requested, Owner: owner}
					}
					if options.SkipLocked {
						skipped++
						skippedRows = append(skippedRows, PlanRow{Operation: PinnedSkipOperation, Package: packageID, Version: installed.Requested, Path: owner})
						continue
					}
					if !rewritten {
						return editplan.Plan{}, nil, skipped, fmt.Errorf("%s is pinned at %q, a range guget cannot rewrite; edit %s by hand to go past it", packageID, installed.Requested, filepath.Base(owner))
					}
				}
				targetVersion = next
			}
			if declaration := project.Declarations[strings.ToLower(packageID)]; declaration.VersionSource == msbuild.VersionCentral || declaration.VersionSource == msbuild.VersionGlobal {
				if err := centralFloatingAllowed(project, targetVersion); err != nil {
					return editplan.Plan{}, nil, skipped, err
				}
			}
			appendOperation(projectedit.UpdateVersion, owner, "update version", targetVersion)
		case "remove":
			if installed == nil {
				continue
			}
			declaration := project.Declarations[strings.ToLower(packageID)]
			if declaration.Global {
				// A GlobalPackageReference applies to every project importing its
				// file; removing it is always a shared-file edit.
				if !options.RemoveInherited {
					return editplan.Plan{}, nil, skipped, fmt.Errorf("package %q is a GlobalPackageReference in %s and applies to every project that imports that file; remove it from that file for all of them", packageID, declaration.ReferenceOwner)
				}
				if !supportedMutationOwner(declaration.ReferenceOwner) {
					return editplan.Plan{}, nil, skipped, fmt.Errorf("unsupported package owner %s; inherited removal is read-only", declaration.ReferenceOwner)
				}
				appendOperation(projectedit.RemoveGlobalReference, declaration.ReferenceOwner, "remove global reference", "")
				continue
			}
			local, err := projectedit.IncludesReference(project.FilePath, packageID)
			if err != nil {
				return editplan.Plan{}, nil, skipped, err
			}
			referenceOwner := project.ReferenceFileForPackage(packageID)
			inherited := !sameMutationFile(referenceOwner, project.FilePath)
			if inherited && !options.RemoveInherited {
				return editplan.Plan{}, nil, skipped, fmt.Errorf("package %q is inherited by %s from %s; no project-owned reference can be removed safely", packageID, project.FileName, referenceOwner)
			}
			if local {
				appendOperation(projectedit.RemoveReference, project.FilePath, "remove reference", "")
			}
			if inherited {
				if !supportedMutationOwner(referenceOwner) || !strings.HasSuffix(strings.ToLower(referenceOwner), ".props") {
					return editplan.Plan{}, nil, skipped, fmt.Errorf("unsupported package owner %s; inherited removal is read-only", referenceOwner)
				}
				appendOperation(projectedit.RemoveReference, referenceOwner, "remove reference", "")
			}
		default:
			return editplan.Plan{}, nil, skipped, fmt.Errorf("unknown mutation %q", verb)
		}
	}
	if verb != "add" && !packageSeen {
		return editplan.Plan{}, nil, skipped, fmt.Errorf("package %q is not installed in the selected scope", packageID)
	}
	plan, err := projectedit.BuildPlan(operations...)
	if err != nil {
		return editplan.Plan{}, nil, skipped, err
	}
	// The plan reports paths as given; rows name each owner by its
	// resolved identity.
	changed := make(map[string]bool)
	for _, path := range plan.Paths() {
		changed[projectedit.InputKey(path)] = true
	}
	actualRows := make([]PlanRow, 0, plan.Len())
	for _, row := range rows {
		path, err := projectedit.CanonicalPath(row.Path)
		if err != nil {
			return editplan.Plan{}, nil, skipped, err
		}
		if changed[path] {
			row.Path = path
			actualRows = append(actualRows, row)
			delete(changed, path)
		}
	}
	seenSkips := make(map[string]bool)
	for _, row := range skippedRows {
		path, err := projectedit.CanonicalPath(row.Path)
		if err != nil {
			return editplan.Plan{}, nil, skipped, err
		}
		if !seenSkips[path] {
			row.Path = path
			actualRows = append(actualRows, row)
			seenSkips[path] = true
		}
	}
	return plan, actualRows, skipped, nil
}

func ProjectCPMTarget(project *msbuild.ParsedProject) string {
	for _, target := range project.AddTargets {
		if target.Kind == msbuild.AddTargetCPM {
			return target.FilePath
		}
	}
	return ""
}

func fileDefinesPackage(path, id string) (bool, error) { return projectedit.DefinesPackage(path, id) }

func sameMutationFile(a, b string) bool {
	first, errA := projectedit.CanonicalPath(a)
	second, errB := projectedit.CanonicalPath(b)
	if errA != nil || errB != nil {
		return filepath.Clean(a) == filepath.Clean(b)
	}
	return first == second
}

// planCentralAdd decides how a CPM add treats the central version. NuGet
// keeps the first PackageVersion for an ID (NU1506), so a second one in the
// central file would have no effect when the ID is already defined, for
// example in an imported parent file. dotnet add package refuses that case
// (NuGet MSBuildAPIUtility.cs:251-257). Guget adds only the reference when
// the existing central version is the requested one, and otherwise refuses
// rather than changing the version every consumer uses.
func planCentralAdd(project *msbuild.ParsedProject, central, packageID, version string) (bool, error) {
	if entry, ok := project.CentralVersions[strings.ToLower(packageID)]; ok {
		owner := entry.Owner
		switch {
		case entry.Conditional || !entry.VersionKnown:
			return false, fmt.Errorf("central version for %q in %s depends on a condition or property; edit it explicitly", packageID, owner)
		case entry.Global:
			return false, fmt.Errorf("package %q is a GlobalPackageReference in %s; every project that imports it already references it", packageID, owner)
		case entry.Version != version:
			return false, fmt.Errorf("%s, then repeat the add", centralVersionRefusal(packageID, entry.Version, version, owner))
		}
		return false, nil
	}
	defined, err := fileDefinesPackage(central, packageID)
	if err != nil {
		return false, err
	}
	if defined {
		return false, fmt.Errorf("package %q is declared in %s without an unconditional PackageVersion Include; edit that file explicitly", packageID, central)
	}
	if err := centralFloatingAllowed(project, version); err != nil {
		return false, err
	}
	return true, nil
}

// centralVersionRefusal says that owner's central version of packageID,
// have, is shared by every project using it, and how to change it to want
// for all of them.
func centralVersionRefusal(packageID, have, want, owner string) string {
	return fmt.Sprintf("central version for %q is %s in %s, which every project using it shares; to change it for all of them, first run: guget update %s --version %s --all --project %s (if no project references %s yet, edit its PackageVersion in %s instead)",
		packageID, have, owner, packageID, want, QuoteShellArg(filepath.Dir(owner)), packageID, owner)
}

// centralFloatingAllowed applies NU1011: a floating PackageVersion needs
// CentralPackageFloatingVersionsEnabled=true (NuGet MSBuildAPIUtility.cs:239-247).
func centralFloatingAllowed(project *msbuild.ParsedProject, version string) error {
	if strings.Contains(version, "*") && !project.CentralFloatingVersions {
		return fmt.Errorf("floating version %s is not allowed for a central PackageVersion unless CentralPackageFloatingVersionsEnabled is true (NU1011); choose an exact version or range", version)
	}
	return nil
}

// declarationProblem refuses version edits that would keep a restore error.
func declarationProblem(project *msbuild.ParsedProject, packageID string) error {
	declaration, ok := project.Declarations[strings.ToLower(packageID)]
	if !ok || declaration.Problem == "" {
		return nil
	}
	code, _, _ := strings.Cut(declaration.Problem, ":")
	switch code {
	case "NU1008":
		return fmt.Errorf("%s sets Version on %q, but it uses central package management, so restore fails (NU1008); replace Version with VersionOverride in %s for a project-specific version, or remove it to use the central PackageVersion",
			project.FileName, packageID, declaration.VersionOwner)
	case "NU1010":
		return fmt.Errorf("%q has no central PackageVersion, so restore fails (NU1010); add a PackageVersion to %s first", packageID, ProjectCPMTarget(project))
	case "NU1013":
		return fmt.Errorf("%s sets VersionOverride on %q while CentralPackageVersionOverrideEnabled is false, so restore fails (NU1013); remove the VersionOverride or enable overrides", project.FileName, packageID)
	}
	return nil
}

// evaluatedMutationProject resolves conditional imports for every framework.
// Source edits still require a unique unconditional literal declaration.
//
// Under a plan cache (ecosystem.WithPlanCache) the project is evaluated
// once for all the plans made under it: T plans a fix for each vulnerable
// package of a project, and each would otherwise run MSBuild again on the
// same unchanged files.
func evaluatedMutationProject(ctx context.Context, project *msbuild.ParsedProject, packageID, verb string, runner msbuild.ProcessRunner) (*msbuild.ParsedProject, error) {
	snapshot, err := evaluationSnapshot(ctx, project, runner)
	if err != nil {
		return nil, fmt.Errorf("%s requires MSBuild evaluation to establish active ownership: %w", project.FileName, EvaluationError{err})
	}
	if verb == "add" && snapshot.CentralPackageManagement != (ProjectCPMTarget(project) != "") {
		return nil, fmt.Errorf("%s has evaluated central-package configuration that cannot be assigned to a unique add target safely", project.FileName)
	}
	copy := *project
	copy.Packages = set.New[msbuild.PackageReference]()
	copy.PackageSources = make(map[string]string)
	var first *msbuild.PackageUse
	for _, use := range snapshot.PackageUses {
		if !strings.EqualFold(use.PackageID, packageID) {
			continue
		}
		if !use.Edit.Supported || use.Implicit {
			return nil, fmt.Errorf("%q in %s is read-only: %s", packageID, project.FileName, use.Edit.Reason)
		}
		if first != nil && (first.ReferenceOwner != use.ReferenceOwner || first.VersionOwner != use.VersionOwner || first.EvaluatedExpression != use.EvaluatedExpression) {
			return nil, fmt.Errorf("%q in %s has different ownership or versions across target frameworks", packageID, project.FileName)
		}
		value := use
		first = &value
	}
	if first != nil {
		declaredOwner, declaredErr := projectedit.CanonicalPath(project.SourceFileForPackage(packageID))
		evaluatedOwner, evaluatedErr := projectedit.CanonicalPath(first.VersionOwner)
		if declaredErr != nil || evaluatedErr != nil || declaredOwner != evaluatedOwner || !sameMutationFile(project.ReferenceFileForPackage(packageID), first.ReferenceOwner) {
			return nil, fmt.Errorf("evaluated ownership of %q in %s differs from declared discovery; this scope is read-only", packageID, project.FileName)
		}
		copy.Packages.Add(msbuild.PackageReference{Name: first.PackageID, Version: nugetversion.RequestedVersion(first.EvaluatedExpression), Requested: first.EvaluatedExpression, Locked: msbuild.IsExactLock(first.EvaluatedExpression), PrivateAssets: first.PrivateAssets, Global: first.Global})
		copy.PackageSources[strings.ToLower(packageID)] = first.VersionOwner
	}
	return &copy, nil
}

// evaluationSnapshot is MSBuild's evaluation of project, once for every
// plan under the same plan cache (ecosystem.WithPlanCache). The key holds
// the revisions of the files static evaluation read, so a cache kept
// across updates (ecosystem.KeptPlanCache) evaluates the project again once
// any of them changes.
func evaluationSnapshot(ctx context.Context, project *msbuild.ParsedProject, runner msbuild.ProcessRunner) (msbuild.ProjectSnapshot, error) {
	return ecosystem.PlanCached(ctx, "nuget msbuild evaluation\x00"+project.FilePath+"\x00"+inputsFingerprint(project.InputRevisions), func() (msbuild.ProjectSnapshot, error) {
		return (msbuild.MSBuildInspector{Runner: runner}).InspectProject(ctx, project.FilePath)
	})
}

// inputsFingerprint is one hash of every path and revision in revisions.
func inputsFingerprint(revisions map[string][sha256.Size]byte) string {
	hash := sha256.New()
	for _, path := range slices.Sorted(maps.Keys(revisions)) {
		revision := revisions[path]
		hash.Write([]byte(path))
		hash.Write([]byte{0})
		hash.Write(revision[:])
	}
	return hex.EncodeToString(hash.Sum(nil))
}

// prepareEvaluations evaluates projects side by side, a few at a time, for
// the plans under ctx's plan cache to use. Each evaluation is a dotnet
// process that mostly waits on its own startup and one core, so a handful
// at once finish in about the time of one.
func prepareEvaluations(ctx context.Context, projects []*msbuild.ParsedProject, runner msbuild.ProcessRunner) {
	limit := make(chan struct{}, min(runtime.NumCPU(), maxParallelEvaluations))
	var wg sync.WaitGroup
	for _, project := range projects {
		wg.Add(1)
		limit <- struct{}{}
		go func() {
			defer func() { <-limit; wg.Done() }()
			evaluationSnapshot(ctx, project, runner) // a failure is reported where it is used
		}()
	}
	wg.Wait()
}

// appendProject appends project to projects unless one at its path is
// there already.
func appendProject(projects []*msbuild.ParsedProject, project *msbuild.ParsedProject) []*msbuild.ParsedProject {
	if slices.ContainsFunc(projects, func(p *msbuild.ParsedProject) bool { return p.FilePath == project.FilePath }) {
		return projects
	}
	return append(projects, project)
}

// maxParallelEvaluations bounds the dotnet processes one plan starts at once.
const maxParallelEvaluations = 8

func supportedMutationOwner(path string) bool {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".csproj", ".fsproj", ".vbproj", ".props":
		return true
	}
	return false
}

// QuoteShellArg quotes a path for a suggested command line. Double quotes
// work in POSIX shells, PowerShell and cmd for ordinary paths with spaces.
func QuoteShellArg(value string) string {
	if value != "" && !strings.ContainsAny(value, " \t\"'$`&|;<>()*?[]{}!#~") {
		return value
	}
	return `"` + strings.ReplaceAll(value, `"`, `\"`) + `"`
}
