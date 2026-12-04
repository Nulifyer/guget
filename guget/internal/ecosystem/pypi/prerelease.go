package pypi

// MatchesPrerelease is Matches with prereleases allowed, as pip's resolver
// tests a spec once no final release satisfies it (packaging's
// SpecifierSet.filter falls back to prereleases; Poetry does the same).
// It is the updates.PrereleaseFallback capability.
func (Versioning) MatchesPrerelease(spec, version string) (bool, bool) {
	c, err := parseConstraint(spec)
	if err != nil {
		return false, false
	}
	v, err := ParseVersion(version)
	if err != nil {
		return false, false
	}
	return c.allows(v), true
}
