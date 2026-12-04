package libman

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
	if len(u.Changes) != 1 || len(u.Commands) != 0 {
		return edit.Change{}, fmt.Errorf("the update is %d edits and %d commands, want one edit", len(u.Changes), len(u.Commands))
	}
	return u.Changes[0], nil
}
