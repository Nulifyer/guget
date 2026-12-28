package main

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem/nuget/framework"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
	nugetversion "github.com/nulifyer/guget/internal/ecosystem/nuget/version"
	"github.com/nulifyer/guget/internal/model"
	"github.com/nulifyer/guget/internal/set"
)

// sharedStop is "b (maven) stops at 1.1.0 in pom.xml, not 1.3.0: it shares
// its version with a".
func sharedStop(what, to, project, own, with string) string {
	return what + " " + stopsAt(to, project, own, with)
}

// stopsAt is sharedStop after the package.
func stopsAt(to, project, own, with string) string {
	return fmt.Sprintf("stops at %s in %s, not %s: it shares its version with %s", to, project, own, with)
}

// propertyUser is a NuGet reference whose version a property sets.
type propertyUser struct {
	project *msbuild.ParsedProject
	name    string
}

// propertySites are the property definitions project's version of name is
// written in, by key, with the text each holds.
func propertySites(project *msbuild.ParsedProject, name string) map[string]string {
	var sites map[string]string
	for _, site := range project.Versions[strings.ToLower(name)].Sites {
		if site.Property != "" {
			if sites == nil {
				sites = map[string]string{}
			}
			sites[site.Key()] = site.Text
		}
	}
	return sites
}

// propertyUsers are the references of projects by the property definition
// that sets their version.
func propertyUsers(projects []*msbuild.ParsedProject) map[string][]propertyUser {
	users := map[string][]propertyUser{}
	for _, project := range projects {
		for ref := range project.Packages {
			for key := range propertySites(project, ref.Name) {
				users[key] = append(users[key], propertyUser{project, ref.Name})
			}
		}
	}
	for _, list := range users {
		slices.SortFunc(list, func(a, b propertyUser) int {
			return cmp.Or(strings.Compare(strings.ToLower(a.name), strings.ToLower(b.name)), strings.Compare(a.project.FilePath, b.project.FilePath))
		})
	}
	return users
}

// settleSharedProperties does for the NuGet moves of update without
// PACKAGE what model.SettleShared does for the other ecosystems': the
// packages whose version one MSBuild property sets move to the newest
// version all of them have released and can use, none past its own target.
// With none, or when one of them stays for a reason of its own (stays),
// they are held back. It returns a warning for each move that goes less
// far; settleNuGetBulk reports those held.
func settleSharedProperties(snapshot *workspaceSnapshot, metadata cliMetadata, checks bool, moves, stays []nugetBulkMove) []string {
	users := propertyUsers(snapshot.ParsedProjects)
	if len(users) == 0 {
		return nil
	}
	// A move writes every definition of its version, so moves with one in
	// common, directly or through others, go to one version.
	group := make([]int, len(moves))
	owner := map[string]int{}
	var find func(int) int
	find = func(i int) int {
		if group[i] != i {
			group[i] = find(group[i])
		}
		return group[i]
	}
	sites := make([]map[string]string, len(moves))
	for i, move := range moves {
		group[i] = i
		sites[i] = propertySites(cmp.Or(move.view, move.project), move.name)
		for key := range sites[i] {
			if j, ok := owner[key]; ok {
				group[find(i)] = find(j)
			} else {
				owner[key] = i
			}
		}
	}
	members := map[int][]int{}
	var order []int
	for i := range moves {
		if len(sites[i]) == 0 {
			continue
		}
		root := find(i)
		if members[root] == nil {
			order = append(order, root)
		}
		members[root] = append(members[root], i)
	}
	stay := func(u propertyUser) bool {
		return slices.ContainsFunc(stays, func(s nugetBulkMove) bool { return s.project == u.project && strings.EqualFold(s.name, u.name) })
	}
	takes := func(u propertyUser, version string) bool {
		info := metadata.forProject(u.name, u.project.FilePath).Info
		if info == nil {
			return false
		}
		listed := listedVersion(info, version)
		if listed == nil {
			return false
		}
		if !checks {
			return true
		}
		frameworks := maps.Clone(snapshot.frameworksFor(u.project)[strings.ToLower(u.name)])
		if frameworks == nil {
			frameworks = set.New[framework.TargetFramework]()
		}
		for framework := range u.project.TargetFrameworks {
			frameworks.Add(framework)
		}
		return !nugetCompatibility(compatibilityOf(info, listed, frameworks)).Disqualifies()
	}
	var notes []string
	for _, root := range order {
		var sharing []propertyUser
		current := nugetversion.SemVer{}
		for _, i := range members[root] {
			for key, text := range sites[i] {
				if at := nugetversion.RequestedVersion(text); at.IsValid() && (!current.IsValid() || at.IsNewerThan(current)) {
					current = at
				}
				for _, u := range users[key] {
					if !slices.Contains(sharing, u) {
						sharing = append(sharing, u)
					}
				}
			}
			if u := (propertyUser{moves[i].project, moves[i].name}); !slices.Contains(sharing, u) {
				sharing = append(sharing, u) // a pin, which no project references
			}
		}
		if !slices.ContainsFunc(sharing, func(u propertyUser) bool { return !strings.EqualFold(u.name, moves[root].name) }) {
			continue // one package
		}
		oldest := moves[members[root][0]].to
		prerelease := false
		for _, i := range members[root] {
			to := nugetversion.ParseSemVer(moves[i].to)
			prerelease = prerelease || to.IsPreRelease()
			if nugetversion.ParseSemVer(oldest).IsNewerThan(to) {
				oldest = moves[i].to
			}
		}
		all := func(version string) bool {
			return !slices.ContainsFunc(sharing, func(u propertyUser) bool { return !takes(u, version) })
		}
		target := ""
		if !slices.ContainsFunc(sharing, stay) {
			var best nugetversion.SemVer
			first := moves[members[root][0]]
			if all(oldest) {
				target = oldest
			} else if info := metadata.forProject(first.name, first.project.FilePath).Info; info != nil {
				for _, v := range info.Versions {
					if v.SemVer.IsNewerThan(nugetversion.ParseSemVer(oldest)) || !v.SemVer.IsNewerThan(current) || v.SemVer.IsPreRelease() && !prerelease ||
						target != "" && !v.SemVer.IsNewerThan(best) || !all(v.SemVer.String()) {
						continue
					}
					target, best = v.SemVer.String(), v.SemVer
				}
			}
		}
		for _, i := range members[root] {
			own := moves[i].to
			with := ""
			for _, u := range sharing {
				if strings.EqualFold(u.name, moves[i].name) {
					continue
				}
				if with == "" || !takes(u, own) {
					with = u.name
				}
				if !takes(u, own) {
					break
				}
			}
			if target == "" {
				moves[i].held = &model.Blocker{Name: with, Project: moves[i].project.FilePath, Shares: true}
				continue
			}
			if own != target {
				moves[i].to, moves[i].lowered = target, true
				notes = append(notes, sharedStop(moves[i].name, target, moves[i].project.FileName, own, with))
			}
			// They go together: writing one moves the others.
			for _, j := range members[root] {
				if !strings.EqualFold(moves[j].name, moves[i].name) {
					moves[i].needs = append(moves[i].needs, model.Blocker{Name: moves[j].name, Requested: current.String(), Minimum: ">=" + target, Project: moves[j].project.FilePath})
				}
			}
		}
	}
	return slices.Compact(notes)
}

// withPropertyUsers adds to requests the packages whose version a property
// sets that sets one of targets' versions too.
func withPropertyUsers(projects, targets []*msbuild.ParsedProject, requests []metadataRequest) []metadataRequest {
	requests = slices.Clone(requests)
	users := propertyUsers(projects)
	for _, target := range targets {
		for ref := range target.Packages {
			for key := range propertySites(target, ref.Name) {
				for _, u := range users[key] {
					i := slices.IndexFunc(requests, func(r metadataRequest) bool { return strings.EqualFold(r.ID, u.name) })
					if i < 0 {
						i = len(requests)
						requests = append(requests, metadataRequest{ID: u.name})
					}
					if !slices.Contains(requests[i].Projects, u.project.FilePath) {
						requests[i].Projects = append(slices.Clip(requests[i].Projects), u.project.FilePath)
					}
				}
			}
		}
	}
	return requests
}
