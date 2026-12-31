// Package model is guget's one package-row model: the rows the TUI's list
// and the CLI's reports are written against, built from what the ecosystem
// adapters report (projects, their dependencies, and assessments). It also
// owns the single status precedence, the sort, and the list filter. It does
// no I/O and imports neither the TUI nor the CLI.
package model

import (
	"cmp"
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
	// made are the moves an update already made here when it settles again.
	made *ecosystem.Moves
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
	// Reason is the adapter's reason the project cannot use Version
	// (PublishedVersion.Reason); empty when it gives none.
	Reason string
}

// Blocker is a package whose own update must come first: the update this
// row offers requires at least Minimum of it (with ">=" or ">" before it),
// and Project's declaration asks for Requested.
type Blocker struct {
	Name, Requested, Minimum string
	// Limit says what Name's declaration allows of the package that would
	// move, when it caps the update and no version of Name is known to
	// allow more (ecosystem.Blocker.Limit); Minimum is then empty.
	Limit string
	// Asks is set when it is the package that would move whose version, Asks,
	// allows Name only as Limit says, and Name is at Requested, past that.
	Asks string
	// Ceiling is the version u stops Name at, when Minimum is above it
	// (ecosystem.Blocker.Ceiling): updating Name first with u cannot help.
	Ceiling string
	// Lack is what the sources have of Name, which Project does not reference,
	// when that does not meet Minimum (ecosystem.Blocker.Lack).
	Lack string
	// Project is the manifest of the project whose declaration must move.
	Project string
	// Stays reports a project that builds against the one moving and
	// keeps Name, the package that would move, at Requested (SettleBulk):
	// Project is that project, and the move would leave it below what it
	// gets through the reference.
	Stays bool
	// Shares reports that the package that would move takes its version
	// from the same definition as Name, and no newer version is known to
	// fit both (SettleShared).
	Shares bool
}

// OwnPin reports whether the limit is another declaration of the package
// that would move: its own range, in this project or one that resolves
// with it.
func (b Blocker) OwnPin() bool { return b.Limit != "" && b.Limit == b.Name+" "+b.Requested }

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
	// to compare. For a row whose references each have their own target
	// (RefUpdates), it is the newest of those.
	Update string
	// RefUpdates is set when u moves the references to different
	// versions: their projects' platforms or specs differ, so no one
	// version is the newest every one of them can use (a test project on
	// an older target framework). RefUpdates[i] is Refs[i]'s own target,
	// what u writes into it, or "" when it has none. UpdateChange is then
	// the largest of their moves and UpdateCompat the worst of their
	// compatibilities. Nil when every reference gets Update.
	RefUpdates   []string
	UpdateChange ecosystem.Change
	UpdateCompat ecosystem.Compatibility
	// PastHold is what u offers past a hold (ecosystem.Dependency.Held)
	// when nothing newer is inside it: the version u would take without
	// the hold (Offer.Unheld). u asks before it writes it, as for a pin,
	// and the rewrite keeps the hold's form. PastHoldChange is its size.
	// Empty while Update is set.
	PastHold       string
	PastHoldChange ecosystem.Change
	// Stable is the latest stable version when it is newer than both Current and
	// Target: outside the spec, or past what the platforms can use.
	Stable string
	// StableReason is the adapter's reason the project's platforms
	// cannot use Stable (PublishedVersion.Reason), when it gives one.
	StableReason string
	// Withheld is the newest version, newer than Stable and what u
	// writes, that the adapter keeps from both with a reason
	// (PublishedVersion.Reason on an Unlisted version), such as another
	// build flavour of a Maven artifact; WithheldReason is that reason.
	// Empty when there is none.
	Withheld, WithheldReason string
	// Unserved is the newest version, newer than everything the row's
	// source lists, that another registry has and the source does not
	// serve yet; its Version is empty when there is none.
	Unserved ecosystem.UnservedVersion
	// Unanswered are the sources that failed for some reference while
	// another source answered, each once: a newer version only they have
	// would not be known.
	Unanswered []ecosystem.SourceProblem

	State State
	// Problem is the registry's error when State is Failed.
	Problem string
	// Unchecked says why nothing is known about a vendored library. It
	// can be set while the row still loads.
	Unchecked string
	// Unlisted is the version in use when no source lists it and every
	// listed version is older, such as a typo'd 99.0.0: nothing says the
	// row is current, so its status is unchecked (?), not current.
	Unlisted string

	// Advisories are those of the versions the references describe, and
	// InstalledAdvisories those of the versions still in a lockfile that
	// is behind.
	Advisories, InstalledAdvisories []ecosystem.Advisory
	Deprecated                      string
	Unusable                        []Unusable
	// InstalledWarnings are installed versions the projects' platforms do
	// not meet but the package manager only warns about
	// (PublishedVersion.WarnOnly): they keep the row's status.
	InstalledWarnings []Unusable
	// InstalledDropped are installed versions that stopped building for
	// their project's platform (ecosystem.Dropped), which restore accepts:
	// they keep the row's status.
	InstalledDropped []Unusable
	// Blockers are the packages Update waits for (the [deps] tag), from
	// an adapter that implements ecosystem.UpdateBlockers, for every
	// project whose version of the package the update changes.
	Blockers []Blocker
	// Limits are what keeps Update below the version it would be without
	// them (Offer.Capped): another installed package allows only older
	// versions, and no version of it allows more (Blocker.Limit), from an
	// adapter that implements ecosystem.UpdateLimiter, or u itself stops
	// another package below what the version needs (Blocker.Ceiling), from
	// an ecosystem.CompanionLimiter. u takes the newest version they allow.
	Limits []Blocker
	// CurrentPublished and TargetPublished are when Current and the
	// newest offered version were published; zero when unknown. The
	// Current and Available sorts use them.
	CurrentPublished, TargetPublished time.Time
	// Apart is the first, by precedence, of the statuses the declarations have
	// in their own projects, for a merged row whose version lists share no
	// version to judge them by (apart). Zero for any other row.
	Apart Status
	// Unsure are the declarations whose own sources do not say whether they
	// are current, in the order of Refs.
	Unsure []Unsure
	// HeldBack is set for a row with an update of its own that is not
	// written, as another package or project keeps it from every version it
	// could take (Settled). Stable is set then.
	HeldBack bool
	// Held is one more than the status-sort rank the row keeps while it
	// loads; zero when it sorts by its own status.
	Held int
}

// Versioning is the version rules of the row's ecosystem.
func (r *Row) Versioning() ecosystem.Versioning { return r.Refs[0].Project.Adapter.Versioning() }

// ReadOnly reports whether guget cannot edit any of the row's declarations.
func (r *Row) ReadOnly() bool {
	return !r.Dep.Edit.Supported && !slices.ContainsFunc(r.Refs, func(ref Ref) bool { return ref.Dependency().Edit.Supported })
}

// Vulnerable reports whether an advisory of the row is a vulnerability
// rather than informational, such as an unmaintained crate.
func (r *Row) Vulnerable() bool { return VulnerabilityCount(r.Advisories) > 0 }

// OffersUpdate reports whether the row has a newer version that counts as
// an update: u's does, and so does a latest stable one that only passes the
// spec;
// one the project's platforms cannot use does not unless u also has one.
func (r *Row) OffersUpdate() bool {
	return r.Update != "" || (r.Stable != "" && !r.Offer.LatestCompat.NotOffered())
}

// StableUnusable reports whether Stable is one the project's platforms cannot
// use: the TUI then says that v shows the versions they can, instead of
// naming it.
func (r *Row) StableUnusable() bool {
	return r.Stable != "" && r.Offer.LatestCompat.NotOffered()
}

// StableDropped reports whether Stable stopped building for the project's
// platform (ecosystem.Dropped); StableReason says so.
func (r *Row) StableDropped() bool {
	return r.Stable != "" && r.Offer.LatestCompat == ecosystem.Dropped
}

// UpdateTo is what u writes: empty when that version is not newer than
// Current.
func (r *Row) UpdateTo() string {
	if r.Update == "" || (r.Current != "" && !ecosystem.Newer(r.Versioning(), r.Update, r.Current)) {
		return ""
	}
	return r.Update
}

// UpdatePastHolds is what u writes when holds do not limit it (the CLI's
// --include-pinned): the version u would take without them
// (Offer.Unheld), else UpdateTo().
func (r *Row) UpdatePastHolds() string {
	if u := r.Offer.Unheld; u != "" && r.Current != "" && ecosystem.Newer(r.Versioning(), u, r.Current) {
		return u
	}
	return r.UpdateTo()
}

// BoundHold reports whether the version past r's hold (UpdatePastHolds) cannot
// be written: the hold, a range with an upper bound, has no form that follows.
func (r *Row) BoundHold() bool {
	return slices.ContainsFunc(r.Refs, func(ref Ref) bool {
		crosses, spec := HoldCrossing(ref.Dependency(), r.Versioning(), r.UpdatePastHolds())
		return crosses && spec == ""
	})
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
// files, which are each project's own. A file projects import has a row
// there only for what no project declares (Dependency.PinsFor).
func Build(ws *Workspace, view View, policy updates.Policy) []Row {
	if view.Project != nil {
		p := view.Project
		if view.Ecosystem != "" && p.Ecosystem != view.Ecosystem {
			return nil
		}
		rows := make([]Row, 0, len(p.Dependencies))
		sharers := newSharers(ws)
		for i := range p.Dependencies {
			r := NewRow([]Ref{{p, i}}, policy)
			r.Blockers = blockersOf(&r, sharers, false)
			rows = append(rows, r)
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
			if p.Imported && len(dep.PinsFor) == 0 {
				continue // the projects that reference it list it
			}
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
	sharers := newSharers(ws)
	for _, refs := range groups {
		r := NewRow(refs, policy)
		r.Blockers = blockersOf(&r, sharers, true)
		rows = append(rows, r)
	}
	return rows
}

// sharers finds the declarations whose version is one shared entry: the
// same package, with the same version owner (a central package file, an
// imported file), in any project of the workspace. It is built when first
// asked.
type sharers struct {
	ws      *Workspace
	byOwner map[string][]Ref
}

func newSharers(ws *Workspace) *sharers { return &sharers{ws: ws} }

func (s *sharers) of(id ecosystem.ID, dep ecosystem.Dependency) []Ref {
	if s.ws == nil || dep.VersionOwner == "" {
		return nil
	}
	if s.byOwner == nil {
		s.byOwner = make(map[string][]Ref)
		for _, p := range s.ws.Projects {
			for i, d := range p.Dependencies {
				if d.VersionOwner != "" && d.Role != ecosystem.RoleVendored {
					key := string(p.Ecosystem) + "\x00" + d.VersionOwner + "\x00" + nameKey(p.Ecosystem, d.Name)
					s.byOwner[key] = append(s.byOwner[key], Ref{p, i})
				}
			}
		}
	}
	return s.byOwner[string(id)+"\x00"+dep.VersionOwner+"\x00"+nameKey(id, dep.Name)]
}

// blockersOf asks the row's adapter, when it is an
// ecosystem.UpdateBlockers, what must update before r.Update: once for each
// project whose version the update changes, which are the references that
// move (in All Projects, pins stay, as u and U leave them) and every
// project sharing their version entry.
func blockersOf(r *Row, sharers *sharers, all bool) []Blocker {
	if r.Update == "" || r.Assessment == nil {
		return nil
	}
	first := r.Refs[0].Project
	if _, ok := first.Adapter.(ecosystem.UpdateBlockers); !ok {
		return nil
	}
	v := first.Adapter.Versioning()
	type consumer struct {
		ref Ref
		to  ecosystem.PublishedVersion
	}
	var consumers []consumer
	seen := make(map[string]bool)
	add := func(ref Ref, to ecosystem.PublishedVersion) {
		key := ref.Project.Manifest + "\x00" + nameKey(ref.Project.Ecosystem, ref.Dependency().Name)
		if !seen[key] {
			seen[key] = true
			consumers = append(consumers, consumer{ref, to})
		}
	}
	for i, ref := range r.Refs {
		d := ref.Dependency()
		if all && d.Pinned {
			continue
		}
		// Each reference moves to its own target in a row that has them.
		target := r.Update
		if r.RefUpdates != nil {
			target = r.RefUpdates[i]
		}
		if target == "" {
			continue
		}
		if current := versionOf(resolvedDependency(ref), v).current; current != "" && sameVersion(v, current, target) {
			continue
		}
		list := r.Assessment.Versions
		if a := ref.Assessment(); a != nil && a.Err == "" {
			list = a.Versions
		}
		to, ok := findVersion(v, list, target)
		if !ok {
			continue
		}
		add(ref, to)
		for _, other := range sharers.of(ref.Project.Ecosystem, d) {
			add(other, to)
		}
	}
	slices.SortStableFunc(consumers, func(a, b consumer) int { return strings.Compare(a.ref.Project.Manifest, b.ref.Project.Manifest) })
	var out []Blocker
	for _, cr := range consumers {
		c, to := cr.ref, cr.to
		for _, b := range needsOf(c.Project, c.Project.Project, c.Dep, to, all) {
			if blocker, ok := blockerOf(c, b); ok && !slices.Contains(out, blocker) {
				out = append(out, blocker)
			}
		}
	}
	return out
}

// cappedBy is updates.Input.Capped for refs: whether another installed
// package caps moving any of them to a version, by the adapter's
// ecosystem.UpdateLimiter; nil when the adapter has none.
func cappedBy(refs []Ref) func(string) bool {
	ul, ok := refs[0].Project.Adapter.(ecosystem.UpdateLimiter)
	if !ok {
		return nil
	}
	return func(version string) bool {
		for _, ref := range refs {
			if len(ul.Limits(ref.Project.Project, ref.Dep, ecosystem.PublishedVersion{Version: version})) > 0 {
				return true
			}
		}
		return false
	}
}

// companionBy is updates.Input.Companion for refs, as cappedBy, by the
// adapter's ecosystem.CompanionLimiter.
func companionBy(refs []Ref, policy updates.Policy) func(string) bool {
	cl, ok := refs[0].Project.Adapter.(ecosystem.CompanionLimiter)
	if !ok {
		return nil
	}
	return func(version string) bool {
		return slices.ContainsFunc(refs, func(ref Ref) bool {
			return len(cl.Companions(ref.Project.Project, ref.Dep, ecosystem.PublishedVersion{Version: version}, policy.AlwaysPrerelease())) > 0
		})
	}
}

// companionsOf are the packages u keeps below what moving refs to version
// needs.
func companionsOf(refs []Ref, version string, policy updates.Policy) []Blocker {
	cl, ok := refs[0].Project.Adapter.(ecosystem.CompanionLimiter)
	if !ok {
		return nil
	}
	var out []Blocker
	for _, ref := range refs {
		for _, b := range cl.Companions(ref.Project.Project, ref.Dep, ecosystem.PublishedVersion{Version: version}, policy.AlwaysPrerelease()) {
			if need, ok := blockerOf(ref, b); ok && !slices.Contains(out, need) {
				out = append(out, need)
			}
		}
	}
	return out
}

// limitsOf are the limits on moving refs to version (Row.Limits).
func limitsOf(refs []Ref, version string) []Blocker {
	ul, ok := refs[0].Project.Adapter.(ecosystem.UpdateLimiter)
	if !ok {
		return nil
	}
	var out []Blocker
	for _, ref := range refs {
		for _, b := range ul.Limits(ref.Project.Project, ref.Dep, ecosystem.PublishedVersion{Version: version}) {
			if limit, ok := blockerOf(ref, b); ok && !slices.Contains(out, limit) {
				out = append(out, limit)
			}
		}
	}
	return out
}

// blockerOf is the adapter's b for c's update as the row model words it:
// a declaration of c's project by its index, or one of another project
// the update reaches by that project's manifest. Projects sharing a
// version entry may report the same declaration; callers keep one.
func blockerOf(c Ref, b ecosystem.Blocker) (Blocker, bool) {
	out := Blocker{Requested: b.Requested, Minimum: b.Minimum, Limit: b.Limit, Ceiling: b.Ceiling, Lack: b.Lack, Project: c.Project.Manifest}
	switch {
	case b.Project != "" && b.Name != "":
		out.Name, out.Project = b.Name, b.Project
	case b.Dep >= 0 && b.Dep < len(c.Project.Dependencies):
		out.Name = c.Project.Dependencies[b.Dep].Name
	default:
		return Blocker{}, false
	}
	return out, true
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

// resolvedDependency is ref's declaration with Resolved taken from its
// assessment when Load could not tell it (Assessment.Resolved): the
// version restore picks for a NuGet floating version or open range.
func resolvedDependency(ref Ref) ecosystem.Dependency {
	d := ref.Dependency()
	if d.Resolved == "" {
		if a := ref.Assessment(); a != nil && a.Resolved != "" {
			d.Resolved = a.Resolved
		}
	}
	return d
}

// CurrentVersion is the version ref's declaration is at: what a row of it
// alone has as Current.
func CurrentVersion(ref Ref) string {
	return versionOf(resolvedDependency(ref), ref.Project.Adapter.Versioning()).current
}

// allows reports whether spec is a range that has version.
func allows(v ecosystem.Versioning, spec, version string) bool {
	m, ok := v.Matches(spec, version)
	return ok && m
}

func versionOf(dep ecosystem.Dependency, v ecosystem.Versioning) refVersion {
	floor := updates.Floor{Version: dep.Resolved, Spec: dep.EffectiveSpec, Pinned: dep.Pinned, Held: dep.Held, Constraints: dep.Constraints}
	if dep.Role == ecosystem.RoleVendored {
		// The files are the version, and no spec limits a move.
		floor.Spec = ""
	}
	r := refVersion{current: dep.Resolved}
	if requested, behind := LockBehind(dep, v); behind {
		r.behind, r.current = true, requested
	} else if dep.PeerRange() && !allows(v, dep.EffectiveSpec, r.current) {
		// Another section installs a version the peer range does not have:
		// the range is still at its own.
		r.current = cmp.Or(v.Floor(dep.EffectiveSpec), r.current)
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
	return newRow(refs, policy, true)
}

// newRow is NewRow; without split, a row of several references keeps the
// one version all of them can use as Update, rather than giving each its
// own (splitUpdate).
func newRow(refs []Ref, policy updates.Policy, split bool) Row {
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
		rv := versionOf(resolvedDependency(ref), v)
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
		if a != nil && a.Err == "" {
			for _, u := range a.Unanswered {
				if !slices.ContainsFunc(r.Unanswered, func(o ecosystem.SourceProblem) bool { return o.Source == u.Source }) {
					r.Unanswered = append(r.Unanswered, u)
				}
			}
		}
		switch {
		case a == nil && FromRegistry(d):
			r.State = Loading
			if r.Held == 0 && ref.Dep < len(ref.Project.Held) {
				r.Held = ref.Project.Held[ref.Dep]
			}
		case a == nil:
		case a.Err != "" && d.Role == ecosystem.RoleVendored:
			// A folder name is only a guess at the package; failing to
			// find it is not an error in the workspace.
			r.Unchecked = "No registry has a package named " + d.Name + ", so Guget cannot check it."
			if host := registryHost(a.Source); host != "" {
				r.Unchecked = "No package on " + host + " is named " + d.Name + ", so Guget cannot check it."
			}
		case ecosystem.Deliberate(a.Err):
			// A setting keeps guget from it: not checked, not failed.
			r.Unchecked = strings.TrimPrefix(a.Err, ecosystem.NotChecked)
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
				if pv, ok := findVersion(v, a.Versions, rv.current); ok && pv.Compat.NotOffered() {
					installed := Unusable{Version: rv.current, Project: ref.Project.Manifest, Reason: pv.Reason}
					if pv.Compat == ecosystem.Dropped {
						r.InstalledDropped = append(r.InstalledDropped, installed)
					} else if pv.WarnOnly {
						r.InstalledWarnings = append(r.InstalledWarnings, installed)
					} else {
						r.Unusable = append(r.Unusable, installed)
					}
				}
			}
		}
	}
	slices.SortStableFunc(r.Unusable, func(a, b Unusable) int { return strings.Compare(a.Project, b.Project) })
	slices.SortStableFunc(r.InstalledWarnings, func(a, b Unusable) int { return strings.Compare(a.Project, b.Project) })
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
		r.Source = SourceLabel(adapter, ecosystem.Dependency{Source: head.Source, SourceName: head.SourceName})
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
		Capped:      cappedBy(refs),
		Companion:   companionBy(refs, policy),
	}, policy)
	if r.Offer.Capped != "" {
		r.Limits = append(limitsOf(refs, r.Offer.Capped), companionsOf(refs, r.Offer.Capped, policy)...)
	}
	if r.Offer.NoCommonVersion && r.State == Assessed {
		r.State = NoCommonVersion
		if !slices.ContainsFunc(refs, func(ref Ref) bool { return FromRegistry(ref.Dependency()) }) {
			// An empty answer for a package with no registry.
			r.State = Local
		}
	}
	r.CurrentPublished = publishedOf(v, versions, r.Current)
	r.Unlisted = unlisted(v, versions, &r)
	if r.Current == "" && allSpecless {
		// Nothing to compare: vendored files that name no version, or a
		// declaration whose version comes from elsewhere (a BOM).
		return r
	}
	if c := r.Offer.Candidate; c != "" && (r.Current == "" || !ecosystem.Newer(v, r.Current, c)) {
		r.Target = c
	}
	shownTarget := ""
	if r.Current != "" {
		// A spec with no version of its own ("*") has nothing to be newer
		// than.
		r.Update = r.Offer.Update
		r.UpdateChange, r.UpdateCompat = r.Offer.UpdateChange, r.Offer.Compat
		if len(refs) == 1 && r.Update != "" && CoveredByHold(refs[0], r.Update) {
			r.Update, r.UpdateChange = "", ecosystem.ChangeUnknown
		}
		if len(refs) == 1 {
			r.Unsure = r.unsure(versions)
		} else if split {
			shownTarget = r.splitUpdate(policy)
		}
		if r.Update == "" && r.Offer.Unheld != "" {
			r.PastHold, r.PastHoldChange = r.Offer.Unheld, r.Offer.UnheldChange
		}
	}
	best := r.Current
	if r.Target != "" && (best == "" || ecosystem.Newer(v, r.Target, best)) {
		best = r.Target
	}
	// The latest stable version is shown when it is newer still: outside the spec's
	// range, or past what the project's platforms can use. Under the
	// stable policy u already writes it.
	if l := r.Offer.LatestUpdate; l != "" && best != "" && ecosystem.Newer(v, l, best) {
		r.Stable = l
		if pv, ok := findVersion(v, versions, l); ok && pv.Compat.NotOffered() {
			r.StableReason = pv.Reason
		}
	}
	// What is newer than u's version and Stable, and kept from both
	// for a reason the adapter gives.
	if l := r.Offer.Latest; l != "" && (best == "" || ecosystem.Newer(v, l, best)) {
		best = l
	}
	r.Withheld, r.WithheldReason = withheld(v, versions, best, r.Offer.Prerelease)
	r.Unserved = unserved(&r, best)
	if shownTarget != "" {
		// After Stable, which is judged against the row's own target.
		r.Target = shownTarget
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

// Unsure is a declaration whose own sources do not say whether it is current.
type Unsure struct {
	Ref Ref
	// Unlisted is its version when no source lists it and every listed one is
	// older. It is empty when the sources list no version at all, or only
	// unlisted ones (OnlyUnlisted).
	Unlisted     string
	OnlyUnlisted bool
}

// unsure is Row.Unsure of a row of one declaration, whose sources have
// versions.
func (r *Row) unsure(versions []ecosystem.PublishedVersion) []Unsure {
	if r.Unlisted == "" && !(FromRegistry(r.Dep) && r.listless()) {
		return nil
	}
	return []Unsure{{Ref: r.Refs[0], Unlisted: r.Unlisted, OnlyUnlisted: r.Unlisted == "" && len(versions) > 0}}
}

// listless reports whether the row's lists have no version to judge it by.
func (r *Row) listless() bool {
	return (r.State == NoCommonVersion || r.State == Assessed) && r.Target == "" && r.Offer.Latest == ""
}

// apart reports whether r is a merged row whose lists have no listed version in
// common: each declaration is then judged by its own.
func (r *Row) apart() bool { return len(r.Refs) > 1 && r.listless() }

// splitUpdate gives each reference of a merged row its own u target when
// one version for all of them is not what u writes: each declaration moves
// to the newest version its own project can use, as model.ChooseUpdate
// picks it. Update and Target become the newest of those targets, so the
// row shows an update while any reference has one. When none has one,
// shown is the newest of the references' own targets, for Target once a
// writes is worked out: the Available column then shows the version the
// newest project uses, as before the update, not the one all of them can.
func (r *Row) splitUpdate(policy updates.Policy) (shown string) {
	v := r.Versioning()
	targets := make([]string, len(r.Refs))
	split := false
	change, compat := ecosystem.ChangeUnknown, ecosystem.CompatUnknown
	newest, newestTarget := "", ""
	// u's targets: each reference's own, or its linked projects' shared
	// one.
	pick := func(row Row) (string, bool) { return row.UpdateTo(), false }
	plan := refTargets(r.Refs, policy, pick, true, nil)
	if slices.ContainsFunc(r.Refs, func(ref Ref) bool { return ref.Dependency().Pinned }) {
		// A pin moves only when u's question is answered, and then takes
		// its linked projects' version: show that one.
		moved := refTargets(r.Refs, policy, pick, false, nil)
		for i, ref := range r.Refs {
			if ref.Dependency().Pinned {
				plan.targets[i], plan.shared[i] = moved.targets[i], moved.shared[i]
			}
		}
	}
	linked, shared := plan.targets, plan.shared
	apart := r.apart()
	kept, keptChange, heldBack := "", ecosystem.ChangeUnknown, false
	for i, ref := range r.Refs {
		own := NewRow([]Ref{ref}, policy)
		r.Unsure = append(r.Unsure, own.Unsure...)
		if apart {
			status, version, change := own.Status(), "", own.Offer.LatestChange
			switch {
			case own.UpdateTo() != "" && linked[i] == "":
				// Another project keeps it from its own update.
				status, version, change, heldBack = min(status, StatusLatest), own.Update, own.UpdateChange, true
			case own.Update == "" && !own.StableUnusable():
				version = own.Stable
			}
			if version != "" && (kept == "" || ecosystem.Newer(v, version, kept)) {
				kept, keptChange = version, change
			}
			if status != StatusNothingToCompare && (r.Apart == 0 || status < r.Apart) {
				r.Apart = status
			}
		}
		// A linked project's own newest is not on offer: it takes its
		// group's version.
		if own.Target != "" && !shared[i] && (newestTarget == "" || ecosystem.Newer(v, own.Target, newestTarget)) {
			newestTarget = own.Target
		}
		t := linked[i]
		targets[i] = t
		if t == "" {
			continue
		}
		if r.Update == "" || !sameVersion(v, t, r.Update) {
			split = true
		}
		if newest == "" || ecosystem.Newer(v, t, newest) {
			newest = t
		}
		if own.Offer.UpdateChange > change {
			change = own.Offer.UpdateChange
		}
		compat = worseCompat(compat, own.Offer.Compat)
	}
	if !slices.ContainsFunc(r.Unsure, func(u Unsure) bool { return u.Unlisted != "" }) {
		// The lists lack it together, not the one its own project has.
		r.Unlisted = ""
	}
	if newest == "" && kept != "" {
		r.Stable, r.Offer.LatestChange, r.HeldBack = kept, keptChange, heldBack
	}
	if !split && newest == "" && r.Update != "" && slices.ContainsFunc(r.Refs, func(ref Ref) bool { return ref.Dependency().Held }) {
		// Every reference's target is one its hold already allows and
		// only a lockfile could take (CoveredByHold): nothing to do.
		r.Update, r.UpdateChange = "", ecosystem.ChangeUnknown
	}
	for i, ref := range r.Refs {
		// A hold that stays beside one that moves to the row's version.
		split = split || newest != "" && targets[i] == "" && CoveredByHold(ref, r.Update)
	}
	if !split {
		if r.Update == "" && newestTarget != "" && (r.Target == "" || ecosystem.Newer(v, newestTarget, r.Target)) {
			shown = newestTarget
		}
		return shown
	}
	r.RefUpdates = targets
	r.Update, r.Target = newest, newest
	r.UpdateChange, r.UpdateCompat = change, compat
	return ""
}

// Kept is r, which has nothing newer of its own to offer, as one that others
// keep from version.
func (r *Row) Kept(version string) Row {
	s := *r
	s.Stable, s.HeldBack = version, true
	s.Offer.LatestChange = ecosystem.UpdateType(r.Versioning(), r.Current, version)
	s.TargetPublished = time.Time{}
	if r.Assessment != nil {
		s.TargetPublished = publishedOf(r.Versioning(), r.Assessment.Versions, version)
	}
	return s
}

// CoveredByHold reports whether ref's hold already allows target in a form
// a rewrite would keep as it is ("5.4.x" for 5.4.5) or cannot keep
// (">=3.0.0 <3.3.0"), and the adapter cannot move the lockfile to it
// (ecosystem.LockfileMover): u then has nothing to do inside the hold. It
// never has inside a peer range (ecosystem.Dependency.PeerRange).
func CoveredByHold(ref Ref, target string) bool {
	d := ref.Dependency()
	if !d.Held || d.Pinned {
		return false
	}
	v, spec := ref.Project.Adapter.Versioning(), holdSpec(d)
	if m, ok := v.Matches(spec, target); !ok || !m {
		return false
	}
	if d.PeerRange() {
		return true
	}
	if next, ok := v.Rewrite(spec, target); ok && next != spec {
		return false
	}
	mover, ok := ref.Project.Adapter.(ecosystem.LockfileMover)
	return !ok || !mover.MovesLockfileOnly(ref.Project.Project, ref.Dep, target)
}

// HoldCrossing is how an update of d to target treats d's hold: crosses
// reports that target is outside it, and spec is the hold rewritten to
// target in its own form ("~5.4.2" to "~7.0.2", "18.x" to "19.x"), empty
// when the hold has no form to keep (an explicitly bounded range) or is not
// Guget's to write (Dependency.HoldByHand), and must
// be edited by hand. A declaration that is no hold, or a pin, never
// crosses.
func HoldCrossing(d ecosystem.Dependency, v ecosystem.Versioning, target string) (crosses bool, spec string) {
	if !d.Held || d.Pinned || target == "" {
		return false, ""
	}
	if m, ok := v.Matches(holdSpec(d), target); ok && m {
		return false, ""
	}
	if !d.HoldByHand {
		spec, _ = v.Rewrite(holdSpec(d), target)
	}
	return true, spec
}

// holdSpec is the spec a hold is judged on: EffectiveSpec, without the
// constraints a file outside the declaration adds to it (pip's -c), which
// limit u whatever the declaration says.
func holdSpec(d ecosystem.Dependency) string {
	if d.Constraints != "" {
		return d.Spec
	}
	return d.EffectiveSpec
}

// RefUpdate is what u writes into Refs[i]: its own target in a row whose
// references have their own (RefUpdates), else Update unless the
// reference is already at it.
func (r *Row) RefUpdate(i int) string {
	if r.RefUpdates != nil {
		return r.RefUpdates[i]
	}
	if r.Update == "" {
		return ""
	}
	if current := versionOf(resolvedDependency(r.Refs[i]), r.Versioning()).current; current != "" && !ecosystem.Newer(r.Versioning(), r.Update, current) {
		return ""
	}
	return r.Update
}

// withheld is the newest version newer than best that the adapter keeps
// from u with a reason, and that reason: an Unlisted version with a
// Reason. A prerelease counts only when prereleases were candidates.
func withheld(v ecosystem.Versioning, versions []ecosystem.PublishedVersion, best string, prerelease bool) (string, string) {
	if best == "" {
		return "", ""
	}
	for _, pv := range versions { // newest first
		c, ok := v.Compare(pv.Version, best)
		if !ok {
			continue
		}
		if c <= 0 {
			break
		}
		if pv.Unlisted && pv.Reason != "" && (prerelease || !pv.Prerelease) {
			return pv.Version, pv.Reason
		}
	}
	return "", ""
}

// unserved is the newest version newer than best that a reference's source
// does not serve yet. A prerelease counts only when prereleases were
// candidates.
func unserved(r *Row, best string) ecosystem.UnservedVersion {
	var newest ecosystem.UnservedVersion
	if best == "" {
		return newest
	}
	for _, ref := range r.Refs {
		a := ref.Assessment()
		if a == nil || a.Err != "" {
			continue
		}
		for _, u := range a.Unserved {
			if (r.Offer.Prerelease || !u.Prerelease) && ecosystem.Newer(r.Versioning(), u.Version, best) {
				newest, best = u, u.Version
			}
		}
	}
	return newest
}

// unlisted is the newest version r is at when no source lists it and no
// listed version is as new, or "". A version older than one listed may be
// a floor that was never published itself, as ">=2.1" is.
func unlisted(v ecosystem.Versioning, versions []ecosystem.PublishedVersion, r *Row) string {
	at := r.Current
	if r.Diverged && r.Newest != "" {
		at = r.Newest
	}
	if at == "" || len(versions) == 0 || !FromRegistry(r.Dep) {
		return ""
	}
	if _, ok := findVersion(v, versions, at); ok {
		return ""
	}
	for _, pv := range versions {
		if c, ok := v.Compare(pv.Version, at); !ok || c >= 0 {
			return ""
		}
	}
	return at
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
