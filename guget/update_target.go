package main

import (
	"github.com/nulifyer/guget/internal/updates"
)

// UpdateTarget is the update-target policy, owned by internal/updates (see
// updates.Policy for the rule).
type UpdateTarget = updates.Policy

const (
	UpdateTargetCompatibleStable = updates.CompatibleStable
	UpdateTargetCompatible       = updates.Compatible
	UpdateTargetStable           = updates.Stable
)

// parseUpdateTarget accepts a policy name or alias in any case.
func parseUpdateTarget(value string) (UpdateTarget, bool) { return updates.ParsePolicy(value) }

// updateTargetOrDefault parses a configured policy, falling back to the
// default for an empty or unknown value (settings report the warning).
func updateTargetOrDefault(value string) UpdateTarget { return updates.PolicyOrDefault(value) }
