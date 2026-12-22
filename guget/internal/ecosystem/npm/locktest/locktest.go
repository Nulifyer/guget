// Package locktest holds the shape of a recorded lockfile scenario: a
// project before and after a change, and what its package manager locked
// for each. The lockfile writers' tests hand theirs to estimatetest.
package locktest

import "net/http"

// Recorded is one scenario of one package manager's release.
type Recorded struct {
	Name          string
	Before, After map[string]string // path -> content
	Lockfile      string            // its name
	// Manager is the packageManager that says, without the lockfile, whose
	// project it is.
	Manager string
	// Fresh is the lockfile a first install wrote for Before, and Next
	// the one an install wrote for After over it. Next is empty when the
	// package manager failed, or was asked for more than an install.
	Fresh, Next string
	// OnlyNext leaves out the comparison without a lockfile, for a Fresh
	// that no first install writes.
	OnlyNext bool
	// Handler is the registry, before (0) and at (1) the change.
	Handler func(stage int) http.Handler
}
