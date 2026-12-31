package main

import (
	"fmt"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem/nuget"
	"github.com/nulifyer/guget/internal/edit"
)

// foldedFrom is how many files a package puts in or takes from a project
// (edit.Change.Of) before they are said in one line, and not each in its own.
const foldedFrom = 4

// fileVerb is what change does to its file.
func fileVerb(change edit.Change) string {
	switch {
	case change.Create:
		return "created"
	case change.Delete:
		return "deleted"
	}
	return "changed"
}

// writtenLines say what changes did to the files of paths, which were
// written: "changed App/App.csproj", "created App/a.js", and for a package's
// own files in a project, when there are more than three, "bootstrap 5.3.9: 44
// files created, 13 deleted in App". show names a file, and folder the
// project's folder, "" for the workspace's.
func writtenLines(changes []edit.Change, paths []string, show, folder func(string) string) []string {
	var written []edit.Change
	files := map[edit.PackageFile]int{}
	for _, path := range paths {
		change := edit.Change{Path: path}
		if at := slices.IndexFunc(changes, func(c edit.Change) bool { return !c.ReadOnly && c.Path == path }); at >= 0 {
			change = changes[at]
		}
		written = append(written, change)
		files[change.Of]++
	}
	var lines []string
	said := map[edit.PackageFile]bool{}
	for _, change := range written {
		if change.Of.Name == "" || files[change.Of] < foldedFrom {
			lines = append(lines, fileVerb(change)+" "+show(change.Path))
			continue
		}
		if said[change.Of] {
			continue
		}
		said[change.Of] = true
		var parts []string
		for _, verb := range []string{"created", "deleted", "changed"} {
			n := 0
			for _, c := range written {
				if c.Of == change.Of && fileVerb(c) == verb {
					n++
				}
			}
			switch {
			case n == 0:
			case len(parts) == 0:
				parts = append(parts, plural(n, "file")+" "+verb)
			default:
				parts = append(parts, fmt.Sprintf("%d %s", n, verb))
			}
		}
		line := strings.TrimSpace(change.Of.Name+" "+change.Of.Version) + ": " + strings.Join(parts, ", ")
		if in := folder(change.Of.Project); in != "" {
			line += " in " + in
		}
		lines = append(lines, line)
	}
	return lines
}

// folderIn names a folder under root for writtenLines.
func folderIn(root string) func(string) string {
	return func(folder string) string {
		if rel := relOrAbs(root, folder); rel != "." {
			return rel
		}
		return ""
	}
}

// foldedRows are rows, those of a plan, with a package's own files in one
// project as one row for each operation when there are more than three of
// them: the path is "44 files in App". The rows of a table are folded, and
// those a program reads are not.
func foldedRows(rows []nuget.PlanRow, base string) []nuget.PlanRow {
	type group struct{ project, name, version string }
	of := func(row nuget.PlanRow) group { return group{row.FileOf, row.Package, row.Version} }
	files := map[group]int{}
	for _, row := range rows {
		if row.FileOf != "" {
			files[of(row)]++
		}
	}
	at := map[nuget.PlanRow]int{}
	counts := map[int]int{}
	var out []nuget.PlanRow
	for _, row := range rows {
		if row.FileOf == "" || files[of(row)] < foldedFrom {
			out = append(out, row)
			continue
		}
		row.Path = ""
		if _, seen := at[row]; !seen {
			at[row], out = len(out), append(out, row)
		}
		counts[at[row]]++
	}
	for i, n := range counts {
		out[i].Path = plural(n, "file")
		if in := tablePath(base, out[i].FileOf); in != "." {
			out[i].Path += " in " + in
		}
	}
	return out
}

// tableRows is source, the rows of a result, as a table shows them.
func tableRows(source any, base string) any {
	switch rows := source.(type) {
	case []nuget.PlanRow:
		return foldedRows(rows, base)
	case *[]nuget.PlanRow:
		return foldedRows(*rows, base)
	}
	return source
}
