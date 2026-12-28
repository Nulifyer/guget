package main

import (
	"cmp"
	"fmt"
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

// linkedVersions is how an update of packageID in targets gives projects
// linked by ProjectReference one version, as the TUI's u does
// (model.refTargets): the targets that reference the package in their own
// file, unpinned and unheld, are grouped by the project references among
// them. A group takes the newest version every one of its projects can
// use, from the sources all of them may use; a project already newer
// stays. When there is none, each takes own's version, except a project
// that would then end newer than a project referencing it, which stays
// (NU1605). select is own for every other reference, and linked lists the
// versions a group shares where a project's own would differ.
func linkedVersions(snapshot *workspaceSnapshot, metadata cliMetadata, targets []*msbuild.ParsedProject, packageID string, policy UpdateTarget, pinsStay bool, own versionSelector) (selectVersion versionSelector, linked, capped []string) {
	chosen, linked, capped := linkedChoices(snapshot, metadata, targets, packageID, policy, pinsStay, own)
	if chosen == nil {
		return own, nil, nil
	}
	return func(project *msbuild.ParsedProject, installed msbuild.PackageReference) (string, bool) {
		// The planner may pass an evaluated copy of the project.
		if version, ok := linkedChoice(chosen, project); ok && strings.EqualFold(installed.Name, packageID) {
			return version, version != ""
		}
		return own(project, installed)
	}, linked, capped
}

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

// linkedChoices is linkedVersions' choice: the version each project of a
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

// behindLinkedWarning is the warning of an update of packageID in some
// projects only, whose plan rows are rows, when it leaves projects linked
// to a moved one by ProjectReference lower than that one: "Db:
// S6.csproj and S8.csproj are linked and stay at 1.0.0; update Db --all
// updates them too". Moving some projects only is the user's choice, so
// the update goes ahead; restore may refuse a project that builds against
// a newer one (NU1605) until it moves too. "" when there is none.
func behindLinkedWarning(snapshot *workspaceSnapshot, metadata cliMetadata, packageID string, rows []nuget.PlanRow) string {
	left := behindLinked(snapshot, metadata, packageID, rows)
	if len(left) == 0 {
		return ""
	}
	names, ats := make([]string, len(left)), make([]string, len(left))
	for i, l := range left {
		names[i], ats[i] = l.project.FileName, l.at
	}
	where := "lower"
	if len(slices.Compact(slices.Sorted(slices.Values(ats)))) == 1 {
		where = "at " + ats[0]
	}
	who, them := linkedStay(names)
	return packageID + ": " + who + " " + where + "; update " + packageID + " --all updates " + them + " too"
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

// behindLinkedBulkWarnings is behindLinkedWarning for an update without
// PACKAGE of the projects targets, whose moves are moves: a warning per
// package, or one for all of them when several leave projects lower: "S6.csproj
// is linked and stays lower for Db and Log; update --all updates it too".
// A target that stays has its own note.
func behindLinkedBulkWarnings(snapshot *workspaceSnapshot, metadata cliMetadata, targets []*msbuild.ParsedProject, moves []nugetBulkMove) []string {
	var order []string
	rows := map[string][]nuget.PlanRow{}
	for _, move := range moves {
		if move.held != nil {
			continue
		}
		if _, ok := rows[move.name]; !ok {
			order = append(order, move.name)
		}
		rows[move.name] = append(rows[move.name], nuget.PlanRow{Operation: "update version", Package: move.name, Version: move.to, Path: move.project.SourceFileForPackage(move.name)})
	}
	var names, packages, warnings []string
	for _, name := range order {
		behind := false
		for _, l := range behindLinked(snapshot, metadata, name, rows[name]) {
			if slices.Contains(targets, l.project) {
				continue
			}
			behind = true
			if !slices.Contains(names, l.project.FileName) {
				names = append(names, l.project.FileName)
			}
		}
		if behind {
			packages = append(packages, name)
			warnings = append(warnings, behindLinkedWarning(snapshot, metadata, name, rows[name]))
		}
	}
	if len(packages) < 2 {
		return warnings
	}
	what := packages[0] + " and " + packages[1]
	if len(packages) > 2 {
		what = strconv.Itoa(len(packages)) + " packages"
	}
	who, them := linkedStay(names)
	return []string{who + " lower for " + what + "; update --all updates " + them + " too"}
}

// behindProject is a project an update leaves lower than one it is linked
// to, at version at.
type behindProject struct {
	project *msbuild.ParsedProject
	at      string
}

// behindLinked are the projects behindLinkedWarning names, by file.
func behindLinked(snapshot *workspaceSnapshot, metadata cliMetadata, packageID string, rows []nuget.PlanRow) []behindProject {
	// The rows name files by their resolved path, the scan by the path it
	// was given (a macOS temp folder's /var is /private/var), so both are
	// keyed by the file's identity.
	written := map[string]string{}
	for _, row := range rows {
		if row.Operation == "update version" && strings.EqualFold(row.Package, packageID) {
			written[nuget.OwnerKey(outputPathIdentity(row.Path))] = row.Version
		}
	}
	if len(written) == 0 {
		return nil
	}
	v := nugetversion.Versioning{}
	type declared struct {
		project *msbuild.ParsedProject
		at      string
		to      string // the version it moves to, or ""
	}
	var all []declared
	for _, project := range snapshot.ParsedProjects {
		for ref := range project.Packages {
			if !strings.EqualFold(ref.Name, packageID) {
				continue
			}
			var info *feed.PackageInfo
			if metadata.packages != nil {
				info = metadata.forProject(packageID, project.FilePath).Info
			}
			d := declared{project: project, at: rowVersion(ref, info).String()}
			if to, ok := written[nuget.OwnerKey(outputPathIdentity(project.SourceFileForPackage(packageID)))]; ok {
				d.to = v.Floor(to)
			}
			all = append(all, d)
			break
		}
	}
	slices.SortFunc(all, func(a, b declared) int { return strings.Compare(a.project.FilePath, b.project.FilePath) })
	references := nuget.ProjectReferences(snapshot.ParsedProjects)
	var left []behindProject
	for _, d := range all {
		if d.to != "" || d.at == "" {
			continue
		}
		for _, moved := range all {
			if moved.to == "" || !slices.Contains(references[d.project.FilePath], moved.project.FilePath) && !slices.Contains(references[moved.project.FilePath], d.project.FilePath) {
				continue
			}
			if c, ok := v.Compare(d.at, moved.to); ok && c < 0 {
				left = append(left, behindProject{d.project, d.at})
				break
			}
		}
	}
	return left
}

// needsWarnings are the warnings of an update of packageID whose plan rows
// are rows, for each other package restore needs at a newer version than
// the update leaves it at: "Design 10.0.16 needs Relational >=10.0.16, and
// Directory.Packages.props has 9.0.0; restore fails until it moves too".
// The user named the package, so the update goes ahead.
func needsWarnings(snapshot *workspaceSnapshot, metadata cliMetadata, packageID string, rows []nuget.PlanRow) []string {
	if metadata.packages == nil {
		return nil // --version: nothing was fetched
	}
	written := map[string]nugetversion.SemVer{}
	for _, row := range rows {
		if row.Operation == "update version" && strings.EqualFold(row.Package, packageID) {
			written[nuget.OwnerKey(outputPathIdentity(row.Path))] = nugetversion.ParseSemVer(nugetversion.Versioning{}.Floor(row.Version))
		}
	}
	var warnings []string
	indirect := metadata.indirect()
	for _, project := range snapshot.ParsedProjects {
		to, ok := written[nuget.OwnerKey(outputPathIdentity(project.SourceFileForPackage(packageID)))]
		info := metadata.forProject(packageID, project.FilePath).Info
		if !ok || info == nil || !nuget.ReferencesPackage(project, packageID) {
			continue
		}
		for _, version := range info.Versions {
			if !version.SemVer.Equal(to) {
				continue
			}
			for _, need := range nuget.MergeNeeds(nuget.Needs(project, packageID, version.DependencyGroups), indirect.Needs(project, packageID, to)) {
				warning := fmt.Sprintf("%s %s needs %s %s, and %s has %s; restore fails until it moves too",
					packageID, to.String(), need.Name, need.Minimum, filepath.Base(cmp.Or(need.Project, project.FilePath)), need.Requested)
				if !slices.Contains(warnings, warning) {
					warnings = append(warnings, warning)
				}
			}
			break
		}
	}
	return warnings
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

// linkedNeedsWarnings are the warnings of update --file whose moves are
// moves for each package a linked project needs newer than it has, so its
// restore fails (NU1605), and that planned, the rows of the other packages
// the update moves, leaves behind. The update goes ahead: --file is the
// user's choice of projects.
func linkedNeedsWarnings(snapshot *workspaceSnapshot, metadata cliMetadata, moves []nugetBulkMove, planned map[string][]nuget.PlanRow) []string {
	var warnings []string
	indirect := metadata.indirect()
	graph := nuget.NewProjectGraph(snapshot.ParsedProjects, nil)
	v := nugetversion.Versioning{}
	// movesToo reports whether planned gives need's project what it needs.
	movesToo := func(need nuget.Need) bool {
		owner := need.Project
		if i := slices.IndexFunc(snapshot.ParsedProjects, func(p *msbuild.ParsedProject) bool { return p.FilePath == need.Project }); i >= 0 {
			owner = snapshot.ParsedProjects[i].SourceFileForPackage(need.Name)
		}
		for name, rows := range planned {
			for _, row := range rows {
				if c, ok := v.Compare(v.Floor(row.Version), v.Floor(need.Minimum)); ok && c >= 0 && strings.EqualFold(name, need.Name) && nuget.OwnerKey(outputPathIdentity(row.Path)) == nuget.OwnerKey(outputPathIdentity(owner)) {
					return true
				}
			}
		}
		return false
	}
	for _, move := range moves {
		for _, consumer := range move.consumers(snapshot.ParsedProjects) {
			for _, need := range indirect.LinkedNeeds(graph, consumer, move.name, nugetversion.ParseSemVer(move.to)) {
				if need.Minimum == "" || need.Limit != "" || movesToo(need) {
					continue
				}
				warning := fmt.Sprintf("%s has %s %s, and %s %s needs %s there, or restore fails; without --file, the update includes it",
					filepath.Base(need.Project), need.Name, need.Requested, move.name, move.to, need.Minimum)
				if !slices.Contains(warnings, warning) {
					warnings = append(warnings, warning)
				}
			}
		}
	}
	return warnings
}
