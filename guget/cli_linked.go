package main

import (
	"cmp"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem/nuget"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/feed"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/framework"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
	nugetversion "github.com/nulifyer/guget/internal/ecosystem/nuget/version"
	"github.com/nulifyer/guget/internal/set"
)

// versionSelector is the version an update writes into one reference, and
// whether there is one.
type versionSelector func(*msbuild.ParsedProject, msbuild.PackageReference) (string, bool)

// linkedDeclaration is one definition of a package in a project's own file:
// the project as the frameworks reading it see it, the reference with the
// version written for them, and the definition's key in linkedChoices.
type linkedDeclaration struct {
	project   *msbuild.ParsedProject
	installed msbuild.PackageReference
	key       string
}

// linkedDeclarations are the definitions of ref in project: one, or one
// per group of frameworks (nuget.DeclarationViews).
func linkedDeclarations(project *msbuild.ParsedProject, ref msbuild.PackageReference) []linkedDeclaration {
	views := nuget.DeclarationViews(project, ref)
	if len(views) < 2 {
		return []linkedDeclaration{{project, ref, nuget.OwnerKey(filepath.Clean(project.FilePath))}}
	}
	out := make([]linkedDeclaration, len(views))
	for i, view := range views {
		out[i] = linkedDeclaration{view.Project, view.Ref, linkedViewKey(view.Project)}
	}
	return out
}

// linkedViewKey is the key of the definition that project's frameworks read.
func linkedViewKey(project *msbuild.ParsedProject) string {
	var frameworks []string
	for tf := range project.TargetFrameworks {
		frameworks = append(frameworks, tf.String())
	}
	return nuget.OwnerKey(filepath.Clean(project.FilePath)) + "\x00" + frameworkKey(frameworks)
}

// linkedChoice is the version linkedChoices chose for project, or for the
// definition its frameworks read when its file has several.
func linkedChoice(chosen map[string]string, project *msbuild.ParsedProject) (version string, ok bool) {
	if version, ok = chosen[linkedViewKey(project)]; !ok {
		version, ok = chosen[nuget.OwnerKey(filepath.Clean(project.FilePath))]
	}
	return version, ok
}

// linkedChoices are the versions list and show choose: the version each project of a
// linked group takes, and each project capped by one referencing it,
// empty where it stays, by linkedDeclaration.key. Other projects are
// not in it, and it is nil when there are none. With pinsStay (an update
// that leaves exact pins where they are, as --all does without
// --include-pinned), a pin or a hold of a project referencing another
// caps it: the referenced project does not move past the version the pin
// keeps, since restore would refuse that (NU1605). capped says so for
// each: "M.csproj stays at 6.0.0: S6.csproj pins Npgsql to [6.0.0]".
func linkedChoices(snapshot *workspaceSnapshot, metadata cliMetadata, targets []*msbuild.ParsedProject, packageID string, policy UpdateTarget, pinsStay bool, own versionSelector) (chosen map[string]string, linked, capped []string) {
	chosen, linked, groups := linkedGroupChoices(snapshot, metadata, targets, packageID, policy, !pinsStay, own)
	// Every declaration in a project's own file, and where it ends.
	type declared struct {
		linkedDeclaration
		pinned bool
	}
	var all []declared
	for _, project := range targets {
		if !sameOwnerFile(project.SourceFileForPackage(packageID), project.FilePath) {
			continue
		}
		for ref := range project.Packages {
			if strings.EqualFold(ref.Name, packageID) {
				for _, d := range linkedDeclarations(project, ref) {
					requested := cmp.Or(d.installed.Requested, d.installed.Version.Raw)
					all = append(all, declared{d, d.installed.Locked || nugetversion.Held(requested)})
				}
			}
		}
	}
	if len(all) < 2 {
		return chosen, linked, nil
	}
	slices.SortFunc(all, func(a, b declared) int { return strings.Compare(a.project.FilePath, b.project.FilePath) })
	references := nuget.ProjectReferences(snapshot.ParsedProjects)
	moving := func(d declared) string {
		if version, ok := chosen[d.key]; ok {
			return version
		}
		if d.installed.Locked && pinsStay {
			return ""
		}
		version, ok := own(d.project, d.installed)
		if !ok {
			return ""
		}
		if requested := cmp.Or(d.installed.Requested, d.installed.Version.Raw); pinsStay && !d.installed.Locked && nugetversion.Held(requested) {
			if inside, ok := (nugetversion.Versioning{}).Matches(requested, version); !ok || !inside {
				return "" // a bulk update keeps the hold
			}
		}
		return version
	}
	final := func(d declared) nugetversion.SemVer {
		if version := moving(d); version != "" {
			return nugetversion.ParseSemVer(version)
		}
		// A float is at what restore resolves it to.
		var info *feed.PackageInfo
		if metadata.packages != nil {
			info = metadata.forProject(packageID, d.project.FilePath).Info
		}
		return rowVersion(d.installed, info)
	}
	// usable reports whether d's project can take version: listed by its
	// sources, and under the compatible policies usable by its frameworks.
	usable := func(d declared, version nugetversion.SemVer) bool {
		if metadata.packages == nil {
			return false
		}
		info := metadata.forProject(packageID, d.project.FilePath).Info
		if info == nil {
			return false
		}
		listed := listedVersion(info, version.String())
		if listed == nil {
			return false
		}
		if !updateTargetOrDefault(string(policy)).ChecksCompatibility() {
			return true
		}
		frameworks := set.New[framework.TargetFramework]()
		for tf := range snapshot.frameworksFor(d.project)[strings.ToLower(packageID)] {
			frameworks.Add(tf)
		}
		for tf := range d.project.TargetFrameworks {
			frameworks.Add(tf)
		}
		compat := compatibilityOf(info, listed, frameworks)
		return compat == framework.FrameworkCompatible || compat == framework.FrameworkFallback
	}
	for changed := true; changed; {
		changed = false
		for _, a := range all {
			for _, b := range all {
				if a.project == b.project || moving(b) == "" || !slices.ContainsFunc(references[a.project.FilePath], func(path string) bool { return sameOwnerFile(path, b.project.FilePath) }) {
					continue
				}
				if !final(a).IsValid() || !final(b).IsNewerThan(final(a)) {
					continue
				}
				if chosen == nil {
					chosen = map[string]string{}
				}
				// b goes no further than a ends: up to there, when that
				// is a move it can make, else it stays.
				chosen[b.key] = ""
				at := cmp.Or(b.installed.Version.String(), cmp.Or(b.installed.Requested, b.installed.Version.Raw))
				var info *feed.PackageInfo
				if metadata.packages != nil {
					info = metadata.forProject(packageID, b.project.FilePath).Info
				}
				if limit := final(a); limit.IsNewerThan(rowVersion(b.installed, info)) && usable(b, limit) {
					chosen[b.key], at = limit.String(), ""
				}
				changed = true
				if a.pinned {
					why := stayReason(a.project.FileName, packageID, cmp.Or(a.installed.Requested, a.installed.Version.Raw), "", true, false)
					note := stayNote(b.project.FileName, at, why)
					if at == "" {
						note = stopNote(b.project.FileName, chosen[b.key], why)
					}
					if !slices.Contains(capped, note) {
						capped = append(capped, note)
					}
				}
			}
		}
	}
	// "linked projects share" a version only when at least two projects
	// of one group end on it.
	shared := linked[:0:0]
	for _, version := range linked {
		at := map[int]string{} // a project of the group that ends on it
		for _, d := range all {
			if g, ok := groups[d.key]; ok && final(d).Equal(nugetversion.ParseSemVer(version)) {
				if at[g] == "" {
					at[g] = d.project.FilePath
				} else if at[g] != d.project.FilePath {
					shared = append(shared, version)
					break
				}
			}
		}
	}
	return chosen, shared, capped
}

// linkedGroupChoices are the versions of linkedChoices' groups of linked
// projects, nil when there is no group, and the group of each project in
// one, by linkedDeclaration.key. With pinsMove (--include-pinned) an
// exact pin or a hold moves on purpose, and joins its group: a pin keeps
// its brackets, and a hold its form. A hold whose form cannot reach its
// group's version (a bounded range it is past) stays out, as without
// pinsMove.
func linkedGroupChoices(snapshot *workspaceSnapshot, metadata cliMetadata, targets []*msbuild.ParsedProject, packageID string, policy UpdateTarget, pinsMove bool, own versionSelector) (chosen map[string]string, linked []string, groups map[string]int) {
	var members []linkedDeclaration
	for _, project := range targets {
		if !sameOwnerFile(project.SourceFileForPackage(packageID), project.FilePath) {
			continue // a central or imported version: one declaration already
		}
		for ref := range project.Packages {
			if !strings.EqualFold(ref.Name, packageID) {
				continue
			}
			for _, d := range linkedDeclarations(project, ref) {
				if ref := d.installed; ref.Locked && pinsMove || !ref.Locked && (pinsMove || !nugetversion.Held(cmp.Or(ref.Requested, ref.Version.Raw))) {
					members = append(members, d)
				}
			}
		}
	}
	for {
		chosen, linked, groups = linkedMemberChoices(snapshot, metadata, members, packageID, policy, own)
		// A hold its group's version is past, in a form that cannot
		// follow it, leaves the group.
		kept := members[:0:0]
		for _, m := range members {
			requested := cmp.Or(m.installed.Requested, m.installed.Version.Raw)
			if !m.installed.Locked && nugetversion.Held(requested) {
				if version := chosen[m.key]; version != "" {
					hold := nugetversion.Versioning{}
					inside, _ := hold.Matches(requested, version)
					if _, ok := hold.Rewrite(requested, version); !inside && !ok {
						continue
					}
				}
			}
			kept = append(kept, m)
		}
		if len(kept) == len(members) {
			return chosen, linked, groups
		}
		members = kept
	}
}

// linkedMemberChoices is linkedGroupChoices for members, the declarations
// that may link.
func linkedMemberChoices(snapshot *workspaceSnapshot, metadata cliMetadata, members []linkedDeclaration, packageID string, policy UpdateTarget, own versionSelector) (chosen map[string]string, linked []string, groups map[string]int) {
	type member = linkedDeclaration
	if len(members) < 2 {
		return nil, nil, nil
	}
	members = slices.Clone(members)
	// at is the version a member is at: a float at what restore
	// resolves it to.
	at := func(i int) nugetversion.SemVer {
		var info *feed.PackageInfo
		if metadata.packages != nil {
			info = metadata.forProject(packageID, members[i].project.FilePath).Info
		}
		return rowVersion(members[i].installed, info)
	}
	slices.SortFunc(members, func(a, b member) int { return strings.Compare(a.project.FilePath, b.project.FilePath) })
	references := nuget.ProjectReferences(snapshot.ParsedProjects)
	caps := newCapReader(snapshot, metadata)
	refers := func(a, b member) bool {
		return slices.ContainsFunc(references[a.project.FilePath], func(path string) bool { return sameOwnerFile(path, b.project.FilePath) })
	}
	parent := make([]int, len(members))
	for i := range parent {
		parent[i] = i
	}
	var find func(int) int
	find = func(i int) int {
		if parent[i] != i {
			parent[i] = find(parent[i])
		}
		return parent[i]
	}
	linkedAny := false
	for i := range members {
		for j := range members {
			if i != j && members[i].project != members[j].project && refers(members[i], members[j]) {
				parent[find(i)] = find(j)
				linkedAny = true
			}
		}
	}
	if !linkedAny {
		return nil, nil, nil
	}
	chosen = map[string]string{} // by linkedDeclaration.key
	groups = map[string]int{}
	byRoot := map[int][]int{}
	var order []int
	for i := range members {
		root := find(i)
		if _, seen := byRoot[root]; !seen {
			order = append(order, root)
		}
		byRoot[root] = append(byRoot[root], i)
	}
	for _, root := range order {
		group := byRoot[root]
		if len(group) < 2 {
			continue
		}
		for _, i := range group {
			groups[members[i].key] = root
		}
		mine := make([]string, len(group))
		for k, i := range group {
			mine[k], _ = own(members[i].project, members[i].installed)
		}
		paths := make([]string, len(group))
		installed := make([]msbuild.PackageReference, len(group))
		frameworks := set.New[framework.TargetFramework]()
		for k, i := range group {
			paths[k] = members[i].project.FilePath
			installed[k] = members[i].installed
			if requested := cmp.Or(installed[k].Requested, installed[k].Version.Raw); !installed[k].Locked && nugetversion.Held(requested) {
				// A hold that joins moves on purpose: it does not keep
				// the group inside it.
				if v := at(i); v.IsValid() {
					installed[k].Requested, installed[k].Version = v.String(), v
				}
			}
			for tf := range members[i].project.TargetFrameworks {
				frameworks.Add(tf)
			}
		}
		var info *feed.PackageInfo
		if metadata.packages != nil {
			info = feed.IntersectScopedMetadata(metadata.mapping.ScopesForPaths(paths...), metadata.packages[strings.ToLower(packageID)]).Info
		}
		// The newest version every member can use, whether or not it
		// moves anyone: a member already there, or past it, still keeps
		// the others at it.
		// No member moves past a cap another installed package puts on it.
		projects := make([]*msbuild.ParsedProject, len(group))
		for k, i := range group {
			projects[k] = members[i].project
		}
		limits := caps.limitsOn(projects, packageID, policy)
		if candidate := assessPackageCapped(info, installed, frameworks, policy, limits).Candidate; candidate != nil {
			together := candidate.SemVer
			for k, i := range group {
				version := ""
				if together.IsNewerThan(at(i)) {
					version = together.String()
				}
				chosen[members[i].key] = version
				if version != mine[k] && version != "" && !slices.Contains(linked, version) {
					linked = append(linked, version)
				}
			}
			continue
		}
		// No one version: each its own, none newer than what a project
		// referencing it ends on.
		final := make([]nugetversion.SemVer, len(group))
		versions := slices.Clone(mine)
		for k, i := range group {
			final[k] = at(i)
			if versions[k] != "" {
				final[k] = nugetversion.ParseSemVer(versions[k])
			}
		}
		for changed := true; changed; {
			changed = false
			for a := range group {
				for b := range group {
					if a == b || versions[b] == "" || !refers(members[group[a]], members[group[b]]) || !final[b].IsNewerThan(final[a]) {
						continue
					}
					// Any version b could take below final[a] is one a could
					// take too, so the group would share it: b stays.
					versions[b], final[b] = "", at(group[b])
					changed = true
				}
			}
		}
		for k, i := range group {
			chosen[members[i].key] = versions[k]
		}
	}
	return chosen, linked, groups
}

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
