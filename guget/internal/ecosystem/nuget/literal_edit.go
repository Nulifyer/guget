package nuget

import (
	"bytes"
	"crypto/sha256"
	"encoding/xml"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/projectedit"
)

// CanEditLiteralDeclaration decides whether a TUI version edit or removal can
// use the owner static evaluation found instead of MSBuild evaluation
// (MutationOptions.StaticOwnership; the CLI always evaluates). Static
// evaluation is the authority when it has no gaps and every consumed file
// holds only literal declarations it models, with no condition that can
// decide this package's declaration (simpleLiteralUpdateInput): one reference
// and one version owner. Without CPM the version is the reference's Version; under
// CPM it is the central PackageVersion, or a VersionOverride in the file that
// declares the reference, which wins over the central version (NU1013 is
// refused before this check). Anything else, such as a condition on the
// package's own items, Choose, Update, Remove, or a property-valued version,
// keeps MSBuild evaluation.
// Generated NuGet build imports can affect evaluation without changing which
// file declares the version, so they do not prevent the edit. Imports outside
// the workspace that static evaluation cannot see are checked separately, once
// per plan (msbuild.UnmodeledMSBuildImports). Callers still check that the consumed
// revisions are current and apply the normal transaction.
func CanEditLiteralDeclaration(project *msbuild.ParsedProject, packageID string) bool {
	return LiteralEditBlocker(project, packageID) == ""
}

// LiteralEditBlocker says why CanEditLiteralDeclaration refuses packageID, or
// returns "" when the literal edit is certain.
func LiteralEditBlocker(project *msbuild.ParsedProject, packageID string) string {
	if len(project.InputRevisions) == 0 || len(project.DiscoveryErrors) != 0 {
		return "the project has no recorded inputs or could not be read"
	}
	declaration, declared := project.Declarations[strings.ToLower(packageID)]
	switch {
	case !declared:
		return "the package is not declared"
	case declaration.Conditional:
		return "the declaration depends on a condition"
	case declaration.Duplicate:
		return "the package is declared more than once"
	}
	override := declaration.VersionSource == msbuild.VersionOverride
	// Static evaluation reads Directory.Build.targets and the other implicit
	// imports. When it could not decide an import, switch, or condition, the
	// recorded inputs may be incomplete, so require MSBuild evaluation.
	if len(project.StaticGaps) != 0 {
		return "static evaluation could not decide: " + strings.Join(project.StaticGaps, "; ")
	}
	projectPath, err := filepath.Abs(project.FilePath)
	if err != nil {
		return "the project path cannot be resolved"
	}
	inputs := make(map[string]bool, len(project.InputRevisions))
	for path := range project.InputRevisions {
		inputs[projectedit.InputKey(path)] = true
	}
	if !inputs[projectedit.InputKey(project.FilePath)] {
		return "the project file is not among the inputs"
	}
	owner := projectedit.InputKey(project.SourceFileForPackage(packageID))
	central := ProjectCPMTarget(project)
	centralOwner := central != "" && owner == projectedit.InputKey(central)
	if !inputs[owner] || !supportedMutationOwner(owner) {
		return "the version owner " + filepath.Base(owner) + " is not an editable input"
	}
	versions, references := 0, 0
	for path, revision := range project.InputRevisions {
		data, err := os.ReadFile(path)
		if err != nil || sha256.Sum256(data) != revision || !simpleLiteralUpdateInput(data, packageID) {
			return "cannot read " + filepath.Base(path) + " or it uses a construct the literal check does not model"
		}
		var source msbuild.Project
		if xml.Unmarshal(data, &source) != nil {
			return "cannot parse " + filepath.Base(path)
		}
		switch source.SDK {
		case "", "Microsoft.NET.Sdk", "Microsoft.NET.Sdk.Web", "Microsoft.NET.Sdk.Worker", "Microsoft.NET.Sdk.Razor", "Microsoft.NET.Sdk.WindowsDesktop":
		default:
			return "SDK " + source.SDK + " in " + filepath.Base(path) + " is not modeled"
		}
		if len(source.SDKElements) != 0 {
			return "an Sdk element in " + filepath.Base(path) + " names an SDK that is not modeled"
		}
		for i, group := range source.PropertyGroups {
			for name := range group.Properties {
				name = strings.TrimLeft(strings.ToLower(name), "_")
				if name == "baseintermediateoutputpath" || strings.HasPrefix(name, "msbuild") ||
					strings.HasPrefix(name, "custom") || strings.HasPrefix(name, "import") ||
					strings.HasPrefix(name, "directorybuild") || strings.HasPrefix(name, "directorypackages") {
					// Custom SDK and import locations are not in the declared graph.
					return "property " + name + " in " + filepath.Base(path) + " moves imports or restore output"
				}
			}
			// simpleLiteralUpdateInput allowed these conditions: they
			// assign no property that decides ownership.
			source.PropertyGroups[i].Condition, source.PropertyGroups[i].HasConditionalProperties = "", false
		}
		// Other packages' items cannot change this package's declaration,
		// whatever their conditions or duplicates, so the per-file check
		// sees only the items that are, or might expand to, this package.
		for i, group := range source.ItemGroups {
			source.ItemGroups[i] = msbuild.ItemGroup{
				PackageReferences:       itemsFor(group.PackageReferences, packageID),
				PackageVersions:         itemsFor(group.PackageVersions, packageID),
				GlobalPackageReferences: itemsFor(group.GlobalPackageReferences, packageID),
			}
		}
		for _, imported := range source.Imports {
			resolved, ok := msbuild.ImportPath(imported.Project, path, projectPath)
			if !ok || !inputs[projectedit.InputKey(resolved)] {
				return "an import in " + filepath.Base(path) + " is not a recorded input"
			}
		}
		source.SDK, source.Imports = "", nil
		if msbuild.ProjectNeedsEvaluation(source) {
			return "an item in " + filepath.Base(path) + " is conditional, updated, duplicated or not literal"
		}
		for _, group := range source.ItemGroups {
			for _, ref := range group.PackageReferences {
				if !strings.EqualFold(ref.EffectiveName(), packageID) {
					continue
				}
				references++
				if ref.VersionOverride != "" || ref.OverrideChild != "" {
					// The override is the effective version in and out of CPM.
					// Require it to be the only version on the reference.
					if !override || (ref.VersionOverride != "") == (ref.OverrideChild != "") || ref.Version != "" || ref.VersionChild != "" {
						return "a VersionOverride is not the only version on the reference"
					}
					versions++
					if projectedit.InputKey(path) != owner || projectedit.ValidateVersion(ref.VersionExpression()) != nil {
						return "the VersionOverride is not a literal version in its owner"
					}
					continue
				}
				if override {
					return "the VersionOverride is on another reference"
				}
				if centralOwner {
					if ref.VersionExpression() != "" {
						return "a centrally managed reference sets a version"
					}
				} else {
					versions++
					if projectedit.InputKey(path) != owner || projectedit.ValidateVersion(ref.VersionExpression()) != nil {
						return "the version is not a literal version in its owner"
					}
				}
			}
			for _, ref := range group.GlobalPackageReferences {
				if !strings.EqualFold(ref.EffectiveName(), packageID) {
					continue
				}
				// A GlobalPackageReference is both the reference and the version.
				references++
				versions++
				if projectedit.InputKey(path) != owner || projectedit.ValidateVersion(ref.VersionExpression()) != nil {
					return "the GlobalPackageReference version is not a literal version in its owner"
				}
			}
			for _, ref := range group.PackageVersions {
				if !strings.EqualFold(ref.EffectiveName(), packageID) {
					continue
				}
				if override {
					continue // shadowed by the VersionOverride; restore ignores it
				}
				versions++
				if !centralOwner || projectedit.InputKey(path) != owner || projectedit.ValidateVersion(ref.VersionExpression()) != nil {
					return "the PackageVersion is not the literal central version owner"
				}
			}
		}
	}
	if versions != 1 || references != 1 {
		return fmt.Sprintf("found %d references and %d versions; a literal edit needs one of each", references, versions)
	}
	return ""
}

// itemsFor returns the items that declare packageID or whose name is not
// literal, so might.
func itemsFor[T interface{ EffectiveName() string }](items []T, packageID string) []T {
	var kept []T
	for _, item := range items {
		if name := item.EffectiveName(); strings.EqualFold(name, packageID) || !literalItemName(name) {
			kept = append(kept, item)
		}
	}
	return kept
}

// literalItemName reports whether an item specification names exactly one
// item, with no property, item or metadata reference, list or wildcard.
func literalItemName(name string) bool {
	return !strings.ContainsAny(name, "$@%;*?")
}

// literalModelNames are the element and attribute names the declared Project
// model and simpleLiteralUpdateInput read, by lowercase name. The model
// matches them exactly, but MSBuild item types and metadata names ignore case,
// so <packageReference Update="..."> is an Update the model would not see.
var literalModelNames = func() map[string]string {
	names := map[string]string{}
	for _, name := range []string{
		"Project", "PropertyGroup", "ItemGroup", "Import", "ImportGroup", "Choose", "Sdk",
		"PackageReference", "PackageVersion", "GlobalPackageReference",
		"Include", "Update", "Remove", "Condition", "Version", "VersionOverride", "IsImplicitlyDefined",
	} {
		names[strings.ToLower(name)] = name
	}
	return names
}()

// literalModelName reports whether name, spelled as written, is how the
// declared model reads it: a model name in its own spelling, or a name the
// model does not read.
func literalModelName(name string) bool {
	canonical, modeled := literalModelNames[strings.ToLower(name)]
	return !modeled || canonical == name
}

// Reject constructs that the declared Project model does not represent, rather
// than interpreting an omitted Choose, ImportGroup, or item removal as harmless.
// A model name spelled in another case, such as <packageReference>, needs
// MSBuild evaluation too.
//
// Conditions are allowed only where they cannot decide packageID's
// declaration:
//   - on property groups and properties that assign no property deciding
//     ownership (msbuild.OwnershipProperty), which must also be literal
//     wherever they are set. Static evaluation makes a property it cannot
//     decide unknown, and a declaration, import or version that uses an
//     unknown value is uncertain, so such a condition cannot change which
//     file the edit writes. A property deciding ownership is read by name
//     instead, so no such use would catch a wrong guess.
//   - on item groups, items and metadata that declare other packages or
//     other item types. Only an item of packageID, or one whose name is not
//     literal, can change its declaration.
//
// Conditions on imports, and on anything else declaring packageID, decide
// its declaration directly.
func simpleLiteralUpdateInput(data []byte, packageID string) bool {
	decoder := xml.NewDecoder(bytes.NewReader(data))
	depth := 0
	var parents [2]string     // the open elements at depths 0 and 1
	conditionalGroup := false // the open PropertyGroup or ItemGroup has a condition
	ownership := false        // the open property decides ownership
	ours := false             // the open item is, or might be, packageID
	for {
		token, err := decoder.Token()
		if err == io.EOF {
			return true
		}
		if err != nil {
			return false
		}
		switch token := token.(type) {
		case xml.StartElement:
			if !literalModelName(token.Name.Local) {
				return false
			}
			if token.Name.Local == "IsImplicitlyDefined" {
				return false
			}
			if depth == 1 {
				switch token.Name.Local {
				case "Target", "UsingTask", "ProjectExtensions":
					// Evaluation never runs targets or reads task
					// registrations, and MSBuild's own answer (-getItem) is
					// an evaluation too, so these change nothing it would.
					if decoder.Skip() != nil {
						return false
					}
					continue
				case "PropertyGroup", "ItemGroup", "Import":
				default:
					return false
				}
			}
			conditional := false
			for _, attr := range token.Attr {
				if attr.Name.Local == "Condition" && strings.TrimSpace(attr.Value) != "" {
					conditional = true
				}
			}
			property := depth == 2 && parents[1] == "PropertyGroup"
			if property {
				ownership = msbuild.OwnershipProperty(token.Name.Local)
				if ownership && (conditional || conditionalGroup) {
					return false
				}
			}
			item := depth == 2 && parents[1] == "ItemGroup"
			if item {
				ours = false
				switch token.Name.Local {
				case "PackageReference", "PackageVersion", "GlobalPackageReference":
					for _, attr := range token.Attr {
						switch attr.Name.Local {
						case "Include", "Update", "Remove":
							if name := strings.TrimSpace(attr.Value); strings.EqualFold(name, packageID) || !literalItemName(name) {
								ours = true
							}
						}
					}
				}
				if ours && (conditional || conditionalGroup) {
					return false
				}
			}
			metadata := depth == 3 && parents[1] == "ItemGroup"
			if depth == 1 {
				conditionalGroup = (token.Name.Local == "PropertyGroup" || token.Name.Local == "ItemGroup") && conditional
			}
			switch {
			case !conditional, property, item, depth == 1 && (token.Name.Local == "PropertyGroup" || token.Name.Local == "ItemGroup"):
			case metadata && !ours:
			default:
				return false
			}
			for _, attr := range token.Attr {
				if !literalModelName(attr.Name.Local) {
					return false
				}
				if attr.Name.Local == "IsImplicitlyDefined" {
					return false
				}
				if token.Name.Local == "Import" && attr.Name.Local == "Sdk" {
					return false
				}
				if (token.Name.Local == "PackageReference" || token.Name.Local == "PackageVersion" || token.Name.Local == "GlobalPackageReference") &&
					(attr.Name.Local == "Remove" || attr.Name.Local == "Update") {
					return false
				}
			}
			if depth < len(parents) {
				parents[depth] = token.Name.Local
			}
			depth++
		case xml.CharData:
			// A property deciding ownership must not take its value from
			// other properties, which may be conditional.
			if ownership && depth >= 3 && bytes.ContainsAny(token, "$@%") {
				return false
			}
		case xml.EndElement:
			depth--
			if depth == 2 {
				ownership = false
			}
		}
	}
}
