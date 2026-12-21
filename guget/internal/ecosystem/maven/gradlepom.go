package maven

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// Gradle reads a POM much as Maven builds its model (parents, properties,
// imported BOMs, dependencyManagement filling a dependency's version and
// scope), with differences the lock writer must not get wrong. Its
// mavenResolver runs in gradle mode, which keeps Maven's model and refuses
// where Gradle's reading would differ (Gradle's PomReader and
// GradlePomModuleDescriptorBuilder):
//   - profiles: Gradle activates only those active by default or by a
//     property's absence, never settings.xml's or the JDK's; a profile
//     that could be active and changes dependencies or properties is
//     refused
//   - relocation: Gradle follows it in its own way; refused
//   - an imported BOM overrides the parent's dependencyManagement in
//     Gradle, where Maven keeps the parent's; refused when they differ
//   - a dependency with exclusions of its own keeps only those; one with
//     none takes the managed entry's

// lockRefusal is a case the lock writer does not cover: the lockfile is
// left to Gradle, with why.
type lockRefusal struct{ why string }

func (r *lockRefusal) Error() string { return r.why }

func refuse(format string, args ...any) error {
	return &lockRefusal{fmt.Sprintf(format, args...)}
}

// refusalOf is err's refusal, if it is one.
func refusalOf(err error) (string, bool) {
	var r *lockRefusal
	if errors.As(err, &r) {
		return r.why, true
	}
	return "", false
}

// gradlePOMCheck refuses a POM Gradle would read differently from Maven's
// model: a relocation, or a profile Gradle may activate that changes
// dependencies or properties.
func gradlePOMCheck(m *model) error {
	id := m.group + ":" + m.artifact + ":" + m.version
	if m.group == "" && m.parent != nil {
		id = m.parent.groupID + ":" + m.artifact + ":" + m.version
	}
	if m.relocation != nil {
		return refuse("%s is relocated", id)
	}
	for _, p := range m.profiles {
		act := p.child("activation")
		if act == nil {
			continue
		}
		active := strings.TrimSpace(act.childText("activeByDefault")) == "true" || act.child("property") != nil
		if !active {
			continue
		}
		for _, name := range []string{"dependencies", "dependencyManagement", "properties"} {
			if c := p.child(name); c != nil && len(c.children) > 0 {
				return refuse("a profile of %s's POM sets %s", id, name)
			}
		}
	}
	return nil
}

// gradleImports imports m's BOMs and completes its dependencies from its
// dependencyManagement, as Gradle does. rawManaged are the managed
// entries of m's POM and each of its parents, child first, as written.
func (r *mavenResolver) gradleImports(ctx context.Context, m *model, rawManaged [][]modelDep, repos []string, seen map[string]bool) error {
	levels := make([][]modelDep, len(rawManaged))
	for i, raw := range rawManaged {
		tmp := *m
		tmp.props = maps.Clone(m.props)
		tmp.deps, tmp.repos, tmp.relocation = nil, nil, nil
		tmp.managed = slices.Clone(raw)
		r.act.interpolate(&tmp)
		levels[i] = tmp.managed
	}
	// Where a BOM imported at one level manages a key that only a parent
	// above it manages too, Gradle takes the BOM's entry and Maven the
	// parent's.
	for l, entries := range levels {
		own := map[string]bool{}
		for _, lv := range levels[:l+1] {
			for _, d := range lv {
				if d.scope != "import" {
					own[d.mgmtKey()] = true
				}
			}
		}
		above := map[string]string{}
		for _, lv := range levels[l+1:] {
			for _, d := range lv {
				if _, ok := above[d.mgmtKey()]; !ok && d.scope != "import" {
					above[d.mgmtKey()] = d.version
				}
			}
		}
		if len(above) == 0 {
			continue
		}
		for _, d := range entries {
			if d.scope != "import" || d.typ != "pom" {
				continue
			}
			g := gav{d.group, d.artifact, d.version}
			if seen[g.String()] {
				continue
			}
			bom, err := r.effective(ctx, g, r.declaredRepos(repos, m.repos), withSeen(seen, g.String()))
			if err != nil {
				return fmt.Errorf("import of %s: %w", g, err)
			}
			for _, b := range bom.managed {
				if v, ok := above[b.mgmtKey()]; ok && !own[b.mgmtKey()] && v != b.version {
					return refuse("%s:%s imports %s over its parent's version of %s:%s", m.group, m.artifact, g, b.group, b.artifact)
				}
			}
		}
	}
	if err := r.importBOMs(ctx, m, r.declaredRepos(repos, m.repos), seen); err != nil {
		return err
	}
	managed := map[string]modelDep{}
	for _, d := range m.managed {
		if _, ok := managed[d.mgmtKey()]; !ok {
			managed[d.mgmtKey()] = d
		}
	}
	for i, d := range m.deps {
		md, ok := managed[d.mgmtKey()]
		if !ok {
			continue
		}
		if d.version == "" {
			d.version = md.version
		}
		if d.scope == "" {
			d.scope = md.scope
		}
		if len(d.exclusions) == 0 {
			d.exclusions = slices.Clone(md.exclusions)
		}
		m.deps[i] = d
	}
	return nil
}
