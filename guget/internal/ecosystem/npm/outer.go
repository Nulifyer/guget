package npm

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/npm/npmsemver"
)

// outerWorkspace are the files that make a directory above root a
// workspace one of manifests, package.json files in root, is a member of:
// its package.json, its pnpm-workspace.yaml, or both. It is empty when
// there is none, or when root is a workspace root itself.
func outerWorkspace(root string, manifests []string) []string {
	if len(manifests) == 0 || !filepath.IsAbs(root) {
		return nil
	}
	if _, members := workspaceAt(root); members != nil {
		return nil
	}
	for dir := filepath.Dir(root); ; dir = filepath.Dir(dir) {
		files, members := workspaceAt(dir)
		if slices.ContainsFunc(members, func(member string) bool { return slices.Contains(manifests, member) }) {
			return files
		}
		if dir == filepath.Dir(dir) {
			return nil
		}
	}
}

// workspaceAt are the files that make dir a workspace root and the
// package.json files of its members, nil when it is none.
func workspaceAt(dir string) (files, members []string) {
	var patterns []string
	manifest := filepath.Join(dir, "package.json")
	if m, err := readManifest(manifest); err == nil {
		files, patterns = append(files, manifest), m.workspaces().Packages
	}
	workspace := filepath.Join(dir, "pnpm-workspace.yaml")
	if data, err := os.ReadFile(workspace); err == nil {
		files = append(files, workspace)
		if packages := parseYAMLite(data).get("packages"); packages != nil {
			patterns = packages.items
		}
	}
	if len(patterns) == 0 {
		return nil, nil
	}
	return files, append([]string{}, expandWorkspaceGlobs(dir, patterns)...)
}

// within reports whether path is in dir.
func within(dir, path string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// nodeFor is projectNode for one dependency of project. A version from an
// entry of the workspace, such as a catalog's, is also that of its sharers,
// which no caller weighs: the oldest Node.js any of them declares counts.
func (a *Adapter) nodeFor(project ecosystem.Project, dep ecosystem.Dependency) *nodeFloor {
	node := projectNode(project)
	for _, other := range a.sharers(project, dep) {
		if floor := projectNode(other); floor != nil && (node == nil || npmsemver.Compare(floor.oldest, node.oldest) < 0) {
			floor.of = other.Name
			node = floor
		}
	}
	return node
}

// LeaveOut implements ecosystem.SharedVersions.
func (a *Adapter) LeaveOut(projects []ecosystem.Project) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.leftOut = projects
}

// sharers are the members outside the directory Load read, or outside the
// update (LeaveOut), whose version of dep comes from the same entry of the
// workspace as project's.
func (a *Adapter) sharers(project ecosystem.Project, dep ecosystem.Dependency) []ecosystem.Project {
	if dep.VersionOwner == project.Manifest || dep.VersionOwner == "" {
		return nil
	}
	a.mu.Lock()
	outside := slices.Concat(a.outside, a.leftOut)
	a.mu.Unlock()
	var out []ecosystem.Project
	for _, other := range outside {
		if other.Manifest != project.Manifest && slices.ContainsFunc(other.Dependencies, func(d ecosystem.Dependency) bool { return sameEntry(d, dep) }) {
			out = append(out, other)
		}
	}
	return out
}

func sameEntry(a, b ecosystem.Dependency) bool {
	return a.Name == b.Name && a.VersionOwner == b.VersionOwner && a.VersionRef == b.VersionRef
}

// beside are the packages the sharers of dep install beside it, each once.
// A move of project leaves them where they are, but for those whose entry
// project uses too: its own Blockers weigh these.
func (a *Adapter) beside(project ecosystem.Project, dep ecosystem.Dependency) []besideDep {
	type key struct{ name, source, spec, resolved string }
	seen := map[key]bool{}
	var out []besideDep
	for _, other := range a.sharers(project, dep) {
		for _, d := range other.Dependencies {
			k := key{d.Name, d.Source, d.EffectiveSpec, d.Resolved}
			if d.Name == dep.Name || d.Role == ecosystem.RolePeer || d.Source == "" || seen[k] ||
				d.VersionOwner != other.Manifest && slices.ContainsFunc(project.Dependencies, func(own ecosystem.Dependency) bool { return sameEntry(own, d) }) {
				continue
			}
			seen[k] = true
			out = append(out, besideDep{other, d})
		}
	}
	return out
}

type besideDep struct {
	project ecosystem.Project
	dep     ecosystem.Dependency
}

// besideRefuses says why a version of dep, whose document is doc, does not
// work with what other members install beside it, by the peers either
// states; "" when it does. It is nil when no version is refused for that.
// Like Blockers, it reads only documents already fetched.
func (a *Adapter) besideRefuses(project ecosystem.Project, dep ecosystem.Dependency, doc *packument) func(raw string) string {
	type limit struct {
		besideDep
		at    string
		doc   *packument
		rules peerRules
		// takes are the ranges of dep that the package installed, or one
		// its range allows, works with; nil for any.
		takes  []npmsemver.Range
		stated string
		asks   map[string]peerAsk // what dep's versions ask of it
	}
	var limits []limit
	for _, b := range a.beside(project, dep) {
		cfg := a.client.projectConfig(b.project)
		other := a.cachedDocFor(cfg, b.dep.Source, b.dep.Name)
		if other == nil || cfg.peers.legacy {
			continue
		}
		l := limit{besideDep: b, at: cfg.installs(other, b.dep), doc: other, rules: cfg.peers}
		if !cfg.peers.accepts(dep.Name) {
			in, inErr := npmsemver.ParseRangeLoose(b.dep.EffectiveSpec)
			at, atErr := npmsemver.Parse(l.at)
			for _, ask := range other.peerAsks(dep.Name) {
				installed := ask.raw == l.at
				if !installed && (inErr != nil || !in.Satisfies(ask.version) || atErr == nil && npmsemver.Compare(ask.version, at) < 0) {
					continue
				}
				if !ask.asks {
					l.takes, l.stated = nil, ""
					break
				}
				if installed {
					l.stated = ask.stated
				}
				l.takes = append(append(l.takes, ask.want), cfg.peers.allowedFor(b.dep.Name, ask.raw, dep.Name)...)
			}
		}
		if !cfg.peers.accepts(b.dep.Name) {
			for _, ask := range doc.peerAsks(b.dep.Name) {
				if ask.asks {
					if l.asks == nil {
						l.asks = map[string]peerAsk{}
					}
					l.asks[ask.raw] = ask
				}
			}
		}
		if l.stated != "" || l.asks != nil {
			limits = append(limits, l)
		}
	}
	if len(limits) == 0 {
		return nil
	}
	return func(raw string) string {
		v, err := npmsemver.Parse(raw)
		if err != nil {
			return ""
		}
		for _, l := range limits {
			if l.stated != "" && !anySatisfies(l.takes, v) {
				return fmt.Sprintf("%s does not work with %s %s in %s, which shares this version and allows %s only.", raw, l.dep.Name, l.at, l.project.Name, l.stated)
			}
			if ask, ok := l.asks[raw]; ok {
				want := append([]npmsemver.Range{ask.want}, l.rules.allowedFor(dep.Name, raw, l.dep.Name)...)
				if at, err := npmsemver.Parse(l.at); (err != nil || !anySatisfies(want, at)) && !allowsSatisfying(l.doc, l.dep.EffectiveSpec, want) {
					return fmt.Sprintf("%s needs %s %s, but %s, which shares this version, has %s.", raw, l.dep.Name, ask.stated, l.project.Name, l.at)
				}
			}
		}
		return ""
	}
}

// ownLockfiles reports whether each member of the pnpm workspace in dir,
// with doc its pnpm-workspace.yaml, has a lockfile of its own.
func (a *Adapter) ownLockfiles(dir string, doc *yamlNode) bool {
	return doc != nil && (doc.str("sharedWorkspaceLockfile") == "false" ||
		a.client.readNpmrc(filepath.Join(dir, ".npmrc")).last("shared-workspace-lockfile") == "false")
}
