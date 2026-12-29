package main

import (
	"strings"

	"github.com/nulifyer/guget/internal/model"
)

// withheldWhy says why guget leaves out the only versions newer than row's,
// such as a release-age gate, and names the newest; "" when nothing newer is
// left out, or when the row has a newer version to offer.
func withheldWhy(row model.Row) string {
	if row.Withheld == "" || row.UpdateTo() != "" || row.PastHold != "" || row.Stable != "" {
		return ""
	}
	return strings.TrimSuffix(row.WithheldReason, ".")
}

// withheldNotes are the withheldWhy of refs, one for each project.
func withheldNotes(refs []ecoRef) []string {
	var notes []string
	seen := map[*ecoProject]bool{}
	for _, ref := range refs {
		if why := withheldWhy(newEcoPackageRow(ref.project, ref.index).eco.Row); why != "" && !seen[ref.project] {
			seen[ref.project] = true
			notes = append(notes, ecoProjectName(ref.project)+": nothing newer; "+why)
		}
	}
	return notes
}
