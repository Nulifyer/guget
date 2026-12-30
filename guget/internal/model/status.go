package model

// Status is a row's one status, by a single precedence for every
// ecosystem. The constants are in that order: a row has the first status
// whose condition it meets.
type Status int

const (
	// StatusLoading (.): an assessment is on its way.
	StatusLoading Status = iota
	// StatusVulnerable (▲): a version the row describes has a known
	// vulnerability.
	StatusVulnerable
	// StatusFailed (✗): the registry could not answer.
	StatusFailed
	// StatusLatest (⇑): there is a newer version than u writes, or only one it
	// does not write, such as in a row guget cannot edit, that the project's
	// platforms can use.
	StatusLatest
	// StatusUpdate (↑): u writes a newer version, and none is newer still.
	StatusUpdate
	// StatusDeprecated (~): the registry marks the package or version
	// deprecated.
	StatusDeprecated
	// StatusUnusable (!): an installed version is one a project's platforms
	// cannot use.
	StatusUnusable
	// StatusUnchecked (?): nothing says whether the row is current:
	// vendored files guget cannot check, no version listed, a version in
	// use that no source lists, references whose lists share no version
	// and that are not each current, or a source that did not answer while another one did.
	StatusUnchecked
	// StatusNothingToCompare (-): a workspace member, a path or git
	// dependency, or a declaration with no version of its own.
	StatusNothingToCompare
	// StatusCurrent (✓): nothing newer to offer. A newer version only the
	// project's platforms cannot use still counts as current; the detail
	// says why it is not offered.
	StatusCurrent
)

func (s Status) String() string {
	switch s {
	case StatusLoading:
		return "loading"
	case StatusVulnerable:
		return "vulnerable"
	case StatusFailed:
		return "failed"
	case StatusLatest:
		return "latest"
	case StatusUpdate:
		return "update"
	case StatusDeprecated:
		return "deprecated"
	case StatusUnusable:
		return "unusable"
	case StatusUnchecked:
		return "unchecked"
	case StatusNothingToCompare:
		return "nothing-to-compare"
	case StatusCurrent:
		return "current"
	}
	return "unknown"
}

// Status is the row's status.
func (r *Row) Status() Status {
	switch {
	case r.State == Loading:
		return StatusLoading
	case r.Vulnerable():
		return StatusVulnerable
	case r.State == Failed:
		return StatusFailed
	case r.Update != "" && (r.ReadOnly() || r.Stable != "" && r.stableBeyondUpdate()):
		return StatusLatest
	case r.Update != "":
		return StatusUpdate
	case r.HeldBack, r.Stable != "" && !r.Offer.LatestCompat.NotOffered():
		// Only a has a version: outside the spec. One the platforms
		// cannot use is not offered. Nor does u write one that others keep
		// the row from.
		return StatusLatest
	case r.Deprecated != "":
		return StatusDeprecated
	case len(r.Unusable) > 0:
		return StatusUnusable
	case r.State == Unchecked, r.Unlisted != "", len(r.Unanswered) > 0:
		return StatusUnchecked
	case r.Target == "" && (!FromRegistry(r.Dep) || r.Current == ""):
		// ✓ would claim it was checked.
		return StatusNothingToCompare
	case r.State == NoCommonVersion && !r.EachCurrent || (r.State == Assessed && r.Target == "" && r.Offer.Latest == ""):
		// No registry listed a version (a build with no repositories),
		// or the references share none and are not each known to be
		// current: nothing says the row is.
		return StatusUnchecked
	}
	return StatusCurrent
}

// stableBeyondUpdate reports whether Stable is newer than what u writes. Build
// only sets Stable newer than Target, which is u's version; NuGet's list,
// until it builds its rows here, also shows a stable choice older than a
// prerelease target (under the compatible policy), which is no ⇑.
func (r *Row) stableBeyondUpdate() bool {
	if len(r.Refs) == 0 {
		return true
	}
	c, ok := r.Versioning().Compare(r.Stable, r.Update)
	return !ok || c > 0
}

// Rank is the row's place in the status sort, worst first, in the order of
// the status precedence. ⇑ and ↑ share a rank. A loading row ranks with
// current rows, unless it holds the rank it had before it started loading
// again (Held).
func (r *Row) Rank() int {
	s := r.Status()
	if s == StatusLoading {
		if r.Held > 0 {
			return r.Held - 1
		}
		s = StatusCurrent
	}
	if s >= StatusUpdate {
		return int(s) - 2
	}
	return int(s) - 1
}
