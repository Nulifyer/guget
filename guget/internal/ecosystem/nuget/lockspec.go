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
}

// lockProject is one project of the graph as restore evaluates it: once,
// or once per framework of TargetFrameworks.
type lockProject struct {
	path       string
	name       string
	frameworks []string
	parsed     []framework.TargetFramework
	inner      []*msbuild.Evaluation
	base       *msbuild.Evaluation
}

type lockEvaluator struct {
	read     func(string) ([]byte, error)
	cache    *msbuild.ParseCache
	projects map[string]*lockProject
}

// lockSpec evaluates the project at path, and the projects it references,
// reading files through read, into the restore its lock file comes from.
// why says what guget does not evaluate as restore does.
func (a *Adapter) lockSpec(ctx context.Context, path string, read func(string) ([]byte, error), src *lockSource, old *lockgraph.Lockfile) (*lockPlan, string, error) {
	ev := &lockEvaluator{read: read, cache: msbuild.NewParseCache(), projects: map[string]*lockProject{}}
	root, why, err := ev.project(path)
	if err != nil || why != "" {
		return nil, why, err
	}
	base := root.base
	if !base.CentralPackageManagementKnown {
		return nil, "central package management needs MSBuild evaluation", nil
	}
	plan := &lockPlan{Spec: lockgraph.Spec{CentralManagement: base.CentralPackageManagement}}
	plan.ProjectID = func(name string) string {
		if p := ev.byName(name); p != nil && sameName(strings.TrimSuffix(filepath.Base(p.path), filepath.Ext(p.path)), name) {
			return strings.ToLower(name)
		}
		return name
	}
	if why := ev.strictness(base, &plan.warningsFail); why != "" {
		return nil, why, nil
	}
	for _, target := range old.Targets {
		if strings.Contains(target.Name, "/") {
			return nil, "runtime identifiers are left to restore", nil
		}
	}
	if len(old.Targets) != len(root.frameworks) {
		return nil, "the project's target frameworks changed", nil
	}
	pruningProject := false
	for _, tf := range root.parsed {
		pruningProject = pruningProject || tf.IsNetCoreApp(10)
	}
	used := make([]bool, len(root.frameworks))
	for _, target := range old.Targets {
		at := -1
		key := framework.ParseTargetFramework(target.Name)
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
		inner := root.inner[at]
		fw := lockgraph.FrameworkSpec{Name: target.Name, Root: lockgraph.ProjectNode{Name: root.name}}
		if why := runtimeIdentifiers(inner); why != "" {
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
			fw.Central = map[string]lockgraph.Central{}
			for _, c := range inner.CentralVersions {
				if c.Conditional || !c.VersionKnown {
					return nil, fmt.Sprintf("the PackageVersion of %s needs MSBuild evaluation", c.ID), nil
				}
				if c.Duplicate {
					return nil, fmt.Sprintf("%s has more than one PackageVersion (NU1506)", c.ID), nil
				}
				rng, ok := nugetversion.ParseVersionRange(c.Version)
				if !ok || rng.IsFloating() {
					return nil, fmt.Sprintf("the central version %q of %s is not covered", c.Version, c.ID), nil
				}
				fw.Central[strings.ToLower(c.ID)] = lockgraph.Central{ID: c.ID, Range: rng}
			}
			pinning, why := boolProperty(inner, "CentralPackageTransitivePinningEnabled")
			if why != "" {
				return nil, why, nil
			}
			fw.Pinning = pinning
		}
		pruning, set, known := false, false, true
		if text, k, s := inner.Property("RestoreEnablePackagePruning"); s {
			set, known = true, k
			pruning = strings.EqualFold(strings.TrimSpace(text), "true")
		}
		if !known {
			return nil, "RestoreEnablePackagePruning needs MSBuild evaluation", nil
		}
		fw.Pruning = pruning || !set && pruningProject
		projects, why, err := ev.graphProjects(root, at)
		if err != nil || why != "" {
			return nil, why, err
		}
		fw.Provider = src.provider(root.parsed[at], projects)
		plan.Frameworks = append(plan.Frameworks, fw)
		plan.targets = append(plan.targets, root.parsed[at])
	}
	return plan, "", ctx.Err()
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
	options := msbuild.Options{ReadFile: ev.read, Cache: ev.cache}
	base, err := msbuild.Evaluate(path, options)
	if err != nil {
		return nil, "", err
	}
	if why := evaluationGaps(base); why != "" {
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
			if why := evaluationGaps(inner); why != "" {
				return nil, why, nil
			}
		}
		for _, name := range []string{"AssetTargetFallback", "PackageTargetFallback", "DisableImplicitAssetTargetFallback", "RestoreAdditionalProjectFallbackFolders", "RestoreFallbackFolders"} {
			if text, _, set := inner.Property(name); set && strings.TrimSpace(text) != "" {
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

func evaluationGaps(e *msbuild.Evaluation) string {
	switch {
	case len(e.Errors) > 0:
		return e.Errors[0].Error()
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
		switch {
		case pkg.Conditional:
			return nil, fmt.Sprintf("the reference to %s needs MSBuild evaluation", pkg.ID), nil
		case !pkg.VersionKnown:
			return nil, fmt.Sprintf("the version of %s needs MSBuild evaluation", pkg.ID), nil
		case pkg.Problem != "":
			return nil, fmt.Sprintf("%s: %s", pkg.ID, pkg.Problem), nil
		case pkg.Duplicate:
			return nil, fmt.Sprintf("%s is referenced more than once (NU1504)", pkg.ID), nil
		case !pkg.PrivateAssetsKnown:
			return nil, fmt.Sprintf("PrivateAssets of %s needs MSBuild evaluation", pkg.ID), nil
		}
		rng, ok := nugetversion.ParseVersionRange(pkg.Version)
		switch {
		case strings.TrimSpace(pkg.Version) == "":
			return nil, fmt.Sprintf("%s has no version", pkg.ID), nil
		case !ok:
			return nil, fmt.Sprintf("the version %q of %s is not valid", pkg.Version, pkg.ID), nil
		case rng.IsFloating():
			return nil, fmt.Sprintf("the floating version %s of %s is left to restore", pkg.Version, pkg.ID), nil
		case !rng.HasMin:
			return nil, fmt.Sprintf("the version %s of %s has no lower bound (NU1604)", pkg.Version, pkg.ID), nil
		}
		deps = append(deps, lockgraph.Dependency{Name: pkg.ID, Range: rng, HasRange: true, Kind: lockgraph.KindPackage, Suppress: privateAll(pkg.PrivateAssets)})
	}
	for _, ref := range inner.ProjectReferenceItems {
		if ref.Conditional || !ref.PrivateAssetsKnown {
			return nil, fmt.Sprintf("the reference to %s needs MSBuild evaluation", filepath.Base(ref.Path)), nil
		}
		target, why, err := ev.project(ref.Path)
		if err != nil || why != "" {
			return nil, why, err
		}
		deps = append(deps, lockgraph.Dependency{Name: target.name, Kind: lockgraph.KindProject, Suppress: privateAll(ref.PrivateAssets)})
	}
	return deps, "", nil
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
			if err != nil {
				return nil, fmt.Sprintf("the framework of %s that %s uses is not covered", p.name, target.String()), nil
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
			out[strings.ToLower(p.name)] = &lockgraph.ProjectNode{Name: p.name, Dependencies: deps}
		}
		for _, ref := range p.inner[pick].ProjectReferenceItems {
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
