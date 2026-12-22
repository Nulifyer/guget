package pnpmlock_test

import (
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem/npm/estimatetest"
	"github.com/nulifyer/guget/internal/ecosystem/npm/pnpmlock"
)

func TestEstimateMatchesPnpm(t *testing.T) {
	const nine = "pnpm 9 passes over the overrides of pnpm-workspace.yaml, and the project pins no pnpm"
	estimatetest.Run(t, pnpmlock.RecordedLocks(t, estimatetest.Document), map[string]string{
		"override-*/9/*":                       nine,
		"late-deprecation-override/9/outdated": nine,
		"override-removed/10/outdated":         "pnpm 10 keeps the version an override gave; 11 and later resolve it again",
		"override-package-json/10/outdated":    "the project pins no pnpm, and 11 and later pass over package.json's pnpm field",
		"peer-reached-again/*/outdated":        "pnpm resolves the package with a moved peer again",
		"random-04/*/outdated":                 "which of pnpm's fetches returns first decides",
	})
}
