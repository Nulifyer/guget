package updates

import (
	"slices"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// Floor is one reference's place in the version line: what one declaration
// of the package is at.
type Floor struct {
	// Version is the version in use: the installed or restored version, or
	// what restore would select for a floating spec. Empty when unknown;
	// the spec's own floor (Versioning.Floor) then stands in for it, and a
	// floor with neither is below every version.
	Version string
	// Spec is the declared expression. Its floor decides the prerelease
	// rule: a reference written at a prerelease follows prereleases, as
	// `dotnet package update` does for a prerelease MinVersion. A floor with
	// no spec (vendored files) uses Version for that instead.
	Spec string
	// Pinned is an exact pin. Its spec does not limit an update: moving a
	// pin is always a choice the user makes on purpose.
	Pinned bool
	// Held is a range narrowed on purpose (ecosystem.Dependency.Held), such
	// as npm "~5.4.2" or Python "~=1.4". It limits the compatible policies
	// even with PastSpec: u stays inside it, and Offer.Unheld is what u
	// would take without it.
	Held bool
	// Constraints limit the reference from outside its declaration (pip's
	// constraints files), so that the package manager refuses any version
	// they rule out, pinned or not. Under the compatible policies a version
	// must match them too, PastSpec or not: an update rewrites the spec,
	// never the constraints. Empty when nothing does.
	Constraints string
}

// Input is everything Choose needs about one package in one scope: a
// project, or every project sharing a decision such as All Projects or a
// central version.
type Input struct {
	V ecosystem.Versioning
	// Versions are the versions every reference can use, newest first:
	// for several references, the intersection of their lists, with
	// Unlisted set when any list has it so and Compat the worst over every
	// project. Empty means no version is available to every reference.
	Versions []ecosystem.PublishedVersion
	// Floors are the references the choice applies to. With none, the
	// choice is for a new reference: any candidate is an update.
	Floors []Floor
	// PastSpec lets the compatible policies leave the spec
	// (ecosystem.Info.UpdatePastSpec): u is the newest version the
	// project's platforms can use, and an update past the spec rewrites it.
	// The spec still decides the prerelease rule, and whether a version past
	// Recommended counts (Recommended).
	PastSpec bool
	// CompatOf, when set, gives Versions[i]'s compatibility in place of its
	// Compat field, for an ecosystem whose check is costly (NuGet's
	// framework reduction): Choose asks only for the versions it looks at,
	// once each.
	CompatOf func(i int) ecosystem.Compatibility
	// DroppedFor, when set, gives Versions[i].DroppedFor in place of the
	// field, as CompatOf does Compat.
	DroppedFor func(i int) []string
	// Capped, when set, reports that another installed package caps
	// version: its dependency range has an upper bound that version
	// passes and no version of it lifts (NuGet's NU1608 and NU1107).
	// Under the compatible policies a capped version does not qualify,
	// so u takes the newest version below the cap (Offer.Capped). Choose
	// asks only when the policy's choice would be a capped update, then
	// for the versions it walks and the floors' own. A floor already at a
	// capped version lifts the cap: nothing is kept working by it.
	Capped func(version string) bool
	// Companion, when set, reports that version needs another reference of
	// the project's above the newest version u offers for that one, because
	// its newer versions dropped the project's platform
	// (ecosystem.CompanionLimiter). Under the compatible policies such a
	// version does not qualify, as with Capped. The stable choice ignores
	// it: a moves the other reference too.
	Companion func(version string) bool
	// Recommended is the registry's own latest pointer
	// (ecosystem.Assessment.Recommended). The stable choice never goes
	// past it. With PastSpec a compatible choice follows npm's rule
	// inside the specs: Recommended when they allow it and it is usable,
	// else the newest version they allow. A version past Recommended
	// therefore counts only when they allow it and not Recommended. A
	// deprecated version is passed over while another one fits. Empty when
	// the registry keeps none.
	Recommended string
	// Prereleases counts prereleases for a choice with no Floors: a new
	// declaration of a package that has published no final release.
	Prereleases bool
}

// Offer is what a package's references are offered under one policy.
type Offer struct {
	// Candidate is the newest listed version the policy allows, whether or
	// not it is newer than what the references are at: the Available
	// column. Empty when none qualifies.
	Candidate string
	// Compat is Candidate's compatibility with the scope's platforms.
	// Under stable it can be Incompatible.
	Compat ecosystem.Compatibility
	// Prerelease reports whether prereleases were candidates: always under
	// compatible, otherwise while the newest reference follows prereleases
	// and no stable version newer than it qualifies, or when the
	// ecosystem's resolver falls back to prereleases (pip).
	Prerelease bool
	// Update is Candidate when it is an update, what u writes: no reference
	// would move below its version and at least one would move up. Empty
	// when the references are up to date under the policy.
	Update string
	// Latest is the stable policy's choice, what a writes, whether or not
	// it is newer: the same walk ignoring spec and compatibility, and never
	// past Recommended. Under stable it equals Candidate.
	Latest string
	// LatestCompat is Latest's compatibility with the scope's platforms.
	LatestCompat ecosystem.Compatibility
	// LatestUpdate is Latest when it is an update, by the same test as
	// Update. Under stable it equals Update.
	LatestUpdate string
	// UpdateChange and LatestChange are how far Update and LatestUpdate
	// move from the oldest known floor, the version a merged row shows:
	// patch, minor, or major, with the caret rule for 0.x. Unknown when
	// there is no update or no known floor. They never block an update.
	UpdateChange, LatestChange ecosystem.Change
	// Skipped is Latest when the policy passed over it only because the
	// scope's platforms cannot use it, and it is newer than Candidate and
	// than the oldest known floor: NuGet's "not usable by every target
	// framework" detail. Empty under stable.
	Skipped string
	// Unheld is the compatible policy's update with every hold left loose
	// (Floor.Held), when it is newer than Update: what u offers past a
	// hold once the user agrees. UnheldChange is its size, as for Update.
	// Empty when no floor is held, under stable, or when the holds keep
	// nothing back.
	Unheld       string
	UnheldChange ecosystem.Change
	// Capped is what u would take if no other package kept it out
	// (Input.Capped, Input.Companion), when one keeps Update below it;
	// Limit is then LimitDependency. Empty otherwise.
	Capped string
	// LatestCapped is the newest version Latest's walk takes when the
	// versions Input.Capped reports are left out, when the cap keeps
	// LatestUpdate out and it is an update: what a bulk update to the
	// latest stable version (Ctrl+A) takes, as u stops below the cap.
	// Empty otherwise, under every policy.
	LatestCapped string
	// Limit says why the compatible policy's choice stops below what a
	// writes: why Update is older than LatestUpdate, or why there is no
	// Update while there is a LatestUpdate, or why u asks first (Unheld).
	// Empty when nothing holds u back, and under stable.
	Limit Limit
	// NoCommonVersion reports an empty Versions: the references' sources
	// share no version (NuGet's errNoCommonVersion). Nothing else is set.
	NoCommonVersion bool
}

// Limit is the reason the compatible policies stop below the latest
// stable version, the same for every ecosystem.
type Limit string

const (
	// LimitPlatform: the newer versions need a newer platform than the
	// scope declares (Skipped): target frameworks, engines.node,
	// rust-version, requires-python, Go's go line, or the Java release.
	LimitPlatform Limit = "platform"
	// LimitUnchecked: the newer versions' platform was not checked
	// (Unchecked), so u does not offer them.
	LimitUnchecked Limit = "unchecked"
	// LimitHold: a range narrowed on purpose (Floor.Held) keeps u inside
	// it; Unheld is what u offers past it once the user agrees.
	LimitHold Limit = "hold"
	// LimitConstraints: a constraints file outside the declaration
	// (Floor.Constraints) rules the newer versions out.
	LimitConstraints Limit = "constraints"
	// LimitRange: the ecosystem's update stays inside the spec (no
	// PastSpec), which for Go is the module's major version.
	LimitRange Limit = "range"
	// LimitDependency: another installed package's dependency range
	// allows only older versions, and no version of it allows more
	// (Input.Capped), or the newer versions need that package above the
	// version u stops it at (Input.Companion).
	LimitDependency Limit = "dependency"
)

// PrereleaseFallback is a Versioning whose resolver takes prereleases for a
// spec when no final release satisfies it, as pip and Poetry do. Its
// Matches leaves prereleases out (unless the spec names one); this method
// is the same test with prereleases allowed.
type PrereleaseFallback interface {
	MatchesPrerelease(spec, version string) (match, ok bool)
}

// Choose picks the versions a package's references are offered under
// policy p; an unknown policy means compatible-stable. It is NuGet's
// update-target computation applied to every ecosystem's data:
//
//  1. Unlisted versions never count.
//  2. Prereleases count under compatible, or when the newest floor's spec
//     is written at a prerelease; such a floor follows prereleases until a
//     qualifying stable newer than it is listed, then takes the newest
//     stable.
//  3. Under the compatible policies a version qualifies only when Compat is
//     neither Incompatible nor Unchecked, every floor's Constraints match
//     it, and, unless PastSpec, every non-pinned floor's spec does too; a
//     held floor's spec limits them even with PastSpec (Offer.Unheld is
//     the choice without it).
//     When the choice would be an update that Input.Capped or
//     Input.Companion reports, it is the newest version neither reports
//     (Offer.Capped). When every floor is at a Dropped version already,
//     a Dropped version qualifies if it dropped no platform that every
//     floor's version has not dropped already (DroppedFor).
//     With PastSpec and a Recommended, a version past it qualifies only
//     when those specs match it and Recommended is no choice inside them,
//     and a deprecated version only when no other one does. With a
//     PrereleaseFallback Versioning, a spec no listed, usable final
//     release matches lets prereleases in.
//  4. Under stable, spec and compatibility do not count, and no version past
//     Recommended does.
//  5. An update never moves a floor down.
func Choose(in Input, p Policy) Offer {
	p, ok := ParsePolicy(string(p))
	if !ok {
		p = CompatibleStable
	}
	if len(in.Versions) == 0 {
		return Offer{NoCommonVersion: true}
	}
	c := newChooser(in)
	var o Offer
	var latestPrerelease bool
	o.Latest, o.LatestCompat, latestPrerelease = c.walk(Stable)
	if p == Stable {
		o.Candidate, o.Compat, o.Prerelease = o.Latest, o.LatestCompat, latestPrerelease
	} else {
		o.Candidate, o.Compat, o.Prerelease = c.walk(p)
		if o.Candidate != "" && c.isUpdate(o.Candidate) && (c.capped(o.Candidate) || c.companion(o.Candidate)) {
			if c.capping, c.companions = !c.pastCap(), !c.pastCompanion(); c.leftOut(o.Candidate) {
				// The newest version below the cap, as u inside a hold.
				o.Capped = o.Candidate
				o.Candidate, o.Compat, o.Prerelease = c.walk(p)
			}
		}
	}
	if o.Candidate != "" && c.isUpdate(o.Candidate) {
		o.Update = o.Candidate
		o.UpdateChange = c.change(o.Update)
	}
	if p != Stable && c.held() {
		c.looseHolds = true
		unheld, _, _ := c.walk(p)
		c.looseHolds = false
		if unheld != "" && c.isUpdate(unheld) && (o.Update == "" || c.newer(unheld, o.Update)) {
			o.Unheld, o.UnheldChange = unheld, c.change(unheld)
		}
	}
	if o.Latest != "" && c.isUpdate(o.Latest) {
		o.LatestUpdate = o.Latest
		o.LatestChange = c.change(o.LatestUpdate)
		if c.capped(o.Latest) && !c.pastCap() {
			c.capping, c.companions = true, false
			under, _, _ := c.walk(Stable)
			if under != "" && c.isUpdate(under) {
				o.LatestCapped = under
			}
		}
	}
	if p != Stable && o.Latest != "" && o.LatestCompat.NotOffered() &&
		(o.Candidate == "" || c.newer(o.Latest, o.Candidate)) &&
		(!c.haveFloor || c.newer(o.Latest, c.oldest)) {
		o.Skipped = o.Latest
	}
	if p != Stable {
		o.Limit = c.limit(p, o)
	}
	return o
}

// limit is o.Limit under a compatible policy p.
func (c *chooser) limit(p Policy, o Offer) Limit {
	if o.Unheld != "" {
		return LimitHold
	}
	if o.Capped != "" {
		return LimitDependency
	}
	latest := o.LatestUpdate
	if latest == "" || (o.Update != "" && !c.newer(latest, o.Update)) {
		return ""
	}
	if o.Skipped != "" {
		return LimitPlatform
	}
	if o.LatestCompat == ecosystem.Unchecked {
		return LimitUnchecked
	}
	for _, f := range c.floors {
		if f.Pinned || f.Spec == "" {
			if f.Constraints != "" && !c.matches(f.Constraints, latest) {
				return LimitConstraints
			}
			continue
		}
		if c.in.PastSpec && f.Held && !c.matches(f.Spec, latest) {
			return LimitHold
		}
		if f.Constraints != "" && !c.matches(f.Constraints, latest) {
			return LimitConstraints
		}
	}
	if !c.in.PastSpec && !c.specChecks(p).allow(latest) {
		return LimitRange
	}
	return ""
}

// matches reports whether spec accepts version, prereleases included.
func (c *chooser) matches(spec, version string) bool {
	m, ok := c.in.V.Matches(spec, version)
	return ok && m
}

// chooser holds the floors of one Input, which every policy shares.
type chooser struct {
	in     Input
	floors []floor
	// newest and oldest are the newest and oldest known floor versions.
	newest, oldest string
	haveFloor      bool
	// compat caches CompatOf: 0 not asked yet, else the value plus one.
	compat []uint8
	// followsPrerelease is the prerelease rule before the policy: a floor
	// at the newest version (or any floor, when none is known) is written
	// at a prerelease.
	followsPrerelease bool
	// looseHolds treats held floors as any other spec PastSpec may leave,
	// for Offer.Unheld.
	looseHolds bool
	// capping leaves out the versions Input.Capped reports, and companions
	// those Input.Companion reports; cappedAt and companionAt cache their
	// answers.
	capping, companions   bool
	cappedAt, companionAt map[string]bool
	// dropped remembers droppedAlready, nil until asked: whether every
	// floor is at a Dropped version, and the platforms all of them
	// dropped.
	dropped *droppedFloors
	// live leaves out deprecated versions.
	live bool
}

// pastCap reports whether a floor is at a version Input.Capped reports
// already: the cap then keeps nothing working, and u is not held by it.
func (c *chooser) pastCap() bool {
	for _, f := range c.floors {
		if f.known && c.capped(f.version) {
			return true
		}
	}
	return false
}

type droppedFloors struct {
	all  bool
	gone []string
}

// droppedAlready reports whether Versions[i], a Dropped version, drops
// nothing the floors still have: every floor is at a Dropped version
// already, and each platform i dropped, every floor's version dropped too.
// Passing over it then keeps nothing working.
func (c *chooser) droppedAlready(i int) bool {
	if c.dropped == nil {
		c.dropped = c.droppedFloors()
	}
	if !c.dropped.all {
		return false
	}
	for _, p := range c.droppedFor(i) {
		if !slices.Contains(c.dropped.gone, p) {
			return false
		}
	}
	return true
}

func (c *chooser) droppedFloors() *droppedFloors {
	var gone []string
	for n, f := range c.floors {
		i := slices.IndexFunc(c.in.Versions, func(v ecosystem.PublishedVersion) bool { return f.known && c.equal(v.Version, f.version) })
		if i < 0 || c.compatOf(i) != ecosystem.Dropped {
			return &droppedFloors{}
		}
		if n == 0 {
			gone = slices.Clone(c.droppedFor(i))
		} else {
			own := c.droppedFor(i)
			gone = slices.DeleteFunc(gone, func(p string) bool { return !slices.Contains(own, p) })
		}
	}
	return &droppedFloors{all: len(c.floors) > 0, gone: gone}
}

func (c *chooser) droppedFor(i int) []string {
	if c.in.DroppedFor != nil {
		return c.in.DroppedFor(i)
	}
	return c.in.Versions[i].DroppedFor
}

// capped is Input.Capped, asked once per version.
func (c *chooser) capped(version string) bool {
	return askOnce(&c.cappedAt, c.in.Capped, version)
}

// companion is Input.Companion, asked once per version.
func (c *chooser) companion(version string) bool {
	return askOnce(&c.companionAt, c.in.Companion, version)
}

func askOnce(answers *map[string]bool, ask func(string) bool, version string) bool {
	if ask == nil {
		return false
	}
	at, ok := (*answers)[version]
	if !ok {
		at = ask(version)
		if *answers == nil {
			*answers = map[string]bool{}
		}
		(*answers)[version] = at
	}
	return at
}

// pastCompanion reports whether every floor is at a version
// Input.Companion reports already.
func (c *chooser) pastCompanion() bool {
	for _, f := range c.floors {
		if !f.known || !c.companion(f.version) {
			return false
		}
	}
	return len(c.floors) > 0
}

// leftOut reports whether a cap or a companion in force leaves version out.
func (c *chooser) leftOut(version string) bool {
	return c.capping && c.capped(version) || c.companions && c.companion(version)
}

// held reports whether a floor's hold limits the compatible policies: a
// held, unpinned floor with a spec, under PastSpec (without it every spec
// limits u already).
func (c *chooser) held() bool {
	if !c.in.PastSpec {
		return false
	}
	for _, f := range c.floors {
		if f.Held && !f.Pinned && f.Spec != "" {
			return true
		}
	}
	return false
}

type floor struct {
	Floor
	version string // Version, else the spec's floor; valid when known
	known   bool
}

func newChooser(in Input) *chooser {
	c := &chooser{in: in, floors: make([]floor, 0, len(in.Floors))}
	if in.CompatOf != nil {
		c.compat = make([]uint8, len(in.Versions))
	}
	for _, f := range in.Floors {
		x := floor{Floor: f, version: f.Version}
		if !c.valid(x.version) {
			x.version = in.V.Floor(f.Spec)
		}
		x.known = c.valid(x.version)
		if x.known {
			if !c.haveFloor || c.newer(x.version, c.newest) {
				c.newest = x.version
			}
			if !c.haveFloor || c.newer(c.oldest, x.version) {
				c.oldest = x.version
			}
			c.haveFloor = true
		}
		c.floors = append(c.floors, x)
	}
	c.followsPrerelease = in.Prereleases && len(in.Floors) == 0
	for _, f := range c.floors {
		if c.writtenAtPrerelease(f.Floor) && (!c.haveFloor || (f.known && c.equal(f.version, c.newest))) {
			c.followsPrerelease = true
			break
		}
	}
	return c
}

// writtenAtPrerelease reports whether f's spec is written at a prerelease
// (NuGet: VersionRange.MinVersion.IsPrerelease).
func (c *chooser) writtenAtPrerelease(f Floor) bool {
	if f.Spec == "" {
		return c.in.V.Prerelease(f.Version)
	}
	return c.in.V.Prerelease(c.in.V.Floor(f.Spec))
}

// compatOf is Versions[i]'s compatibility.
func (c *chooser) compatOf(i int) ecosystem.Compatibility {
	if c.compat == nil {
		return c.in.Versions[i].Compat
	}
	if c.compat[i] == 0 {
		c.compat[i] = uint8(c.in.CompatOf(i)) + 1
	}
	return ecosystem.Compatibility(c.compat[i] - 1)
}

func (c *chooser) valid(v string) bool {
	if v == "" {
		return false
	}
	_, ok := c.in.V.Compare(v, v)
	return ok
}

func (c *chooser) newer(a, b string) bool { return ecosystem.Newer(c.in.V, a, b) }

func (c *chooser) equal(a, b string) bool {
	n, ok := c.in.V.Compare(a, b)
	return ok && n == 0
}

// isUpdate reports whether moving every floor to v raises at least one and
// lowers none. A floor whose version is unknown is raised by anything.
func (c *chooser) isUpdate(v string) bool {
	raises, lowers := len(c.floors) == 0, false
	for _, f := range c.floors {
		switch {
		case !f.known:
			raises = true
		case c.newer(v, f.version):
			raises = true
		case !c.equal(v, f.version):
			lowers = true
		}
	}
	return raises && !lowers
}

func (c *chooser) change(to string) ecosystem.Change {
	if !c.haveFloor {
		return ecosystem.ChangeUnknown
	}
	return ecosystem.UpdateType(c.in.V, c.oldest, to)
}

// walk is the policy's choice over the newest-first versions: the
// candidate, its compatibility, and whether prereleases counted. Where
// Recommended guides a compatible choice, deprecated versions count only
// when the others leave nothing at or above the versions in use and
// nothing the specs allow.
func (c *chooser) walk(p Policy) (string, ecosystem.Compatibility, bool) {
	specs := c.specChecks(p)
	if p != Stable && c.in.PastSpec && c.valid(c.in.Recommended) {
		c.live = true
		candidate, compat, prerelease := c.walkSpecs(p, specs)
		c.live = false
		if candidate != "" && (!c.haveFloor || !c.newer(c.newest, candidate) || specs.limits() && specs.matches(candidate)) {
			return candidate, compat, prerelease
		}
	}
	return c.walkSpecs(p, specs)
}

func (c *chooser) walkSpecs(p Policy, specs specChecks) (string, ecosystem.Compatibility, bool) {
	checks := p.ChecksCompatibility()
	prerelease := p.AlwaysPrerelease() || c.followsPrerelease || specs.fallback
	// A prerelease floor follows prereleases only until a qualifying
	// stable version newer than it is listed.
	untilStable := prerelease && !p.AlwaysPrerelease() && c.haveFloor
	capped := (p == Stable || c.in.PastSpec) && c.valid(c.in.Recommended)
	pastRecommended := func(version string) bool { return false }
	if capped && p != Stable {
		pastRecommended = c.pastRecommended(specs)
	}

	var candidate, newerStable string
	var candidateCompat, newerStableCompat ecosystem.Compatibility
	for i, v := range c.in.Versions { // newest first
		if candidate != "" && (!untilStable || newerStable != "" || !c.newer(candidate, c.newest)) {
			break
		}
		if v.Unlisted || !c.valid(v.Version) {
			continue
		}
		pre := c.in.V.Prerelease(v.Version)
		if pre && !prerelease {
			continue
		}
		needStable := untilStable && newerStable == "" && !pre && c.newer(v.Version, c.newest)
		if candidate != "" && !needStable {
			continue
		}
		compat := c.compatOf(i)
		if checks && compat.Disqualifies() && !(compat == ecosystem.Dropped && c.droppedAlready(i)) {
			continue
		}
		if c.leftOut(v.Version) {
			continue
		}
		if c.live && v.Deprecated != "" {
			continue
		}
		if capped && c.newer(v.Version, c.in.Recommended) && !pastRecommended(v.Version) {
			continue
		}
		if !specs.allow(v.Version) {
			continue
		}
		if needStable {
			newerStable, newerStableCompat = v.Version, compat
		}
		if candidate == "" {
			candidate, candidateCompat = v.Version, compat
		}
	}
	if newerStable != "" {
		return newerStable, newerStableCompat, false
	}
	return candidate, candidateCompat, prerelease
}

// pastRecommended is which versions past Recommended a compatible choice
// may take: those the specs allow, when Recommended itself is no choice
// inside them. With no spec to judge by (exact pins), it is a reference
// already past Recommended that may go on.
func (c *chooser) pastRecommended(specs specChecks) func(version string) bool {
	past := false
	if !specs.limits() {
		past = c.haveFloor && c.newer(c.newest, c.in.Recommended)
	} else {
		past = !specs.matches(c.in.Recommended) || !c.usable(c.in.Recommended)
	}
	return func(version string) bool { return past && specs.matches(version) }
}

// usable reports whether version is listed, not deprecated, and one the
// scope's platforms can use.
func (c *chooser) usable(version string) bool {
	for i, v := range c.in.Versions {
		if c.equal(v.Version, version) {
			return !v.Unlisted && v.Deprecated == "" && !c.compatOf(i).Disqualifies()
		}
	}
	return false
}

// specChecks is the spec test of one policy, under the compatible
// policies: every floor's Constraints must match, and every non-pinned
// floor's spec too unless the update may leave it (PastSpec and not held).
// A spec an
// update may leave is kept apart (loose): it still decides pip's
// prerelease fallback and whether a version past Recommended counts.
type specChecks struct {
	v     ecosystem.Versioning
	specs []specCheck
	loose []specCheck
	// fallback reports that some spec takes prereleases because no final
	// release matches it.
	fallback bool
}

type specCheck struct {
	spec     string
	fallback PrereleaseFallback // set when the spec takes prereleases
}

func (c *chooser) specChecks(p Policy) specChecks {
	s := specChecks{v: c.in.V}
	fb, hasFallback := c.in.V.(PrereleaseFallback)
	// A package that has listed nothing but prereleases offers them to
	// any spec, an empty one included, under every policy: pip installs
	// its newest prerelease rather than nothing.
	if hasFallback && !c.anyFinal() {
		s.fallback = true
	}
	if !p.ChecksCompatibility() {
		return s
	}
	check := func(spec string) specCheck {
		check := specCheck{spec: spec}
		if hasFallback && !c.finalMatches(spec) {
			check.fallback, s.fallback = fb, true
		}
		return check
	}
	for _, f := range c.floors {
		if f.Constraints != "" {
			s.specs = append(s.specs, check(f.Constraints))
		}
		if f.Pinned || f.Spec == "" {
			continue
		}
		if c.in.PastSpec && (!f.Held || c.looseHolds) {
			s.loose = append(s.loose, check(f.Spec))
		} else {
			s.specs = append(s.specs, check(f.Spec))
		}
	}
	return s
}

// anyFinal reports whether any final release is listed.
func (c *chooser) anyFinal() bool {
	for _, v := range c.in.Versions {
		if !v.Unlisted && !c.in.V.Prerelease(v.Version) {
			return true
		}
	}
	return false
}

// finalMatches reports whether a listed, usable final release satisfies
// spec: pip's test for whether a spec takes prereleases.
func (c *chooser) finalMatches(spec string) bool {
	for i, v := range c.in.Versions {
		if v.Unlisted || c.in.V.Prerelease(v.Version) || c.compatOf(i).Disqualifies() {
			continue
		}
		if m, ok := c.in.V.Matches(spec, v.Version); ok && m {
			return true
		}
	}
	return false
}

// allow reports whether every spec that limits the update accepts
// version. A spec the resolver cannot judge (a git, path, or workspace
// spec) accepts nothing.
func (s specChecks) allow(version string) bool { return s.accept(s.specs, version) }

// limits reports whether there is any spec.
func (s specChecks) limits() bool { return len(s.specs)+len(s.loose) > 0 }

// matches reports whether every spec accepts version, those the update may
// leave included: the package manager's own update inside them could take
// it.
func (s specChecks) matches(version string) bool {
	return s.accept(s.specs, version) && s.accept(s.loose, version)
}

func (s specChecks) accept(checks []specCheck, version string) bool {
	for _, check := range checks {
		match, ok := s.v.Matches(check.spec, version)
		if !match && check.fallback != nil && s.v.Prerelease(version) {
			match, ok = check.fallback.MatchesPrerelease(check.spec, version)
		}
		if !ok || !match {
			return false
		}
	}
	return true
}
