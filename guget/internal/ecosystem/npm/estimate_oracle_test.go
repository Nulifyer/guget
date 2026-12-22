package npm_test

import (
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem/npm"
	"github.com/nulifyer/guget/internal/ecosystem/npm/estimatetest"
)

func TestEstimateMatchesYarnAndDeno(t *testing.T) {
	const order = "deno's order decides which version overlapping ranges share"
	estimatetest.Run(t, npm.RecordedLocks(), map[string]string{
		"deno/peers-optional-joins/outdated":                   "finding a locked package's optional peers would ask for every package again",
		"deno/ranges-deno-writes/outdated":                     order,
		"deno/probe-ranges-2/outdated":                         order,
		"yarn1/workspaces-negated-and-unversioned/no-lockfile": "yarn 1 passes over a workspace without a version; guget shows what it declares",
	})
}
