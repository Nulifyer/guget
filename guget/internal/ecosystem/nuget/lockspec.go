package nuget

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem/nuget/framework"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/lockgraph"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
	nugetversion "github.com/nulifyer/guget/internal/ecosystem/nuget/version"
)

// lockPlan is a project's restore for its lock file.
type lockPlan struct {
	lockgraph.Spec
	// warningsFail is set when the project turns restore warnings into
	// errors, or may.
	warningsFail bool
	// targets are the frameworks of Frameworks, in order.
	targets []framework.TargetFramework
	// pruneWhy, by framework of Frameworks, says why guget does not know
	// what restore prunes where it may prune (FrameworkSpec.Pruning).
	pruneWhy []string
	// pruneWarnings are the warnings restore raises for references it
	// would prune (NU1510, NU1511).
	pruneWarnings []string
	// assumed are the properties conditions read as empty because no file
	// sets them (msbuild.Evaluation.Assumed).
	assumed []string
	// lockedMode is set where RestoreLockedMode is true, or unknown: guget
	// restores with --force-evaluate there (PlanRestore), which writes the
	// lock file whether it is still valid or not.
	lockedMode bool
}

// lockProject is one project of the graph as restore evaluates it: once,
// or once per framework of TargetFrameworks.
type lockProject struct {
	path       string
	name       string
	version    nugetversion.SemVer
	frameworks []string
	parsed     []framework.TargetFramework
	inner      []*msbuild.Evaluation
	base       *msbuild.Evaluation
}

type lockEvaluator struct {
	read     func(string) ([]byte, error)
	cache    *msbuild.ParseCache
	projects map[string]*lockProject
	// dir is where dotnet looks for global.json: the restored project's
	// folder.
	dir      string
	sdk      *dotnetSDK
	sdkWhy   string
	sdkFound bool
	assumed  []string
	// estimate evaluates for a graph to look at (estimateGraph), not for a
	// lock file: what restore may do differently is let through.
	estimate bool
}

// assume records the properties e read as empty.
func (ev *lockEvaluator) assume(e *msbuild.Evaluation) {
	for _, name := range e.Assumed {
		if !slices.ContainsFunc(ev.assumed, func(n string) bool { return strings.EqualFold(n, name) }) {
			ev.assumed = append(ev.assumed, name)
		}
	}
}

// lockSpec evaluates the project at path, and the projects it references,
// reading files through read, into the restore its lock file comes from.
// why says what guget does not evaluate as restore does.
func (a *Adapter) lockSpec(ctx context.Context, path string, read func(string) ([]byte, error), src *lockSource, old *lockgraph.Lockfile) (*lockPlan, string, error) {
	ev := &lockEvaluator{read: read, cache: msbuild.NewParseCache(), projects: map[string]*lockProject{}, dir: filepath.Dir(path)}
	root, why, err := ev.project(path)
	if err != nil || why != "" {
		return nil, why, err
	}
	return ev.plan(ctx, root, src, old)
}

// plan is root's restore for the lock file old, or, for an estimate, for
// its frameworks in their own order (old is nil).
func (ev *lockEvaluator) plan(ctx context.Context, root *lockProject, src *lockSource, old *lockgraph.Lockfile) (*lockPlan, string, error) {
	base := root.base
	lockedMode := false
	// Restore uses an existing lock file unless the project turns it off,
	// which fails (NU1005).
	if text, known, set := base.Property("RestorePackagesWithLockFile"); !ev.estimate && set && strings.TrimSpace(text) != "" {
		if !known {
			return nil, "RestorePackagesWithLockFile needs MSBuild evaluation", nil
		}
		if !strings.EqualFold(strings.TrimSpace(text), "true") {
			return nil, "RestorePackagesWithLockFile is false (NU1005)", nil
		}
	}
	locked, known, set := base.Property("RestoreLockedMode")
	env, inEnv := os.LookupEnv("RestoreLockedMode")
	switch {
	case set:
		lockedMode = !known || strings.EqualFold(strings.TrimSpace(locked), "true")
	case inEnv:
		lockedMode = strings.EqualFold(strings.TrimSpace(env), "true")
	}
	if !base.CentralPackageManagementKnown {
		return nil, "central package management needs MSBuild evaluation", nil
	}
	plan := &lockPlan{Spec: lockgraph.Spec{CentralManagement: base.CentralPackageManagement}, lockedMode: lockedMode}
	plan.ProjectID = func(name string) string {
		if p := ev.byName(name); p != nil && sameName(strings.TrimSuffix(filepath.Base(p.path), filepath.Ext(p.path)), name) {
			return strings.ToLower(name)
		}
		return name
	}
	if why := ev.strictness(base, &plan.warningsFail); why != "" {
		return nil, why, nil
	}
	type target struct {
		name string
		at   int
	}
	var targets []target
	if ev.estimate {
		for at, name := range root.frameworks {
			targets = append(targets, target{name, at})
		}
	} else {
		for _, t := range old.Targets {
			if strings.Contains(t.Name, "/") {
				return nil, "runtime identifiers are left to restore", nil
			}
		}
		if len(old.Targets) != len(root.frameworks) {
			return nil, "the project's target frameworks changed", nil
		}
		used := make([]bool, len(root.frameworks))
		for _, t := range old.Targets {
			at := -1
			key := framework.ParseTargetFramework(t.Name)
			for i, tf := range root.parsed {
				if !used[i] && framework.SameFramework(key, tf) {
					at = i
					break
				}
			}
			if at < 0 {
				return nil, "the project's target frameworks changed", nil
			}
			used[at] = true
			targets = append(targets, target{t.Name, at})
		}
	}
	for _, t := range targets {
		at := t.at
		inner := root.inner[at]
		fw := lockgraph.FrameworkSpec{Name: t.name, Root: lockgraph.ProjectNode{Name: root.name}}
		if why := runtimeIdentifiers(inner); why != "" && !ev.estimate {
			return nil, why, nil
		}
		if why := ev.strictness(inner, &plan.warningsFail); why != "" {
			return nil, why, nil
		}
		deps, why, err := ev.dependencies(root, at)
		if err != nil || why != "" {
			return nil, why, err
		}
		fw.Root.Dependencies = deps
		if base.CentralPackageManagement {
			floats := false
			fw.Central = map[string]lockgraph.Central{}
			for _, c := range inner.CentralVersions {
				if ev.estimate && (!c.VersionKnown || c.Duplicate) {
					continue
				}
				if (c.Conditional || !c.VersionKnown) && !ev.estimate {
					return nil, fmt.Sprintf("the PackageVersion of %s needs MSBuild evaluation", c.ID), nil
				}
				if c.Duplicate {
					return nil, fmt.Sprintf("%s has more than one PackageVersion (NU1506)", c.ID), nil
				}
				rng, ok := nugetversion.ParseVersionRange(c.Version)
				if !ok && ev.estimate {
					continue
				}
				if !ok {
					return nil, fmt.Sprintf("the central version %q of %s is not covered", c.Version, c.ID), nil
				}
				if rng.IsFloating() && !ev.estimate {
					floats = true
					if on, why := boolProperty(inner, "CentralPackageFloatingVersionsEnabled"); !on || why != "" {
						return nil, fmt.Sprintf("the floating version %s of %s fails restore (NU1011)", c.Version, c.ID), nil
					}
				}
				fw.Central[strings.ToLower(c.ID)] = lockgraph.Central{ID: c.ID, Range: rng}
			}
			pinning, why := boolProperty(inner, "CentralPackageTransitivePinningEnabled")
			if why != "" && !ev.estimate {
				return nil, why, nil
			}
			if pinning && floats {
				return nil, "floating central versions with transitive pinning are left to restore", nil
			}
			fw.Pinning = pinning
		}
		pruning, why := ev.pruningEnabled(root, at)
		if why != "" && !ev.estimate {
			return nil, why, nil
		}
		pruneWhy := ""
		if pruning {
			if why := pruneItems(inner); why != "" && !ev.estimate {
				return nil, why, nil
			}
			fw.Prune, pruneWhy = ev.packagesToPrune(root, at)
			fw.Pruning = pruneWhy != ""
		}
		projects, why, err := ev.graphProjects(root, at)
		if err != nil || why != "" {
			return nil, why, err
		}
		fw.Provider = src.provider(root.parsed[at], projects)
		plan.Frameworks = append(plan.Frameworks, fw)
		plan.targets = append(plan.targets, root.parsed[at])
		plan.pruneWhy = append(plan.pruneWhy, pruneWhy)
	}
	plan.pruneWarnings = pruneWarnings(plan)
	plan.assumed = ev.assumed
	return plan, "", ctx.Err()
}

// pruningEnabled is NuGet's RestoreEnablePackagePruning for p's framework
// at: as the project sets it, else on when any of its frameworks is .NET
// 10 or later (RestorePackagePruningDefault).
func (ev *lockEvaluator) pruningEnabled(p *lockProject, at int) (bool, string) {
	inner := p.inner[at]
	if text, known, set := inner.Property("RestoreEnablePackagePruning"); set && strings.TrimSpace(text) != "" {
		if !known {
			return false, "RestoreEnablePackagePruning needs MSBuild evaluation"
		}
		return strings.EqualFold(strings.TrimSpace(text), "true"), ""
	}
	if text, known, set := inner.Property("SdkAnalysisLevel"); set {
		if !known {
			return false, "SdkAnalysisLevel needs MSBuild evaluation"
		}
		if v := nugetversion.ParseSemVer(strings.TrimSpace(text)); !v.IsValid() || v.Compare(nugetversion.ParseSemVer("10.0.100")) < 0 {
			return false, "SdkAnalysisLevel is left to restore"
		}
	}
	for _, tf := range p.parsed {
		if tf.IsNetCoreApp(10) {
			return true, ""
		}
	}
	return false, ""
}

// pruneItems refuses PrunePackageReference items of the project's own:
// they may name any package, so the SDK's data alone does not tell what
// restore prunes.
func pruneItems(inner *msbuild.Evaluation) string {
	if len(inner.PrunePackageReferences) > 0 || inner.ItemsUnknown["PrunePackageReference"] {
		return "PrunePackageReference items are left to restore"
	}
	return ""
}

// pruneSettings are properties that change where the SDK finds its
// pruning data.
var pruneSettings = []string{"PrunePackageDataRoot", "PrunePackageTargetingPackRoots", "NetCoreTargetingPackRoot", "NetCoreRoot", "AllowMissingPrunePackageData", "LoadPrunePackageDataFromNearestFramework", "NETCoreSdkVersion"}

// packagesToPrune is what restore prunes for p's framework at, where
// pruning is on, or why guget does not know. An estimate then takes the
// closest data an installed SDK has (nearestPrune).
func (ev *lockEvaluator) packagesToPrune(p *lockProject, at int) (map[string]nugetversion.SemVer, string) {
	prune, why := ev.exactPrune(p, at)
	if tf := p.parsed[at]; why != "" && ev.estimate && strings.EqualFold(tf.Framework, ".NETCoreApp") {
		refs, _ := sharedFrameworks(p.inner[at])
		if len(refs) == 0 {
			refs = []string{"Microsoft.NETCore.App"}
		}
		return nearestPrune(tf, refs), ""
	}
	return prune, why
}

func (ev *lockEvaluator) exactPrune(p *lockProject, at int) (map[string]nugetversion.SemVer, string) {
	inner, tf := p.inner[at], p.parsed[at]
	fail := func(why string) (map[string]nugetversion.SemVer, string) {
		return nil, fmt.Sprintf("package pruning in %s: %s", tf.String(), why)
	}
	for _, name := range pruneSettings {
		if _, _, set := inner.Property(name); set || os.Getenv(name) != "" {
			return fail(name + " is left to restore")
		}
	}
	refs, why := sharedFrameworks(inner)
	if why != "" {
		return fail(why)
	}
	if !strings.EqualFold(tf.Framework, ".NETCoreApp") {
		refs = nil
	}
	sdk, why := ev.dotnet()
	if !tf.IsNetCoreApp(10) {
		// What restore last recorded serves where it came from the same
		// SDK for the same frameworks.
		if why == "" {
			if prune, ok := restoredPrune(p, at, sdk, refs); ok {
				return prune, ""
			}
		}
		return fail("its data is built into the .NET SDK")
	}
	if why != "" {
		return fail(why)
	}
	prune, why := sdk.packagesToPrune(tf, refs)
	if why != "" {
		return fail(why)
	}
	return prune, ""
}

// sharedFrameworks are the shared frameworks a .NET project references
// that the SDK prunes for: Microsoft.NETCore.App, and
// Microsoft.AspNetCore.App from Microsoft.NET.Sdk.Web or a
// FrameworkReference.
func sharedFrameworks(inner *msbuild.Evaluation) ([]string, string) {
	disabled, why := boolProperty(inner, "DisableImplicitFrameworkReferences")
	if why != "" {
		return nil, why
	}
	for _, name := range []string{"UseWPF", "UseWindowsForms"} {
		if on, why := boolProperty(inner, name); on || why != "" {
			return nil, name + " is left to restore"
		}
	}
	if inner.ItemsUnknown["FrameworkReference"] {
		return nil, "a FrameworkReference needs MSBuild evaluation"
	}
	var refs []string
	add := func(name string) {
		if !slices.Contains(refs, name) {
			refs = append(refs, name)
		}
	}
	if !disabled {
		add("Microsoft.NETCore.App")
		for _, sdk := range inner.BuiltInSDKs {
			switch strings.ToLower(sdk) {
			case "microsoft.net.sdk.web":
				add("Microsoft.AspNetCore.App")
			case "microsoft.net.sdk.windowsdesktop":
				return nil, sdk + " is left to restore"
			}
		}
	}
	for _, ref := range inner.FrameworkReferences {
		if ref.Conditional {
			return nil, "the FrameworkReference to " + ref.ID + " needs MSBuild evaluation"
		}
		switch {
		case strings.EqualFold(ref.ID, "Microsoft.NETCore.App"):
			add("Microsoft.NETCore.App")
		case strings.EqualFold(ref.ID, "Microsoft.AspNetCore.App"):
			add("Microsoft.AspNetCore.App")
		default:
			return nil, "the FrameworkReference to " + ref.ID + " is left to restore"
		}
	}
	for _, pkg := range inner.References {
		if strings.EqualFold(pkg.ID, "Microsoft.AspNetCore.App") {
			return nil, "the PackageReference to Microsoft.AspNetCore.App is left to restore"
		}
	}
	return refs, ""
}

// prunes reports whether restore prunes a dependency on name with rng.
func prunes(prune map[string]nugetversion.SemVer, name string, rng nugetversion.VersionRange) bool {
	max, ok := prune[strings.ToLower(name)]
	return ok && rng.Satisfies(max)
}

// pruneWarnings are restore's warnings for the project's own references
// that pruning covers, when one of its frameworks is .NET 10 or later: a
// PackageReference pruned in every framework that has it (NU1510), and a
// ProjectReference named like a pruned package (NU1511).
func pruneWarnings(plan *lockPlan) []string {
	newer := slices.ContainsFunc(plan.targets, func(tf framework.TargetFramework) bool { return tf.IsNetCoreApp(10) })
	if !newer {
		return nil
	}
	var out []string
	pruned := map[string]bool{}
	kept := map[string]bool{}
	var order []string
	for i, fw := range plan.Frameworks {
		known := plan.pruneWhy[i] == ""
		for _, d := range fw.Root.Dependencies {
			key := strings.ToLower(d.Name)
			switch {
			case d.Kind == lockgraph.KindProject:
				if _, ok := fw.Prune[key]; ok {
					out = append(out, fmt.Sprintf("project %s is named like a pruned package (NU1511)", d.Name))
				}
			case d.HasRange && prunes(fw.Prune, d.Name, d.Range):
				if !pruned[key] {
					order = append(order, d.Name)
				}
				pruned[key] = true
			case known:
				// A framework whose pruning guget does not know may
				// prune it too.
				kept[key] = true
			}
		}
	}
	for _, name := range order {
		if !kept[strings.ToLower(name)] {
			out = append(out, name+" is pruned (NU1510)")
		}
	}
	return out
}

func sameName(a, b string) bool {
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

func (ev *lockEvaluator) byName(name string) *lockProject {
	for _, p := range ev.projects {
		if p != nil && strings.EqualFold(p.name, name) {
			return p
		}
	}
	return nil
}

// project evaluates the project at path as restore does.
func (ev *lockEvaluator) project(path string) (*lockProject, string, error) {
	key := filepath.Clean(path)
	if p, ok := ev.projects[key]; ok {
		if p == nil {
			return nil, "project references form a cycle", nil
		}
		return p, "", nil
	}
	ev.projects[key] = nil
	if _, err := ev.read(path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, filepath.Base(path) + " is not found", nil
		}
		return nil, "", err
	}
	options := msbuild.Options{ReadFile: ev.read, Cache: ev.cache, Restore: true}
	base, err := msbuild.Evaluate(path, options)
	if err != nil {
		return nil, "", err
	}
	ev.assume(base)
	if why := ev.gaps(base); why != "" {
		return nil, why, nil
	}
	if !base.UsesSDK {
		return nil, filepath.Base(path) + " is not an SDK-style project", nil
	}
	p := &lockProject{path: key, base: base}
	name, why := restoreName(base, path)
	if why != "" {
		return nil, why, nil
	}
	p.name = name
	if p.version, why = restoreVersion(base); why != "" {
		if !ev.estimate {
			return nil, why, nil
		}
		p.version = nugetversion.ParseSemVer("1.0.0")
	}
	text, known, set := base.Property("TargetFrameworks")
	multi := set && strings.TrimSpace(text) != ""
	if set && !known {
		return nil, "TargetFrameworks needs MSBuild evaluation", nil
	}
	if multi {
		p.frameworks = splitFrameworks(text)
	} else {
		text, known, set := base.Property("TargetFramework")
		if !set || !known || strings.TrimSpace(text) == "" {
			return nil, filepath.Base(path) + " has no target framework guget reads", nil
		}
		p.frameworks = []string{strings.TrimSpace(text)}
	}
	for _, raw := range p.frameworks {
		tf := framework.ParseTargetFramework(raw)
		if tf.IsUnsupported() {
			return nil, fmt.Sprintf("target framework %s is not covered", raw), nil
		}
		p.parsed = append(p.parsed, tf.Restored())
		inner := base
		if multi {
			options.GlobalProperties = map[string]string{"TargetFramework": raw}
			if inner, err = msbuild.Evaluate(path, options); err != nil {
				return nil, "", err
			}
			ev.assume(inner)
			if why := ev.gaps(inner); why != "" {
				return nil, why, nil
			}
		}
		for _, name := range []string{"AssetTargetFallback", "PackageTargetFallback", "DisableImplicitAssetTargetFallback", "RestoreAdditionalProjectFallbackFolders", "RestoreFallbackFolders"} {
			if text, _, set := inner.Property(name); !ev.estimate && set && strings.TrimSpace(text) != "" {
				return nil, name + " is left to restore", nil
			}
		}
		p.inner = append(p.inner, inner)
	}
	ev.projects[key] = p
	return p, "", nil
}

func splitFrameworks(text string) []string {
	var out []string
	for _, part := range strings.Split(text, ";") {
		if part = strings.TrimSpace(part); part != "" && !slices.ContainsFunc(out, func(s string) bool { return strings.EqualFold(s, part) }) {
			out = append(out, part)
		}
	}
	return out
}

// gaps says what of e guget did not evaluate. An estimate goes on without
// it, as the package list does.
func (ev *lockEvaluator) gaps(e *msbuild.Evaluation) string {
	switch {
	case len(e.Errors) > 0:
		return e.Errors[0].Error()
	case ev.estimate:
		return ""
	case len(e.SDKGaps) > 0:
		return e.SDKGaps[0]
	case len(e.Gaps) > 0:
		return e.Gaps[0]
	}
	return ""
}

// restoreName is the project's name in restore: PackageId, else
// AssemblyName, else the file name.
func restoreName(e *msbuild.Evaluation, path string) (string, string) {
	for _, name := range []string{"PackageId", "AssemblyName"} {
		text, known, set := e.Property(name)
		if !set {
			continue
		}
		if !known {
			return "", name + " needs MSBuild evaluation"
		}
		if text = strings.TrimSpace(text); text != "" {
			return text, ""
		}
	}
	return strings.TrimSuffix(filepath.Base(path), filepath.Ext(path)), ""
}

// restoreVersion is the project's version in restore: PackageVersion,
// else Version, which the SDK makes VersionPrefix-VersionSuffix, else
// 1.0.0.
func restoreVersion(e *msbuild.Evaluation) (nugetversion.SemVer, string) {
	text := ""
	for _, name := range []string{"PackageVersion", "Version"} {
		value, known, set := e.Property(name)
		if set && !known {
			return nugetversion.SemVer{}, name + " needs MSBuild evaluation"
		}
		if text = strings.TrimSpace(value); text != "" {
			break
		}
	}
	if text == "" {
		prefix, known, _ := e.Property("VersionPrefix")
		suffix, suffixKnown, _ := e.Property("VersionSuffix")
		if !known || !suffixKnown {
			return nugetversion.SemVer{}, "VersionPrefix needs MSBuild evaluation"
		}
		if text = prefix; text == "" {
			text = "1.0.0"
		}
		if suffix != "" {
			text += "-" + suffix
		}
	}
	v := nugetversion.ParseSemVer(text)
	if !v.IsValid() {
		return v, fmt.Sprintf("the project version %q is not valid", text)
	}
	return v, ""
}

func boolProperty(e *msbuild.Evaluation, name string) (bool, string) {
	text, known, set := e.Property(name)
	if !set {
		return false, ""
	}
	if !known {
		return false, name + " needs MSBuild evaluation"
	}
	return strings.EqualFold(strings.TrimSpace(text), "true"), ""
}

func runtimeIdentifiers(e *msbuild.Evaluation) string {
	for _, name := range []string{"RuntimeIdentifier", "RuntimeIdentifiers"} {
		text, known, set := e.Property(name)
		if set && (!known || strings.TrimSpace(text) != "") {
			return "runtime identifiers are left to restore"
		}
	}
	return ""
}

// strictness notes whether e turns restore warnings into errors.
func (ev *lockEvaluator) strictness(e *msbuild.Evaluation, fail *bool) string {
	if text, known, set := e.Property("TreatWarningsAsErrors"); set && (!known || strings.EqualFold(strings.TrimSpace(text), "true")) {
		*fail = true
	}
	if text, known, set := e.Property("WarningsAsErrors"); set && (!known || strings.Contains(strings.ToUpper(text), "NU1603")) {
		*fail = true
	}
	return ""
}

// allAssets are the asset flags PrivateAssets="All" stands for.
var allAssets = []string{"compile", "runtime", "contentfiles", "build", "native", "analyzers", "buildtransitive"}

// privateAll reports whether a PrivateAssets value is All.
func privateAll(text string) bool {
	flags := map[string]bool{}
	for _, part := range strings.Split(text, ";") {
		part = strings.ToLower(strings.TrimSpace(part))
		if part == "all" {
			return true
		}
		flags[part] = true
	}
	for _, f := range allAssets {
		if !flags[f] {
			return false
		}
	}
	return true
}

// dependencies are the PackageReferences and ProjectReferences of p's
// framework at.
func (ev *lockEvaluator) dependencies(p *lockProject, at int) ([]lockgraph.Dependency, string, error) {
	inner := p.inner[at]
	var deps []lockgraph.Dependency
	for _, pkg := range inner.References {
		if ev.estimate && pkg.Duplicate && slices.ContainsFunc(deps, func(d lockgraph.Dependency) bool { return strings.EqualFold(d.Name, pkg.ID) }) {
			continue
		}
		switch {
		case pkg.Conditional && !ev.estimate:
			return nil, fmt.Sprintf("the reference to %s needs MSBuild evaluation", pkg.ID), nil
		case !pkg.VersionKnown:
			return nil, fmt.Sprintf("the version of %s needs MSBuild evaluation", pkg.ID), nil
		case pkg.Problem != "":
			return nil, fmt.Sprintf("%s: %s", pkg.ID, pkg.Problem), nil
		case pkg.Duplicate && !ev.estimate:
			return nil, fmt.Sprintf("%s is referenced more than once (NU1504)", pkg.ID), nil
		case !pkg.PrivateAssetsKnown && !ev.estimate:
			return nil, fmt.Sprintf("PrivateAssets of %s needs MSBuild evaluation", pkg.ID), nil
		}
		rng, ok := nugetversion.ParseVersionRange(pkg.Version)
		switch {
		case strings.TrimSpace(pkg.Version) == "":
			return nil, fmt.Sprintf("%s has no version", pkg.ID), nil
		case !ok:
			return nil, fmt.Sprintf("the version %q of %s is not valid", pkg.Version, pkg.ID), nil
		case !rng.HasMin:
			return nil, fmt.Sprintf("the version %s of %s has no lower bound (NU1604)", pkg.Version, pkg.ID), nil
		}
		deps = append(deps, lockgraph.Dependency{Name: pkg.ID, Range: rng, HasRange: true, Kind: lockgraph.KindPackage, Suppress: privateAll(pkg.PrivateAssets)})
	}
	implicit, why := ev.referenceAssemblies(p, at)
	if why != "" && !ev.estimate {
		return nil, why, nil
	}
	if implicit != nil {
		deps = append(deps, *implicit)
	}
	if inner.ItemsUnknown["ProjectReference"] && !ev.estimate {
		return nil, "a ProjectReference needs MSBuild evaluation", nil
	}
	var seen []string
	for _, ref := range inner.ProjectReferenceItems {
		if (ref.Conditional || !ref.PrivateAssetsKnown || !ref.ReferenceOutputAssemblyKnown) && !ev.estimate {
			return nil, fmt.Sprintf("the reference to %s needs MSBuild evaluation", filepath.Base(ref.Path)), nil
		}
		if !restored(ref) {
			continue
		}
		// Restore keeps the first reference to each project
		// (MSBuildRestoreUtility.AddProjectReferences).
		if slices.ContainsFunc(seen, func(path string) bool { return sameFile(path, ref.Path) }) {
			continue
		}
		seen = append(seen, ref.Path)
		target, why, err := ev.project(ref.Path)
		if err != nil || why != "" {
			return nil, why, err
		}
		deps = append(deps, lockgraph.Dependency{Name: target.name, Kind: lockgraph.KindProject, Suppress: privateAll(ref.PrivateAssets)})
	}
	return deps, "", nil
}

// restored reports whether restore follows a project reference: unless
// ReferenceOutputAssembly is set to anything but true
// (GetRestoreProjectReferencesTask).
func restored(ref msbuild.ProjectReference) bool {
	text := strings.TrimSpace(ref.ReferenceOutputAssembly)
	return text == "" || strings.EqualFold(text, "true")
}

// graphProjects are the projects root's framework at reaches through
// project references, each with its dependencies for the framework
// nearest the root's.
func (ev *lockEvaluator) graphProjects(root *lockProject, at int) (map[string]*lockgraph.ProjectNode, string, error) {
	out := map[string]*lockgraph.ProjectNode{}
	target := root.parsed[at]
	queue := []*lockProject{root}
	for len(queue) > 0 {
		p := queue[0]
		queue = queue[1:]
		pick := at
		if p != root {
			i, err := framework.Nearest(target, p.parsed)
			if err != nil && ev.estimate {
				i, err = 0, nil
			}
			if err != nil {
				return nil, fmt.Sprintf("the framework of %s that %s uses is not covered", p.name, target.String()), nil
			}
			if i < 0 && ev.estimate {
				i = 0
			}
			if i < 0 {
				return nil, fmt.Sprintf("%s has no framework compatible with %s (NU1201)", p.name, target.String()), nil
			}
			pick = i
		}
		deps, why, err := ev.dependencies(p, pick)
		if err != nil || why != "" {
			return nil, why, err
		}
		if p != root {
			if why := ev.pruneReferenced(p, pick, deps); why != "" && !ev.estimate {
				return nil, why, nil
			}
			out[strings.ToLower(p.name)] = &lockgraph.ProjectNode{Name: p.name, Version: p.version, Dependencies: deps}
		}
		for _, ref := range p.inner[pick].ProjectReferenceItems {
			if !restored(ref) {
				continue
			}
			next, why, err := ev.project(ref.Path)
			if err != nil || why != "" {
				return nil, why, err
			}
			if _, seen := out[strings.ToLower(next.name)]; !seen && next != root && !slices.Contains(queue, next) {
				queue = append(queue, next)
			}
		}
	}
	return out, "", nil
}

// pruneReferenced marks the PackageReferences of a referenced project p
// that its own pruning covers for its framework at: restore suppresses
// them, so they do not flow to the project restoring.
func (ev *lockEvaluator) pruneReferenced(p *lockProject, at int, deps []lockgraph.Dependency) string {
	on, why := ev.pruningEnabled(p, at)
	if why != "" || !on {
		return why
	}
	if why := pruneItems(p.inner[at]); why != "" {
		return p.name + ": " + why
	}
	prune, why := ev.packagesToPrune(p, at)
	if why != "" {
		for _, d := range deps {
			if d.Kind == lockgraph.KindPackage && !d.Suppress && frameworkProvided(d.Name) {
				return p.name + ": " + why
			}
		}
		return ""
	}
	for i, d := range deps {
		if d.Kind == lockgraph.KindPackage && d.HasRange && prunes(prune, d.Name, d.Range) {
			deps[i].Suppress = true
		}
	}
	return ""
}
