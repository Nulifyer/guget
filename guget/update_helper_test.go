package main

import (
	"fmt"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/edit"
)

// manifestChange is the one manifest edit an UpdateVersion plans, for
// tests of its edits. It fails when the update is anything else, such as a
// lockfile command.
func manifestChange(u ecosystem.Update, err error) (edit.Change, error) {
	if err != nil {
		return edit.Change{}, err
	}
	// Guards (edit.Guard) check files the update read; they write nothing.
	var edits []edit.Change
	for _, change := range u.Changes {
		if !change.ReadOnly {
			edits = append(edits, change)
		}
	}
	if len(edits) != 1 || len(u.Commands) != 0 {
		return edit.Change{}, fmt.Errorf("the update is %d edits and %d commands, want one edit", len(edits), len(u.Commands))
	}
	return edits[0], nil
}
