package msbuildtest

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/projectedit"
	editplan "github.com/nulifyer/guget/internal/edit"
)

// OracleReport compares guget's static evaluation of a set of projects
// with MSBuild's own, use by use: one package in one project for one
// target framework, as MSBuild evaluates it for restore.
type OracleReport struct {
	Projects int `json:"projects"`
	// Uses are MSBuild's package uses, implicit SDK references left out.
	Uses int `json:"uses"`
	// Certain uses are those MSBuild's evaluation makes certain: it names
	// the file that holds the version, and the file holds it literally.
	Certain int `json:"certain"`
	// CertainMatched are the certain uses whose static version and owner
	// file match MSBuild's, of those static evaluation decides.
	CertainMatched int `json:"certainMatched"`
	// Undecided are the uses under a condition static evaluation cannot
	// decide whose static version differs from this evaluation's; they are
	// not counted as certain.
	Undecided int `json:"undecided"`
	// Unversioned are the uses MSBuild evaluates with no version, such as
	// one whose version property this configuration leaves empty. guget's
	// edits cannot land in them.
	Unversioned int `json:"unversioned"`
	// VersionMatched are the uses, certain or not, whose static version
	// matches MSBuild's.
	VersionMatched int `json:"versionMatched"`
	// Edits are the uses whose version guget can edit (a site, none
	// unwritten, not added by an SDK package), and EditsLanded those whose version MSBuild reads, after
	// guget writes a different sentinel version at every site, as one of
	// the sentinels written for that use's framework.
	Edits            int `json:"edits"`
	EditsLanded      int `json:"editsLanded"`
	CertainEdits     int `json:"certainEdits"`
	CertainLanded    int `json:"certainLanded"`
	AmbiguousEdits   int `json:"ambiguousEdits"`
	AmbiguousLanded  int `json:"ambiguousLanded"`
	SitesWritten     int `json:"sitesWritten"`
	SitesOutsideRoot int `json:"sitesOutsideRoot"`
	// Refused are uses guget refuses to update, by reason.
	Refused map[string]int `json:"refused"`
	// Shapes are the uses MSBuild's evaluation left read-only or ambiguous,
	// by its reason, with what guget writes for them and whether the edit
	// landed.
	Shapes map[string]*ShapeTally `json:"shapes"`
	// Implicit are MSBuild's implicit SDK references, such as
	// NETStandard.Library, and ImplicitMatched those static evaluation adds
	// with the same version.
	Implicit        int `json:"implicit"`
	ImplicitMatched int `json:"implicitMatched"`
	// Problems are every mismatch, one line each.
	Problems []string `json:"problems"`
	// DeclaredOutside counts the uses static evaluation does not see because
	// a file outside the workspace declares them, such as an MSBuild SDK
	// package's targets, by that file. guget cannot edit those files.
	DeclaredOutside map[string]int `json:"declaredOutside,omitempty"`
	// Failed are the projects MSBuild could not evaluate, left out of the
	// rest, with its error.
	Failed []string `json:"failed,omitempty"`
}

// ShapeTally counts the uses of one shape and what guget writes for them.
type ShapeTally struct {
	Uses   int            `json:"uses"`
	Landed int            `json:"landed"`
	Writes map[string]int `json:"writes"`
}

type oracleUse struct {
	project, framework string
	msb                PackageUse
	parsed             *msbuild.ParsedProject
}

// RunOracle evaluates each project with MSBuild and statically, compares
// them, then writes a distinct sentinel version at every place guget would
// edit a version (msbuild.PackageVersions) under root, evaluates the
// projects with MSBuild again, and checks each use reads one of its own
// sentinels. It changes the files under root, which must be a copy. It
// runs at most parallel evaluations at once.
func RunOracle(ctx context.Context, inspector MSBuildInspector, root string, projects []string, parallel int) (OracleReport, error) {
	report := OracleReport{Projects: len(projects), Refused: map[string]int{}, Shapes: map[string]*ShapeTally{}, DeclaredOutside: map[string]int{}}
	before, failed := inspectAll(ctx, inspector, projects, parallel)
	var evaluated []string
	for _, project := range projects {
		if err := failed[project]; err != nil {
			report.Failed = append(report.Failed, fmt.Sprintf("%s: %v", project, err))
			continue
		}
		evaluated = append(evaluated, project)
	}
	projects = evaluated
	parsed := make(map[string]*msbuild.ParsedProject, len(projects))
	for _, project := range projects {
		p, err := msbuild.ParseCsproj(project)
		if err != nil {
			return report, fmt.Errorf("parse %s: %w", project, err)
		}
		parsed[project] = p
	}
	rel := func(path string) string {
		if inside(root, path) {
			r, _ := filepath.Rel(root, path)
			return filepath.ToSlash(r)
		}
		return path
	}

	// Each place a version is written gets its own sentinel.
	sentinels := map[string]string{}
	sites := map[string]msbuild.Site{}
	var uses []oracleUse
	for _, project := range projects {
		p := parsed[project]
		for _, use := range before[project].PackageUses {
			if use.Implicit {
				continue
			}
			report.Uses++
			uses = append(uses, oracleUse{project, use.TargetFramework, use, p})
			key := strings.ToLower(use.PackageID)
			versions := p.Versions[key]
			for _, site := range versions.Sites {
				if _, ok := sentinels[site.Key()]; ok {
					continue
				}
				sentinel := fmt.Sprintf("7.7.%d", len(sentinels)+1)
				if strings.HasPrefix(strings.TrimSpace(site.Text), "[") && msbuild.IsExactLock(site.Text) {
					sentinel = "[" + sentinel + "]"
				}
				sentinels[site.Key()] = sentinel
				sites[site.Key()] = site.Site
			}
		}
	}

	// Compare MSBuild's evaluation with the static one.
	for _, u := range uses {
		key := strings.ToLower(u.msb.PackageID)
		certain := u.msb.Edit.Supported
		static, found := staticUse(u.parsed, u.msb.PackageID, u.framework)
		staticVersion := static.Version
		where := fmt.Sprintf("%s %s (%s)", rel(u.project), u.msb.PackageID, cmpFramework(u.framework))
		if !found && !inside(root, u.msb.ReferenceOwner) {
			report.DeclaredOutside[sdkFile(u.msb.ReferenceOwner)]++
			continue
		}
		if !found {
			report.Problems = append(report.Problems, where+": MSBuild declares it, static evaluation does not")
			continue
		}
		if u.msb.EvaluatedExpression == "" {
			report.Unversioned++
		}
		group := groupSites(u.parsed.Versions[key], u.framework)
		// A version under a condition static evaluation cannot decide may
		// differ from the one this evaluation takes.
		undecided := (static.Conditional || !static.VersionKnown) && staticVersion != u.msb.EvaluatedExpression
		switch {
		case staticVersion == u.msb.EvaluatedExpression:
			report.VersionMatched++
		case undecided:
			report.Undecided++
		default:
			report.Problems = append(report.Problems, fmt.Sprintf("%s: version %q, MSBuild %q", where, staticVersion, u.msb.EvaluatedExpression))
		}
		if certain && !undecided {
			report.Certain++
		}
		if certain && !undecided {
			owner := ""
			for i, site := range group {
				if i == 0 {
					owner = site.File
				} else if site.File != owner {
					owner = ""
					break
				}
			}
			if staticVersion == u.msb.EvaluatedExpression && samePath(owner, u.msb.VersionOwner) {
				report.CertainMatched++
			} else if staticVersion == u.msb.EvaluatedExpression {
				report.Problems = append(report.Problems, fmt.Sprintf("%s: owner %s, MSBuild %s", where, rel(owner), rel(u.msb.VersionOwner)))
			}
		}
		// guget lists the packages an MSBuild SDK package adds read-only:
		// the SDK's files are not the project's to edit.
		if static.SDK != "" {
			report.Refused["added by an SDK package"]++
			continue
		}
		if why := u.parsed.Versions[key].Unwritten; why != "" {
			report.Refused[why]++
			continue
		}
		if len(group) == 0 {
			report.Refused["no version written"]++
		}
	}

	// Static evaluation declares nothing MSBuild does not, but under a
	// condition it cannot decide, and the implicit
	// references the SDK adds match.
	for _, project := range projects {
		p := parsed[project]
		for _, use := range p.Uses {
			where := fmt.Sprintf("%s %s (%s)", rel(project), use.ID, cmpFramework(use.Framework))
			msb, ok := msbuildUse(before[project], use.ID, use.Framework)
			switch {
			case !ok && use.Conditional:
				// Under a condition static evaluation cannot decide, which
				// this configuration evaluates false.
			case !ok:
				report.Problems = append(report.Problems, where+": static evaluation declares it, MSBuild does not")
			case use.Implicit != msb.Implicit:
				report.Problems = append(report.Problems, fmt.Sprintf("%s: implicit %v, MSBuild %v", where, use.Implicit, msb.Implicit))
			case use.Implicit && use.Version != msb.EvaluatedExpression:
				report.Problems = append(report.Problems, fmt.Sprintf("%s: implicit version %q, MSBuild %q", where, use.Version, msb.EvaluatedExpression))
			case use.Implicit:
				report.ImplicitMatched++
			}
		}
		for _, use := range before[project].PackageUses {
			if !use.Implicit {
				continue
			}
			report.Implicit++
			if _, found := staticImplicit(p, use.PackageID, use.TargetFramework); !found {
				report.Problems = append(report.Problems, fmt.Sprintf("%s %s (%s): MSBuild adds it implicitly, static evaluation does not", rel(project), use.PackageID, cmpFramework(use.TargetFramework)))
			}
		}
	}

	// Write every sentinel.
	byFile := map[string][]projectedit.ValueEdit{}
	for key, site := range sites {
		if !inside(root, site.File) {
			report.SitesOutsideRoot++
			continue
		}
		byFile[site.File] = append(byFile[site.File], projectedit.ValueEdit{
			Start: site.Start, TagEnd: site.TagEnd, InnerEnd: site.InnerEnd, Attribute: site.Attribute,
			Old: site.Text, New: sentinels[key],
		})
		report.SitesWritten++
	}
	var changes []editplan.Change
	for file, edits := range byFile {
		change, err := projectedit.PlanSetValues(file, edits, nil)
		if err != nil {
			return report, err
		}
		changes = append(changes, change)
	}
	plan, err := editplan.NewPlan(changes...)
	if err != nil {
		return report, err
	}
	if _, err := plan.ApplyContext(context.Background()); err != nil {
		return report, err
	}

	// MSBuild reads the sentinels written for each use.
	after, failed := inspectAll(ctx, inspector, projects, parallel)
	for project, err := range failed {
		report.Problems = append(report.Problems, fmt.Sprintf("%s: MSBuild cannot evaluate it after the edits: %v", rel(project), err))
	}
	for _, u := range uses {
		key := strings.ToLower(u.msb.PackageID)
		versions := u.parsed.Versions[key]
		group := groupSites(versions, u.framework)
		if static, found := staticUse(u.parsed, u.msb.PackageID, u.framework); !found || static.SDK != "" || versions.Unwritten != "" || len(group) == 0 || u.msb.EvaluatedExpression == "" {
			continue
		}
		var want []string
		var writes []string
		for _, site := range group {
			want = append(want, sentinels[site.Key()])
			writes = append(writes, describeSite(site.Site))
		}
		sort.Strings(writes)
		writes = slices.Compact(writes)
		got, ok := afterUse(after[u.project], u.msb.PackageID, u.framework)
		landed := ok && slices.Contains(want, got)
		report.Edits++
		if u.msb.Edit.Supported {
			report.CertainEdits++
		} else {
			report.AmbiguousEdits++
		}
		if landed {
			report.EditsLanded++
			if u.msb.Edit.Supported {
				report.CertainLanded++
			} else {
				report.AmbiguousLanded++
			}
		} else {
			report.Problems = append(report.Problems, fmt.Sprintf("%s %s (%s): wrote %v at %s, MSBuild reads %q",
				rel(u.project), u.msb.PackageID, cmpFramework(u.framework), want, strings.Join(writes, "; "), got))
		}
		if !u.msb.Edit.Supported {
			shape := shapeOf(u.msb.Edit.Reason)
			tally := report.Shapes[shape]
			if tally == nil {
				tally = &ShapeTally{Writes: map[string]int{}}
				report.Shapes[shape] = tally
			}
			tally.Uses++
			if landed {
				tally.Landed++
			}
			tally.Writes[strings.Join(writes, " + ")]++
		}
	}
	sort.Strings(report.Problems)
	return report, nil
}

// inspectAll runs MSBuild's evaluation of each project, parallel at a time,
// and returns the evaluations and, by project, the errors.
func inspectAll(ctx context.Context, inspector MSBuildInspector, projects []string, parallel int) (map[string]ProjectSnapshot, map[string]error) {
	out := make(map[string]ProjectSnapshot, len(projects))
	failed := map[string]error{}
	var mu sync.Mutex
	sem := make(chan struct{}, max(1, parallel))
	var wg sync.WaitGroup
	for _, project := range projects {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			snapshot, err := inspector.InspectProject(ctx, project)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				failed[project] = err
				return
			}
			out[project] = snapshot
		}()
	}
	wg.Wait()
	return out, failed
}

// staticUse is static evaluation's use of packageID for framework ("" for
// a project evaluated once).
func staticUse(p *msbuild.ParsedProject, packageID, framework string) (msbuild.Package, bool) {
	for _, use := range p.Uses {
		if use.Implicit || !strings.EqualFold(use.ID, packageID) {
			continue
		}
		if use.Framework == framework || use.Framework == "" || framework == "" {
			return use.Package, true
		}
	}
	return msbuild.Package{}, false
}

// staticImplicit is static evaluation's implicit reference to packageID
// for framework.
func staticImplicit(p *msbuild.ParsedProject, packageID, framework string) (msbuild.Package, bool) {
	for _, use := range p.Uses {
		if use.Implicit && strings.EqualFold(use.ID, packageID) && (use.Framework == framework || use.Framework == "" || framework == "") {
			return use.Package, true
		}
	}
	return msbuild.Package{}, false
}

// msbuildUse is MSBuild's use of packageID for framework.
func msbuildUse(snapshot ProjectSnapshot, packageID, framework string) (PackageUse, bool) {
	for _, use := range snapshot.PackageUses {
		if strings.EqualFold(use.PackageID, packageID) && (use.TargetFramework == framework || use.TargetFramework == "" || framework == "") {
			return use, true
		}
	}
	return PackageUse{}, false
}

// groupSites are the places framework reads packageID's version from.
func groupSites(versions msbuild.PackageVersions, framework string) []msbuild.VersionSite {
	var out []msbuild.VersionSite
	for _, site := range versions.Sites {
		if site.Frameworks == nil || framework == "" || slices.Contains(site.Frameworks, framework) {
			out = append(out, site)
		}
	}
	return out
}

func afterUse(snapshot ProjectSnapshot, packageID, framework string) (string, bool) {
	for _, use := range snapshot.PackageUses {
		if strings.EqualFold(use.PackageID, packageID) && use.TargetFramework == framework {
			return use.EvaluatedExpression, true
		}
	}
	return "", false
}

// describeSite is what guget writes at site, by kind of file: "property in
// .props", "Version in .csproj".
func describeSite(site msbuild.Site) string {
	what := site.Attribute
	switch {
	case site.Property != "":
		what = "property"
	case what == "":
		what = "element text"
	}
	ext := strings.ToLower(filepath.Ext(site.File))
	if base := filepath.Base(site.File); strings.EqualFold(base, "Directory.Packages.props") || strings.EqualFold(base, "Directory.Build.props") || strings.EqualFold(base, "Directory.Build.targets") {
		ext = base
	}
	return what + " in " + ext
}

// shapeOf is MSBuild's reason for leaving a use read-only, without the
// paths and package names in it.
func shapeOf(reason string) string {
	switch {
	case reason == "":
		return "(no reason)"
	case strings.Contains(reason, "uses property expression"):
		return "the version is a property"
	case strings.Contains(reason, "ownership is not unique"):
		return "more than one definition"
	case strings.Contains(reason, "conditional ownership"):
		return "conditional ownership"
	case strings.Contains(reason, "no editable literal version"):
		return "no editable literal version"
	}
	for _, cut := range []string{": /", ": \\", " in /"} {
		if i := strings.Index(reason, cut); i >= 0 {
			reason = reason[:i]
		}
	}
	if i := strings.Index(reason, ": "+string(os.PathSeparator)); i >= 0 {
		reason = reason[:i]
	}
	return reason
}

// inside reports whether path is under root.
func inside(root, path string) bool {
	r, err := filepath.Rel(root, path)
	return err == nil && r != ".." && !strings.HasPrefix(r, ".."+string(filepath.Separator))
}

// sdkFile names a file outside the workspace by its package folder when it
// is in one: "bitwarden.server.sdk/1.2.0/Sdk/Sdk.targets".
func sdkFile(path string) string {
	parts := strings.Split(filepath.ToSlash(path), "/")
	for i := len(parts) - 1; i >= 2; i-- {
		if strings.EqualFold(parts[i], "Sdk") && i+1 < len(parts) {
			return strings.Join(parts[i-2:], "/")
		}
	}
	return filepath.Base(path)
}

// samePath reports whether a and b name one file. On Windows the two
// sides can spell it differently: a temporary folder under an 8.3 short
// name (C:\Users\RUNNER~1) on guget's side and the long name in MSBuild's
// answer, and either case, so both are resolved to their final long form.
func samePath(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	norm := func(p string) string {
		if resolved, err := filepath.EvalSymlinks(p); err == nil {
			p = resolved
		}
		return filepath.Clean(p)
	}
	if runtime.GOOS == "windows" {
		return strings.EqualFold(norm(a), norm(b))
	}
	return norm(a) == norm(b)
}

func cmpFramework(framework string) string {
	if framework == "" {
		return "all"
	}
	return framework
}
