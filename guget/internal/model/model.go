// Package model is guget's one package-row model: the rows the TUI's list
// and the CLI's reports are written against, built from what the ecosystem
// adapters report (projects, their dependencies, and assessments). It also
// owns the single status precedence, the sort, and the list filter. It does
// no I/O and imports neither the TUI nor the CLI.
package model

import (
	"slices"
	"strings"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/updates"
)

// Workspace is every loaded project the rows are built from.
type Workspace struct {
	Projects []*Project
}

// Project is one adapter's project and what is known about its
// dependencies.
type Project struct {
	ecosystem.Project
	Adapter ecosystem.Adapter
	// Assessments[i] describes Dependencies[i]; shorter while the
	// assessment is still on its way.
	Assessments []ecosystem.Assessment
	// Stale[i] marks an assessment carried from an earlier load that does
	// not fit the dependency any more; its row is loading until the new
	// one arrives. Nil when every assessment is current.
	Stale []bool
	// InstalledAdvisories[i] are the advisories of the version dependency
	// i's lockfile still has while the manifest asks for a newer one; the
	// assessment then describes the requested version. Nil when no
	// lockfile is behind.
	InstalledAdvisories [][]ecosystem.Advisory
	// Held[i] is one more than the status-sort rank dependency i's row
	// keeps while its new assessment loads; zero holds nothing.
	Held []int
	// Policy is the update-target policy the project was loaded under.
	// Empty uses the policy Build is given.
	Policy updates.Policy
}

// assessment is dependency i's current assessment, or nil while it loads
// or after its declaration changed.
func (p *Project) assessment(i int) *ecosystem.Assessment {
	if i < len(p.Assessments) && (i >= len(p.Stale) || !p.Stale[i]) {
		return &p.Assessments[i]
	}
	return nil
}

// Ref is one declaration of a package: a project and the index of the
// dependency in it.
type Ref struct {
	Project *Project
	Dep     int
}

// Dependency is the declaration the reference points at.
func (r Ref) Dependency() ecosystem.Dependency { return r.Project.Dependencies[r.Dep] }

// Assessment is the reference's current assessment, or nil while it loads
// or after its declaration changed.
func (r Ref) Assessment() *ecosystem.Assessment { return r.Project.assessment(r.Dep) }

// State is how far a row's assessment got.
type State int

const (
	// Assessed: every reference has an answer and the versions are known.
	Assessed State = iota
	// Loading: a reference with a registry to ask has no assessment yet.
	Loading
	// Failed: the registry could not answer for a reference (Problem).
	Failed
	// Unchecked: nothing about the package can be checked (Unchecked says
	// why): vendored files that name no version, or whose folder names no
	// package.
	Unchecked
	// NoCommonVersion: the references' version lists share no version, or
	// the registry listed none (a build with no repositories).
	NoCommonVersion
	// Local: there is no registry to ask, as for a workspace member, a
	// path, or a git dependency.
	Local
)

// Unusable is an installed version a project's platforms cannot use.
type Unusable struct {
	Version string
	Project string // the project's manifest
}

// Blocker is a package whose own update must come first: the update this
// row offers requires at least Minimum of it, and the workspace asks for
// Requested.
type Blocker struct {
	Name, Requested, Minimum string
}

// Row is one package in a list: one dependency of a project, or in All
// Projects every declaration of the package by name.
type Row struct {
	Ecosystem ecosystem.ID
	Name      string
	// Refs are the declarations the row stands for, in workspace order.
	Refs []Ref
	// Dep is the first reference's declaration.
	Dep ecosystem.Dependency
	// Assessment is the first reference's assessment; nil while it loads.
	Assessment *ecosystem.Assessment
	// Source is the Source column: the adapter's short name for a public
	// registry, the host, "vendored", or "-" with no registry.
	Source string

	// Current is the version the row is at: the installed version, or the
	// requested version when the lockfile is behind. For several
	// references it is the oldest, and Newest the newest; Diverged reports
	// that they differ.
	Current, Newest string
	Diverged        bool
	// LockBehind reports that a lockfile resolves an older version than
	// its manifest asks for: the row describes the requested version.
	LockBehind bool

	// Offer is updates.Choose's result over the references; zero until
	// the first assessment answers.
	Offer updates.Offer
	// Target is the Available column's first version: the policy's
	// candidate when it is not older than Current.
	Target string
	// Update is what u writes: Offer.Update, when the row has a version
	// to compare.
	Update string
	// Stable is what a writes when it is newer than both Current and
	// Target: outside the spec, or past what the platforms can use.
	Stable string

	State State
	// Problem is the registry's error when State is Failed.
	Problem string
	// Unchecked says why nothing is known about a vendored library. It
	// can be set while the row still loads.
	Unchecked string

	// Advisories are those of the versions the references describe, and
	// InstalledAdvisories those of the versions still in a lockfile that
	// is behind.
	Advisories, InstalledAdvisories []ecosystem.Advisory
	Deprecated                      string
	Unusable                        []Unusable
	// Blockers are the packages Update waits for (the [deps] tag). No
	// adapter reports them yet.
	Blockers []Blocker
	// CurrentPublished and TargetPublished are when Current and the
	// newest offered version were published; zero when unknown. The
	// Current and Available sorts use them.
	CurrentPublished, TargetPublished time.Time
	// Held is one more than the status-sort rank the row keeps while it
	// loads; zero when it sorts by its own status.
	Held int
}

// Versioning is the version rules of the row's ecosystem.
func (r *Row) Versioning() ecosystem.Versioning { return r.Refs[0].Project.Adapter.Versioning() }

// ReadOnly reports whether guget cannot edit the row's declaration.
func (r *Row) ReadOnly() bool { return !r.Dep.Edit.Supported }

// Vulnerable reports whether an advisory of the row is a vulnerability
// rather than informational, such as an unmaintained crate.
func (r *Row) Vulnerable() bool { return VulnerabilityCount(r.Advisories) > 0 }

// OffersUpdate reports whether u or a has a version to write that the row
// counts as an update: a latest version that only passes the spec does,
// one the project's platforms cannot use does not unless u also has one.
func (r *Row) OffersUpdate() bool {
	return r.Update != "" || (r.Stable != "" && r.Offer.LatestCompat != ecosystem.Incompatible)
}

// UpdateTo is what u writes, or with stable what a writes: empty when that
// version is not newer than Current.
func (r *Row) UpdateTo(stable bool) string {
	target := r.Update
	if stable && r.Stable != "" {
		target = r.Stable
	}
	if target == "" || (r.Current != "" && !ecosystem.Newer(r.Versioning(), target, r.Current)) {
		return ""
	}
	return target
}

// VulnerabilityCount counts the advisories that are vulnerabilities,
// leaving out informational ones such as an unmaintained crate.
func VulnerabilityCount(advisories []ecosystem.Advisory) int {
	n := 0
	for _, a := range advisories {
		if a.Vulnerability() {
			n++
		}
	}
	return n
}

// View selects the rows Build makes.
type View struct {
	// Project gives one row per dependency of that project. Nil is All
	// Projects: the declarations of one package, by name, are one row.
	Project *Project
	// Ecosystem keeps only that ecosystem's rows; empty keeps every one.
	Ecosystem ecosystem.ID
}

// Build makes the rows of view, in workspace order. policy is the
// update-target policy for projects that name none. In All Projects the
// declarations of a package in one ecosystem are one row, except vendored
// files, which are each project's own.
func Build(ws *Workspace, view View, policy updates.Policy) []Row {
	if view.Project != nil {
		p := view.Project
		if view.Ecosystem != "" && p.Ecosystem != view.Ecosystem {
			return nil
		}
		rows := make([]Row, 0, len(p.Dependencies))
		for i := range p.Dependencies {
			rows = append(rows, NewRow([]Ref{{p, i}}, policy))
		}
		return rows
	}
	var groups [][]Ref
	index := make(map[string]int)
	for _, p := range ws.Projects {
		if view.Ecosystem != "" && p.Ecosystem != view.Ecosystem {
			continue
		}
		for i, dep := range p.Dependencies {
			ref := Ref{p, i}
			if dep.Role == ecosystem.RoleVendored {
				groups = append(groups, []Ref{ref})
				continue
			}
			key := string(p.Ecosystem) + "\x00" + nameKey(p.Ecosystem, dep.Name)
			if at, ok := index[key]; ok {
				groups[at] = append(groups[at], ref)
				continue
			}
			index[key] = len(groups)
			groups = append(groups, []Ref{ref})
		}
	}
	rows := make([]Row, 0, len(groups))
	for _, refs := range groups {
		rows = append(rows, NewRow(refs, policy))
	}
	return rows
}

// nameKey is how the ecosystem tells package names apart: NuGet IDs ignore
// case, and Python names also treat -, _, and . alike (PEP 503).
func nameKey(id ecosystem.ID, name string) string {
	switch id {
	case ecosystem.NuGet:
		return strings.ToLower(name)
	case ecosystem.PyPI:
		return strings.NewReplacer("_", "-", ".", "-").Replace(strings.ToLower(name))
	}
	return name
}

// refVersion is one reference's place: the version it is at and the floor
// it gives updates.Choose.
type refVersion struct {
	current string
	behind  bool
	floor   updates.Floor
}

func versionOf(dep ecosystem.Dependency, v ecosystem.Versioning) refVersion {
	floor := updates.Floor{Version: dep.Resolved, Spec: dep.EffectiveSpec, Pinned: dep.Pinned}
	if dep.Role == ecosystem.RoleVendored {
		// The files are the version, and no spec limits a move.
		floor.Spec = ""
	}
	r := refVersion{current: dep.Resolved}
	if requested, behind := LockBehind(dep, v); behind {
		r.behind, r.current = true, requested
	} else if r.current == "" && dep.Role != ecosystem.RoleVendored {
		r.current = v.Floor(dep.EffectiveSpec)
	}
	floor.Version = r.current
	r.floor = floor
	return r
}

// NewRow builds the row for refs, the declarations of one package; refs
// must not be empty. The first reference's project gives the ecosystem,
// the adapter, and the policy (or policy when it names none).
func NewRow(refs []Ref, policy updates.Policy) Row {
	first := refs[0].Project
	if first.Policy != "" {
		policy = first.Policy
	}
	adapter := first.Adapter
	v := adapter.Versioning()
	dep := refs[0].Dependency()
	r := Row{
		Ecosystem:  first.Ecosystem,
		Name:       dep.Name,
		Refs:       refs,
		Dep:        dep,
		Assessment: refs[0].Assessment(),
		Source:     SourceLabel(adapter, dep),
	}

	var floors []updates.Floor
	var assessed []*ecosystem.Assessment
	var firstCurrent string
	allSpecless := true
	for i, ref := range refs {
		d := ref.Dependency()
		rv := versionOf(d, v)
		floors = append(floors, rv.floor)
		allSpecless = allSpecless && rv.floor.Spec == ""
		if i == 0 {
			firstCurrent = rv.current
		} else if !sameVersion(v, rv.current, firstCurrent) {
			r.Diverged = true
		}
		if rv.current != "" {
			if r.Current == "" || ecosystem.Newer(v, r.Current, rv.current) {
				r.Current = rv.current
			}
			if r.Newest == "" || ecosystem.Newer(v, rv.current, r.Newest) {
				r.Newest = rv.current
			}
		}
		if rv.behind {
			r.LockBehind = true
			if ia := ref.Project.InstalledAdvisories; ref.Dep < len(ia) {
				r.InstalledAdvisories = appendAdvisories(r.InstalledAdvisories, ia[ref.Dep])
			}
		}
		if d.Role == ecosystem.RoleVendored && d.Resolved == "" {
			r.Unchecked = "No file names its version, so Guget cannot compare it."
		}

		a := ref.Assessment()
		switch {
		case a == nil && d.Source != "":
			r.State = Loading
			if r.Held == 0 && ref.Dep < len(ref.Project.Held) {
				r.Held = ref.Project.Held[ref.Dep]
			}
		case a == nil:
		case a.Err != "" && d.Role == ecosystem.RoleVendored:
			// A folder name is only a guess at the package; failing to
			// find it is not an error in the workspace.
			r.Unchecked = "No npm package is named " + d.Name + ", so Guget cannot check it."
		case a.Err != "":
			if r.Problem == "" {
				r.Problem = a.Err
			}
		default:
			assessed = append(assessed, a)
			r.Advisories = appendAdvisories(r.Advisories, a.Advisories)
			if r.Deprecated == "" {
				r.Deprecated = a.Deprecated
			}
			if rv.current != "" {
				if pv, ok := findVersion(v, a.Versions, rv.current); ok && pv.Compat == ecosystem.Incompatible {
					r.Unusable = append(r.Unusable, Unusable{Version: rv.current, Project: ref.Project.Manifest})
				}
			}
		}
	}
	slices.SortStableFunc(r.Unusable, func(a, b Unusable) int { return strings.Compare(a.Project, b.Project) })
	switch {
	case r.State == Loading:
	case r.Problem != "":
		r.State = Failed
	case r.Unchecked != "":
		r.State = Unchecked
	case len(assessed) == 0:
		r.State = Local
	}
	head := r.Assessment
	if head != nil && head.Err == "" && head.Source != "" {
		r.Source = SourceLabel(adapter, ecosystem.Dependency{Source: head.Source})
	}
	if len(assessed) == 0 || head == nil || head.Err != "" {
		// Only Current is known while the first assessment is missing or
		// failed; later ones that are missing or failed are left out.
		return r
	}

	versions := commonVersions(v, assessed)
	r.Offer = updates.Choose(updates.Input{
		V:           v,
		Versions:    versions,
		Floors:      floors,
		PastSpec:    adapter.Info().UpdatePastSpec,
		Recommended: recommendedOf(v, assessed),
	}, policy)
	if r.Offer.NoCommonVersion && r.State == Assessed {
		r.State = NoCommonVersion
		if !slices.ContainsFunc(refs, func(ref Ref) bool { return ref.Dependency().Source != "" }) {
			// An empty answer for a package with no registry.
			r.State = Local
		}
	}
	r.CurrentPublished = publishedOf(v, versions, r.Current)
	if r.Current == "" && allSpecless {
		// Nothing to compare: vendored files that name no version, or a
		// declaration whose version comes from elsewhere (a BOM).
		return r
	}
	if c := r.Offer.Candidate; c != "" && (r.Current == "" || !ecosystem.Newer(v, r.Current, c)) {
		r.Target = c
	}
	if r.Current != "" {
		// A spec with no version of its own ("*") has nothing to be newer
		// than.
		r.Update = r.Offer.Update
	}
	best := r.Current
	if r.Target != "" && (best == "" || ecosystem.Newer(v, r.Target, best)) {
		best = r.Target
	}
	// a writes the latest when it is newer still: outside the spec's
	// range, or past what the project's platforms can use. Under the
	// stable policy u already writes it.
	if l := r.Offer.LatestUpdate; l != "" && best != "" && ecosystem.Newer(v, l, best) {
		r.Stable = l
	}
	switch {
	case r.Stable != "":
		r.TargetPublished = publishedOf(v, versions, r.Stable)
	case r.Target != "":
		r.TargetPublished = publishedOf(v, versions, r.Target)
	case r.Offer.Latest != "":
		r.TargetPublished = publishedOf(v, versions, r.Offer.Latest)
	}
	return r
}

func sameVersion(v ecosystem.Versioning, a, b string) bool {
	if a == b {
		return true
	}
	c, ok := v.Compare(a, b)
	return ok && c == 0
}

func publishedOf(v ecosystem.Versioning, versions []ecosystem.PublishedVersion, version string) time.Time {
	if version == "" {
		return time.Time{}
	}
	pv, _ := findVersion(v, versions, version)
	return pv.Published
}

// appendAdvisories adds the advisories to list that it does not have yet.
func appendAdvisories(list, add []ecosystem.Advisory) []ecosystem.Advisory {
	for _, a := range add {
		if !slices.ContainsFunc(list, func(b ecosystem.Advisory) bool {
			return a.ID == b.ID && a.Title == b.Title && a.URL == b.URL && a.Range == b.Range
		}) {
			list = append(list, a)
		}
	}
	return list
}
