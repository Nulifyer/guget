package nuget

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem/nuget/lockgraph"
	nugetversion "github.com/nulifyer/guget/internal/ecosystem/nuget/version"
)

// referenceAssembliesPackage is the package the .NET SDK references for a
// .NET Framework target whose reference assemblies the machine lacks
// (IncludeTargetingPackReference).
const referenceAssembliesPackage = "Microsoft.NETFramework.ReferenceAssemblies"

// referenceAssembliesFound reports whether MSBuild's GetReferenceAssemblyPaths
// finds the reference assemblies of .NET Framework version (v4.7.2) on this
// machine, where the SDK then adds no package. On Windows they are under
// Program Files (x86); the .NET SDK's MSBuild elsewhere has no such folder.
var referenceAssembliesFound = func(version string) (bool, string) {
	if runtime.GOOS != "windows" {
		return false, ""
	}
	root := os.Getenv("ProgramFiles(x86)")
	if root == "" {
		return false, "ProgramFiles(x86) is not set"
	}
	dir := filepath.Join(root, "Reference Assemblies", "Microsoft", "Framework", ".NETFramework", version)
	if _, err := os.Stat(dir); err != nil {
		return false, ""
	}
	if _, err := os.Stat(filepath.Join(dir, "RedistList", "FrameworkList.xml")); err != nil {
		return false, "the reference assemblies in " + dir + " are left to restore"
	}
	return true, ""
}

// referenceAssemblies is the reference the SDK adds to a .NET Framework
// target of p, or nil.
func (ev *lockEvaluator) referenceAssemblies(p *lockProject, at int) (*lockgraph.Dependency, string) {
	inner := p.inner[at]
	if !strings.EqualFold(p.parsed[at].Framework, ".NETFramework") {
		return nil, ""
	}
	for _, pkg := range inner.References {
		if strings.EqualFold(pkg.ID, referenceAssembliesPackage) {
			return nil, ""
		}
	}
	text, known, set := inner.Property("AutomaticallyUseReferenceAssemblyPackages")
	if set && !known {
		return nil, "AutomaticallyUseReferenceAssemblyPackages needs MSBuild evaluation"
	}
	if set && !strings.EqualFold(strings.TrimSpace(text), "true") {
		return nil, ""
	}
	for _, name := range []string{"TargetFrameworkRootPath", "TargetFrameworkFallbackSearchPaths", "TargetFrameworkProfile"} {
		if text, _, set := inner.Property(name); set && strings.TrimSpace(text) != "" || os.Getenv(name) != "" {
			return nil, name + " is left to restore"
		}
	}
	version, known, _ := inner.Property("TargetFrameworkVersion")
	if !known || strings.TrimSpace(version) == "" {
		return nil, "TargetFrameworkVersion needs MSBuild evaluation"
	}
	found, why := referenceAssembliesFound(strings.TrimSpace(version))
	if why != "" || found {
		return nil, why
	}
	name := "MicrosoftNETFrameworkReferenceAssembliesLatestPackageVersion"
	text, known, set = inner.Property(name)
	if set && !known {
		return nil, name + " needs MSBuild evaluation"
	}
	if !set || strings.TrimSpace(text) == "" {
		sdk, why := ev.dotnet()
		if why != "" {
			return nil, "the version of " + referenceAssembliesPackage + ": " + why
		}
		if text, why = sdk.sdkProperty(name); why != "" {
			return nil, "the version of " + referenceAssembliesPackage + ": " + why
		}
	}
	rng, ok := nugetversion.ParseVersionRange(text)
	if !ok || !rng.HasMin || rng.IsFloating() {
		return nil, fmt.Sprintf("the version %q of %s is not covered", text, referenceAssembliesPackage)
	}
	return &lockgraph.Dependency{Name: referenceAssembliesPackage, Range: rng, HasRange: true, Kind: lockgraph.KindPackage, Suppress: true}, ""
}

// dotnet is the .NET SDK restore uses for the project.
func (ev *lockEvaluator) dotnet() (*dotnetSDK, string) {
	if !ev.sdkFound {
		ev.sdk, ev.sdkWhy = pruneSDK(ev.dir)
		ev.sdkFound = true
	}
	return ev.sdk, ev.sdkWhy
}

// sdkProperty is the value Microsoft.NET.Sdk.props gives the property:
// one plain assignment, without a condition.
func (s *dotnetSDK) sdkProperty(name string) (string, string) {
	path := filepath.Join(s.root, "sdk", s.name, "Sdks", "Microsoft.NET.Sdk", "targets", "Microsoft.NET.Sdk.props")
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Sprintf(".NET SDK %s has no Microsoft.NET.Sdk.props", s.name)
	}
	pattern := regexp.MustCompile(`<` + regexp.QuoteMeta(name) + `(\s[^>]*)?>([^<]*)</` + regexp.QuoteMeta(name) + `>`)
	matches := pattern.FindAllSubmatch(data, -1)
	if len(matches) != 1 || len(strings.TrimSpace(string(matches[0][1]))) > 0 {
		return "", fmt.Sprintf(".NET SDK %s sets %s in a way guget does not read", s.name, name)
	}
	return strings.TrimSpace(string(matches[0][2])), ""
}
