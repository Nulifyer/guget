package pypi

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/nulifyer/guget/internal/ecosystem"
)

const (
	// estimateRounds bounds how often the estimate chooses again after a
	// new requirement ruled out a choice.
	estimateRounds = 40
	// estimateFetches is how many lookups the estimate runs at once.
	estimateFetches = 8
)

// estimateGraph resolves a project without a lockfile the way pip would,
// in outline, without running pip: each package gets the newest version
// that every requirement on it, the constraints files, the project's
// lowest Python, and its release-age limit allow, and that version's
// requirements are followed in turn. A requirement whose marker depends on
// the platform is followed, so the graph covers every platform, as a
// lockfile's does; an extra is followed only when something asks for it.
// pip backtracks where this does not, and a machine's Python and platform
// can change what it installs, so the graph is Approximate.
//
// A package that cannot be looked up stays in the graph without a version
// or requirements; when no declared package can be, the graph is refused
// with the first error.
func (a *Adapter) estimateGraph(ctx context.Context, project ecosystem.Project) (ecosystem.Graph, error) {
	rules := a.rulesFor(project)
	extras, constraints := a.declaredRequirementExtras(project)
	var (
		names    = map[string]string{}            // normalized → as first written
		specs    = map[string]map[string]string{} // package → requirer ("" for the project) → spec
		wanted   = map[string]map[string]bool{}   // package → extras asked for
		chosen   = map[string]Version{}
		requires = map[string][]requirement{} // of the chosen version
		failed   = map[string]error{}
		direct   = map[string]bool{}
	)
	ask := func(from, name, s string, ex []string) {
		key := normalize(name)
		if _, ok := names[key]; !ok {
			names[key] = name
		}
		if specs[key] == nil {
			specs[key] = map[string]string{}
		}
		specs[key][from] = s
		if wanted[key] == nil {
			wanted[key] = map[string]bool{}
		}
		for _, e := range ex {
			wanted[key][normalize(e)] = true
		}
	}
	for _, dep := range project.Dependencies {
		key := normalize(dep.Name)
		if key == "python" || dep.Source == "" {
			// A URL, path, or workspace requirement comes from no index,
			// so nothing is asked about it.
			continue
		}
		if holds(dep.Condition, rules.python) == no {
			continue
		}
		direct[key] = true
		// Several declarations of one package (one per marker or group)
		// each narrow its choice.
		s := dep.EffectiveSpec
		if prev, ok := specs[key][""]; ok && prev != "" && s != "" && prev != s {
			s = prev + "," + s
		}
		ask("", dep.Name, s, extras[key])
	}
	if len(direct) == 0 {
		return ecosystem.Graph{Nodes: []ecosystem.GraphNode{}, From: estimateFrom(project), Approximate: true}, nil
	}

	pages := map[string]lookupResult{}
	var mu sync.Mutex
	parallel := func(keys []string, work func(key string)) {
		sem := make(chan struct{}, estimateFetches)
		var wg sync.WaitGroup
		for _, key := range keys {
			wg.Add(1)
			sem <- struct{}{}
			go func() {
				defer wg.Done()
				defer func() { <-sem }()
				work(key)
			}()
		}
		wg.Wait()
	}
	reader := &requirementReader{a: a, seen: map[string]func() []requirement{}, locks: map[string]func() ([]lockedPackage, error){}}
	pending := slices.Sorted(func(yield func(string) bool) {
		for k := range specs {
			if !yield(k) {
				return
			}
		}
	})
	for round := 0; round < estimateRounds && len(pending) > 0; round++ {
		if ctx.Err() != nil {
			return ecosystem.Graph{}, ctx.Err()
		}
		var lookups []string
		for _, key := range pending {
			if _, ok := pages[key]; !ok {
				lookups = append(lookups, key)
			}
		}
		parallel(lookups, func(key string) {
			r := a.lookup(ctx, key, a.indexesFor(project, names[key]), rules.merge)
			mu.Lock()
			pages[key] = r
			mu.Unlock()
		})
		// Choose, then read what the new choices require.
		var changed []string
		for _, key := range pending {
			r := pages[key]
			if r.err != nil {
				failed[key] = r.err
				continue
			}
			v, ok := estimateChoice(r.page, key, specs[key], constraints[key], rules)
			if !ok {
				failed[key] = fmt.Errorf("no version of %s on %s fits every requirement on it", names[key], displayIndex(r.from))
				continue
			}
			delete(failed, key)
			if old, had := chosen[key]; !had || CompareVersions(old, v) != 0 || old.raw != v.raw {
				chosen[key] = v
				changed = append(changed, key)
			}
		}
		read := map[string][]requirement{}
		parallel(changed, func(key string) {
			reqs := reader.of(ctx, project, names[key], chosen[key].raw, a.indexesFor(project, names[key]))
			mu.Lock()
			read[key] = reqs
			mu.Unlock()
		})
		next := map[string]bool{}
		for _, key := range changed {
			requires[key] = read[key]
		}
		// Every chosen package's requirements, with the extras asked of it
		// now, decide what each package must satisfy.
		before := map[string]map[string]string{}
		extrasBefore := map[string]int{}
		for target := range specs {
			before[target] = maps.Clone(specs[target])
			extrasBefore[target] = len(wanted[target])
			for from := range specs[target] {
				if from != "" {
					delete(specs[target], from)
				}
			}
		}
		for key := range chosen {
			if failed[key] != nil {
				continue
			}
			for _, r := range applicable(requires[key], wanted[key], rules.python) {
				ask(key, r.name, r.spec, r.extras)
			}
		}
		for key := range specs {
			c, ok := chosen[key]
			switch {
			case !maps.Equal(before[key], specs[key]) || len(wanted[key]) != extrasBefore[key]:
				next[key] = true
			case ok && !estimateAllows(specs[key], constraints[key], c):
				next[key] = true
			case !ok && failed[key] == nil:
				next[key] = true
			}
		}
		// A package that lost every requirer is no longer installed, nor
		// is what only it required.
		for removed := true; removed; {
			removed = false
			for key := range specs {
				if direct[key] || len(specs[key]) > 0 {
					continue
				}
				delete(specs, key)
				delete(chosen, key)
				delete(requires, key)
				delete(failed, key)
				delete(next, key)
				for target := range specs {
					if _, had := specs[target][key]; had {
						delete(specs[target], key)
						next[target] = true
					}
				}
				removed = true
			}
		}
		pending = slices.Sorted(func(yield func(string) bool) {
			for k := range next {
				if !yield(k) {
					return
				}
			}
		})
	}

	allFailed := true
	for key := range direct {
		if failed[key] == nil {
			allFailed = false
		}
	}
	if allFailed {
		for _, dep := range project.Dependencies {
			if err := failed[normalize(dep.Name)]; err != nil {
				return ecosystem.Graph{}, fmt.Errorf("couldn't estimate the dependency tree: %w", err)
			}
		}
	}

	keys := make([]string, 0, len(specs))
	for key := range specs {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	at := map[string]int{}
	g := ecosystem.Graph{Nodes: make([]ecosystem.GraphNode, len(keys)), From: estimateFrom(project), Approximate: true}
	for i, key := range keys {
		at[key] = i
		n := ecosystem.GraphNode{Name: names[key], Direct: direct[key]}
		if v, ok := chosen[key]; ok && failed[key] == nil {
			n.Version = v.String()
		}
		g.Nodes[i] = n
	}
	for _, key := range keys {
		if _, ok := chosen[key]; !ok || failed[key] != nil {
			continue
		}
		from := at[key]
		for _, r := range applicable(requires[key], wanted[key], rules.python) {
			if to, ok := at[normalize(r.name)]; ok && to != from {
				g.Nodes[from].Requires = append(g.Nodes[from].Requires, ecosystem.Edge{Node: to, Spec: r.spec})
			}
		}
		ecosystem.SortEdges(g.Nodes[from].Requires)
		g.Nodes[from].Requires = slices.CompactFunc(g.Nodes[from].Requires, func(x, y ecosystem.Edge) bool { return x.Node == y.Node })
	}
	a.graphSources(project, g.Nodes)
	return g, nil
}

// estimateFrom is what an estimated graph is built from.
func estimateFrom(project ecosystem.Project) string {
	return filepath.Base(project.Manifest) + " and package metadata"
}

// applicable are the requirements that apply with the extras asked for:
// one without an extra, or for an extra in extras, whose marker may hold
// for the project's Python.
func applicable(requires []requirement, extras map[string]bool, python *Version) []requirement {
	var out []requirement
	for _, r := range requires {
		if r.url != "" {
			continue
		}
		ex, condition := splitExtras(r.marker)
		if len(ex) > 0 {
			on := false
			for _, e := range ex {
				on = on || extras[normalize(e)]
			}
			if !on {
				continue
			}
		}
		if holds(condition, python) == no {
			continue
		}
		out = append(out, r)
	}
	return out
}

// estimateChoice is the newest version of page that every spec allows,
// leaving out yanked versions, those the project's Python cannot install,
// and those its release-age limit leaves out. When no version fits every
// spec, the project's own requirement decides, as pip's would win; a
// package the project does not require then has none.
//
// limits are the constraints files' specifiers on the package, which
// narrow every choice.
func estimateChoice(page *projectPage, name string, specs map[string]string, limits []string, rules projectRules) (Version, bool) {
	page = limited(page, name, rules)
	if rules.python != nil {
		page = page.within(supportsPython(page, *rules.python))
	}
	var versions []Version
	for _, v := range page.versions {
		if _, yanked := page.yanked[v.String()]; !yanked {
			versions = append(versions, v)
		}
	}
	try := func(keep func(from string) bool) (Version, bool) {
		all := slices.Clone(limits)
		for from, s := range specs {
			if keep(from) && strings.TrimSpace(s) != "" {
				all = append(all, s)
			}
		}
		c, err := parseConstraint(strings.Join(all, ","))
		if err != nil {
			return Version{}, false
		}
		return best(versions, c)
	}
	if v, ok := try(func(string) bool { return true }); ok {
		return v, true
	}
	if _, own := specs[""]; !own {
		return Version{}, false
	}
	return try(func(from string) bool { return from == "" })
}

// estimateAllows reports whether v fits every spec and limit.
func estimateAllows(specs map[string]string, limits []string, v Version) bool {
	for _, s := range append(slices.Collect(maps.Values(specs)), limits...) {
		if strings.TrimSpace(s) == "" {
			continue
		}
		if c, err := parseConstraint(s); err == nil && !c.allows(v) {
			return false
		}
	}
	return true
}

// declaredRequirementExtras are the extras the project asks of each
// declared package, by normalized name: "requests[socks]" in a
// requirements file or pyproject.toml.
func (a *Adapter) declaredRequirementExtras(project ecosystem.Project) (map[string][]string, map[string][]string) {
	if filepath.Base(project.Manifest) == "pyproject.toml" {
		return declaredExtras(project.Manifest), nil
	}
	data, err := os.ReadFile(project.Manifest)
	if err != nil {
		return nil, nil
	}
	tree := a.readRequirementsTree(project.Manifest, data)
	out := map[string][]string{}
	for _, file := range append([]string{project.Manifest}, tree.inputs...) {
		body, err := os.ReadFile(file)
		if err != nil {
			continue
		}
		sc := bufio.NewScanner(bytes.NewReader(body))
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if i := strings.Index(line, " #"); i >= 0 {
				line = strings.TrimSpace(line[:i])
			}
			if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "-") {
				continue
			}
			if r, err := parseRequirement(line); err == nil && len(r.extras) > 0 {
				out[normalize(r.name)] = append(out[normalize(r.name)], r.extras...)
			}
		}
	}
	return out, tree.constraints
}
