package main

import (
	"fmt"
	"strings"

	"github.com/nulifyer/guget/internal/model"
)

// skippedCounts is what an update of many packages leaves alone, by reason.
type skippedCounts struct {
	// pinned are the outdated declarations kept by an exact pin or a hold, and
	// readOnly those Guget cannot edit: declarations, as update's warnings
	// count them, also of a package that moves elsewhere.
	pinned, readOnly int
	// The rest are packages none of whose declarations moves. loading are
	// those whose data has not arrived; waiting those whose every move needs
	// another package first, which the run does not move far enough
	// (model.Settle).
	loading, waiting int
	// limited are those whose every move another installed package caps with a
	// limit no version of it lifts (Blocker.Limit).
	limited int
	// unanswered are the outdated ones left alone because one of their
	// sources did not answer: the target was chosen without its versions.
	unanswered int
	// shared are those that take their version from one definition with
	// another package, and have no newer version in common with it.
	shared int
}

// total is how many the counts name together.
func (c skippedCounts) total() int {
	return c.pinned + c.readOnly + c.unanswered + c.waiting + c.limited + c.shared + c.loading
}

// skippedText is "3 pinned, 2 read-only", or "".
func (c skippedCounts) skippedText() string {
	needs := "need"
	if c.waiting == 1 {
		needs = "needs"
	}
	var parts []string
	for _, part := range []struct {
		n    int
		what string
	}{
		{c.pinned, "pinned"},
		{c.readOnly, "read-only"},
		{c.unanswered, "not fully checked"},
		{c.waiting, needs + " another package first"},
		{c.limited, "capped by another package"},
		{c.shared, "sharing a version with no newer one in common"},
		{c.loading, "still loading"},
	} {
		if part.n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", part.n, part.what))
		}
	}
	return strings.Join(parts, ", ")
}

// outdatedLeft counts the outdated declarations s leaves where they are,
// whatever for, also of a package none of whose declarations moves.
func (s bulkSettlement) outdatedLeft() int {
	n := 0
	for _, move := range s.withoutFollowers().Moves {
		if move.To == "" && move.Own != "" {
			n++
		}
	}
	return n
}

// nothingNewer counts those of moves that stay as nothing is newer for them.
func nothingNewer(moves []model.SettledMove) int {
	n := 0
	for _, move := range moves {
		if move.To == "" && move.Own == "" && !move.Along && move.Why != model.WhyReadOnly && move.Why != model.WhyLoading {
			n++
		}
	}
	return n
}

// heldBack counts the outdated declarations s leaves alone for an exact pin,
// and those for a hold with nothing newer inside it. One that --include-pinned
// cannot take past its range (Bound) is in neither.
func (s bulkSettlement) heldBack() (pinned, held int) {
	for _, move := range s.Moves {
		switch {
		case move.Own == "":
		case move.Why == model.WhyPinned:
			pinned++
		case move.Why == model.WhyHeld && !move.Bound:
			held++
		}
	}
	return pinned, held
}
