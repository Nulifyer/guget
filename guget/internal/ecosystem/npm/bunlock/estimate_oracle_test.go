package bunlock_test

import (
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem/npm/bunlock"
	"github.com/nulifyer/guget/internal/ecosystem/npm/estimatetest"
)

func TestEstimateMatchesBun(t *testing.T) {
	const (
		older  = "bun 1.3 resolves it otherwise than 1.4, which guget follows"
		copies = "two copies of one version resolve their peers apart; guget shows the package once"
	)
	estimatetest.Run(t, bunlock.RecordedLocks(t, estimatetest.Document), map[string]string{
		"workspaces/1.3*/outdated":                      older,
		"latest-tag-and-deprecated/1.3*/outdated":       older,
		"remove-a-peer-target-two-loaded/1.3*/outdated": older,
		"remove-an-optional-peer-target/1.3*/outdated":  older,
		"scoped-override/1.3*/*":                        older,
		"root-peer-moves*/1.3*/outdated":                older,
		"workspace-peer-moves/1.3*/outdated":            older,
		"peer-copies-upper-range/1.3*/*":                older,
		"workspaces-peer-copies/*/no-lockfile":          "without a lockfile guget resolves a project apart from the others of its workspace",
		"bundle-peer-on-a-prerelease/*/*":               copies,
		"peer-copies-upper-range-both-sides/*/*":        copies,
	})
}
