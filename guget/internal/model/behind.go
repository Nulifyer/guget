package model

import "slices"

// Behind is a declaration that an update of one project leaves below the
// version a project linked to it by project references moves to, or for a
// version the user picked, at another one.
type Behind struct {
	Ref Ref
	// At is the version it stays at.
	At string
	// References reports that its project builds against the moved one,
	// so restore can refuse the result as a downgrade (NuGet's NU1605).
	References bool
	// Referenced reports that it stays newer and the moved project builds
	// against its project, which restore can refuse too.
	Referenced bool
}

// LeftBehind are the declarations among all, other than edited, that an
// update moving edited[i] to versions[i] leaves below the version of a
// project linked to theirs by project references: the projects u on All
// Projects would have moved with them. The user chose to move one project
// only; the update goes ahead, and this is what to warn about. Each
// declaration is listed once, in the order of all. With picked, versions are
// the one the user named, and the declarations left above it are listed too.
func LeftBehind(all, edited []Ref, versions []string, picked bool) []Behind {
	var out []Behind
	for _, r := range all {
		if slices.Contains(edited, r) {
			continue
		}
		v := r.Project.Adapter.Versioning()
		at := versionOf(resolvedDependency(r), v).current
		if at == "" {
			continue
		}
		b := Behind{Ref: r, At: at}
		behind := false
		for i, e := range edited {
			if e.Project == r.Project || e.Project.Ecosystem != r.Project.Ecosystem || i >= len(versions) {
				continue
			}
			references := slices.Contains(r.Project.References, e.Project.Manifest)
			referenced := slices.Contains(e.Project.References, r.Project.Manifest)
			if !references && !referenced {
				continue
			}
			c, ok := v.Compare(at, versions[i])
			switch {
			case ok && c < 0:
				behind = true
				b.References = b.References || references
			case ok && c > 0 && picked:
				behind = true
				b.Referenced = b.Referenced || referenced
			}
		}
		if behind {
			out = append(out, b)
		}
	}
	return out
}
