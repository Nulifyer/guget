package main

import (
	"path/filepath"
	"strconv"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem/nuget"
)

// linkedStay is "S6.csproj and S8.csproj are linked and stay", and the
// pronoun for them.
func linkedStay(names []string) (who, them string) {
	switch len(names) {
	case 1:
		return names[0] + " is linked and stays", "it"
	case 2:
		return names[0] + " and " + names[1] + " are linked and stay", "them"
	}
	return names[0] + " and " + strconv.Itoa(len(names)-1) + " more linked projects stay", "them"
}

func sameOwnerFile(a, b string) bool {
	return nuget.OwnerKey(filepath.Clean(a)) == nuget.OwnerKey(filepath.Clean(b))
}

// linkedNotes are what an update of packageID says about linked projects:
// "Npgsql: linked projects share 8.0.9", and each project a pin keeps
// where it is, "Npgsql: M.csproj stays at 6.0.0: S6.csproj pins Npgsql
// to [6.0.0]".
func linkedNotes(packageID string, linked, capped []string) []string {
	var notes []string
	if len(linked) > 0 {
		notes = append(notes, packageID+": "+linkedShare+strings.Join(linked, " and "))
	}
	for _, note := range capped {
		notes = append(notes, packageID+": "+note)
	}
	return notes
}
