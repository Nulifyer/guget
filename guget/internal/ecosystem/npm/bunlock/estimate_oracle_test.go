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
		above  = "bun binds a peer out of range to the copy above; guget gives it one in range until the lockfile is written"
		dedupe = "bun binds the new packages to the fewest new versions once all are resolved; the lockfile guget writes has it"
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
		"stale-dedupe-*/*/outdated":                     dedupe,
		"stale-order-by-name/*/outdated":                "bun resolves by name and keeps the version it finds first; the lockfile guget writes has it",
		"stale-workspace-keeps-the-range*/*/outdated":   "bun moves what depends on a package a project moved; the lockfile guget writes has it",
		"bundle-peer-on-a-prerelease/*/*":               copies,
		"peer-copies-upper-range-both-sides/*/*":        copies,
		"override-removed*/*/outdated":                  "a package keeps the version a removed override gave it until the lockfile is written",
		"peers-*/1.3*/outdated":                         older,
		"peers-workspace-gains-a-package/1.3*/*":        older,
		"peers-workspace-dependency-and-peer/1.3*/*":    older,
		"peers-pick-of-a-served-peer/*/*":               "bun picks a version that suits all who ask for the peer; the lockfile guget writes has it",
		"peers-workspace-change-moves-another/*/*":      "without a lockfile guget resolves a project apart from the others of its workspace",
		"peers-beside-a-locked-unmet-peer/*/*":          above,
		"peers-new-copy-beside-a-locked-range/*/*":      above,
		"peers-of-an-installed-peer-provided/*/*":       above,
		"peers-above-lists-it-as-a-peer/*/*":            above,
		"peers-no-shared-version/*/*":                   above,
		"peers-locked-peer-loses-its-copy/*/*":          above,
		"peers-no-version/*/*":                          above,
		"peers-peers-in-a-circle/*/*":                   above,
		"peers-stays-beside-a-locked-peer/*/*":          "bun may keep the old copy for a new package",
		"peers-workspace-peer-in-dedupe/*/*":            above,
		"peers-locked-copy-counts-in-dedupe/*/*":        dedupe,
		"peers-locked-copy-once-peers-came/*/*":         "bun may keep the old copy for a new package",
		"peers-unmet-by-two-served/*/*":                 above,
		"peers-own-peer-of-a-changed-workspace/*/*":     above,
		"peers-prerelease-picks/*/outdated":             "bun takes latest for such a range only where the range starts there; the lockfile guget writes has it",
		"peers-prerelease-copies/*/outdated":            "bun keeps the version it finds first; the lockfile guget writes has it",
		"peers-tilde-before-a-range/*/*":                "bun keeps the version it finds first; the lockfile guget writes has it",
	})
}
