package gomod

import (
	"context"
	"net/url"
	"path/filepath"
	"strings"
	"sync"

	"golang.org/x/mod/modfile"
	"golang.org/x/mod/module"
	"golang.org/x/mod/semver"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/osv"
)

func (a *Adapter) Assess(ctx context.Context, projects []ecosystem.Project) [][]ecosystem.Assessment {
	out := make([][]ecosystem.Assessment, len(projects))
	type ref struct{ i, j int }
	type job struct {
		proxy, path string
		refs        []ref
	}
	jobs := map[string]*job{}
	var order []string
	for i, project := range projects {
		out[i] = make([]ecosystem.Assessment, len(project.Dependencies))
		for j, dep := range project.Dependencies {
			out[i][j].Advisories = []ecosystem.Advisory{}
			if dep.Source == "" {
				continue // replaced or a workspace module
			}
			r := a.env.route(dep.Name)
			if r.proxy == "" {
				out[i][j].Err = r.reason
				continue
			}
			key := r.proxy + " " + dep.Name
			if jobs[key] == nil {
				jobs[key] = &job{proxy: r.proxy, path: dep.Name}
				order = append(order, key)
			}
			jobs[key].refs = append(jobs[key].refs, ref{i, j})
		}
	}

	excludes := a.excludes(projects)
	sem := make(chan struct{}, maxConcurrentFetches)
	var wg sync.WaitGroup
	for _, key := range order {
		jb := jobs[key]
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				for _, r := range jb.refs {
					out[r.i][r.j].Err = ctx.Err().Error()
				}
				return
			}
			defer func() { <-sem }()
			info, err := a.client.module(ctx, jb.proxy, jb.path)
			for _, r := range jb.refs {
				if err != nil {
					out[r.i][r.j].Err = err.Error()
					continue
				}
				dep := projects[r.i].Dependencies[r.j]
				excluded := excludes[projects[r.i].Manifest][dep.Name]
				assessFromInfo(&out[r.i][r.j], dep.Resolved, info, excluded)
				a.pseudoUpgrade(ctx, &out[r.i][r.j], jb.proxy, jb.path, dep.Resolved, info, excluded)
			}
		}()
	}
	wg.Wait()
	a.assessAdvisories(ctx, projects, out)
	return out
}

// excludes reads the exclude directives of each go.mod, which Load does not
// carry in the project: manifest -> module path -> excluded versions.
func (a *Adapter) excludes(projects []ecosystem.Project) map[string]map[string]map[string]bool {
	out := map[string]map[string]map[string]bool{}
	for _, project := range projects {
		if filepath.Base(project.Manifest) != "go.mod" {
			continue
		}
		if _, done := out[project.Manifest]; done {
			continue
		}
		byPath := map[string]map[string]bool{}
		out[project.Manifest] = byPath
		f, _, err := parseMod(project.Manifest)
		if err != nil {
			continue
		}
		for _, ex := range f.Exclude {
			if byPath[ex.Mod.Path] == nil {
				byPath[ex.Mod.Path] = map[string]bool{}
			}
			byPath[ex.Mod.Path][ex.Mod.Version] = true
		}
	}
	return out
}

func assessFromInfo(result *ecosystem.Assessment, current string, info *moduleInfo, excluded map[string]bool) {
	result.Wanted, result.Latest = choose(current, info, excluded)
	result.Successor = info.successor
	if r := retraction(current, info); r != "" {
		result.Deprecated = r
	} else {
		result.Deprecated = info.deprecated
	}
}

// choose picks Wanted, the best version in current's major, and Latest, the
// best version of the module path. Neither is retracted, excluded, or older
// than current. The best is the newest stable release; a prerelease is
// offered only when current is itself a prerelease (a pseudo-version counts
// as a prerelease of its base) and no stable release at least as new as
// current exists, and then it is the newest prerelease. +incompatible
// versions count toward Latest only when current is one or the module has
// nothing else. Both fall back to current when nothing qualifies.
func choose(current string, info *moduleInfo, excluded map[string]bool) (wanted, latest string) {
	if !semver.IsValid(current) {
		return "", latestVersion(info.versions)
	}
	allowPre := semver.Prerelease(current) != ""
	currentIncompatible := semver.Build(current) == "+incompatible"
	hasCompatible := false
	for _, v := range info.versions {
		if semver.Build(v) != "+incompatible" {
			hasCompatible = true
			break
		}
	}
	// A module with no tags has only its @latest pseudo-version to offer.
	onlyPseudo := len(info.versions) == 1 && module.IsPseudoVersion(info.versions[0])
	var wantedStable, wantedPre, latestStable, latestPre string
	newest := func(best *string, v string) {
		if *best == "" || semver.Compare(v, *best) > 0 {
			*best = v
		}
	}
	for _, v := range info.versions {
		if excluded[v] || retracted(v, info) != nil || semver.Compare(v, current) < 0 {
			continue
		}
		pre := semver.Prerelease(v) != ""
		if pre && !allowPre && !onlyPseudo {
			continue
		}
		wantedBest, latestBest := &wantedStable, &latestStable
		if pre {
			wantedBest, latestBest = &wantedPre, &latestPre
		}
		if semver.Major(v) == semver.Major(current) && (semver.Build(v) == "+incompatible") == currentIncompatible {
			newest(wantedBest, v)
		}
		if semver.Build(v) == "+incompatible" && !currentIncompatible && hasCompatible {
			continue
		}
		newest(latestBest, v)
	}
	wanted, latest = firstOf(wantedStable, wantedPre, current), firstOf(latestStable, latestPre)
	if latest == "" || semver.Compare(wanted, latest) > 0 {
		latest = wanted
	}
	return wanted, latest
}

// pseudoUpgrade applies the go command's last resort for a module at a
// pseudo-version that no tagged version reaches: `go get -u` and `go list
// -m -u` then offer what the proxy's @latest names, when it is newer and
// neither retracted nor excluded. That is usually a newer pseudo-version.
func (a *Adapter) pseudoUpgrade(ctx context.Context, result *ecosystem.Assessment, proxy, path, current string, info *moduleInfo, excluded map[string]bool) {
	if !module.IsPseudoVersion(current) || result.Latest != current {
		return
	}
	v, err := a.client.latestOf(ctx, proxy, path)
	if err != nil || !semver.IsValid(v) || semver.Compare(v, current) <= 0 || excluded[v] || retracted(v, info) != nil ||
		module.CheckPathMajor(v, pathMajor(path)) != nil {
		return
	}
	result.Latest = v
	if semver.Major(v) == semver.Major(current) && semver.Build(v) == semver.Build(current) {
		result.Wanted = v
	}
}

func firstOf(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// retracted is the retract directive covering v, or nil.
func retracted(v string, info *moduleInfo) *modfile.Retract {
	for _, r := range info.retracts {
		if semver.Compare(r.Low, v) <= 0 && semver.Compare(v, r.High) <= 0 {
			return r
		}
	}
	return nil
}

// retraction describes current's retraction, or "" when it is not retracted.
func retraction(current string, info *moduleInfo) string {
	if !semver.IsValid(current) {
		return ""
	}
	r := retracted(current, info)
	if r == nil {
		return ""
	}
	return retractionText(r)
}

// assessAdvisories asks OSV about every module version fetched from the
// public proxy, in one batch. Other module paths stay on this machine, and
// their rows say they were not checked.
func (a *Adapter) assessAdvisories(ctx context.Context, projects []ecosystem.Project, out [][]ecosystem.Assessment) {
	type ref struct{ i, j int }
	index := map[osv.Query]int{}
	var queries []osv.Query
	var refs [][]ref
	for i, project := range projects {
		for j, dep := range project.Dependencies {
			if why := a.uncheckedReason(dep); why != "" {
				out[i][j].AdvisoryErr = why
				continue
			}
			if dep.Source == "" {
				continue // a workspace module: the user's own code
			}
			q := osv.Query{Ecosystem: osv.EcosystemGo, Name: dep.Name, Version: strings.TrimPrefix(dep.Resolved, "v")}
			at, ok := index[q]
			if !ok {
				at = len(queries)
				index[q] = at
				queries = append(queries, q)
				refs = append(refs, nil)
			}
			refs[at] = append(refs[at], ref{i, j})
		}
	}
	if len(queries) == 0 {
		return
	}
	found, err := a.osv.Advisories(ctx, queries, compareOSV)
	for at, rs := range refs {
		for _, r := range rs {
			if err != nil {
				out[r.i][r.j].AdvisoryErr = "advisories: " + err.Error()
				continue
			}
			advisories := make([]ecosystem.Advisory, len(found[at]))
			for k, adv := range found[at] {
				if adv.Fixed != "" && !strings.HasPrefix(adv.Fixed, "v") {
					adv.Fixed = "v" + adv.Fixed
				}
				advisories[k] = adv
			}
			out[r.i][r.j].Advisories = advisories
		}
	}
}

// uncheckedReason says why dep's advisories are not looked up, or "" when
// they are (or, for a workspace module, do not apply).
func (a *Adapter) uncheckedReason(dep ecosystem.Dependency) string {
	if dep.Source == "" {
		if dep.Edit.Reason == "workspace module" {
			return ""
		}
		return "not checked: " + dep.Edit.Reason
	}
	r := a.env.route(dep.Name)
	switch {
	case r.proxy == "":
		return "not checked: " + r.why
	case !isPublicProxy(r.proxy):
		return "not checked: " + proxyHost(r.proxy) + " is not the public Go proxy"
	case !semver.IsValid(dep.Resolved):
		return "not checked: no version"
	}
	return ""
}

// isPublicProxy reports whether proxy is the Go team's public module mirror,
// proxy.golang.org. Only modules served by it are known to be public: a
// corporate GOPROXY serves internal modules too, so a module fetched through
// any other proxy must not be named to OSV.
func isPublicProxy(proxy string) bool {
	u, err := url.Parse(proxy)
	return err == nil && u.Scheme == "https" && u.User == nil &&
		strings.EqualFold(u.Host, "proxy.golang.org") && strings.Trim(u.Path, "/") == ""
}

// compareOSV orders OSV's Go versions, which drop the leading "v".
func compareOSV(a, b string) (int, bool) {
	return Versioning{}.Compare("v"+strings.TrimPrefix(a, "v"), "v"+strings.TrimPrefix(b, "v"))
}
