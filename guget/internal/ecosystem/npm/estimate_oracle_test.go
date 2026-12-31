package npm_test

import (
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem/npm"
	"github.com/nulifyer/guget/internal/ecosystem/npm/estimatetest"
)

func TestEstimateMatchesYarnAndDeno(t *testing.T) {
	const order = "deno's order decides which version overlapping ranges share"
	const shared = "deno moves locked requirements down to a version all of them allow; the lockfile guget writes has it"
	const notInstalled = "deno installs no optional or peer dependency of a project"
	estimatetest.Run(t, npm.RecordedLocks(), map[string]string{
		"deno/peers-optional-joins/outdated":                       "finding a locked package's optional peers would ask for every package again",
		"deno/bundled-and-deprecated-without-a-text/outdated":      "deno leaves out bundled packages; the lockfile guget writes does too",
		"deno/picked-lower-needed-by-another/outdated":             "deno gives up the version a changed requirement had, for the packages that need it too",
		"deno/locked-above-what-the-update-allows/outdated":        shared,
		"deno/direct-locked-above-what-the-update-allows/outdated": shared,
		"deno/workspace-links/no-lockfile":                         "the estimate links a member whatever its version",
		"deno/workspace-optional-and-peer/no-lockfile":             notInstalled,
		"deno/workspace-optional-and-peer/outdated":                notInstalled,
		"deno/workspace-order/outdated":                            order,
		"deno/workspace-root-edit/no-lockfile":                     order,
		"deno/ranges-deno-writes/outdated":                         order,
		"deno/probe-ranges-2/outdated":                             order,
	})
}
