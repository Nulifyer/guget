package gomod

import (
	"context"
	"errors"
	"go/version"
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

// maxCompatProbes bounds the .mod files guget reads per module looking for
// a Wanted version whose go line the project allows.
const maxCompatProbes = 16

func (a *Adapter) Assess(ctx context.Context, projects []ecosystem.Project) [][]ecosystem.Assessment {
	out := make([][]ecosystem.Assessment, len(projects))
	// served is the proxy that answered for each dependency, or "".
	served := make([][]string, len(projects))
	type ref struct{ i, j int }
	type job struct {
		r    route
		path string
		refs []ref
	}
	jobs := map[string]*job{}
	var order []string
	for i, project := range projects {
		out[i] = make([]ecosystem.Assessment, len(project.Dependencies))
		served[i] = make([]string, len(project.Dependencies))
		for j, dep := range project.Dependencies {
			out[i][j].Advisories = []ecosystem.Advisory{}
			if dep.Source == "" {
				continue // replaced or a workspace module
			}
			r := a.env.route(dep.Name)
			if len(r.proxies) == 0 && !a.needsGoList(r, nil) {
				out[i][j].Err = r.reason
				continue
			}
			if jobs[dep.Name] == nil {
				jobs[dep.Name] = &job{r: r, path: dep.Name}
				order = append(order, dep.Name)
			}
			jobs[dep.Name].refs = append(jobs[dep.Name].refs, ref{i, j})
		}
	}

	settings := a.modSettings(projects)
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
			var proxy string
			var info *moduleInfo
			err := errors.New(jb.r.reason)
			if len(jb.r.proxies) > 0 {
				proxy, info, err = a.client.lookupModule(ctx, jb.r, jb.path)
			}
			for _, r := range jb.refs {
				dep := projects[r.i].Dependencies[r.j]
				res := &out[r.i][r.j]
				refProxy, refInfo, refErr := proxy, info, err
				if refErr != nil && a.needsGoList(jb.r, refErr) {
					refProxy = ""
					refInfo, refErr = a.goListModule(ctx, projects[r.i], jb.path)
				}
				if refErr != nil {
					res.Err = refErr.Error()
					continue
				}
				ms := settings[projects[r.i].Manifest]
				excluded := ms.excluded[dep.Name]
				assessFromInfo(res, dep.Resolved, refInfo, excluded)
				if refProxy == "" {
					// The go command answered; the proxy-only steps (a newer
					// pseudo-version, go lines of candidate versions) do not
					// apply.
					res.Source = sourceGoList
					continue
				}
				served[r.i][r.j] = refProxy
				a.pseudoUpgrade(ctx, res, refProxy, jb.path, dep.Resolved, refInfo, excluded)
				a.compatibleWanted(ctx, res, refProxy, jb.path, dep.Resolved, refInfo, excluded, ms.goLimit)
				if src := redact(refProxy); src != dep.Source {
					res.Source = src
				}
			}
		}()
	}
	wg.Wait()
	a.assessAdvisories(ctx, projects, out, served)
	return out
}

// modSetting is what a go.mod or go.work says that Load does not carry in
// the project.
type modSetting struct {
	// excluded is module path -> versions its exclude directives name.
	excluded map[string]map[string]bool
	// goLimit is the newest go version the project accepts without raising
	// its go line: the go line, or the toolchain line when that is newer,
	// as a go/version string ("go1.22.3"). Empty when it has no go line.
	goLimit string
}

// modSettings reads each project's go.mod or go.work: manifest -> settings.
func (a *Adapter) modSettings(projects []ecosystem.Project) map[string]modSetting {
	out := map[string]modSetting{}
	for _, project := range projects {
		if _, done := out[project.Manifest]; done {
			continue
		}
		ms := modSetting{excluded: map[string]map[string]bool{}}
		out[project.Manifest] = ms
		var goLine, toolchain string
		switch filepath.Base(project.Manifest) {
		case "go.mod":
			f, _, err := parseMod(project.Manifest)
			if err != nil {
				continue
			}
			for _, ex := range f.Exclude {
				if ms.excluded[ex.Mod.Path] == nil {
					ms.excluded[ex.Mod.Path] = map[string]bool{}
				}
				ms.excluded[ex.Mod.Path][ex.Mod.Version] = true
			}
			if f.Go != nil {
				goLine = f.Go.Version
			}
			if f.Toolchain != nil {
				toolchain = f.Toolchain.Name
			}
		case "go.work":
			f, _, err := parseWork(project.Manifest)
			if err != nil {
				continue
			}
			if f.Go != nil {
				goLine = f.Go.Version
			}
			if f.Toolchain != nil {
				toolchain = f.Toolchain.Name
			}
		}
		ms.goLimit = goLimit(goLine, toolchain)
		out[project.Manifest] = ms
	}
	return out
}

// goLimit is the go version a project accepts from a dependency's go line
// without `go get` raising its own: the go line, or the toolchain line when
// that names a newer release. "" when there is no go line, which leaves
// every version allowed.
func goLimit(goLine, toolchain string) string {
	if goLine == "" || !version.IsValid("go"+goLine) {
		return ""
	}
	limit := "go" + goLine
	// A toolchain name may carry a suffix ("go1.22.3+auto"); go/version
	// reads what precedes it.
	if version.IsValid(toolchain) && version.Compare(toolchain, limit) > 0 {
		limit = toolchain
	}
	return limit
}

// excludes is the exclude directives of each go.mod: manifest -> module path
// -> excluded versions.
func (a *Adapter) excludes(projects []ecosystem.Project) map[string]map[string]map[string]bool {
	out := map[string]map[string]map[string]bool{}
	for manifest, ms := range a.modSettings(projects) {
		out[manifest] = ms.excluded
	}
	return out
}

// compatibleWanted keeps Wanted, the safe update, within the project's go
// line: Go's counterpart of NuGet's framework compatibility. Since Go 1.21
// `go get` raises the main module's go line to the highest go line of the
// modules it selects (https://go.dev/doc/toolchain#get), so a version whose
// go.mod asks for a newer go than limit is no safe update. Wanted becomes the
// newest version choose would offer whose go line does not exceed limit, or
// current when none within maxCompatProbes does. A go.mod with no go line,
// or one guget cannot read, does not hold a version back. Latest stays as
// it is.
func (a *Adapter) compatibleWanted(ctx context.Context, result *ecosystem.Assessment, proxy, path, current string, info *moduleInfo, excluded map[string]bool, limit string) {
	if limit == "" || !semver.IsValid(current) || result.Wanted == "" || result.Wanted == current {
		return
	}
	skip := map[string]bool{}
	for v := range excluded {
		skip[v] = true
	}
	wanted := result.Wanted
	for range maxCompatProbes {
		if wanted == current {
			break
		}
		line, err := a.client.goLine(ctx, proxy, path, wanted)
		if ctx.Err() != nil {
			return
		}
		if err != nil || line == "" || !version.IsValid(line) || version.Compare(line, limit) <= 0 {
			result.Wanted = wanted
			return
		}
		skip[wanted] = true
		wanted, _ = choose(current, info, skip)
	}
	result.Wanted = current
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

// assessAdvisories asks OSV about every public module version, in one
// batch. Other module paths stay on this machine, and their rows say they
// were not checked. served[i][j] is the proxy that answered for the
// dependency, or "".
func (a *Adapter) assessAdvisories(ctx context.Context, projects []ecosystem.Project, out [][]ecosystem.Assessment, served [][]string) {
	type ref struct{ i, j int }
	index := map[osv.Query]int{}
	var queries []osv.Query
	var refs [][]ref
	for i, project := range projects {
		for j, dep := range project.Dependencies {
			if why := a.uncheckedReason(dep, served[i][j]); why != "" {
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
// they are (or, for a workspace module, do not apply). servedBy is the proxy
// that answered for it, or "". Whether a module may be named to OSV depends
// on the go command's own settings, not on which proxy serves it: a module
// the go command checks against sum.golang.org is public, behind a corporate
// proxy too, and one GOPRIVATE, GONOSUMDB, or GONOPROXY names is not.
func (a *Adapter) uncheckedReason(dep ecosystem.Dependency, servedBy string) string {
	if dep.Source == "" {
		if dep.Edit.Reason == "workspace module" {
			return ""
		}
		return ecosystem.NotChecked + dep.Edit.Reason
	}
	if servedBy == "" {
		servedBy = a.env.route(dep.Name).first()
	}
	switch {
	case !a.env.public(dep.Name, servedBy):
		return ecosystem.NotChecked + a.env.notPublicReason(dep.Name, servedBy)
	case !semver.IsValid(dep.Resolved):
		return ecosystem.NotChecked + "no version"
	}
	return ""
}

// isPublicProxy reports whether proxy is the Go team's public module mirror,
// proxy.golang.org, which serves public modules only.
func isPublicProxy(proxy string) bool {
	u, err := url.Parse(proxy)
	return err == nil && u.Scheme == "https" && u.User == nil &&
		strings.EqualFold(u.Host, "proxy.golang.org") && strings.Trim(u.Path, "/") == ""
}

// compareOSV orders OSV's Go versions, which drop the leading "v".
func compareOSV(a, b string) (int, bool) {
	return Versioning{}.Compare("v"+strings.TrimPrefix(a, "v"), "v"+strings.TrimPrefix(b, "v"))
}
