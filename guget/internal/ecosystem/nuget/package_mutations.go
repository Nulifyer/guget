package nuget

import (
	"bytes"
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/projectedit"
	editplan "github.com/nulifyer/guget/internal/edit"
)

// MutationTarget records an explicit add location when the TUI location picker
// supplies one. CLI additions use the project's central version owner by default.
type MutationTarget struct {
	Project   *msbuild.ParsedProject
	AddTarget *msbuild.AddTarget
	// Frameworks, when set, limits an update to the declarations of the
	// package for exactly these target frameworks (versionGroups), as the
	// TUI lists them; otherwise every declaration is updated.
	Frameworks []string
}

// MutationOptions are the front end's choices for PlanPackageMutation.
type MutationOptions struct {
	Context         context.Context
	RemoveInherited bool
	// SelectVersion, when set, chooses each update target's version instead
	// of the plan's single version, from the project and its installed
	// reference. ok=false leaves the reference unchanged (nothing newer).
	// For a declaration that only some target frameworks read, project has
	// just those frameworks, so each declaration gets its frameworks' own
	// target.
	SelectVersion func(project *msbuild.ParsedProject, installed msbuild.PackageReference) (version string, ok bool)
	// NoDowngrade leaves a declaration whose chosen version is older than
	// the one it is at unchanged: an update the user did not name a
	// version for never moves a declaration down.
	NoDowngrade bool
	// Pending are edits not written yet that an add or a remove is planned
	// on top of. The targets' projects are read with them.
	Pending []editplan.Change
	// checked are the files an update need not check again.
	checked *projectedit.Checked
}

// PlanRow is one file change in a mutation plan, as the CLI reports it.
type PlanRow struct {
	Operation string `json:"operation"`
	Package   string `json:"package"`
	Version   string `json:"version"`
	Path      string `json:"path"`
	// Property names the MSBuild property an update writes the version
	// to, and SharedWith the other packages whose version it also sets,
	// comma-separated.
	Property   string `json:"property,omitempty"`
	SharedWith string `json:"sharedWith,omitempty"`
	// RaisedBy names the package whose update or add raises this
	// declaration with it, as go get raises the requirements a new
	// version needs.
	RaisedBy string `json:"raisedBy,omitempty"`
	// NeededBy names the package that needs a declaration a removal keeps.
	NeededBy string `json:"neededBy,omitempty"`
	// ProjectPath is the manifest of a project the update was not asked
	// for, whose declaration moves because it takes its version from Path.
	ProjectPath string `json:"projectPath,omitempty"`
	// TargetFramework names the target frameworks the row's version is for,
	// comma-separated, when the package has a version for each.
	TargetFramework string `json:"targetFramework,omitempty"`
	// FileOf is the project's folder for a row of a file the package puts in
	// it (edit.Change.Of), which a table folds.
	FileOf string `json:"-"`
}

// PinnedSkipOperation marks a plan row for an exact pin that a bulk update left
// unchanged. Such rows have no file operation.
const PinnedSkipOperation = "skip (pinned)"

// UnchangedOperation marks a plan row for a reference that a latest-version
// update leaves alone because nothing newer qualifies. It has no file
// operation.
const UnchangedOperation = "unchanged"

// BuildMutationPlan plans verb for packageID in every project with default
// options.
func BuildMutationPlan(verb, packageID, version string, projects []*msbuild.ParsedProject) (editplan.Plan, []PlanRow, error) {
	return buildMutationPlanContext(context.Background(), verb, packageID, version, projects)
}

func buildMutationPlanContext(ctx context.Context, verb, packageID, version string, projects []*msbuild.ParsedProject) (editplan.Plan, []PlanRow, error) {
	targets := make([]MutationTarget, 0, len(projects))
	for _, project := range projects {
		targets = append(targets, MutationTarget{Project: project})
	}
	plan, rows, err := PlanPackageMutation(verb, packageID, version, targets, MutationOptions{Context: ctx})
	return plan, rows, err
}

// PlanPackageMutation is the shared scope and ownership policy for both front
// ends. Every file edit is prepared before the resulting transaction can apply.
func PlanPackageMutation(verb, packageID, version string, targets []MutationTarget, options MutationOptions) (editplan.Plan, []PlanRow, error) {
	if verb != "remove" && !(verb == "update" && options.SelectVersion != nil) {
		if err := projectedit.ValidateVersion(version); err != nil {
			return editplan.Plan{}, nil, err
		}
	}
	var operations []projectedit.Operation
	values := make(map[string][]projectedit.ValueEdit) // by file
	var valueFiles []string
	var rows []PlanRow
	var unchanged []PlanRow
	packageSeen := false
	appendOperation := func(kind projectedit.Kind, path, operation, targetVersion string) {
		operations = append(operations, projectedit.Operation{Kind: kind, Path: path, Package: packageID, Version: targetVersion})
		rows = append(rows, PlanRow{Operation: operation, Package: packageID, Version: targetVersion, Path: path})
	}
	for _, target := range targets {
		project := target.Project
		if verb == "update" || verb == "remove" {
			if err := sdkProblem(project, packageID); err != nil {
				return editplan.Plan{}, nil, err
			}
		}
		if verb == "update" {
			if err := declarationProblem(project, packageID); err != nil {
				return editplan.Plan{}, nil, err
			}
		}
		var installed *msbuild.PackageReference
		for ref := range project.Packages {
			if strings.EqualFold(ref.Name, packageID) {
				copy := ref
				installed = &copy
				packageSeen = true
				if ref.Global {
					break // a file can have a PackageVersion of it too
				}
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
				return editplan.Plan{}, nil, fmt.Errorf("%s uses central package management; choose %s as the add location", project.FileName, central)
			}
			if !supportedMutationOwner(location.FilePath) {
				return editplan.Plan{}, nil, fmt.Errorf("unsupported add target %s; choose a project or .props file", location.FilePath)
			}
			if location.Kind == msbuild.AddTargetCPM {
				addCentral, err := planCentralAdd(options.Pending, project, location.FilePath, packageID, version)
				if err != nil {
					return editplan.Plan{}, nil, err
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
			edits, siteRows, err := planVersionSites(project, target.Frameworks, packageID, version, *installed, options)
			if err != nil {
				return editplan.Plan{}, nil, err
			}
			for _, row := range siteRows {
				if row.Operation == UnchangedOperation {
					unchanged = append(unchanged, row)
				} else {
					rows = append(rows, row)
				}
			}
			for _, e := range edits {
				if _, seen := values[e.file]; !seen {
					valueFiles = append(valueFiles, e.file)
				}
				values[e.file] = append(values[e.file], e.ValueEdit)
			}
		case "remove":
			if installed == nil {
				continue
			}
			declaration, declared := project.Declarations[strings.ToLower(packageID)]
			if !declared && installed.Global {
				// A file read on its own (msbuild.ParsePropsAsProject).
				declaration = msbuild.PackageDeclaration{Global: true, ReferenceOwner: project.FilePath}
			}
			if declaration.Global {
				// A GlobalPackageReference applies to every project importing its
				// file; removing it is always a shared-file edit.
				if !options.RemoveInherited {
					return editplan.Plan{}, nil, fmt.Errorf("package %q is a GlobalPackageReference in %s and applies to every project that imports that file; remove it from that file for all of them", packageID, declaration.ReferenceOwner)
				}
				if !supportedMutationOwner(declaration.ReferenceOwner) {
					return editplan.Plan{}, nil, fmt.Errorf("unsupported package owner %s; inherited removal is read-only", declaration.ReferenceOwner)
				}
				appendOperation(projectedit.RemoveGlobalReference, declaration.ReferenceOwner, "remove global reference", "")
				continue
			}
			local, err := projectedit.IncludesReferenceOn(options.Pending, project.FilePath, packageID)
			if err != nil {
				return editplan.Plan{}, nil, err
			}
			referenceOwner := project.ReferenceFileForPackage(packageID)
			inherited := !sameMutationFile(referenceOwner, project.FilePath)
			if inherited && !options.RemoveInherited {
				return editplan.Plan{}, nil, fmt.Errorf("package %q is inherited by %s from %s; no project-owned reference can be removed safely", packageID, project.FileName, referenceOwner)
			}
			if local {
				appendOperation(projectedit.RemoveReference, project.FilePath, "remove reference", "")
			}
			if inherited {
				if !supportedMutationOwner(referenceOwner) || !strings.HasSuffix(strings.ToLower(referenceOwner), ".props") {
					return editplan.Plan{}, nil, fmt.Errorf("unsupported package owner %s; inherited removal is read-only", referenceOwner)
				}
				appendOperation(projectedit.RemoveReference, referenceOwner, "remove reference", "")
			}
		default:
			return editplan.Plan{}, nil, fmt.Errorf("unknown mutation %q", verb)
		}
	}
	if verb != "add" && !packageSeen {
		return editplan.Plan{}, nil, fmt.Errorf("package %q is not installed in the selected scope", packageID)
	}
	plan, err := projectedit.BuildPlanOn(options.Pending, operations...)
	if err != nil {
		return editplan.Plan{}, nil, err
	}
	if len(valueFiles) > 0 {
		changes := plan.Changes()
		for _, file := range valueFiles {
			change, err := projectedit.PlanSetValues(file, values[file], options.checked)
			if err != nil {
				return editplan.Plan{}, nil, err
			}
			if !bytes.Equal(change.Before, change.After) {
				changes = append(changes, change)
			}
		}
		if plan, err = editplan.NewPlan(changes...); err != nil {
			return editplan.Plan{}, nil, err
		}
	}
	// The plan reports paths as given; rows name each owner by its
	// resolved identity.
	changed := make(map[string]bool)
	for _, path := range plan.Paths() {
		changed[projectedit.InputKey(path)] = true
	}
	actualRows := make([]PlanRow, 0, plan.Len())
	seenRows := make(map[string]bool)
	for _, row := range rows {
		path, err := projectedit.CanonicalPath(row.Path)
		if err != nil {
			return editplan.Plan{}, nil, err
		}
		key := path + "\x00" + row.Operation + "\x00" + row.Version + "\x00" + row.Property
		if changed[path] && !seenRows[key] {
			row.Path = path
			actualRows = append(actualRows, row)
			seenRows[key] = true
		}
	}
	seenUnchanged := make(map[string]bool)
	for _, row := range unchanged {
		path, err := projectedit.CanonicalPath(row.Path)
		if err != nil {
			return editplan.Plan{}, nil, err
		}
		if !seenUnchanged[path] {
			row.Path = path
			actualRows = append(actualRows, row)
			seenUnchanged[path] = true
		}
	}
	return plan, actualRows, nil
}

func ProjectCPMTarget(project *msbuild.ParsedProject) string {
	for _, target := range project.AddTargets {
		if target.Kind == msbuild.AddTargetCPM {
			return target.FilePath
		}
	}
	return ""
}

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
func planCentralAdd(pending []editplan.Change, project *msbuild.ParsedProject, central, packageID, version string) (bool, error) {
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
	defined, err := projectedit.DefinesPackageOn(pending, central, packageID)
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
	return fmt.Sprintf("central version for %q is %s in %s, which every project using it shares; to change it for all of them, first run: guget update %s --version %s --all --project %s",
		packageID, have, owner, packageID, want, QuoteShellArg(filepath.Dir(owner)))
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

// SDKPackageError refuses to change a package an SDK declares, or whose
// version an SDK's own file sets: those files are the SDK package's, in
// the NuGet global packages folder, not the project's.
type SDKPackageError struct {
	Package string
	SDK     msbuild.SDK
	// Version is set when only the version comes from the SDK.
	Version bool
}

func (e SDKPackageError) Error() string {
	if e.Version {
		return fmt.Sprintf("the version of %s is set by the %s %s SDK; change it with the property the SDK reads, or with the SDK's version in global.json", e.Package, e.SDK.Name, e.SDK.Version)
	}
	return fmt.Sprintf("%s is added by the %s %s SDK; the SDK's version in global.json, or a property it reads, decides it", e.Package, e.SDK.Name, e.SDK.Version)
}

// declarationSDK is the SDK whose files declare packageID's reference.
func declarationSDK(project *msbuild.ParsedProject, packageID string) (msbuild.SDK, bool) {
	declaration := project.Declarations[strings.ToLower(packageID)]
	if declaration.SDK == "" {
		return msbuild.SDK{}, false
	}
	for _, sdk := range project.SDKs {
		if strings.EqualFold(sdk.Name, declaration.SDK) {
			return sdk, true
		}
	}
	return msbuild.SDK{Name: declaration.SDK}, true
}

// sdkProblem refuses a change to a package an SDK declares or versions.
func sdkProblem(project *msbuild.ParsedProject, packageID string) error {
	if sdk, ok := declarationSDK(project, packageID); ok {
		return SDKPackageError{Package: packageID, SDK: sdk}
	}
	for _, site := range project.Versions[strings.ToLower(packageID)].Sites {
		if sdk, ok := project.SDKOf(site.File); ok {
			return SDKPackageError{Package: packageID, SDK: sdk, Version: true}
		}
	}
	return nil
}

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
