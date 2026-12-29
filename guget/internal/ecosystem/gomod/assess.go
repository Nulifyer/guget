package gomod

import (
	"context"
	"errors"
	"go/version"
	"net/url"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"

	"golang.org/x/mod/modfile"
	"golang.org/x/mod/module"
	"golang.org/x/mod/semver"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/osv"
)

// maxCompatProbes bounds the .mod files guget reads per module looking for
// a version whose go line the project allows (probeGoLines): the newest
// compatProbesInOrder versions one by one, then the rest by halves, which
// finds one among 4096 versions.
const (
	maxCompatProbes     = 16
	compatProbesInOrder = 4
)

func (a *Adapter) Assess(ctx context.Context, projects []ecosystem.Project, emit func(project, dep int, assessment ecosystem.Assessment)) {
	ecosystem.EmitAll(a.assessAll(ctx, projects), emit)
}

// assessAll is Assess's answers for every dependency at once: result[i][j]
// describes projects[i].Dependencies[j].
func (a *Adapter) assessAll(ctx context.Context, projects []ecosystem.Project) [][]ecosystem.Assessment {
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
			if len(r.proxies) == 0 && !a.needsDirect(r, nil) {
				// A setting keeps guget from the module: a skip, not a
				// failure.
				out[i][j].Err = ecosystem.NotChecked + r.reason
				continue
			}
			if jobs[dep.Name] == nil {
				jobs[dep.Name] = &job{r: r, path: dep.Name}
				order = append(order, dep.Name)
			}
			jobs[dep.Name].refs = append(jobs[dep.Name].refs, ref{i, j})
		}
	}

	// When no answer can change which modules may be named to OSV, the
	// query goes out while the proxies are asked.
	var advisories func()
	early := true
	for _, project := range projects {
		for _, dep := range project.Dependencies {
			early = early && a.advisoryReasonKnown(dep)
		}
	}
	if early {
		advisories = a.assessAdvisories(ctx, projects, out, nil)
	}

	settings := a.modSettings(projects)
	lists := &versionLists{lists: map[*moduleInfo][]ecosystem.PublishedVersion{}}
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
			legacy := err == nil && a.legacyLatest(ctx, proxy, jb.path, info)
			for _, r := range jb.refs {
				dep := projects[r.i].Dependencies[r.j]
				res := &out[r.i][r.j]
				refProxy, refInfo, refErr := proxy, info, err
				if refErr != nil && a.needsDirect(jb.r, refErr) {
					refProxy = ""
					refInfo, refErr = a.directModule(ctx, jb.path)
				}
				if refErr != nil {
					res.Err = refErr.Error()
					continue
				}
				ms := settings[projects[r.i].Manifest]
				excluded := ms.excluded[dep.Name]
				refLegacy := legacy
				if refProxy == "" {
					refLegacy = refInfo.legacy
				}
				p := assessFromInfo(res, dep.Resolved, refInfo, excluded, refLegacy)
				if refProxy == "" {
					// The module's repository answered; the proxy-only steps
					// (a newer pseudo-version, go lines of candidate
					// versions) do not apply.
					res.Source = refInfo.from
					res.Versions = projectVersions(lists.base(refInfo), refInfo, excluded, nil, p.wanted, p.latest)
					res.Recommended = p.latest
					continue
				}
				served[r.i][r.j] = refProxy
				res.Successor = a.client.successorKnown(ctx, refProxy, jb.path, refInfo.versions)
				a.pseudoUpgrade(ctx, &p, refProxy, jb.path, dep.Resolved, refInfo, excluded)
				compat := a.goLineCompat(refProxy, jb.path, ms.goLimit, nil)
				if current := dep.Resolved; compat != nil && semver.IsValid(current) && p.wanted != current {
					newest, found := a.probeGoLines(ctx, refProxy, jb.path, candidates(p.wanted, current, refInfo, excluded), ms.goLimit)
					if !found {
						newest = current
					}
					if newest != p.wanted {
						compat = a.goLineCompat(refProxy, jb.path, ms.goLimit, func(v string) bool {
							return sameLine(v, current) && semver.Compare(v, newest) > 0
						})
					}
				}
				res.Versions = projectVersions(lists.base(refInfo), refInfo, excluded, compat, p.wanted, p.latest)
				// a stops at what the go command upgrades to, which leaves
				// +incompatible majors out of a module with a go.mod.
				res.Recommended = p.latest
				if src := redact(refProxy); src != dep.Source {
					res.Source = src
				}
			}
		}()
	}
	wg.Wait()
	if !early {
		advisories = a.assessAdvisories(ctx, projects, out, served)
	}
	advisories()
	return out
}

// versionLists holds the version list of each module, built once per
// Assess call and shared by every requirement on it that needs no change
// of its own.
type versionLists struct {
	mu    sync.Mutex
	lists map[*moduleInfo][]ecosystem.PublishedVersion
}

// base is info's versions newest first. A retracted version is Unlisted,
// with its retraction as Deprecated, since the go command never selects
// one for an upgrade.
func (l *versionLists) base(info *moduleInfo) []ecosystem.PublishedVersion {
	l.mu.Lock()
	defer l.mu.Unlock()
	if list, ok := l.lists[info]; ok {
		return list
	}
	list := make([]ecosystem.PublishedVersion, 0, len(info.versions))
	for _, v := range info.versions {
		list = append(list, publishedVersion(v, info))
	}
	sortNewestFirst(list)
	l.lists[info] = list
	return list
}

func publishedVersion(v string, info *moduleInfo) ecosystem.PublishedVersion {
	pv := ecosystem.PublishedVersion{Version: v, Prerelease: semver.Prerelease(v) != ""}
	if r := retracted(v, info); r != nil {
		pv.Unlisted, pv.Deprecated = true, retractionText(r)
	}
	return pv
}

// sortNewestFirst orders list by semantic version, newest first; versions
// equal but for build metadata keep a fixed order.
func sortNewestFirst(list []ecosystem.PublishedVersion) {
	sort.SliceStable(list, func(i, j int) bool {
		if c := semver.Compare(list[i].Version, list[j].Version); c != 0 {
			return c > 0
		}
		return list[i].Version > list[j].Version
	})
}

// projectVersions is base as one requirement sees it: versions its go.mod
// excludes are Unlisted too, compat (nil for none) judges each version
// against the project's go line, and extra versions Assess offers that
// the list lacks (a pseudo-version from @latest) are added. It returns
// base itself when nothing differs, so requirements share one list.
func projectVersions(base []ecosystem.PublishedVersion, info *moduleInfo, excluded map[string]bool, compat func(string) ecosystem.Compatibility, extra ...string) []ecosystem.PublishedVersion {
	listed := func(v string) bool {
		for i := range base {
			if base[i].Version == v {
				return true
			}
		}
		return false
	}
	var missing []string
	for _, v := range extra {
		if semver.IsValid(v) && !listed(v) && !slices.Contains(missing, v) {
			missing = append(missing, v)
		}
	}
	differs := len(missing) > 0
	for i := 0; i < len(base) && !differs; i++ {
		v := base[i].Version
		differs = (excluded[v] && !base[i].Unlisted) || (compat != nil && compat(v) != ecosystem.CompatUnknown)
	}
	if !differs {
		return base
	}
	list := make([]ecosystem.PublishedVersion, len(base), len(base)+len(missing))
	copy(list, base)
	for _, v := range missing {
		list = append(list, publishedVersion(v, info))
	}
	if len(missing) > 0 {
		sortNewestFirst(list)
	}
	for i := range list {
		if excluded[list[i].Version] {
			list[i].Unlisted = true
		}
		if compat != nil {
			list[i].Compat = compat(list[i].Version)
		}
	}
	return list
}

// goLineCompat judges a version of path by the go line of its go.mod, for
// the go.mod files proxy already served: a go line newer than limit is
// Incompatible, since `go get` would raise the project's own to it. A
// version whose go.mod guget has not read stays CompatUnknown, or is
// Unchecked when passed reports that probeGoLines went past it; nothing is
// fetched for it. passed may be nil, and the result is nil when limit is
// empty.
func (a *Adapter) goLineCompat(proxy, path, limit string, passed func(version string) bool) func(string) ecosystem.Compatibility {
	if limit == "" {
		return nil
	}
	return func(v string) ecosystem.Compatibility {
		line, ok := a.client.cachedGoLine(proxy, path, v)
		switch {
		case !ok && passed != nil && passed(v):
			return ecosystem.Unchecked
		case !ok:
			return ecosystem.CompatUnknown
		case line == "" || (version.IsValid(line) && version.Compare(line, limit) <= 0):
			return ecosystem.Compatible
		case version.IsValid(line):
			return ecosystem.Incompatible
		}
		return ecosystem.CompatUnknown
	}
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
// without needing a newer Go: the go line, or the toolchain line when that
// names a newer release. "" when there is no go line, which leaves every
// version allowed.
//
// A go line without a patch ("go 1.24") names the language version, which
// go/version orders before the release 1.24.0. `go get` would raise such a
// line to "go 1.24.0" for a module that says so, but every 1.24 toolchain
// builds either, so the limit is the release: a dependency that says
// "go 1.24.0" or "go 1.24" fits, and one that says "go 1.24.3" does not.
func goLimit(goLine, toolchain string) string {
	if goLine == "" || !version.IsValid("go"+goLine) {
		return ""
	}
	limit := "go" + goLine
	if version.Lang(limit) == limit && strings.Count(goLine, ".") == 1 {
		limit += ".0"
	}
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

// probeGoLines reads the go.mod files goLineCompat judges u's candidates
// by: Go's counterpart of NuGet's framework compatibility. Since Go 1.21
// `go get` raises the main module's go line to the highest go line of the
// modules it selects (https://go.dev/doc/toolchain#get), so a version whose
// go.mod asks for a newer go than limit is Incompatible. list is the
// candidates, newest first; it looks for the newest whose go line does not
// exceed limit.
//
// It reads the newest compatProbesInOrder one by one. A go.mod with no go
// line, or one guget cannot read, fits there. When none of them fits it
// searches the rest by halves, since a module's go line rises with its
// versions, and takes only a version whose go.mod it read. A go line that
// fell again would hide a newer version that fits, so the reads left then
// go to the newest versions the search passed over.
//
// It reads at most maxCompatProbes files, and reports whether it found one.
// The caller marks the versions newer than it that were not read Unchecked
// rather than CompatUnknown (goLineCompat), so that u does not offer a
// version it knows nothing about while the newer ones it read need a newer
// go.
func (a *Adapter) probeGoLines(ctx context.Context, proxy, path string, list []string, limit string) (newest string, found bool) {
	reads := 0
	read := make(map[int]bool)
	probe := func(i int) (fits, known bool) {
		reads++
		read[i] = true
		return a.goLineFits(ctx, proxy, path, list[i], limit)
	}
	inOrder := min(compatProbesInOrder, len(list))
	for i := range inOrder {
		if fits, known := probe(i); fits || !known {
			return list[i], true
		}
	}
	// at is the newest candidate read that fits; len(list) for none.
	at := len(list)
	for lo := inOrder; lo < at && reads < maxCompatProbes && ctx.Err() == nil; {
		mid := (lo + at) / 2
		if fits, _ := probe(mid); fits {
			at = mid
		} else {
			lo = mid + 1
		}
	}
	// The reads left need not wait for each other.
	var passed []int
	for i := inOrder; i < at && reads+len(passed) < maxCompatProbes; i++ {
		if !read[i] {
			passed = append(passed, i)
		}
	}
	fits := make([]bool, len(passed))
	var wg sync.WaitGroup
	for n, i := range passed {
		wg.Go(func() { fits[n], _ = a.goLineFits(ctx, proxy, path, list[i], limit) })
	}
	wg.Wait()
	if n := slices.Index(fits, true); n >= 0 {
		at = passed[n]
	}
	if at == len(list) {
		return "", false
	}
	return list[at], true
}

// goLineFits reads v's go.mod and reports whether its go line does not
// exceed limit; known is false when guget could not read it.
func (a *Adapter) goLineFits(ctx context.Context, proxy, path, v, limit string) (fits, known bool) {
	line, err := a.client.goLine(ctx, proxy, path, v)
	if err != nil {
		return false, false
	}
	return line == "" || !version.IsValid(line) || version.Compare(line, limit) <= 0, true
}

// sameLine reports whether a and b are versions u moves between: one major
// version, and both +incompatible or neither.
func sameLine(a, b string) bool {
	return semver.Major(a) == semver.Major(b) && (semver.Build(a) == "+incompatible") == (semver.Build(b) == "+incompatible")
}

// candidates are the versions u could offer for a requirement on current,
// newest first from wanted: those choose would pick for its major, each
// once the newer ones are left out. Releases come before the prereleases a
// prerelease current may move to.
func candidates(wanted, current string, info *moduleInfo, excluded map[string]bool) []string {
	list := []string{wanted}
	var releases, prereleases []string
	for _, v := range info.versions {
		if v == wanted || excluded[v] || retracted(v, info) != nil || semver.Compare(v, current) <= 0 || !sameLine(v, current) {
			continue
		}
		if semver.Prerelease(v) == "" {
			releases = append(releases, v)
		} else if semver.Prerelease(current) != "" {
			prereleases = append(prereleases, v)
		}
	}
	newestFirst := func(x, y string) int { return semver.Compare(y, x) }
	slices.SortStableFunc(releases, newestFirst)
	slices.SortStableFunc(prereleases, newestFirst)
	return append(append(list, releases...), prereleases...)
}

// picks are Assess's own choices for one requirement (choose): wanted, the
// best version in current's major, and latest, the best of the module
// path. They are not part of the assessment: probeGoLines starts at
// wanted, and projectVersions adds either one to the version list when the list lacks it (a
// pseudo-version from @latest, or the one in use).
type picks struct{ wanted, latest string }

// assessFromInfo fills result's Deprecated from info, and returns choose's
// picks for current.
func assessFromInfo(result *ecosystem.Assessment, current string, info *moduleInfo, excluded map[string]bool, legacy bool) picks {
	var p picks
	p.wanted, p.latest = choose(current, info, excluded, legacy)
	if r := retraction(current, info); r != "" {
		result.Deprecated = r
	} else {
		result.Deprecated = info.deprecated
	}
	return p
}

// choose picks wanted, the best version in current's major, and latest,
// the best version of the module path. Neither is retracted, excluded, or older
// than current. The best is the newest stable release; a prerelease is
// offered only when current is itself a prerelease (a pseudo-version counts
// as a prerelease of its base) and no stable release at least as new as
// current exists, and then it is the newest prerelease. +incompatible
// versions count toward latest only when current is one, the module has
// nothing else, or legacy (legacyLatest). Both fall back to current when
// nothing qualifies.
func choose(current string, info *moduleInfo, excluded map[string]bool, legacy bool) (wanted, latest string) {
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
		if semver.Build(v) == "+incompatible" && !currentIncompatible && hasCompatible && !legacy {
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

// legacyLatest reports whether the go command takes path's +incompatible
// versions as its latest even for a requirement on a compatible version:
// the module has some, and its newest compatible version that is not
// retracted has no go.mod of its own (the proxy serves the go command's
// stand-in, "module path"). A go.mod there means the author moved to
// semantic import paths, and @latest and -u leave +incompatible versions
// out (golang.org/issue/34165). A go.mod that cannot be fetched counts as
// one.
func (a *Adapter) legacyLatest(ctx context.Context, proxy, path string, info *moduleInfo) bool {
	compatible, incompatible := "", false
	for _, v := range info.versions {
		switch {
		case semver.Build(v) == "+incompatible":
			incompatible = true
		case retracted(v, info) == nil && (compatible == "" || semver.Compare(v, compatible) > 0):
			compatible = v
		}
	}
	if !incompatible || compatible == "" {
		return false
	}
	body, err := a.client.versionFile(ctx, proxy, path, compatible, "mod")
	return err == nil && string(body) == "module "+modfile.AutoQuote(path)+"\n"
}

// pseudoUpgrade applies the go command's last resort for a module at a
// pseudo-version that no tagged version reaches: `go get -u` and `go list
// -m -u` then offer what the proxy's @latest names, when it is newer and
// neither retracted nor excluded. That is usually a newer pseudo-version.
func (a *Adapter) pseudoUpgrade(ctx context.Context, p *picks, proxy, path, current string, info *moduleInfo, excluded map[string]bool) {
	if !module.IsPseudoVersion(current) || p.latest != current {
		return
	}
	v, err := a.client.latestOf(ctx, proxy, path)
	if err != nil || !semver.IsValid(v) || semver.Compare(v, current) <= 0 || excluded[v] || retracted(v, info) != nil ||
		module.CheckPathMajor(v, pathMajor(path)) != nil {
		return
	}
	p.latest = v
	if semver.Major(v) == semver.Major(current) && semver.Build(v) == semver.Build(current) {
		p.wanted = v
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
// batch, and returns a func that waits for the answer and fills it in.
// Other module paths stay on this machine, and their rows say they were
// not checked. served[i][j] is the proxy that answered for the dependency,
// or "" (and nil when none has yet).
func (a *Adapter) assessAdvisories(ctx context.Context, projects []ecosystem.Project, out [][]ecosystem.Assessment, served [][]string) func() {
	type ref struct{ i, j int }
	index := map[osv.Query]int{}
	var queries []osv.Query
	var refs [][]ref
	for i, project := range projects {
		for j, dep := range project.Dependencies {
			servedBy := ""
			if served != nil {
				servedBy = served[i][j]
			}
			if why := a.uncheckedReason(dep, servedBy); why != "" {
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
		return func() {}
	}
	var found [][]ecosystem.Advisory
	var err error
	done := make(chan struct{})
	go func() {
		defer close(done)
		found, err = a.osv.Advisories(ctx, queries, compareOSV)
	}()
	return func() {
		<-done
		for at, rs := range refs {
			for _, r := range rs {
				if err != nil {
					out[r.i][r.j].AdvisoryErr = err.Error()
					continue
				}
				out[r.i][r.j].Advisories = goAdvisories(found[at])
			}
		}
	}
}

// goAdvisories is OSV's advisories with Go's spelling of the fixed version,
// which OSV writes without the leading "v".
func goAdvisories(found []ecosystem.Advisory) []ecosystem.Advisory {
	out := make([]ecosystem.Advisory, len(found))
	for i, adv := range found {
		if adv.Fixed != "" && !strings.HasPrefix(adv.Fixed, "v") {
			adv.Fixed = "v" + adv.Fixed
		}
		out[i] = adv
	}
	return out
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

// advisoryReasonKnown reports whether uncheckedReason(dep, servedBy) is the
// same whichever proxy of its route answers for dep, or none does.
func (a *Adapter) advisoryReasonKnown(dep ecosystem.Dependency) bool {
	why := a.uncheckedReason(dep, "")
	for _, spec := range a.env.route(dep.Name).proxies {
		if spec.isProxy() && a.uncheckedReason(dep, spec.url) != why {
			return false
		}
	}
	return true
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
