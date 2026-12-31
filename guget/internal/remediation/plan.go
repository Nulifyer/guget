package remediation

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/edit"
)

// Lookup answers the registry questions Plan asks. Both functions go
// through the project's PackageManager, so a private package's name never
// reaches a public service.
type Lookup struct {
	// Versions lists name's published versions, newest first.
	Versions func(name string) ([]ecosystem.PublishedVersion, error)
	// Requires lists what version of name declares.
	Requires func(name, version string) ([]ecosystem.DeclaredDependency, error)
}

// Request is what Plan plans for: moving Graph.Nodes[Node] to Fixed or
// later.
type Request struct {
	Graph ecosystem.Graph
	V     ecosystem.Versioning
	Node  int
	// Fixed is the lowest version that fixes every vulnerability of the
	// node's version (FixedVersion).
	Fixed string
	// Declared is the spec the project declares for a direct package, for
	// telling a parent's update inside its spec from one past it; "" when
	// the project declares none guget can judge.
	Declared func(name string) string
	// Same reports whether two names are the same package, by the
	// ecosystem's rule; nil compares them case-insensitively.
	Same func(a, b string) bool
	// Exact is the version the user named, or "". Plan then lists only the
	// fixes that give exactly it, and Fixed is not read.
	Exact string
	// Below is what an override lower than another package's requirement
	// does (ecosystem.LowOverrider).
	Below ecosystem.LowOverride
	// Supports are the fix kinds the project's package manager can make
	// (PackageManager.Fixes).
	Supports []ecosystem.FixKind
	// NewestLockMove is set when the project's lock move takes no version
	// and moves to the newest one allowed (ecosystem.NewestLockMover): a
	// lock move, and a transitive parent's update, then name that one.
	NewestLockMove bool
	Lookup
}

// Fix is one way to move the vulnerable package.
type Fix struct {
	Kind ecosystem.FixKind `json:"kind"`
	// Package is what moves: the vulnerable package for a lock move or an
	// override, the package requiring it for a parent bump.
	Package string `json:"package"`
	From    string `json:"from"`
	To      string `json:"to"`
	// Major is set when the package that moves crosses a major version: it
	// may break the code that uses the package.
	Major bool `json:"major"`
	// Direct is set for a parent bump of a package the project declares,
	// which moves through UpdateVersion; a transitive parent moves through
	// LockMove.
	Direct bool `json:"direct"`
	// Frameworks are the target frameworks an override applies to, when the
	// package resolves to this version in only some of the project's.
	Frameworks []string `json:"frameworks,omitempty"`
	// Note says what else the fix needs or leaves, or is empty.
	Note string `json:"note,omitempty"`
	// Exact is set for a fix to the version the user named, and ToolPicks
	// when the tool's own lockfile move would go to another one: only a
	// lockfile guget writes holds it.
	Exact     bool `json:"-"`
	ToolPicks bool `json:"-"`
	// Warning is why the tool may refuse a fix to the version the user
	// named, or "".
	Warning string `json:"-"`
}

// Plan lists the ways to move the request's node to its fixed version,
// best first: a lock move inside every parent's spec, then each blocking
// parent's update inside its declared spec, then each one past it
// (labelled Major), then an override. Only the kinds in Supports are
// planned. notes say why a kind was left out when that is not plain from
// Supports (no fixed version, a parent whose requirement is unknown).
//
// Each fix moves as little as fixes the package, as npm audit fix
// (without --force) and Dependabot do: the lowest fixed version, kept in
// the installed minor, then major, version when one is published there
// (Prefer), and a parent's lowest version that takes one. A lock move the
// tool makes without a version (NewestLockMove) names the newest version
// every parent allows instead, since that is where the tool moves it. A
// fix that crosses a major version is labelled Major.
func Plan(req Request) (fixes []Fix, notes []string) {
	g, v := req.Graph, req.V
	if req.Node < 0 || req.Node >= len(g.Nodes) {
		return nil, []string{"the package is not in the resolved graph"}
	}
	same := req.Same
	if same == nil {
		same = strings.EqualFold
	}
	target := g.Nodes[req.Node]
	if req.Exact != "" {
		return planExact(req)
	}
	if req.Fixed == "" {
		return nil, []string{"no fixed version of " + target.Name + " is published"}
	}
	supports := func(k ecosystem.FixKind) bool { return slices.Contains(req.Supports, k) }
	requires := cachedRequires(req.Requires)

	// candidates are the fixed versions, lowest first.
	candidates := fixedVersions(v, req.Versions, target.Name, req.Fixed)

	parents := requirers(req, requires, same)
	admits := func(spec, version string) (bool, bool) { return admits(v, spec, version) }
	// allows is the lowest candidate spec admits, "" when none does; ok is
	// false when spec cannot be judged.
	allows := func(spec string) (string, bool) {
		for _, c := range candidates {
			match, ok := admits(spec, c)
			if !ok {
				return "", false
			}
			if match {
				return c, true
			}
		}
		return "", true
	}

	var blockers []parent
	lockTo := ""
	if len(parents) == 0 {
		edges := false
		for _, n := range g.Nodes {
			edges = edges || len(n.Requires) > 0
		}
		if edges {
			notes = append(notes, "nothing in the resolved graph requires "+target.Name)
		} else {
			notes = append(notes, "the resolved graph does not say what requires "+target.Name+", so no parent update can be planned")
		}
	} else {
		unknown := false
		var admitted []string
		for _, c := range candidates {
			all := true
			for _, p := range parents {
				match, ok := admits(p.spec, c)
				if !p.known || !ok {
					unknown = true
				}
				if !match || !ok || !p.known {
					all = false
				}
			}
			if all {
				admitted = append(admitted, c)
			}
		}
		pick := Prefer(v, target.Version, admitted)
		lockPick := pick
		if req.NewestLockMove && len(admitted) > 0 {
			lockPick = admitted[len(admitted)-1]
		}
		for _, p := range parents {
			if !p.known {
				notes = append(notes, fmt.Sprintf("what %s requires of %s is unknown", label(g.Nodes[p.node]), target.Name))
				continue
			}
			if c, ok := allows(p.spec); ok && c == "" {
				blockers = append(blockers, p)
			}
		}
		switch {
		case pick != "" && supports(ecosystem.FixLockMove):
			lockTo = pick
			fixes = append(fixes, Fix{Kind: ecosystem.FixLockMove, Package: target.Name, From: target.Version, To: lockPick, Major: ecosystem.UpdateType(v, target.Version, lockPick) == ecosystem.ChangeMajor})
		case pick != "":
			lockTo = pick // the parents allow it; only an override can make the move here
		case !unknown && len(blockers) == 0:
			notes = append(notes, "no single fixed version of "+target.Name+" is allowed by every package requiring it")
		}
	}

	if lockTo == "" && supports(ecosystem.FixBumpParent) {
		var inRange, across []Fix
		for _, p := range blockers {
			pn := g.Nodes[p.node]
			fix, major, why := bumpParent(req, requires, same, candidates, pn, parentsOf(g, p.node))
			switch {
			case fix != nil:
				inRange = append(inRange, *fix)
			case why != "":
				notes = append(notes, why)
			}
			if major != nil && (fix == nil || major.To != fix.To) {
				across = append(across, *major)
			}
		}
		fixes = append(fixes, inRange...)
		fixes = append(fixes, across...)
	}

	if supports(ecosystem.FixOverride) {
		// The lowest fixed version every parent allows, else the lowest
		// fixed one.
		to := lockTo
		if to == "" {
			to = Prefer(v, target.Version, candidates)
		}
		fix := Fix{Kind: ecosystem.FixOverride, Package: target.Name, From: target.Version, To: to, Major: ecosystem.UpdateType(v, target.Version, to) == ecosystem.ChangeMajor}
		if len(target.Frameworks) < len(g.Frameworks()) {
			// Elsewhere the package has another version, or none: one
			// reference for every framework would move those too, or
			// downgrade them.
			fix.Frameworks = target.Frameworks
		}
		var names []string
		for _, p := range blockers {
			names = append(names, fmt.Sprintf("%s (%s)", label(g.Nodes[p.node]), p.spec))
		}
		// One override sets every copy of the package, so a copy at
		// another version moves too: never down, and its parents count
		// as the target's do.
		var down []string
		for i, n := range g.Nodes {
			if i == req.Node || n.Local || !same(n.Name, target.Name) || n.Version == to || len(fix.Frameworks) > 0 {
				continue
			}
			if c, ok := v.Compare(n.Version, to); !ok || c > 0 {
				down = append(down, n.Version)
				continue
			}
			for _, pn := range g.Nodes {
				for _, e := range pn.Requires {
					if e.Node != i || e.Spec == "" {
						continue
					}
					if match, ok := admits(e.Spec, to); !match || !ok {
						if name := fmt.Sprintf("%s (%s)", label(pn), e.Spec); !slices.Contains(names, name) {
							names = append(names, name)
						}
					}
				}
			}
		}
		switch {
		case len(down) > 0:
			notes = append(notes, fmt.Sprintf("an override of %s would move %s %s down to %s too", target.Name, target.Name, strings.Join(down, ", "), to))
		default:
			if len(names) > 0 {
				fix.Note = "forces a version " + strings.Join(names, ", ") + " does not ask for"
			}
			fixes = append(fixes, fix)
		}
	}
	return fixes, notes
}

// parent is a package that requires the one to move, and the spec it has for
// it. known is false when the spec could not be read.
type parent struct {
	node  int
	spec  string
	known bool
}

// requirers are the packages requiring req's node, by name.
func requirers(req Request, requires func(string, string) ([]ecosystem.DeclaredDependency, error), same func(a, b string) bool) []parent {
	g, name := req.Graph, req.Graph.Nodes[req.Node].Name
	var parents []parent
	for i, n := range g.Nodes {
		for _, e := range n.Requires {
			if e.Node != req.Node {
				continue
			}
			spec, known := e.Spec, e.Spec != ""
			if !known && requires != nil && !n.Local {
				if deps, err := requires(n.Name, n.Version); err == nil {
					spec, known = specFor(deps, name, same)
				}
			}
			parents = append(parents, parent{i, spec, known})
		}
	}
	slices.SortStableFunc(parents, func(a, b parent) int {
		return strings.Compare(strings.ToLower(g.Nodes[a.node].Name), strings.ToLower(g.Nodes[b.node].Name))
	})
	return parents
}

func admits(v ecosystem.Versioning, spec, version string) (match, ok bool) {
	if spec == "" {
		return true, true
	}
	return v.Matches(spec, version)
}

// planExact lists the ways to move req's node to req.Exact and no other
// version: in the lockfile when every package requiring it allows the
// version, else by an override. Updating a parent is none of them, since the
// tool then picks the version. notes say which packages rule the version out.
func planExact(req Request) (fixes []Fix, notes []string) {
	g, v, target := req.Graph, req.V, req.Graph.Nodes[req.Node]
	same := req.Same
	if same == nil {
		same = strings.EqualFold
	}
	parents := requirers(req, cachedRequires(req.Requires), same)
	fix := Fix{Package: target.Name, From: target.Version, To: req.Exact, Exact: true}
	var versions []ecosystem.PublishedVersion
	if req.Versions != nil {
		versions, _ = req.Versions(target.Name)
	}
	if pv, ok := published(v, versions, req.Exact); ok {
		fix.To = pv.Version // as the registry writes it
	}
	fix.Major = ecosystem.UpdateType(v, target.Version, fix.To) == ecosystem.ChangeMajor
	allowed := func(version string) bool {
		return len(parents) > 0 && !slices.ContainsFunc(parents, func(p parent) bool {
			match, ok := admits(v, p.spec, version)
			return !p.known || !ok || !match
		})
	}
	above := above(v, g, req.Node, parents, fix.To)
	needs := strings.Join(needsText(target.Name, above), ", ")
	// The parents that rule the version out.
	var blockers []string
	for _, p := range parents {
		by := label(g.Nodes[p.node])
		match, ok := admits(v, p.spec, fix.To)
		if p.known && ok && !match {
			blockers = append(blockers, fmt.Sprintf("%s (%s)", by, p.spec))
		}
	}
	if slices.Contains(req.Supports, ecosystem.FixLockMove) {
		if allowed(fix.To) {
			move := fix
			move.Kind = ecosystem.FixLockMove
			if req.NewestLockMove {
				_, listed := published(v, versions, fix.To)
				move.ToolPicks = !listed || slices.ContainsFunc(versions, func(pv ecosystem.PublishedVersion) bool {
					return !pv.Unlisted && (!pv.Prerelease || v.Prerelease(fix.To)) && ecosystem.Newer(v, pv.Version, fix.To) && allowed(pv.Version)
				})
			}
			fixes = append(fixes, move)
		} else if len(blockers) > 0 {
			notes = append(notes, fix.To+" is not allowed by "+strings.Join(blockers, ", "))
		} else {
			notes = append(notes, "what requires "+target.Name+" is unknown")
		}
	}
	if !slices.Contains(req.Supports, ecosystem.FixOverride) {
		return fixes, notes
	}
	if len(above) > 0 && req.Below == ecosystem.LowOverrideIgnored {
		return fixes, append(notes, HighestWins(target.Name, above))
	}
	fix.Kind = ecosystem.FixOverride
	if len(target.Frameworks) < len(g.Frameworks()) {
		fix.Frameworks = target.Frameworks
	}
	if len(blockers) > 0 {
		fix.Note = "forces a version " + strings.Join(blockers, ", ") + " does not ask for"
	}
	if len(above) > 0 && req.Below == ecosystem.LowOverrideRefused {
		fix.Warning = needs + "; restore may fail"
	}
	return append(fixes, fix), notes
}

// Requirer is a node of a graph that asks for a version of another, Spec.
type Requirer struct {
	ecosystem.GraphNode
	Spec string
}

// above are the parents of g.Nodes[node] that need a version newer than to.
func above(v ecosystem.Versioning, g ecosystem.Graph, node int, parents []parent, to string) []Requirer {
	var out []Requirer
	for _, p := range parents {
		match, ok := admits(v, p.spec, to)
		if c, plain := v.Compare(p.spec, to); plain && c > 0 || !plain && !(p.known && ok && match) && ecosystem.Newer(v, g.Nodes[node].Version, to) {
			out = append(out, Requirer{g.Nodes[p.node], p.spec})
		}
	}
	return out
}

func needsText(name string, above []Requirer) []string {
	out := make([]string, len(above))
	for i, r := range above {
		out[i] = strings.TrimSpace(label(r.GraphNode) + " needs " + name + " " + r.Spec)
	}
	return out
}

// HighestWins is why a tool that takes the highest version asked for
// (ecosystem.LowOverrideIgnored) installs a newer name than an override sets.
func HighestWins(name string, above []Requirer) string {
	return strings.Join(needsText(name, above), ", ") + ", and the highest version asked for wins"
}

// Above are what in g needs a version of g.Nodes[node] newer than version.
func Above(v ecosystem.Versioning, g ecosystem.Graph, node int, version string, same func(a, b string) bool) []Requirer {
	return above(v, g, node, requirers(Request{Graph: g, V: v, Node: node}, nil, same), version)
}

// bumpParent finds a version of parent p whose requirement of the
// vulnerable package allows a fixed version: the lowest one inside its
// declared spec (or its major version when the project declares none, or
// the specs of the packages requiring it, for a transitive parent), and
// the lowest one past that, labelled Major. A transitive parent has no
// Major move: its own parents would have to change first.
func bumpParent(req Request, requires func(string, string) ([]ecosystem.DeclaredDependency, error), same func(a, b string) bool, candidates []string, p ecosystem.GraphNode, grand []edgeTo) (inRange, major *Fix, why string) {
	v := req.V
	target := req.Graph.Nodes[req.Node]
	if p.Local {
		// A project of the workspace is not published anywhere: its own
		// requirement moves with a fix planned for that project.
		return nil, nil, fmt.Sprintf("%s is a project of the workspace; its requirement of %s changes in that project", p.Name, target.Name)
	}
	if req.Versions == nil || requires == nil {
		return nil, nil, "cannot look up newer versions of " + p.Name
	}
	versions, err := req.Versions(p.Name)
	if err != nil {
		return nil, nil, fmt.Sprintf("cannot look up newer versions of %s: %v", p.Name, err)
	}
	declared := ""
	if p.Direct && req.Declared != nil {
		declared = req.Declared(p.Name)
	}
	inside := func(version string) bool {
		if !p.Direct {
			for _, e := range grand {
				if e.spec == "" {
					return false
				}
				if match, ok := v.Matches(e.spec, version); !ok || !match {
					return false
				}
			}
			return true
		}
		if declared != "" {
			if match, ok := v.Matches(declared, version); ok {
				return match
			}
		}
		return ecosystem.UpdateType(v, p.Version, version) != ecosystem.ChangeMajor
	}
	fixes := func(version string) bool {
		deps, err := requires(p.Name, version)
		if err != nil {
			return false
		}
		spec, found := specFor(deps, target.Name, same)
		if !found {
			return true // the version no longer requires it
		}
		for _, c := range candidates {
			if match, ok := v.Matches(spec, c); ok && match {
				return true
			}
		}
		return false
	}
	// The versions newer than the parent's, lowest first.
	var newer []string
	for _, pv := range versions {
		if pv.Unlisted || pv.Prerelease && !v.Prerelease(p.Version) || !ecosystem.Newer(v, pv.Version, p.Version) {
			continue
		}
		newer = append(newer, pv.Version)
	}
	sortAscending(v, newer)
	var in, past []string
	for _, version := range newer {
		if inside(version) {
			in = append(in, version)
		} else {
			past = append(past, version)
		}
	}
	// A transitive parent moves by a lock move; one that takes no version
	// moves it to the newest version allowed.
	toInside := lowestFixing(in, fixes)
	if !p.Direct && req.NewestLockMove {
		toInside = ""
		if len(in) > 0 && fixes(in[len(in)-1]) {
			toInside = in[len(in)-1]
		}
	}
	if toInside != "" {
		inRange = &Fix{Kind: ecosystem.FixBumpParent, Package: p.Name, From: p.Version, To: toInside, Direct: p.Direct}
		if !p.Direct {
			inRange.Note = "then move " + target.Name + " in the lockfile"
		}
	}
	if p.Direct {
		if toPast := lowestFixing(past, fixes); toPast != "" {
			major = &Fix{Kind: ecosystem.FixBumpParent, Package: p.Name, From: p.Version, To: toPast, Direct: true,
				Major: ecosystem.UpdateType(v, p.Version, toPast) == ecosystem.ChangeMajor}
		}
	}
	if inRange == nil && major == nil {
		why = fmt.Sprintf("no newer version of %s allows a fixed %s", p.Name, target.Name)
		if !p.Direct {
			why = fmt.Sprintf("no version of %s that the packages requiring it allow takes a fixed %s", p.Name, target.Name)
		}
	}
	return inRange, major, why
}

// lowestFixing is the lowest of versions, sorted lowest first, for which
// fixes holds, or "". It takes a version that fixes to keep fixing in
// every later one, as a package's releases do, and so asks about
// log2(len(versions))+1 of them: each may be a registry request.
func lowestFixing(versions []string, fixes func(string) bool) string {
	if len(versions) == 0 || !fixes(versions[len(versions)-1]) {
		return ""
	}
	lo, hi := 0, len(versions)-1 // versions[hi] fixes
	for lo < hi {
		mid := (lo + hi) / 2
		if fixes(versions[mid]) {
			hi = mid
		} else {
			lo = mid + 1
		}
	}
	return versions[hi]
}

type edgeTo struct {
	node int
	spec string
}

// parentsOf are the edges into node.
func parentsOf(g ecosystem.Graph, node int) []edgeTo {
	var out []edgeTo
	for i, n := range g.Nodes {
		for _, e := range n.Requires {
			if e.Node == node {
				out = append(out, edgeTo{i, e.Spec})
			}
		}
	}
	return out
}

// specFor is the requirement deps state for name; found is false when
// they do not require it.
func specFor(deps []ecosystem.DeclaredDependency, name string, same func(a, b string) bool) (spec string, found bool) {
	for _, d := range deps {
		if same(d.Name, name) {
			return d.Spec, true
		}
	}
	return "", false
}

// fixedVersions are the published versions of name at or above fixed,
// lowest first, leaving out unlisted ones and prereleases unless fixed is
// one. Without a version list, fixed alone.
func fixedVersions(v ecosystem.Versioning, list func(string) ([]ecosystem.PublishedVersion, error), name, fixed string) []string {
	var out []string
	if list != nil {
		if versions, err := list(name); err == nil {
			for _, pv := range versions {
				if pv.Unlisted || pv.Prerelease && !v.Prerelease(fixed) && pv.Version != fixed {
					continue
				}
				if c, ok := v.Compare(pv.Version, fixed); ok && c >= 0 {
					out = append(out, pv.Version)
				}
			}
		}
	}
	if len(out) == 0 {
		out = []string{fixed}
	}
	sortAscending(v, out)
	return out
}

// sortAscending sorts versions lowest first, keeping versions v cannot
// compare in their order.
func sortAscending(v ecosystem.Versioning, versions []string) {
	slices.SortStableFunc(versions, func(a, b string) int {
		if c, ok := v.Compare(a, b); ok {
			return c
		}
		return 0
	})
}

// Prefer is the version to move current to among fixed, the versions
// that fix it: the lowest one in current's minor version, else the lowest
// in its major version, else the lowest of all (a major change). It is ""
// when fixed is empty.
func Prefer(v ecosystem.Versioning, current string, fixed []string) string {
	rank := func(version string) int {
		switch ecosystem.UpdateType(v, current, version) {
		case ecosystem.ChangePatch:
			return 0
		case ecosystem.ChangeMinor:
			return 1
		}
		return 2
	}
	best := ""
	for _, version := range fixed {
		if best == "" || rank(version) < rank(best) {
			best = version
			continue
		}
		if rank(version) == rank(best) {
			if c, ok := v.Compare(version, best); ok && c < 0 {
				best = version
			}
		}
	}
	return best
}

// cachedRequires asks each name and version once.
func cachedRequires(f func(string, string) ([]ecosystem.DeclaredDependency, error)) func(string, string) ([]ecosystem.DeclaredDependency, error) {
	if f == nil {
		return nil
	}
	type answer struct {
		deps []ecosystem.DeclaredDependency
		err  error
	}
	var mu sync.Mutex
	seen := map[string]answer{}
	return func(name, version string) ([]ecosystem.DeclaredDependency, error) {
		key := name + "\x00" + version
		mu.Lock()
		a, ok := seen[key]
		mu.Unlock()
		if ok {
			return a.deps, a.err
		}
		deps, err := f(name, version)
		mu.Lock()
		seen[key] = answer{deps, err}
		mu.Unlock()
		return deps, err
	}
}

// FixedVersion is the lowest version that fixes every vulnerability among
// advisories: the highest of their Fixed versions. unfixed names the
// vulnerabilities that give no fixed version; fixed is then "".
func FixedVersion(v ecosystem.Versioning, advisories []ecosystem.Advisory) (fixed string, unfixed []string) {
	for _, a := range advisories {
		if !a.Vulnerability() {
			continue
		}
		if a.Fixed == "" {
			id := a.ID
			if id == "" {
				id = a.Title
			}
			if id == "" {
				id = a.URL
			}
			unfixed = append(unfixed, id)
			continue
		}
		if fixed == "" || ecosystem.Newer(v, a.Fixed, fixed) {
			fixed = a.Fixed
		}
	}
	if len(unfixed) > 0 {
		return "", unfixed
	}
	return fixed, nil
}

// FixedInVersions is the lowest version above current that carries none of
// advisories, by the advisories versions list for each version: listed,
// and not a prerelease unless current is one. It is for a registry that
// reports advisories per version rather than a fixed version (NuGet). It
// is "" when versions list none of advisories for current itself, since
// the registry then says nothing about the others either, or when no
// such version is published.
func FixedInVersions(v ecosystem.Versioning, current string, advisories []ecosystem.Advisory, versions []ecosystem.PublishedVersion) string {
	carries := func(pv ecosystem.PublishedVersion) bool {
		for _, a := range advisories {
			if a.Vulnerability() && slices.ContainsFunc(pv.Advisories, a.Same) {
				return true
			}
		}
		return false
	}
	listed := false
	for _, pv := range versions {
		if c, ok := v.Compare(pv.Version, current); ok && c == 0 && carries(pv) {
			listed = true
		}
	}
	if !listed {
		return ""
	}
	best := ""
	for _, pv := range versions {
		if pv.Unlisted || pv.Prerelease && !v.Prerelease(current) || !ecosystem.Newer(v, pv.Version, current) || carries(pv) {
			continue
		}
		if best == "" || ecosystem.Newer(v, best, pv.Version) {
			best = pv.Version
		}
	}
	return best
}

// Step is a Fix made concrete by the project's package manager: the file
// changes and commands that apply it, or why it cannot be applied here.
type Step struct {
	Fix
	Changes  []edit.Change       `json:"-"`
	Commands []ecosystem.Command `json:"-"`
	// Lock is what the fix moves in a lockfile the adapter writes itself
	// (ecosystem.LockWriter): the caller writes it instead of running
	// Commands.
	Lock []ecosystem.LockMove `json:"-"`
	// Refused says why the package manager cannot make this fix; Changes
	// and Commands are then empty. Unsupported marks a refusal because the
	// ecosystem or tool cannot make the kind of fix at all.
	Refused     string `json:"refused,omitempty"`
	Unsupported bool   `json:"unsupported,omitempty"`
	// Shared, with Refused, is a fix refused because the version it would
	// set is shared by several projects: the update to make instead.
	Shared *ecosystem.SharedVersionError `json:"-"`
}

// Prepare asks pm for the changes and commands of each fix, in order. It
// plans only; it writes and runs nothing. Each fix is planned on its own on
// top of pending, the edits planned and not written yet
// (Adapter.UpdateVersion).
func Prepare(ctx context.Context, pending []edit.Change, pm ecosystem.PackageManager, project ecosystem.Project, fixes []Fix, same func(a, b string) bool) []Step {
	if same == nil {
		same = strings.EqualFold
	}
	steps := make([]Step, 0, len(fixes))
	for _, f := range fixes {
		s := Step{Fix: f}
		var err error
		switch {
		case f.Kind == ecosystem.FixLockMove, f.Kind == ecosystem.FixBumpParent && !f.Direct:
			s.Commands, err = pm.LockMove(project, f.Package, f.To)
			s.Lock = []ecosystem.LockMove{{Name: f.Package, Version: f.To, Refresh: true, Exact: f.Exact}}
			if err == nil && f.ToolPicks {
				s.Commands = nil
				if w, ok := pm.(ecosystem.LockWriter); !ok || !w.WritesLock(project.Lockfile) {
					err = fmt.Errorf("%s would move %s to another version", project.Tool, f.Package)
				}
			}
		case f.Kind == ecosystem.FixBumpParent:
			dep := -1
			for i, d := range project.Dependencies {
				if same(d.Name, f.Package) && d.Edit.Supported {
					dep = i
					break
				}
			}
			if dep < 0 {
				err = fmt.Errorf("%s declares %s nowhere guget can edit", project.Name, f.Package)
				break
			}
			var u ecosystem.Update
			u, err = pm.UpdateVersion(ctx, pending, project, dep, f.To)
			s.Changes, s.Commands, s.Lock = u.Changes, u.Commands, u.Lock
			s.Note = strings.Join(slices.DeleteFunc(append([]string{s.Note}, u.Warnings...), func(note string) bool { return note == "" }), "; ")
		case f.Kind == ecosystem.FixOverride && len(f.Frameworks) > 0:
			s.Changes, err = OverrideFrameworks(ctx, pending, pm, project, f.Package, []Fix{f})
		case f.Kind == ecosystem.FixOverride:
			s.Changes, err = pm.Override(ctx, pending, project, f.Package, f.To)
		}
		if err != nil {
			s.Refused = err.Error()
			s.Unsupported = errors.Is(err, ecosystem.ErrUnsupportedFix)
			errors.As(err, &s.Shared)
			s.Changes, s.Commands, s.Lock = nil, nil, nil
		}
		steps = append(steps, s)
	}
	return steps
}

// OverrideFrameworks plans overrides of one package in project, each for its
// own target frameworks, as one edit on top of pending.
func OverrideFrameworks(ctx context.Context, pending []edit.Change, pm ecosystem.PackageManager, project ecosystem.Project, name string, fixes []Fix) ([]edit.Change, error) {
	overrider, ok := pm.(ecosystem.FrameworkOverrider)
	if !ok {
		return nil, ecosystem.UnsupportedFix(name + " resolves to more than one version, which one override cannot keep apart")
	}
	versions := make([]ecosystem.FrameworkVersion, 0, len(fixes))
	for _, f := range fixes {
		versions = append(versions, ecosystem.FrameworkVersion{Frameworks: f.Frameworks, Version: f.To})
	}
	return overrider.OverrideFrameworks(ctx, pending, project, name, versions)
}

// Options are what FixPlan needs beyond the package manager.
type Options struct {
	// Same is the ecosystem's name rule; nil compares case-insensitively.
	Same func(a, b string) bool
	// Exact, when set, is the version the user named: the fixes give exactly
	// it, whatever the advisories say (Request.Exact).
	Exact string
	// Versions are the package's versions as Assess listed them. When an
	// advisory names no fixed version, FixedInVersions finds one in them.
	Versions []ecosystem.PublishedVersion
}

// FixPlan plans and prepares the fixes of g.Nodes[node] for project: the
// fixed version from advisories, Plan with the package manager's
// registries for its lookups, then Prepare. notes say what was left out
// and why. The fixes are planned on top of pending. It writes and runs
// nothing; ctx limits its registry requests.
func FixPlan(ctx context.Context, pending []edit.Change, pm ecosystem.PackageManager, project ecosystem.Project, g ecosystem.Graph, node int, advisories []ecosystem.Advisory, opts Options) (steps []Step, notes []string) {
	v := pm.Versioning()
	fixed := ""
	if opts.Exact == "" {
		var unfixed []string
		fixed, unfixed = FixedVersion(v, advisories)
		if len(unfixed) > 0 {
			if f := FixedInVersions(v, g.Nodes[node].Version, advisories, opts.Versions); f != "" {
				fixed, unfixed = f, nil
			}
		}
		if len(unfixed) > 0 {
			return nil, []string{"no fixed version is published for " + strings.Join(unfixed, ", ")}
		}
		if fixed == "" {
			return nil, []string{"no known vulnerability to fix"}
		}
	}
	declared := func(name string) string {
		for _, d := range project.Dependencies {
			if (opts.Same != nil && opts.Same(d.Name, name) || opts.Same == nil && strings.EqualFold(d.Name, name)) && d.Role != ecosystem.RoleTransitive {
				return d.EffectiveSpec
			}
		}
		return ""
	}
	req := Request{
		Graph: g, V: v, Node: node, Fixed: fixed, Exact: opts.Exact, Declared: declared, Same: opts.Same, Supports: pm.Fixes(),
		Lookup: Lookup{
			Versions: func(name string) ([]ecosystem.PublishedVersion, error) {
				info, err := pm.Package(ctx, project, name)
				return info.Versions, err
			},
			Requires: func(name, version string) ([]ecosystem.DeclaredDependency, error) {
				return pm.Dependencies(ctx, project, name, version)
			},
		},
	}
	if m, ok := pm.(ecosystem.NewestLockMover); ok {
		req.NewestLockMove = m.LockMovesToNewest(project)
	}
	if low, ok := pm.(ecosystem.LowOverrider); ok {
		req.Below = low.OverrideBelow(project)
	}
	if reader, ok := pm.(ecosystem.OverrideReader); ok {
		if _, overridden := reader.Overridden(project, g.Nodes[node].Name); overridden {
			// The override decides the version, whatever the lockfile or a
			// parent says: only it can move the package.
			req.Supports = []ecosystem.FixKind{ecosystem.FixOverride}
		}
	}
	fixes, notes := Plan(req)
	return Prepare(ctx, pending, pm, project, fixes, opts.Same), notes
}

// Usable is the first step that can be applied, or nil.
func Usable(steps []Step) *Step {
	for i := range steps {
		if steps[i].Refused == "" && (len(steps[i].Changes) > 0 || len(steps[i].Commands) > 0 || steps[i].ToolPicks) {
			return &steps[i]
		}
	}
	return nil
}

// Describe is a step in words: "move lodash 4.17.20 → 4.17.21 in the
// lockfile", "update express 4.17.1 → 4.21.2 (major)", "override qs
// 6.5.2 → 6.5.3".
func Describe(f Fix) string {
	var text string
	switch f.Kind {
	case ecosystem.FixLockMove:
		text = fmt.Sprintf("move %s %s → %s in the lockfile", f.Package, f.From, f.To)
	case ecosystem.FixBumpParent:
		text = fmt.Sprintf("update %s %s → %s", f.Package, f.From, f.To)
		if !f.Direct {
			text += " in the lockfile"
		}
	case ecosystem.FixOverride:
		text = fmt.Sprintf("override %s %s → %s", f.Package, f.From, f.To)
	default:
		text = fmt.Sprintf("%s %s %s → %s", f.Kind, f.Package, f.From, f.To)
	}
	if len(f.Frameworks) > 0 {
		text += " for " + strings.Join(f.Frameworks, ", ")
	}
	if f.Major {
		text += " (major)"
	}
	return text
}

// label names n in a note: "express 4.17.1", or a workspace project by
// name alone, since its version is not a package version.
func label(n ecosystem.GraphNode) string {
	return strings.TrimSpace(n.Name + " " + n.ShownVersion())
}
