package nuget

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/framework"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
	nugetversion "github.com/nulifyer/guget/internal/ecosystem/nuget/version"
)

// assetsDocument is the part of project.assets.json the graph needs: what
// restore resolved for each target framework, and what the project
// declared when it ran.
type assetsDocument struct {
	Version int `json:"version"`
	// Targets are each framework's resolved libraries by "Name/Version". A
	// key with a runtime identifier ("net8.0/linux-x64") repeats a
	// framework for one runtime.
	Targets map[string]map[string]assetsLibrary `json:"targets"`
	// ProjectFileDependencyGroups are each framework's direct references,
	// packages and projects, as "Name >= 1.0.0", keyed as Targets are.
	ProjectFileDependencyGroups map[string][]string `json:"projectFileDependencyGroups"`
	// Libraries say where each library of Targets is.
	Libraries map[string]assetsLocation `json:"libraries"`
	Project   struct {
		Frameworks map[string]assetsFramework `json:"frameworks"`
	} `json:"project"`
}

// assetsLocation is a library's place: for a project, its project file,
// relative to the project that restores.
type assetsLocation struct {
	MSBuildProject string `json:"msbuildProject"`
}

type assetsFramework struct {
	TargetAlias  string `json:"targetAlias"`
	Dependencies map[string]struct {
		Version        string `json:"version"`
		AutoReferenced bool   `json:"autoReferenced"`
	} `json:"dependencies"`
}

type assetsLibrary struct {
	Type         string            `json:"type"`
	Dependencies map[string]string `json:"dependencies"`
}

// AssetsFile is the project.assets.json restore writes for project: where
// static evaluation puts it (msbuild.AssetsFilePath), or obj/ next to the
// project when nothing is there.
func AssetsFile(project *msbuild.ParsedProject) string {
	fallback := filepath.Join(filepath.Dir(project.FilePath), "obj", "project.assets.json")
	if project.AssetsFile == "" {
		return fallback
	}
	if _, err := os.Stat(project.AssetsFile); err != nil && errors.Is(err, fs.ErrNotExist) {
		if _, err := os.Stat(fallback); err == nil {
			return fallback
		}
	}
	return project.AssetsFile
}

// assetsGraph reads the resolved graph of the project at manifest from the
// project.assets.json at path.
func assetsGraph(manifest, path string, data []byte) (ecosystem.Graph, error) {
	var doc assetsDocument
	if err := json.Unmarshal(data, &doc); err != nil {
		return ecosystem.Graph{}, fmt.Errorf("%s: %w", path, err)
	}
	if doc.Version < 3 {
		return ecosystem.Graph{}, fmt.Errorf("%s: unsupported project.assets.json version %d", path, doc.Version)
	}
	graph := doc.graph(manifest)
	graph.From = filepath.Base(path)
	return graph, nil
}

// graph is the resolved graph doc holds for the project at manifest: one
// node per package or project and
// version (and whether the project references it directly), edges from
// each library's dependencies with the range it asks for. A project with
// more than one target framework names them on each node, and on each edge
// that holds in only some of them, by the frameworks' aliases
// (TargetFramework values). Runtime-specific targets repeat a framework's
// libraries and are left out.
func (doc assetsDocument) graph(manifest string) ecosystem.Graph {
	var keys []string
	for key := range doc.Targets {
		if !strings.Contains(key, "/") {
			keys = append(keys, key)
		}
	}
	type target struct{ key, alias string }
	targets := make([]target, 0, len(keys))
	for _, key := range keys {
		targets = append(targets, target{key, frameworkAlias(doc, key)})
	}
	sort.Slice(targets, func(i, j int) bool { return targets[i].alias < targets[j].alias })
	multi := len(targets) > 1

	graph := ecosystem.Graph{}
	nodes := make(map[string]int)
	// edgeIn[from][to] are the frameworks the edge holds in.
	edgeIn := make(map[int]map[int][]string)
	specs := make(map[[2]int]string)
	for _, t := range targets {
		libraries := doc.Targets[t.key]
		direct := make(map[string]bool)
		for _, group := range dependencyGroups(doc, t.key) {
			for _, entry := range group {
				name, _, _ := strings.Cut(strings.TrimSpace(entry), " ")
				direct[strings.ToLower(name)] = true
			}
		}
		// byName finds a library of this framework by name.
		byName := make(map[string]string, len(libraries))
		names := make([]string, 0, len(libraries))
		for id := range libraries {
			name, _, _ := strings.Cut(id, "/")
			byName[strings.ToLower(name)] = id
			names = append(names, id)
		}
		sort.Slice(names, func(i, j int) bool { return strings.ToLower(names[i]) < strings.ToLower(names[j]) })
		nodeOf := func(id string) int {
			name, version, _ := strings.Cut(id, "/")
			lib := libraries[id]
			isDirect := direct[strings.ToLower(name)]
			local := lib.Type == "project"
			key := fmt.Sprintf("%s/%s/%t/%t", strings.ToLower(name), strings.ToLower(version), isDirect, local)
			at, ok := nodes[key]
			if !ok {
				at = len(graph.Nodes)
				nodes[key] = at
				node := ecosystem.GraphNode{Name: name, Version: version, Direct: isDirect, Local: local}
				if local {
					node.Manifest = projectFileAt(manifest, doc.Libraries[id].MSBuildProject)
				}
				graph.Nodes = append(graph.Nodes, node)
			}
			if multi && !slices.Contains(graph.Nodes[at].Frameworks, t.alias) {
				graph.Nodes[at].Frameworks = append(graph.Nodes[at].Frameworks, t.alias)
			}
			return at
		}
		for _, id := range names {
			from := nodeOf(id)
			deps := make([]string, 0, len(libraries[id].Dependencies))
			for dep := range libraries[id].Dependencies {
				deps = append(deps, dep)
			}
			sort.Strings(deps)
			for _, dep := range deps {
				child, ok := byName[strings.ToLower(dep)]
				if !ok {
					// Pruned (a package the framework itself supplies) or
					// left out by the restore; nothing to follow.
					continue
				}
				to := nodeOf(child)
				if edgeIn[from] == nil {
					edgeIn[from] = make(map[int][]string)
				}
				if !slices.Contains(edgeIn[from][to], t.alias) {
					edgeIn[from][to] = append(edgeIn[from][to], t.alias)
				}
				specs[[2]int{from, to}] = libraries[id].Dependencies[dep]
			}
		}
	}
	for from, tos := range edgeIn {
		for to, frameworks := range tos {
			edge := ecosystem.Edge{Node: to, Spec: specs[[2]int{from, to}]}
			if multi && len(frameworks) < len(shared(graph.Nodes[from].Frameworks, graph.Nodes[to].Frameworks)) {
				edge.Frameworks = frameworks
			}
			graph.Nodes[from].Requires = append(graph.Nodes[from].Requires, edge)
		}
		ecosystem.SortEdges(graph.Nodes[from].Requires)
	}
	return graph
}

// projectFileAt is the project file path names, relative to manifest's
// folder; "" for none. Restore writes the separators of its system.
func projectFileAt(manifest, path string) string {
	if path == "" {
		return ""
	}
	path = filepath.FromSlash(strings.ReplaceAll(path, "\\", "/"))
	if !filepath.IsAbs(path) {
		path = filepath.Join(filepath.Dir(manifest), path)
	}
	return filepath.Clean(path)
}

// shared are the frameworks in both a and b.
func shared(a, b []string) []string {
	var out []string
	for _, f := range a {
		if slices.Contains(b, f) {
			out = append(out, f)
		}
	}
	return out
}

// dependencyGroups are the projectFileDependencyGroups that apply to the
// target key: its own, matched as a framework, and the one for every
// framework ("").
func dependencyGroups(doc assetsDocument, key string) [][]string {
	want := framework.ParseTargetFramework(key)
	var out [][]string
	for group, entries := range doc.ProjectFileDependencyGroups {
		if group == "" || group == key || framework.SameFramework(framework.ParseTargetFramework(group), want) {
			out = append(out, entries)
		}
	}
	return out
}

// frameworkAlias is the TargetFramework value restore resolved the target
// key for ("net8.0-windows" for the key "net8.0-windows7.0", "net8.0" for
// ".NETCoreApp,Version=v8.0"), or the key when the file does not say.
func frameworkAlias(doc assetsDocument, key string) string {
	if f, ok := doc.Project.Frameworks[key]; ok {
		if f.TargetAlias != "" {
			return f.TargetAlias
		}
		return key
	}
	want := framework.ParseTargetFramework(key)
	for name, f := range doc.Project.Frameworks {
		if framework.SameFramework(framework.ParseTargetFramework(name), want) {
			if f.TargetAlias != "" {
				return f.TargetAlias
			}
			return name
		}
	}
	return key
}

// staleAssets says why the assets file no longer matches what the project
// declares, or "": a target framework the last restore did not resolve, or
// resolved but the project no longer targets; or a package the project
// references unconditionally that the last restore did not record, or
// recorded at another version. A conditional reference is not judged,
// since static evaluation cannot always say which frameworks have it.
func staleAssets(project *msbuild.ParsedProject, data []byte) string {
	var doc assetsDocument
	if json.Unmarshal(data, &doc) != nil {
		return ""
	}
	if stale := staleFrameworks(project, doc); stale != "" {
		return stale
	}
	recorded := make(map[string][]string)
	for _, f := range doc.Project.Frameworks {
		for name, dep := range f.Dependencies {
			key := strings.ToLower(name)
			recorded[key] = append(recorded[key], dep.Version)
		}
	}
	var refs []msbuild.PackageReference
	for ref := range project.Packages {
		refs = append(refs, ref)
	}
	sort.Slice(refs, func(i, j int) bool { return strings.ToLower(refs[i].Name) < strings.ToLower(refs[j].Name) })
	for _, ref := range refs {
		key := strings.ToLower(ref.Name)
		if declaration := project.Declarations[key]; declaration.Conditional || declaration.Problem != "" {
			continue
		}
		versions, ok := recorded[key]
		if !ok {
			return fmt.Sprintf("%s references %s, which its last restore did not", project.FileName, ref.Name)
		}
		requested := ref.Requested
		if requested == "" {
			continue
		}
		want, okWant := nugetversion.ParseVersionRange(requested)
		if !okWant {
			continue
		}
		same := false
		for _, v := range versions {
			got, okGot := nugetversion.ParseVersionRange(v)
			same = same || !okGot || sameRange(want, got)
		}
		if !same {
			return fmt.Sprintf("%s references %s %s, but its last restore used %s", project.FileName, ref.Name, requested, versions[0])
		}
	}
	return ""
}

// staleFrameworks says which target framework the project and its last
// restore disagree on, or "". A project whose frameworks static evaluation
// could not read is not judged.
func staleFrameworks(project *msbuild.ParsedProject, doc assetsDocument) string {
	if project.TargetFrameworks.Len() == 0 || len(doc.Project.Frameworks) == 0 {
		return ""
	}
	type restoredFramework struct {
		name       string
		key, alias framework.TargetFramework
	}
	var restored []restoredFramework
	for key, f := range doc.Project.Frameworks {
		name := cmp.Or(f.TargetAlias, key)
		restored = append(restored, restoredFramework{name: name, key: framework.ParseTargetFramework(key), alias: framework.ParseTargetFramework(name)})
	}
	sort.Slice(restored, func(i, j int) bool { return restored[i].name < restored[j].name })
	var targets []framework.TargetFramework
	for target := range project.TargetFrameworks {
		if target.IsUnsupported() {
			return ""
		}
		targets = append(targets, target)
	}
	sort.Slice(targets, func(i, j int) bool { return targets[i].String() < targets[j].String() })
	same := func(target framework.TargetFramework, r restoredFramework) bool {
		return framework.SameFramework(target, r.alias) || framework.SameFramework(target, r.key)
	}
	names := make([]string, len(restored))
	for i, r := range restored {
		names[i] = r.name
	}
	for _, target := range targets {
		if !slices.ContainsFunc(restored, func(r restoredFramework) bool { return same(target, r) }) {
			return fmt.Sprintf("%s targets %s, but its last restore was for %s", project.FileName, target, strings.Join(names, ", "))
		}
	}
	for _, r := range restored {
		if !slices.ContainsFunc(targets, func(target framework.TargetFramework) bool { return same(target, r) }) {
			return fmt.Sprintf("%s no longer targets %s, but its last restore was for it", project.FileName, r.name)
		}
	}
	return ""
}

// sameRange compares two NuGet version ranges by their bounds and float.
func sameRange(a, b nugetversion.VersionRange) bool {
	bound := func(has bool, v nugetversion.SemVer, include bool) string {
		if !has {
			return ""
		}
		return fmt.Sprintf("%s/%t", v.Normalized(), include)
	}
	return bound(a.HasMin, a.Min, a.IncludeMin) == bound(b.HasMin, b.Min, b.IncludeMin) &&
		bound(a.HasMax, a.Max, a.IncludeMax) == bound(b.HasMax, b.Max, b.IncludeMax) &&
		a.IsFloating() == b.IsFloating()
}

// RestoredReference is a package reference the last restore recorded for
// one target framework (project.assets.json's project section).
type RestoredReference struct {
	Name, Requested string
	// AutoReferenced is an implicit reference the SDK adds.
	AutoReferenced bool
}

// RestoredReferences are the package references the last restore of
// project recorded, by target framework alias (TargetFramework value):
// those its files declare, and those something outside them added, such
// as an MSBuild SDK package's targets. A project never restored has none.
func RestoredReferences(project *msbuild.ParsedProject) (map[string][]RestoredReference, error) {
	data, err := os.ReadFile(AssetsFile(project))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var doc assetsDocument
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("%s: %w", AssetsFile(project), err)
	}
	out := make(map[string][]RestoredReference, len(doc.Project.Frameworks))
	for key, f := range doc.Project.Frameworks {
		alias := cmp.Or(f.TargetAlias, key)
		for name, dep := range f.Dependencies {
			out[alias] = append(out[alias], RestoredReference{Name: name, Requested: dep.Version, AutoReferenced: dep.AutoReferenced})
		}
		sort.Slice(out[alias], func(i, j int) bool { return strings.ToLower(out[alias][i].Name) < strings.ToLower(out[alias][j].Name) })
	}
	return out, nil
}

// restoredRequest is the version the last restore recorded for dep, whose
// version in project an MSBuild expression computes that static evaluation
// cannot, or "": the lowest one when the target frameworks differ.
func restoredRequest(project *msbuild.ParsedProject, dep ecosystem.Dependency) string {
	if InPackagesConfig(dep) {
		return ""
	}
	if _, readable := nugetversion.ParseVersionRange(dep.Spec); readable || project.Versions[strings.ToLower(dep.Name)].Unwritten == "" {
		return ""
	}
	restored, err := RestoredReferences(project)
	if err != nil {
		return ""
	}
	lowest := ""
	for _, refs := range restored {
		for _, ref := range refs {
			if strings.EqualFold(ref.Name, dep.Name) && (lowest == "" || nugetversion.RequestedVersion(lowest).IsNewerThan(nugetversion.RequestedVersion(ref.Requested))) {
				lowest = ref.Requested
			}
		}
	}
	return lowest
}
