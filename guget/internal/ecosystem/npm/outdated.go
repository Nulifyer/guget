package npm

import (
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/npm/bunlock"
	"github.com/nulifyer/guget/internal/ecosystem/npm/npmsemver"
)

// A lockfile that records what each project declared says itself whether
// it still fits, without asking a registry: npm ci, pnpm install
// --frozen-lockfile, and the others compare the same way. The checks here
// read what Load has in memory, and say nothing when they cannot tell.

// recordedDeps is what a lockfile says one project declared: each name's
// spec, as the project's file wrote it then.
type recordedDeps map[string][]string

func (r recordedDeps) add(specs map[string]string) {
	for name, spec := range specs {
		r[name] = append(r[name], spec)
	}
}

// lockOutdated is how lock no longer fits project, in a few words, or "".
// linked are the names that link to a project of the workspace.
func lockOutdated(project ecosystem.Project, lock lockfile, linked map[string]bool, rules []depRule, rel string) string {
	var recorded recordedDeps
	listed := true
	// fits says whether a changed spec still takes what is locked.
	fits := func(d ecosystem.Dependency) bool { return false }
	// optional names may be missing from recorded.
	optional := func(d ecosystem.Dependency) bool { return false }
	switch l := lock.(type) {
	case *packageLock:
		if why := unmetOverride(rules, l); why != "" {
			return why
		}
		recorded, listed = l.recorded(rel)
		fits = func(d ecosystem.Dependency) bool {
			s, ok := parseYarnSpec(d.Name, d.Spec)
			return ok && !s.alias && satisfiesRange(s.rng, d.Resolved)
		}
	case *bunLock:
		if why := changedOverride(rules, l.overrides, flavorBun); why != "" {
			return why
		}
		if why := changedCatalog(project, l.catalogSpec); why != "" {
			return why
		}
		recorded, listed = l.recorded(rel)
		// bun 1.3 keeps the range it wrote for one that means the same.
		fits = func(d ecosystem.Dependency) bool {
			return l.version == 1 && slices.ContainsFunc(recorded[d.Name], func(was string) bool { return bunlock.SameRange(was, d.EffectiveSpec) })
		}
	case *pnpmLock:
		if slices.ContainsFunc(project.Loads, func(f string) bool { return strings.HasPrefix(filepath.Base(f), ".pnpmfile") }) {
			return "" // its hooks may have changed what the lockfile records
		}
		if why := changedOverride(rules, l.overrides(), flavorPnpm); why != "" {
			return why
		}
		if why := changedCatalog(project, l.catalogSpec); why != "" {
			return why
		}
		recorded, listed = l.recorded(rel)
		// An override rewrites what the lockfile records of the project.
		fits = func(d ecosystem.Dependency) bool {
			return slices.ContainsFunc(rules, func(r depRule) bool {
				return r.name == d.Name && slices.ContainsFunc(recorded[d.Name], func(was string) bool { return sameSpec(was, r.spec) })
			})
		}
		optional = func(d ecosystem.Dependency) bool {
			return d.Role == ecosystem.RolePeer || d.Role == ecosystem.RoleOptional || linked[d.Name] || strings.HasPrefix(d.Spec, "link:")
		}
	case *yarnLock:
		recorded, listed = l.workspaces[rel], l.workspaces == nil || l.workspaces[rel] != nil
		if l.workspaces != nil {
			optional = func(d ecosystem.Dependency) bool { return d.Role == ecosystem.RolePeer }
			break
		}
		return unlocked(project, linked)
	case *denoLock:
		return l.outdated(project, linked, rel)
	default:
		return ""
	}
	if !listed {
		if len(project.Dependencies) == 0 {
			return ""
		}
		return "it does not list " + project.Name
	}
	declared := map[string]bool{}
	for _, d := range project.Dependencies {
		if d.Role != ecosystem.RolePeer {
			declared[d.Name] = true
		}
	}
	for _, d := range project.Dependencies {
		if d.Role == ecosystem.RolePeer && declared[d.Name] {
			continue // the lockfile records the other declaration
		}
		declared[d.Name] = true
		specs, ok := recorded[d.Name]
		switch {
		case !ok && optional(d):
		case !ok:
			return "it lacks " + d.Name
		case slices.ContainsFunc(specs, func(was string) bool { return sameSpec(was, d.Spec) || sameSpec(was, d.EffectiveSpec) }), fits(d):
		default:
			return "it has " + d.Name + " " + specs[0] + ", not " + d.Spec
		}
	}
	for _, name := range sortedNames(recorded) {
		if !declared[name] && !strings.HasPrefix(recorded[name][0], "runtime:") {
			return "it still has " + name
		}
	}
	return ""
}

// removed are the "npm:name@range" the lockfile lists for the package.json
// at rel that project no longer declares. It passes over a package project
// gives a range guget does not know how deno writes.
func (l *denoLock) removed(project ecosystem.Project, rel string) []string {
	declared, unclear := map[string]bool{}, map[string]bool{}
	for _, d := range project.Dependencies {
		s, ok := parseYarnSpec(d.Name, d.EffectiveSpec)
		if !ok {
			continue
		}
		rng, ok := denoRange(s.rng)
		unclear[s.name] = unclear[s.name] || !ok
		declared["npm:"+s.name+"@"+rng], declared["npm:"+s.name+"@"+s.rng] = true, true
	}
	var out []string
	for _, was := range l.workspaces[rel] {
		name, isNPM := strings.CutPrefix(was, "npm:")
		if name, _ = splitDescriptor(name); isNPM && !declared[was] && !unclear[name] {
			out = append(out, was)
		}
	}
	return out
}

// outdated compares project with the ranges deno.lock lists for its
// package.json.
func (l *denoLock) outdated(project ecosystem.Project, linked map[string]bool, rel string) string {
	names := map[string]bool{}
	for descriptor := range l.specifiers {
		name, _ := splitDescriptor(strings.TrimPrefix(descriptor, "npm:"))
		names[name] = true
	}
	sure := project
	sure.Dependencies = slices.DeleteFunc(slices.Clone(project.Dependencies), func(d ecosystem.Dependency) bool {
		s, _ := parseYarnSpec(d.Name, d.EffectiveSpec)
		_, ok := denoRange(s.rng)
		return !ok && names[s.name] // maybe written otherwise than guget expects
	})
	if why := unlocked(sure, linked); why != "" {
		return why
	}
	if gone := l.removed(project, rel); len(gone) > 0 {
		return "it still has " + strings.TrimPrefix(gone[0], "npm:")
	}
	return ""
}

// unlocked is the first dependency of project from a registry that the
// lockfile, which lists packages by name and range, has no version for.
func unlocked(project ecosystem.Project, linked map[string]bool) string {
	for _, d := range project.Dependencies {
		if _, ok := parseYarnSpec(d.Name, d.EffectiveSpec); !ok || d.Resolved != "" || linked[d.Name] || d.Role == ecosystem.RolePeer || d.Role == ecosystem.RoleOptional {
			continue
		}
		return "it lacks " + d.Name + " " + d.EffectiveSpec
	}
	return ""
}

// changedOverride is the override that differs from those the lockfile
// was written with. bun's lockfile leaves out the nested ones.
func changedOverride(rules []depRule, was map[string]string, tool string) string {
	have := map[string]bool{}
	for _, r := range rules {
		have[r.key] = true
		if tool == flavorBun && r.parent != "" {
			continue
		}
		if spec, ok := was[r.key]; !ok || !sameSpec(spec, r.spec) {
			return "it lacks the override of " + r.key + " to " + r.spec
		}
	}
	for _, key := range slices.Sorted(maps.Keys(was)) {
		if !have[key] && (len(rules) > 0 || tool == flavorPnpm) {
			return "it still has the override of " + key
		}
	}
	return ""
}

// unmetOverride is the override of a plain name a package-lock.json, which
// does not record overrides, has a copy against.
func unmetOverride(rules []depRule, l *packageLock) string {
	plain := map[string]string{}
	for _, r := range rules {
		if _, ok := npmsemver.ParseRangeLoose(r.spec); ok == nil && r.parent == "" && r.nameRange == "" {
			plain[r.name] = r.spec
		}
	}
	if len(plain) == 0 {
		return ""
	}
	for loc, e := range l.packages {
		at := strings.LastIndex(loc, "node_modules/")
		if at < 0 || e.Link {
			continue
		}
		name := loc[at+len("node_modules/"):]
		if spec, ok := plain[name]; ok && !satisfiesRange(spec, e.Version) {
			return "it has " + name + " " + e.Version + ", overridden to " + spec
		}
	}
	return ""
}

// changedCatalog is the catalog entry the project uses that differs from
// the one the lockfile was written with. locked is that entry's spec.
func changedCatalog(project ecosystem.Project, locked func(catalog, name string) (string, bool)) string {
	for _, d := range project.Dependencies {
		catalog, ok := strings.CutPrefix(d.Spec, "catalog:")
		if !ok || d.Via != ecosystem.ViaCatalog {
			continue
		}
		if spec, ok := locked(catalog, d.Name); ok && !sameSpec(spec, d.EffectiveSpec) {
			return "it has " + d.Name + " " + spec + ", not " + d.EffectiveSpec
		}
	}
	return ""
}

// lockIsOutdated is the Project.LockOutdated of lockfile for why.
func lockIsOutdated(lockfile, why string) string {
	return filepath.Base(lockfile) + " is out of date: " + why
}

func sameSpec(a, b string) bool {
	norm := func(s string) string {
		s = strings.TrimSpace(strings.TrimPrefix(s, "npm:"))
		if s == "" {
			return "*"
		}
		return s
	}
	return a == b || norm(a) == norm(b)
}

func sortedNames(r recordedDeps) []string {
	names := make([]string, 0, len(r))
	for name := range r {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}
