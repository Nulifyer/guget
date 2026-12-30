package arbor_test

import (
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem/npm/arbor"
	"github.com/nulifyer/guget/internal/ecosystem/npm/estimatetest"
)

func TestEstimateMatchesNpm(t *testing.T) {
	const (
		below  = "the lockfile does not record overrides, and guget calls it outdated only where a package's own parent is overridden"
		nests  = "where npm nests a copy decides the version"
		peers  = "npm replaces or overrides a peer as it resolves the packages in its own order"
		reruns = "npm changes its own lockfile when it runs again; guget reads the one there is"
	)
	estimatetest.Run(t, arbor.RecordedLocks(estimatetest.Document), map[string]string{
		"overrides-nested-*/outdated":                     below,
		"overrides-versioned-key-with-children/outdated":  "npm leaves out the override of a version it installs in another range",
		"overrides-plain-in-a-workspace/outdated":         "npm install does not apply a changed override to a workspace's packages; guget says so",
		"peers-overridden-over-the-old-lockfile/outdated": "npm overrides a peer the old lockfile leaves unmet; the estimate gives it its own copy",
		"random-10/outdated":                              nests,
		"random-29/no-lockfile":                           nests,
		"random-35/no-lockfile":                           nests,
		"random-37/outdated":                              nests,
		"random-38/no-lockfile":                           nests,
		"rerun-random-*/no-lockfile":                      nests,
		"random-2681/*":                                   peers,
		"random-3271/no-lockfile":                         peers,
		"random-4918/no-lockfile":                         peers,
		"random-29/outdated":                              reruns,
		"rerun-random-*/outdated":                         reruns,
	})
}
