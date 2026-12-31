package pnpmlock_test

import (
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem/npm/estimatetest"
	"github.com/nulifyer/guget/internal/ecosystem/npm/pnpmlock"
)

func TestEstimateMatchesPnpm(t *testing.T) {
	const nine = "pnpm 9 passes over the overrides of pnpm-workspace.yaml, and the project pins no pnpm"
	const compat = "the estimate reads manifests as published, without what pnpm adds to them; the lockfile guget writes has it"
	estimatetest.Run(t, pnpmlock.RecordedLocks(t, estimatetest.Document), map[string]string{
		"override-*/9/*":                                              nine,
		"late-deprecation-override/9/outdated":                        nine,
		"override-removed/10/outdated":                                "pnpm 10 keeps the version an override gave; 11 and later resolve it again",
		"override-package-json/10/outdated":                           "the project pins no pnpm, and 11 and later pass over package.json's pnpm field",
		"peer-reached-again/*/outdated":                               "pnpm resolves the package with a moved peer again",
		"stale-project-added/12/outdated":                             "pnpm 12 lets no other project's ranges steer a new dependency",
		"stale-project-adds-what-another-moves/12/outdated":           "pnpm 12 lets no other project's ranges steer a new dependency",
		"stale-locked-above-what-a-new-package-brings/1[12]/outdated": "since pnpm 11 a version resolved above a new package wins over a locked one",
		"stale-dependency-of-what-moves/*/outdated":                   "pnpm drops the old dependencies of what moves out of its range",
		"random-04/*/outdated":                                        "which of pnpm's fetches returns first decides",
		"inplace-*/*/outdated":                                        "the estimate keeps what an outdated lockfile has, where pnpm 10 resolves it again and later ones move only the project",
		"respec-*/*/*":                                                "the estimate does not pick again, or keep, what a changed range had",
		"peer-missing-exact*/*/outdated":                              "the estimate takes the required version, and pnpm before 10.30.2 a higher one",
		"peer-missing-optional-narrows/*/outdated":                    "the estimate does not narrow a required peer by an optional one",
		"peer-optional-root-or-below/*/outdated":                      "the estimate takes the workspace root's version for an optional peer",
		"peer-optional-out-of-range/*/outdated":                       "the estimate does not narrow a required peer by an optional one",
		"young-*/*/outdated":                                          "the estimate reads a tag the release-age gate holds back, and an empty deprecation, otherwise than pnpm",
		"ownpeer-*/*/*":                                               "the estimate takes a package's own dependency where pnpm makes it a peer alone",
		"older-*/*/outdated":                                          "the estimate weighs versions, peers and in-place edits as the newest release of a major does, or keeps what the lockfile has",
		"peer-optional-from-root-gone/*/no-lockfile":                  "the estimate does not give a member an optional peer pnpm installed for the workspace root",
		"compat-*/*/*":                                                compat,
		"optpeer-meta-*/9/no-lockfile":                                "the estimate gives a peer that only peerDependenciesMeta names a version too",
		"optpeer-meta-*/10/no-lockfile":                               "the estimate gives a peer that only peerDependenciesMeta names a version too",
		"workspace-order-per-project/*/*":                             "the order in which pnpm resolves the projects decides",
		"override-same-as-spec-removed/10/outdated":                   "pnpm 10 keeps the locked version when an override goes",
		"catalog-moves-down-elsewhere/11/outdated":                    "the estimate does not weigh what another project's catalog entry names",
		"optional-peer-root-version-withheld/*/outdated":              "the estimate gives a member the root's version for an optional peer it does not fit",
		"catalog-entry-widens/10/outdated":                            "pnpm 10 moves a dependency down to the version a project names",
		"resolved-above-decides/*/outdated":                           "the order in which pnpm resolves packages decides",
		"override-gone-below-new/10/outdated":                         "pnpm 10 keeps the locked version when an override goes",
		"dependency-becomes-missing-peer/*/outdated":                  "pnpm moves the dependency of a peer it installs down to the version the project names",
		"peer-raises-dependency/12/outdated":                          "pnpm 12 moves a project's own dependency for a peer",
		"optpeer-*/*/outdated":                                        "the estimate gives an optional peer the highest version other packages have, and not the one an outdated lockfile has",
		"rootpeer-*/*/outdated":                                       "the estimate gives a member the root's package with the root's peers",
		"peercycle-ws-two*/*/outdated":                                "the estimate gives a member the root's package with the root's peers",
		"depcycle-*/*/outdated":                                       "the estimate keeps the locked version pnpm 11 moves below a moved package",
		"pick-*/*/outdated":                                           "the estimate gives an optional peer the highest version other packages have, and not the one an outdated lockfile has",
		"pick-root-only*/*/no-lockfile":                               "the estimate does not give the root an optional peer that a member brings",
		"optpeer-ws-*/*/no-lockfile":                                  "without a lockfile the estimate reads one project, and not what another one brings for its optional peers",
	})
}
