package gomod

import (
	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/updates"
)

// offerAt is what guget offers a requirement at spec from r, under
// compatible-stable: Candidate is u's choice (the newest version spec
// matches, by the prerelease rule) and Latest the latest stable version.
func offerAt(spec string, r ecosystem.Assessment) updates.Offer {
	return updates.Choose(updates.Input{
		V:           Versioning{},
		Versions:    r.Versions,
		Floors:      []updates.Floor{{Version: spec, Spec: spec}},
		Recommended: r.Recommended,
	}, updates.CompatibleStable)
}

// wantedFor is u's choice for a requirement at spec: offerAt's Candidate.
func wantedFor(spec string, r ecosystem.Assessment) string { return offerAt(spec, r).Candidate }

// latestFor is the latest stable version for a requirement at spec:
// offerAt's Latest.
func latestFor(spec string, r ecosystem.Assessment) string { return offerAt(spec, r).Latest }
