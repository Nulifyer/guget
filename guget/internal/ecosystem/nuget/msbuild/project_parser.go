package msbuild

import (
	"crypto/sha256"
	"encoding/xml"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	nugetframework "github.com/nulifyer/guget/internal/ecosystem/nuget/framework"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/projectedit"
	nugetversion "github.com/nulifyer/guget/internal/ecosystem/nuget/version"
	"github.com/nulifyer/guget/internal/logging"
	"github.com/nulifyer/guget/internal/set"
)

// ErrInputsChanged reports that a file changed while a project was read.
var ErrInputsChanged = errors.New("workspace inputs changed while scanning")

type ImportElement struct {
	Project   string `xml:"Project,attr"`
	Condition string `xml:"Condition,attr"`
}

// Project is the literal XML shape of one project or props file. Discovery
// uses Evaluate; this shape serves single-file views and the
// TUI's literal-edit checks.
type Project struct {
	SDK         string `xml:"Sdk,attr"`
	SDKElements []struct {
		Name string `xml:"Name,attr"`
	} `xml:"Sdk"`
	XMLName        xml.Name        `xml:"Project"`
	PropertyGroups []PropertyGroup `xml:"PropertyGroup"`
	ItemGroups     []ItemGroup     `xml:"ItemGroup"`
	Imports        []ImportElement `xml:"Import"`
}

// PropertyGroup captures both the well-known TargetFramework fields and any
// arbitrary MSBuild properties defined inline (e.g. OTelLatestStableVer).
// The custom unmarshaller is needed because encoding/xml cannot map arbitrary
// element names to a map with a struct tag alone.
type PropertyGroup struct {
	TargetFramework          string
	TargetFrameworks         string
	Properties               map[string]string // all other child elements
	Condition                string
	HasConditionalProperties bool
}

func (pg *PropertyGroup) UnmarshalXML(d *xml.Decoder, start xml.StartElement) error {
	for _, attr := range start.Attr {
		if attr.Name.Local == "Condition" {
			pg.Condition = attr.Value
			break
		}
	}
	for {
		tok, err := d.Token()
		if err != nil {
			return err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			for _, attr := range t.Attr {
				if attr.Name.Local == "Condition" && strings.TrimSpace(attr.Value) != "" {
					pg.HasConditionalProperties = true
				}
			}
			var value string
			if err := d.DecodeElement(&value, &t); err != nil {
				return err
			}
			switch t.Name.Local {
			case "TargetFramework":
				pg.TargetFramework = value
			case "TargetFrameworks":
				pg.TargetFrameworks = value
			default:
				if pg.Properties == nil {
					pg.Properties = make(map[string]string)
				}
				pg.Properties[t.Name.Local] = value
			}
		case xml.EndElement:
			return nil
		}
	}
}

type ItemGroup struct {
	Condition               string                `xml:"Condition,attr"`
	PackageReferences       []rawPackageReference `xml:"PackageReference"`
	PackageVersions         []rawPackageReference `xml:"PackageVersion"`
	GlobalPackageReferences []rawPackageReference `xml:"GlobalPackageReference"`
}

// rawPackageReference is used only for XML unmarshalling.
// Both Include (new entry) and Update (modify existing) are captured so that
// unconditional Update elements are not silently dropped.
type rawPackageReference struct {
	Condition       string `xml:"Condition,attr"`
	Include         string `xml:"Include,attr"`
	Update          string `xml:"Update,attr"`
	Version         string `xml:"Version,attr"`
	VersionOverride string `xml:"VersionOverride,attr"`
	VersionChild    string `xml:"Version"`
	OverrideChild   string `xml:"VersionOverride"`
	global          bool
}

// VersionExpression returns the reference's version expression: a
// VersionOverride before a Version, and an attribute before a child element.
func (r rawPackageReference) VersionExpression() string {
	for _, value := range []string{r.VersionOverride, r.OverrideChild, r.Version, r.VersionChild} {
		if value != "" {
			return value
		}
	}
	return ""
}

// EffectiveName returns the package name from Include, falling back to Update.
func (r rawPackageReference) EffectiveName() string {
	if r.Include != "" {
		return r.Include
	}
	return r.Update
}

// buildPropsMap merges all user-defined properties from a slice of PropertyGroups
// into a single flat map for $(PropName) resolution.
func buildPropsMap(groups []PropertyGroup) map[string]string {
	props := make(map[string]string)
	for _, pg := range groups {
		for k, v := range pg.Properties {
			props[k] = v
		}
	}
	return props
}

// resolveProps replaces $(Name) references in s using props.
func resolveProps(s string, props map[string]string) string {
	if !strings.Contains(s, "$(") {
		return s
	}
	for k, v := range props {
		s = strings.ReplaceAll(s, "$("+k+")", v)
	}
	return s
}

// PackageReference is the parsed, usable form with a real SemVer.
type PackageReference struct {
	Name      string
	Version   nugetversion.SemVer
	Requested string // original requested expression before SemVer range normalization
	Locked    bool   // true when the version was specified as [x.y.z] exact pin in the project file
	// PrivateAssets is the reference's PrivateAssets metadata; NuGet sets
	// "All" for a GlobalPackageReference (NuGet.targets:138-162).
	PrivateAssets string
	Global        bool // declared by a GlobalPackageReference
}

// RequestedRange parses the reference's version expression with NuGet's
// VersionRange rules, so callers can ask for its lower bound, whether that
// bound is a prerelease, or whether it floats.
func (r PackageReference) RequestedRange() (nugetversion.VersionRange, bool) {
	expression := r.Requested
	if expression == "" {
		expression = r.Version.Raw
	}
	return nugetversion.ParseVersionRange(expression)
}

// PackageDeclaration records where a package's reference and version are
// declared, as static evaluation determined them.
type PackageDeclaration struct {
	ReferenceOwner string // file with the PackageReference or GlobalPackageReference
	VersionOwner   string // file that sets the effective version
	VersionSource  VersionSource
	Global         bool
	Conditional    bool
	Duplicate      bool
	// Property names the property whose definition holds the version, when
	// the version is written in one place and that place is a property.
	Property string
	// Problem is a restore error for this reference, such as NU1008 for a
	// Version on a centrally managed reference. Version edits are refused.
	Problem string
	// SDK names the SDK whose own files declare the reference (Package.SDK).
	SDK string
}

// PackageDownload is a restore-only PackageDownload item. It is shown but
// never edited: it is not a dependency and is not centrally managed.
type PackageDownload struct {
	Name      string
	Requested string
	Owner     string
}

// LockSetting is a statically evaluated boolean restore property.
type LockSetting int

const (
	LockSettingFalse LockSetting = iota
	LockSettingTrue
	LockSettingUnknown // set conditionally or from SDK-defined properties
)

// LockFileSettings describe a project's packages.lock.json use
// (NuGet PackagesLockFileUtilities.cs:21-62).
type LockFileSettings struct {
	Path         string // the lock file NuGet would use
	WithLockFile LockSetting
	LockedMode   LockSetting
	// Exists records that Path was a regular file when the project was read,
	// so planning a restore needs no file system access. An edit to the
	// project's packages rereads it.
	Exists bool
}

// IsExactLock reports whether a raw version string is a NuGet exact-version pin ([x.y.z]).
func IsExactLock(s string) bool {
	return len(s) > 2 && s[0] == '[' && s[len(s)-1] == ']' && !strings.ContainsRune(s, ',')
}

type AddTargetKind int

const (
	AddTargetProject       AddTargetKind = iota // .csproj/.fsproj
	AddTargetBuildProps                         // Directory.Build.props
	AddTargetCPM                                // Directory.Packages.props (CPM)
	AddTargetImportedProps                      // Explicitly imported .props
)

type AddTarget struct {
	FilePath    string
	Kind        AddTargetKind
	Description string // e.g., "this project only", "all projects under /path"
}

type ParsedProject struct {
	FileName string
	// FrameworksUnknown says why static evaluation found no target
	// framework Guget can use, such as "$(MyFrameworks) is not set"; it is
	// "" when TargetFrameworks has one. See Evaluation.FrameworksUnknown.
	FrameworksUnknown string
	// StaticGaps lists what static evaluation could not decide, such as an
	// unresolved import or an undecidable condition. See Evaluation.Gaps.
	StaticGaps []string
	// SDKGaps are the static gaps that leave out the packages an SDK adds.
	// See Evaluation.SDKGaps.
	SDKGaps                []string
	DiscoveryErrors        []error
	FilePath               string // full path to the .csproj/.fsproj file
	TargetFrameworks       set.Set[nugetframework.TargetFramework]
	Packages               set.Set[PackageReference]
	PackageSources         map[string]string            // lowercase pkg name → absolute path of the file declaring its version
	InputRevisions         map[string][sha256.Size]byte // exact bytes consumed by project/import parsing
	PackageOwnerIdentities map[string]string            // recorded owner path → canonical file identity, resolved during discovery
	AddTargets             []AddTarget                  // possible locations for adding new packages

	// AbsentInputs are the paths static evaluation checked and found missing,
	// such as Directory.Build.props candidates. A scan validates that they
	// stayed missing; they are not files, so they are never watched or
	// compared as revisions.
	AbsentInputs []string

	// Declarations holds reference and version owners by lowercase package ID.
	Declarations map[string]PackageDeclaration
	// Uses are the package references of each evaluation restore makes: one
	// per target framework of a multi-targeted project, else one for all.
	Uses []FrameworkUse
	// Versions holds, by lowercase package ID, every place the package's
	// version is written, which an update edits.
	Versions map[string]PackageVersions
	// CentralVersions holds the effective PackageVersion entries (first
	// wins) by lowercase package ID when central package management is on.
	CentralVersions map[string]CentralVersion
	// CentralFloatingVersions is CentralPackageFloatingVersionsEnabled; without
	// it NuGet rejects floating central versions (NU1011).
	CentralFloatingVersions bool
	// CentralTransitivePinning is CentralPackageTransitivePinningEnabled: a
	// central PackageVersion also pins the version of a package the project
	// only gets transitively.
	CentralTransitivePinning bool
	Downloads                []PackageDownload
	// PackagesConfig is the packages.config NuGet restores the project from,
	// or nil.
	PackagesConfig *PackagesConfig
	// UsesPackageReference is set when NuGet ignores a packages.config beside
	// the project, which guget then does not read.
	UsesPackageReference bool
	ProjectReferences    []string // absolute paths of ProjectReference items
	LockFile             LockFileSettings
	// AssetsFile is where restore writes the project's project.assets.json
	// (AssetsFilePath).
	AssetsFile string

	// MSBuild source overrides, statically evaluated from Directory.Build.props,
	// imports, and the project file. RestoreSources is nil when unset.
	RestoreSources                  *string
	RestoreAdditionalProjectSources string

	// Audit is the project's NuGetAudit, NuGetAuditLevel, and
	// NuGetAuditSuppress configuration.
	Audit ProjectAudit

	// RangeErrors is set when restore refuses a version outside what another
	// package allows (NU1608), which it otherwise only warns of.
	RangeErrors bool

	// downgrades has the lower-cased packages, "" for all, of which restore
	// accepts a reference below what another package needs (AllowsDowngrade).
	downgrades map[string]bool

	// SDKs are the SDKs from NuGet packages static evaluation read, whose
	// files declare packages the project does not own (Evaluation.SDKs).
	SDKs []SDK
}

// SDKOf returns the SDK whose package holds path, if any.
func (pp *ParsedProject) SDKOf(path string) (SDK, bool) {
	for _, sdk := range pp.SDKs {
		if sdk.Owns(path) {
			return sdk, true
		}
	}
	return SDK{}, false
}

// SourceFileForPackage returns the file path where pkgName is defined.
// Falls back to the project's own FilePath if no source is recorded.
func (pp *ParsedProject) SourceFileForPackage(pkgName string) string {
	if source, ok := pp.PackageSources[strings.ToLower(pkgName)]; ok {
		return source
	}
	return pp.FilePath
}

// ReferenceFileForPackage returns the file declaring pkgName's reference,
// which can differ from its version owner under central package management.
func (pp *ParsedProject) ReferenceFileForPackage(pkgName string) string {
	if declaration, ok := pp.Declarations[strings.ToLower(pkgName)]; ok && declaration.ReferenceOwner != "" {
		return declaration.ReferenceOwner
	}
	return pp.SourceFileForPackage(pkgName)
}

// ProjectInputPaths returns the files the project was read from or names:
// the project, every consumed input, each package's version owner and each
// add target.
func ProjectInputPaths(project *ParsedProject) []string {
	paths := []string{project.FilePath}
	for path := range project.InputRevisions {
		paths = append(paths, path)
	}
	for _, path := range project.PackageSources {
		paths = append(paths, path)
	}
	for _, target := range project.AddTargets {
		paths = append(paths, target.FilePath)
	}
	return paths
}

// ParseCsproj statically evaluates a project's package declarations. See
// Evaluate for the MSBuild and NuGet rules it applies.
func ParseCsproj(filePath string) (*ParsedProject, error) {
	return parseCsprojWith(filePath, Options{})
}

// NewProjectParser returns a ParseCsproj for one scan or reconciliation. Its
// projects share parsed imports whose bytes are identical; each parse still
// reads and records every file it consumes.
func NewProjectParser() func(string) (*ParsedProject, error) {
	return NewProjectParserReading(nil, nil)
}

// NewProjectParserReading is NewProjectParser sharing cache, which may
// outlive it, with every file a parse consumes read through read (see
// Options.ReadFile). A nil cache is a new one; a nil read reads the file
// system.
func NewProjectParserReading(cache *ParseCache, read func(string) ([]byte, error)) func(string) (*ParsedProject, error) {
	if cache == nil {
		cache = NewParseCache()
	}
	options := Options{Cache: cache, ReadFile: read}
	return func(filePath string) (*ParsedProject, error) { return parseCsprojWith(filePath, options) }
}

func parseCsprojWith(filePath string, options Options) (*ParsedProject, error) {
	evaluation, err := Evaluate(filePath, options)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", filePath, err)
	}
	outer := evaluation
	if evaluation, err = onlyFramework(outer, options); err != nil {
		return nil, fmt.Errorf("%s: %w", filePath, err)
	}
	absFilePath := evaluation.ProjectPath
	// Owners inside the project keep the caller's spelling of its path.
	owner := func(path string) string {
		if path == absFilePath {
			return filePath
		}
		return path
	}

	uses, inner, err := frameworkUses(evaluation, options)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", filePath, err)
	}

	result := &ParsedProject{
		FileName:          filepath.Base(filePath),
		FilePath:          filePath,
		StaticGaps:        evaluation.Gaps,
		SDKGaps:           evaluation.SDKGaps,
		DiscoveryErrors:   evaluation.Errors,
		TargetFrameworks:  set.New[nugetframework.TargetFramework](),
		Packages:          set.New[PackageReference](),
		PackageSources:    make(map[string]string),
		InputRevisions:    make(map[string][sha256.Size]byte, len(evaluation.Inputs)),
		Declarations:      make(map[string]PackageDeclaration),
		CentralVersions:   make(map[string]CentralVersion),
		ProjectReferences: evaluation.ProjectReferences,
	}
	absent := make(map[string]bool)
	for _, e := range append([]*Evaluation{outer, evaluation}, inner...) {
		for path, digest := range e.Inputs {
			if _, read := result.InputRevisions[path]; read || absent[path] {
				continue // the first evaluation's state of each path counts
			}
			if digest == AbsentInput {
				absent[path] = true
				result.AbsentInputs = append(result.AbsentInputs, path)
			} else {
				result.InputRevisions[path] = digest
			}
		}
		if e != evaluation && e != outer {
			result.DiscoveryErrors = append(result.DiscoveryErrors, e.Errors...)
		}
	}
	slices.Sort(result.AbsentInputs)
	result.Uses = uses
	result.Versions = packageVersions(uses, inner != nil)
	for _, reason := range evaluation.Reasons {
		logging.Debug("%s: static evaluation: %s", filePath, reason)
	}
	for _, framework := range evaluation.TargetFrameworks() {
		result.TargetFrameworks.Add(nugetframework.ParseTargetFramework(framework))
	}
	usable := false
	for framework := range result.TargetFrameworks {
		usable = usable || !framework.IsUnsupported()
	}
	if !usable {
		result.FrameworksUnknown = evaluation.FrameworksUnknown()
	}

	for _, pkg := range evaluation.References {
		if pkg.Implicit {
			continue
		}
		if inner != nil {
			pkg = asRestored(pkg, uses)
		}
		result.Packages.Add(PackageReference{
			Name:          pkg.ID,
			Version:       nugetversion.RequestedVersion(pkg.Version),
			Requested:     pkg.Version,
			Locked:        IsExactLock(pkg.Version),
			PrivateAssets: pkg.PrivateAssets,
			Global:        pkg.Global,
		})
		key := strings.ToLower(pkg.ID)
		versionOwner := pkg.VersionOwner
		if versionOwner == "" {
			versionOwner = pkg.ReferenceOwner
		}
		result.PackageSources[key] = owner(versionOwner)
		result.Declarations[key] = PackageDeclaration{
			ReferenceOwner: owner(pkg.ReferenceOwner), VersionOwner: owner(pkg.VersionOwner), VersionSource: pkg.VersionSource,
			Global: pkg.Global, Conditional: pkg.Conditional, Duplicate: pkg.Duplicate, Problem: pkg.Problem, SDK: pkg.SDK,
		}
	}
	for _, use := range uses {
		// A framework's own evaluation can declare a package the base
		// evaluation, which has no TargetFramework of its own, did not.
		key := strings.ToLower(use.ID)
		if _, declared := result.Declarations[key]; declared || use.Implicit {
			continue
		}
		use.Package = asRestored(use.Package, uses)
		result.Packages.Add(PackageReference{
			Name: use.ID, Version: nugetversion.RequestedVersion(use.Version), Requested: use.Version,
			Locked: IsExactLock(use.Version), PrivateAssets: use.PrivateAssets, Global: use.Global,
		})
		versionOwner := use.VersionOwner
		if versionOwner == "" {
			versionOwner = use.ReferenceOwner
		}
		result.PackageSources[key] = owner(versionOwner)
		result.Declarations[key] = PackageDeclaration{
			ReferenceOwner: owner(use.ReferenceOwner), VersionOwner: owner(use.VersionOwner), VersionSource: use.VersionSource,
			Global: use.Global, Conditional: true, Problem: use.Problem, SDK: use.SDK,
		}
	}
	for key, versions := range result.Versions {
		// A version written in one place is owned by that place, which is a
		// property's file when the version comes from a property.
		if len(versions.Sites) != 1 || versions.Unwritten != "" {
			continue
		}
		site := versions.Sites[0]
		result.PackageSources[key] = owner(site.File)
		declaration := result.Declarations[key]
		declaration.Property = site.Property
		result.Declarations[key] = declaration
	}
	if evaluation.CentralPackageManagement {
		for _, entry := range evaluation.CentralVersions {
			result.CentralVersions[strings.ToLower(entry.ID)] = entry
		}
	}
	for _, download := range evaluation.Downloads {
		result.Downloads = append(result.Downloads, PackageDownload{Name: download.ID, Requested: download.Version, Owner: owner(download.Owner)})
	}
	read := options.ReadFile
	if read == nil {
		read = os.ReadFile
	}
	if err := readPackagesConfig(result, evaluation, read); err != nil {
		return nil, fmt.Errorf("%s: %w", filePath, err)
	}
	if text, known, _ := evaluation.Property("CentralPackageFloatingVersionsEnabled"); known && strings.EqualFold(text, "true") {
		result.CentralFloatingVersions = true
	}
	if text, known, _ := evaluation.Property("CentralPackageTransitivePinningEnabled"); known && strings.EqualFold(strings.TrimSpace(text), "true") {
		result.CentralTransitivePinning = true
	}
	result.LockFile = lockFileSettings(evaluation)
	result.AssetsFile = AssetsFilePath(evaluation)
	result.RestoreSources, result.RestoreAdditionalProjectSources = restoreSourceProperties(filePath, evaluation)
	result.Audit = AuditSettings(filePath, evaluation)
	result.RangeErrors = warningIsError(evaluation, "NU1608")
	property, _, _ := evaluation.Property("NoWarn") // "$(NoWarn);NU1605" is not known whole
	result.downgrades = map[string]bool{"": listsWarning(property, downgradeWarning)}
	for _, pkg := range evaluation.References {
		result.downgrades[strings.ToLower(pkg.ID)] = listsWarning(pkg.NoWarn, downgradeWarning)
	}
	result.AddTargets = addTargets(evaluation, result.FileName)
	result.SDKs = evaluation.SDKs
	for _, e := range inner {
		for _, sdk := range e.SDKs {
			if !slices.ContainsFunc(result.SDKs, func(known SDK) bool { return strings.EqualFold(known.Name, sdk.Name) }) {
				result.SDKs = append(result.SDKs, sdk)
			}
		}
	}

	if len(result.DiscoveryErrors) > 0 {
		// The cause comes first, so it survives a short status row.
		return nil, fmt.Errorf("%s: %w", filePath, errors.Join(result.DiscoveryErrors...))
	}
	cachePackageOwnerIdentities(result)
	return result, nil
}

// warningIsError reports whether the project makes the restore warning code an
// error: by name, or with all of them and no exception for it.
func warningIsError(evaluation *Evaluation, code string) bool {
	lists := func(property string) bool {
		text, _, _ := evaluation.Property(property) // "$(NoWarn);NU1608" is not known whole
		return listsWarning(text, code)
	}
	all, known, _ := evaluation.Property("TreatWarningsAsErrors")
	return !lists("NoWarn") && !lists("WarningsNotAsErrors") && (lists("WarningsAsErrors") || known && strings.EqualFold(strings.TrimSpace(all), "true"))
}

// downgradeWarning is restore's code for a reference below what another package
// needs, an error unless NoWarn lists it.
const downgradeWarning = "NU1605"

// AllowsDowngrade reports whether restore of the project accepts a reference of
// its own to packageID below what another package needs: NoWarn lists NU1605, in
// the project or on the reference. A referenced project's NoWarn does not count.
func (pp *ParsedProject) AllowsDowngrade(packageID string) bool {
	return pp.downgrades[""] || pp.downgrades[strings.ToLower(packageID)]
}

// listsWarning reports whether text, a list such as NoWarn's, has the warning
// code.
func listsWarning(text, code string) bool {
	return slices.ContainsFunc(strings.FieldsFunc(text, func(r rune) bool { return strings.ContainsRune(";, \t\r\n", r) }), func(item string) bool { return strings.EqualFold(item, code) })
}

// addTargets lists where a new reference can go: the project, the
// Directory.Build.props it imports, its central file under CPM, and .props
// files the project or Directory.Build.props import. Files reached through
// the central file or Directory.Build.targets are not add locations.
func addTargets(evaluation *Evaluation, projectName string) []AddTarget {
	targets := []AddTarget{{FilePath: evaluation.ProjectPath, Kind: AddTargetProject, Description: "this project only"}}
	if evaluation.DirectoryBuildProps != "" {
		targets = append(targets, AddTarget{
			FilePath:    evaluation.DirectoryBuildProps,
			Kind:        AddTargetBuildProps,
			Description: "all projects under " + filepath.Base(filepath.Dir(evaluation.DirectoryBuildProps)),
		})
	}
	if evaluation.CentralPackageManagement && evaluation.DirectoryPackagesProps != "" {
		targets = append(targets, AddTarget{FilePath: evaluation.DirectoryPackagesProps, Kind: AddTargetCPM, Description: "central package management"})
	}
	for _, imported := range evaluation.Imports {
		if imported.Kind != ImportExplicit && imported.Kind != ImportCustomBuildProps ||
			imported.Root != ImportExplicit && imported.Root != ImportDirectoryBuildProps && imported.Root != ImportCustomBuildProps ||
			!strings.EqualFold(filepath.Ext(imported.Path), ".props") {
			continue
		}
		description := "imported props"
		if imported.Importer == evaluation.ProjectPath {
			description = "imported by " + projectName
		}
		targets = append(targets, AddTarget{FilePath: imported.Path, Kind: AddTargetImportedProps, Description: description})
	}
	return targets
}

func lockSetting(evaluation *Evaluation, name string) LockSetting {
	text, known, set := evaluation.Property(name)
	switch {
	case !known:
		return LockSettingUnknown
	case set && strings.EqualFold(strings.TrimSpace(text), "true"):
		return LockSettingTrue
	}
	return LockSettingFalse
}

// lockFileSettings follows NuGet PackagesLockFileUtilities.GetNuGetLockFilePath:
// NuGetLockFilePath relative to the project, else packages.<project>.lock.json
// when it exists, else packages.lock.json.
func lockFileSettings(evaluation *Evaluation) LockFileSettings {
	projectDir := filepath.Dir(evaluation.ProjectPath)
	settings := LockFileSettings{
		WithLockFile: lockSetting(evaluation, "RestorePackagesWithLockFile"),
		LockedMode:   lockSetting(evaluation, "RestoreLockedMode"),
	}
	if text, known, _ := evaluation.Property("NuGetLockFilePath"); known && strings.TrimSpace(text) != "" {
		path := filepath.FromSlash(strings.ReplaceAll(strings.TrimSpace(text), `\`, "/"))
		if !filepath.IsAbs(path) {
			path = filepath.Join(projectDir, path)
		}
		settings.Path = filepath.Clean(path)
		settings.Exists = isRegularFile(settings.Path)
		return settings
	}
	name := strings.TrimSuffix(filepath.Base(evaluation.ProjectPath), filepath.Ext(evaluation.ProjectPath))
	named := filepath.Join(projectDir, "packages."+strings.ReplaceAll(name, " ", "_")+".lock.json")
	if _, err := os.Stat(named); err == nil {
		settings.Path = named
	} else {
		settings.Path = filepath.Join(projectDir, "packages.lock.json")
	}
	settings.Exists = isRegularFile(settings.Path)
	return settings
}

// AssetsFilePath is where restore writes project.assets.json, as the SDK
// derives it (Microsoft.Common.props, UseArtifactsOutputPath.props,
// Microsoft.PackageDependencyResolution.targets): ProjectAssetsFile, else
// MSBuildProjectExtensionsPath, else BaseIntermediateOutputPath, else
// obj/ under the artifacts path when UseArtifactsOutput or ArtifactsPath
// is set, else obj/. Each relative path is from the project's directory. A
// property static evaluation cannot decide is passed over, so the result
// is the default rather than a guess.
func AssetsFilePath(evaluation *Evaluation) string {
	projectDir := filepath.Dir(evaluation.ProjectPath)
	property := func(name string) string {
		text, known, set := evaluation.Property(name)
		if !known || !set {
			return ""
		}
		return strings.TrimSpace(text)
	}
	dir := func(path string) string {
		return absoluteFrom(projectDir, path)
	}
	if path := property("ProjectAssetsFile"); path != "" {
		return dir(path)
	}
	for _, name := range []string{"MSBuildProjectExtensionsPath", "BaseIntermediateOutputPath"} {
		if path := property(name); path != "" {
			return filepath.Join(dir(path), "project.assets.json")
		}
	}
	artifacts := property("ArtifactsPath")
	if artifacts != "" || strings.EqualFold(property("UseArtifactsOutput"), "true") {
		if !strings.EqualFold(property("UseArtifactsIntermediateOutput"), "false") {
			include := property("IncludeProjectNameInArtifactsPaths")
			if artifacts == "" && evaluation.DirectoryBuildProps != "" {
				artifacts = filepath.Join(filepath.Dir(evaluation.DirectoryBuildProps), "artifacts")
				if include == "" {
					include = "true"
				}
			} else if artifacts == "" {
				artifacts = filepath.Join(projectDir, "artifacts")
			} else if include == "" {
				include = "true"
			}
			obj := filepath.Join(dir(artifacts), "obj")
			if strings.EqualFold(include, "true") {
				name := property("ArtifactsProjectName")
				if name == "" {
					name = strings.TrimSuffix(filepath.Base(evaluation.ProjectPath), filepath.Ext(evaluation.ProjectPath))
				}
				obj = filepath.Join(obj, name)
			}
			return filepath.Join(obj, "project.assets.json")
		}
	}
	return filepath.Join(projectDir, "obj", "project.assets.json")
}

func isRegularFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

// restoreSourceProperties returns the final RestoreSources and
// RestoreAdditionalProjectSources values. Entries that still reference
// properties the static evaluator cannot resolve are dropped with a warning.
func restoreSourceProperties(projectPath string, evaluation *Evaluation) (*string, string) {
	values := map[string]*string{}
	for _, property := range []string{"RestoreSources", "RestoreAdditionalProjectSources"} {
		text, _, set := evaluation.Property(property)
		if !set {
			continue
		}
		var kept []string
		for _, entry := range strings.Split(text, ";") {
			if strings.Contains(entry, "$(") {
				logging.Warn("%s: ignoring %s entry %q that needs MSBuild evaluation", projectPath, property, strings.TrimSpace(entry))
				continue
			}
			kept = append(kept, entry)
		}
		joined := strings.Join(kept, ";")
		values[property] = &joined
	}
	additional := ""
	if values["RestoreAdditionalProjectSources"] != nil {
		additional = *values["RestoreAdditionalProjectSources"]
	}
	return values["RestoreSources"], additional
}

// ProjectNeedsEvaluation reports whether one file's literal XML uses
// constructs whose effect static reading cannot pin to a single declaration.
func ProjectNeedsEvaluation(project Project) bool {
	if project.SDK != "" || len(project.SDKElements) > 0 || len(project.Imports) > 0 {
		return true
	}
	seen := make(map[string]bool)
	for _, group := range project.PropertyGroups {
		if group.Condition != "" || group.HasConditionalProperties {
			return true
		}
		for name, value := range group.Properties {
			if strings.EqualFold(name, "ManagePackageVersionsCentrally") && !strings.EqualFold(strings.TrimSpace(value), "true") && !strings.EqualFold(strings.TrimSpace(value), "false") {
				return true
			}
		}
	}
	for _, group := range project.ItemGroups {
		if group.Condition != "" {
			return true
		}
		for _, ref := range append(append(group.PackageReferences, group.PackageVersions...), group.GlobalPackageReferences...) {
			key := strings.ToLower(ref.EffectiveName())
			if seen[key] {
				return true
			}
			seen[key] = true
			if ref.Condition != "" || ref.Update != "" || strings.ContainsAny(ref.EffectiveName(), "$*;?") {
				return true
			}
		}
	}
	return false
}

// mergePropertyGroups extracts target frameworks from PropertyGroup elements.
func mergePropertyGroups(result *ParsedProject, groups []PropertyGroup) {
	for _, pg := range groups {
		for _, fw := range strings.Split(pg.TargetFramework+";"+pg.TargetFrameworks, ";") {
			fw = strings.TrimSpace(fw)
			if fw != "" {
				result.TargetFrameworks.Add(nugetframework.ParseTargetFramework(fw))
			}
		}
	}
}

// findDirectoryBuildProps walks up from startDir looking for Directory.Build.props.
// Returns the full path if found, or "" if not found.
func findDirectoryBuildProps(startDir string) string {
	return findFileAbove(startDir, "Directory.Build.props")
}

// FindDirectoryPackagesProps walks up from startDir looking for Directory.Packages.props,
// the central file used by NuGet Central Package Management (CPM).
// Returns the full path if found, or "" if not found.
func FindDirectoryPackagesProps(startDir string) string {
	return findFileAbove(startDir, "Directory.Packages.props")
}

func findFileAbove(startDir, name string) string {
	for dir := startDir; ; dir = filepath.Dir(dir) {
		candidate := filepath.Join(dir, name)
		if _, err := os.Stat(candidate); err == nil {
			return candidate
		}
		if filepath.Dir(dir) == dir {
			return ""
		}
	}
}

// parsePropsFile parses a .props file and returns its PackageReferences, Import
// elements, and PropertyGroups.
func parsePropsFile(filePath string) ([]rawPackageReference, []ImportElement, []PropertyGroup, error) {
	return parsePropsFileRecording(filePath, nil, nil)
}

// parsePropsFileRecording reads the package elements one file declares,
// without following imports. It backs the single-file props views.
func parsePropsFileRecording(filePath string, result *ParsedProject, read func(string) ([]byte, error)) ([]rawPackageReference, []ImportElement, []PropertyGroup, error) {
	if read == nil {
		read = os.ReadFile
	}
	data, err := read(filePath)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("failed to read props file: %w", err)
	}
	if err := recordProjectInput(result, filePath, data); err != nil {
		return nil, nil, nil, err
	}
	var project Project
	if err := xml.Unmarshal(data, &project); err != nil {
		return nil, nil, nil, fmt.Errorf("failed to parse props XML: %w", err)
	}
	// Build a property map so $(PropName) in version strings can be resolved.
	// Properties must be gathered before iterating ItemGroups because they may
	// be declared above or below the PackageVersion elements in the file.
	props := buildPropsMap(project.PropertyGroups)
	elements := func(group ItemGroup) []rawPackageReference {
		var refs []rawPackageReference
		refs = append(refs, group.PackageReferences...)
		refs = append(refs, group.PackageVersions...)
		for _, global := range group.GlobalPackageReferences {
			global.global = true
			refs = append(refs, global)
		}
		return refs
	}

	// First pass: unconditional ItemGroups — these are the canonical versions.
	// Collect conditional groups for a fallback pass below.
	var refs []rawPackageReference
	var conditionalGroups []ItemGroup
	for _, ig := range project.ItemGroups {
		if ig.Condition != "" {
			conditionalGroups = append(conditionalGroups, ig)
			continue
		}
		for _, r := range elements(ig) {
			if r.EffectiveName() == "" {
				continue
			}
			r.Version = resolveProps(r.VersionExpression(), props)
			refs = append(refs, r)
		}
	}

	// Second pass: conditional ItemGroups as a fallback for packages that have
	// no unconditional definition (e.g. target-framework-specific packages like
	// Microsoft.AspNetCore.TestHost). We cannot evaluate MSBuild conditions so
	// we use the first conditional match as a conservative version estimate.
	seen := make(map[string]bool, len(refs))
	for _, r := range refs {
		seen[strings.ToLower(r.EffectiveName())] = true
	}
	for _, ig := range conditionalGroups {
		for _, r := range elements(ig) {
			name := strings.ToLower(r.EffectiveName())
			if name == "" || seen[name] {
				continue
			}
			r.Version = resolveProps(r.VersionExpression(), props)
			refs = append(refs, r)
			seen[name] = true
		}
	}

	return refs, project.Imports, project.PropertyGroups, nil
}

// ParsePropsAsProjectReading parses a .props file and returns a ParsedProject
// containing only the packages directly defined in that file. It reads the
// file through read (see Options.ReadFile); a nil read reads the file system.
//
// frameworks are the target frameworks of the projects importing the file,
// for where the versions it sets under a TargetFramework condition are
// written.
func ParsePropsAsProjectReading(filePath string, read func(string) ([]byte, error), frameworks ...string) (*ParsedProject, error) {
	absPath, err := filepath.Abs(filePath)
	if err != nil {
		return nil, fmt.Errorf("failed to resolve path: %w", err)
	}

	result := &ParsedProject{
		FileName:         filepath.Base(absPath),
		FilePath:         absPath,
		TargetFrameworks: set.New[nugetframework.TargetFramework](),
		Packages:         set.New[PackageReference](),
		PackageSources:   make(map[string]string),
	}

	refs, _, propertyGroups, err := parsePropsFileRecording(absPath, result, read)
	if err != nil {
		return nil, err
	}
	mergePropertyGroups(result, propertyGroups)

	for _, raw := range refs {
		ref := PackageReference{
			Name:      raw.EffectiveName(),
			Version:   nugetversion.RequestedVersion(raw.Version),
			Requested: raw.Version,
			Locked:    IsExactLock(raw.Version),
			Global:    raw.global,
		}
		if raw.global {
			ref.PrivateAssets = "All"
		}
		result.Packages.Add(ref)
		result.PackageSources[strings.ToLower(raw.EffectiveName())] = absPath
	}
	// Where each version is written, for an update of the file's own
	// declarations. A file static evaluation cannot read has none, and
	// its updates are refused.
	result.Versions, _ = fileVersions(absPath, read, frameworks)

	cachePackageOwnerIdentities(result)
	return result, nil
}

// Resolve ownership once during discovery. Render and event handlers can compare
// these identities without probing potentially slow network-mounted filesystems.
func cachePackageOwnerIdentities(project *ParsedProject) {
	project.PackageOwnerIdentities = make(map[string]string)
	for _, source := range project.PackageSources {
		if _, known := project.PackageOwnerIdentities[source]; known {
			continue
		}
		identity, err := projectedit.CanonicalPath(source)
		if err != nil {
			identity = filepath.Clean(source)
		}
		project.PackageOwnerIdentities[source] = identity
	}
}

// Record the bytes actually consumed, not a later reread of the same path. This
// distinguishes a B-then-A editor save from parsing the stable A revision.
func recordProjectInput(project *ParsedProject, path string, data []byte) error {
	if project == nil {
		return nil
	}
	if project.InputRevisions == nil {
		project.InputRevisions = make(map[string][sha256.Size]byte)
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	digest := sha256.Sum256(data)
	if prior, known := project.InputRevisions[absolute]; known && prior != digest {
		return fmt.Errorf("%w: %s was read at multiple revisions", ErrInputsChanged, absolute)
	}
	project.InputRevisions[absolute] = digest
	return nil
}
