package model

import (
	"cmp"
	"net/url"
	"slices"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/updates"
)

// LockBehind reports whether dep's lockfile resolves an older version than
// its manifest now asks for, and that requested version: the one the next
// lockfile update installs at the least. An update guget wrote and an edit
// made elsewhere look the same here.
func LockBehind(dep ecosystem.Dependency, v ecosystem.Versioning) (requested string, behind bool) {
	if dep.Role == ecosystem.RoleVendored || dep.Resolved == "" {
		return "", false // vendored files are the version
	}
	floor := v.Floor(dep.EffectiveSpec)
	if floor == "" || !ecosystem.Newer(v, floor, dep.Resolved) {
		return "", false
	}
	return floor, true
}

// FromRegistry reports whether dep comes from a registry, named in Source
// or not.
func FromRegistry(dep ecosystem.Dependency) bool { return dep.Source != "" || dep.Remote }

// SourceLabel is the Source column: the name the configuration gives the
// source, the adapter's short name for a public registry, or the host.
func SourceLabel(adapter ecosystem.Adapter, dep ecosystem.Dependency) string {
	switch {
	case dep.Role == ecosystem.RoleVendored:
		return "vendored"
	case dep.Source == "":
		// No registry: a workspace member, a path, or a git repository.
		return "-"
	case dep.SourceName != "":
		// The name the configuration gives the source (a NuGet source key).
		return dep.SourceName
	}
	if u, err := url.Parse(dep.Source); err == nil && u.Host != "" {
		if adapter != nil {
			if label, ok := adapter.Info().Registries[u.Host]; ok {
				return label
			}
		}
		return u.Host
	}
	return dep.Source
}

// registryHost is the host of a registry URL, or the URL itself when it
// has none.
func registryHost(source string) string {
	if u, err := url.Parse(source); err == nil && u.Host != "" {
		return u.Host
	}
	return source
}

// commonVersions is the version list Choose works over for a row's
// assessments, newest first: the one list, or for several the versions
// every list has, Unlisted when any list says so, with the worst
// compatibility of any project and the first Reason any list gives; a
// Dropped version's reason goes with that level only.
// Missing and failed assessments are left out.
func commonVersions(v ecosystem.Versioning, assessments []*ecosystem.Assessment) []ecosystem.PublishedVersion {
	var lists [][]ecosystem.PublishedVersion
	for _, a := range assessments {
		if a == nil || a.Err != "" {
			continue
		}
		if len(lists) > 0 && sameList(lists[0], a.Versions) {
			continue // adapters share one list between projects
		}
		lists = append(lists, a.Versions)
	}
	if len(lists) <= 1 {
		if len(lists) == 0 {
			return nil
		}
		return lists[0]
	}
	// Each list in one pass: a package can have thousands of releases, and
	// hundreds of projects.
	out, dropped := slices.Clone(lists[0]), make([]bool, len(lists[0]))
	for _, other := range lists[1:] {
		// By spelling, unless the version is at the same place, as it mostly
		// is in lists of one registry.
		var spelled map[string]int
		for i := range out {
			if dropped[i] {
				continue
			}
			pv := &out[i]
			var match *ecosystem.PublishedVersion
			if i < len(other) && other[i].Version == pv.Version && (i == 0 || other[i-1].Version != pv.Version) {
				match = &other[i]
			} else {
				if spelled == nil {
					spelled = make(map[string]int, len(other))
					for j := len(other) - 1; j >= 0; j-- {
						spelled[other[j].Version] = j // the first of a repeated spelling
					}
				}
				if j, ok := spelled[pv.Version]; ok {
					match = &other[j]
				} else if found, ok := findVersion(v, other, pv.Version); ok {
					match = &found
				} else {
					dropped[i] = true
					continue
				}
			}
			pv.Unlisted = pv.Unlisted || match.Unlisted
			compat := worseCompat(pv.Compat, match.Compat)
			switch {
			case compat != pv.Compat && pv.Compat == ecosystem.Dropped:
				pv.Reason = match.Reason // the worse level's own
			case pv.Reason == "" && (match.Compat != ecosystem.Dropped || compat == ecosystem.Dropped):
				pv.Reason = match.Reason
			}
			pv.Compat = compat
			if pv.Compat == ecosystem.Dropped && len(match.DroppedFor) > 0 {
				pv.DroppedFor = unionSorted(pv.DroppedFor, match.DroppedFor)
			}
		}
	}
	kept := out[:0]
	for i, pv := range out {
		if !dropped[i] {
			kept = append(kept, pv)
		}
	}
	return kept
}

// EveryVersion is every version one of lists has, newest first, for adding a
// package to several projects: each list is what one project's registries have,
// judged for it. A version is as usable as the project that takes it worst can
// use it, and Incompatible when a list lacks it. reason is why the project of
// list i cannot use its pv, nil when the list lacks it; a reason all of them
// share stays as it is.
func EveryVersion(v ecosystem.Versioning, lists [][]ecosystem.PublishedVersion, reason func(i int, pv *ecosystem.PublishedVersion) string) []ecosystem.PublishedVersion {
	if len(lists) == 1 {
		return lists[0]
	}
	out := slices.Clone(lists[0])
	at := make(map[string]int, len(out))
	for i, pv := range out {
		at[pv.Version] = i
	}
	// in[i][j] is where lists[j] has out[i].
	in := make([][]*ecosystem.PublishedVersion, len(out))
	for i := range out {
		in[i] = make([]*ecosystem.PublishedVersion, len(lists))
	}
	for j, list := range lists {
		for k := range list {
			i, ok := at[list[k].Version]
			if !ok {
				i = slices.IndexFunc(out, func(pv ecosystem.PublishedVersion) bool { return sameVersion(v, pv.Version, list[k].Version) })
			}
			if i < 0 {
				i = len(out)
				out, in = append(out, list[k]), append(in, make([]*ecosystem.PublishedVersion, len(lists)))
			}
			at[list[k].Version] = i
			if in[i][j] == nil {
				in[i][j] = &list[k]
			}
		}
	}
	for i := range out {
		mergeEverywhere(&out[i], in[i], reason)
	}
	if len(out) > len(lists[0]) {
		slices.SortStableFunc(out, func(a, b ecosystem.PublishedVersion) int {
			c, _ := v.Compare(b.Version, a.Version)
			return c
		})
	}
	return out
}

// mergeEverywhere makes pv what all of in, the same version in each list, are
// together.
func mergeEverywhere(pv *ecosystem.PublishedVersion, in []*ecosystem.PublishedVersion, reason func(int, *ecosystem.PublishedVersion) string) {
	compat := func(p *ecosystem.PublishedVersion) ecosystem.Compatibility {
		if p == nil {
			return ecosystem.Incompatible
		}
		return p.Compat
	}
	worst := compat(in[0])
	for _, p := range in[1:] {
		worst = worseCompat(worst, compat(p))
	}
	first, shared, warns := -1, true, true
	var advisories []ecosystem.Advisory
	for i, p := range in {
		if p != nil {
			pv.Unlisted = pv.Unlisted || p.Unlisted
			pv.Deprecated = cmp.Or(pv.Deprecated, p.Deprecated)
			advisories = appendAdvisories(advisories, p.Advisories)
		}
		if compat(p) == worst {
			warns = warns && p != nil && p.WarnOnly
			if first < 0 {
				first = i
			}
		}
		shared = shared && p != nil && in[0] != nil && p.Compat == in[0].Compat && p.Reason == in[0].Reason
	}
	pv.Compat, pv.WarnOnly, pv.Advisories = worst, worst == ecosystem.Incompatible && warns, advisories
	if !shared {
		pv.Reason = ""
		if worst.Disqualifies() || worst == ecosystem.Dropped {
			pv.Reason = reason(first, in[first])
		}
	}
}

// unionSorted is a and b's members, sorted, in a new slice.
func unionSorted(a, b []string) []string {
	out := slices.Concat(a, b)
	slices.Sort(out)
	return slices.Compact(out)
}

func sameList(a, b []ecosystem.PublishedVersion) bool {
	return len(a) == len(b) && (len(a) == 0 || &a[0] == &b[0])
}

// findVersion finds version in list, by the ecosystem's equality where it
// can compare them and by spelling otherwise.
func findVersion(v ecosystem.Versioning, list []ecosystem.PublishedVersion, version string) (ecosystem.PublishedVersion, bool) {
	for i := range list {
		if list[i].Version == version {
			return list[i], true
		}
	}
	for i := range list {
		if c, ok := v.Compare(list[i].Version, version); ok && c == 0 {
			return list[i], true
		}
	}
	return ecosystem.PublishedVersion{}, false
}

// worseCompat is the less usable of two compatibilities; unknown counts as
// compatible, and unchecked as worse than fallback.
func worseCompat(a, b ecosystem.Compatibility) ecosystem.Compatibility {
	rank := func(c ecosystem.Compatibility) int {
		switch c {
		case ecosystem.Incompatible:
			return 5
		case ecosystem.Unchecked:
			return 4
		case ecosystem.Dropped:
			return 3
		case ecosystem.Fallback:
			return 2
		case ecosystem.Compatible:
			return 1
		}
		return 0
	}
	if rank(b) > rank(a) {
		return b
	}
	return a
}

// recommendedOf is the oldest of the assessments' Recommended pointers, so
// a merged row's latest is one every project's registry recommends.
func recommendedOf(v ecosystem.Versioning, assessments []*ecosystem.Assessment) string {
	out := ""
	for _, a := range assessments {
		if a == nil || a.Err != "" || a.Recommended == "" {
			continue
		}
		if out == "" || ecosystem.Newer(v, out, a.Recommended) {
			out = a.Recommended
		}
	}
	return out
}

// ChooseAdd is the version of a package policy picks for a new declaration
// in projects of one ecosystem, as NewRow picks an update for one they
// have: each assessment is what one project's registries list for the
// package, judged for that project. limited, when not nil, reports that a
// project's other declarations keep it below a version
// (ecosystem.AddLimiter), which the compatible policies then leave out. A
// deprecated version is the choice only where no other one is.
func ChooseAdd(adapter ecosystem.Adapter, assessments []*ecosystem.Assessment, policy updates.Policy, limited func(version string) bool) updates.Offer {
	v := adapter.Versioning()
	versions, recommended := commonVersions(v, assessments), recommendedOf(v, assessments)
	in := updates.Input{
		V:           v,
		Versions:    versions,
		PastSpec:    adapter.Info().UpdatePastSpec,
		Recommended: recommended,
		Companion:   limited,
		// A package with no final release whose registry still names the
		// version a new install gets, as go get and npm install take it.
		Prereleases: recommended != "" && v.Prerelease(recommended) && !slices.ContainsFunc(versions, func(pv ecosystem.PublishedVersion) bool {
			return !pv.Unlisted && !v.Prerelease(pv.Version)
		}),
	}
	live := in
	live.Versions = slices.DeleteFunc(slices.Clone(versions), func(pv ecosystem.PublishedVersion) bool { return pv.Deprecated != "" })
	if len(live.Versions) < len(versions) {
		if offer := updates.Choose(live, policy); offer.Update != "" {
			return offer
		}
	}
	return updates.Choose(in, policy)
}
