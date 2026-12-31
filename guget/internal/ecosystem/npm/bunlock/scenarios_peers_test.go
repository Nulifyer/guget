package bunlock

import (
	"fmt"
	"slices"
	"strings"
)

func init() {
	for _, p := range peerScenarios {
		sc := parseScenario(p.text)
		sc.name, sc.refused, sc.refusedFor = "peers-"+p.name, p.refused, p.refusedFor
		scenarios = append(scenarios, sc)
	}
}

// peerScenarios are edits whose packages have peers bun resolves. A line is
// a version of a package with its dependencies and then its peers, + for one
// published at stage 1 and ? for an optional peer, or a project (root, or a
// workspace) before and after the edit.
var peerScenarios = []struct {
	name, text string
	refused    string
	refusedFor map[string]string
}{
	// One version for a name that suits all who ask, one's own pick.
	{name: "no-shared-version", refusedFor: map[string]string{"1.3": "bun 1.3 dedupes"}, text: `
		m@1.0.0+: ; ^t ^1.0.0 || ^3.0.0
		n@1.0.0+: ; ^t ^1.0.0 || ^2.0.0
		t@1.0.0:
		t@2.0.0:
		t@3.0.0:
		k@1.0.0:
		root: k ^1.0.0 => k ^1.0.0, m ^1.0.0, n ^1.0.0`},
	{name: "latest-tag", text: `
		n@1.0.0+: ; ^t *
		m@1.0.0+: ; ^t >=1.0.0
		t@1.0.0:
		t@2.0.0:
		t@3.0.0:
		latest t: 2.0.0
		k@1.0.0:
		root: k ^1.0.0 => k ^1.0.0, n ^1.0.0, m ^1.0.0`},
	{name: "beside-a-locked-unmet-peer", text: `
		h@1.0.0: t ^3.0.0
		m@1.0.0: ; ^t ^1.0.0
		r@1.0.0: ; ^t ^3.0.0
		n@1.0.0+: ; ^t ^2.0.0
		t@1.0.0:
		t@2.0.0:
		t@3.0.0:
		root: h ^1.0.0, m ^1.0.0, r ^1.0.0 => h ^1.0.0, m ^1.0.0, n ^1.0.0`},
	{name: "beside-a-served-peer", text: `
		a@1.0.0: h ^1.0.0, t ^3.0.0
		h@1.0.0: ; ^t >=3.0.0
		n@1.0.0+: ; ^t ^1.0.0
		t@1.0.0:
		t@3.0.0:
		root: a ^1.0.0 => a ^1.0.0, n ^1.0.0`},
	{name: "pick-of-a-served-peer", text: `
		p@1.0.0: ; ^t ^1.0.0
		n@1.0.0+: ; ^t >=1.1.0
		t@1.0.0:
		t@1.1.0+:
		t@2.0.0+:
		root: p ^1.0.0 => p ^1.0.0, n ^1.0.0`},
	// The peers of packages installed for a peer.
	{name: "of-an-installed-peer", refusedFor: map[string]string{"1.3": "bun 1.3 dedupes"}, text: `
		m@1.0.0+: ; ^p ^1.0.0, ^q ^1.0.0
		p@1.0.0+: ; ^t ^1.0.0 || ^2.0.0
		q@1.0.0+: ; ^t *
		t@1.0.0:
		t@2.0.0:
		t@3.0.0:
		k@1.0.0:
		root: k ^1.0.0 => k ^1.0.0, m ^1.0.0`},
	{name: "of-an-installed-peer-conflict", refusedFor: map[string]string{"1.3": "bun 1.3 dedupes"}, text: `
		m@1.0.0+: ; ^p ^1.0.0, ^q ^1.0.0
		p@1.0.0+: ; ^t ^1.0.0
		q@1.0.0+: ; ^t ^3.0.0
		t@1.0.0:
		t@3.0.0:
		k@1.0.0:
		root: k ^1.0.0 => k ^1.0.0, m ^1.0.0`},
	{name: "of-an-installed-peer-provided", refusedFor: map[string]string{"1.3": "bun 1.3 dedupes"}, text: `
		m@1.0.0+: ; ^p ^1.0.0
		p@1.0.0+: s ^1.0.0, t ^3.0.0
		s@1.0.0+: ; ^t ^1.0.0
		t@1.0.0:
		t@3.0.0:
		k@1.0.0:
		root: k ^1.0.0 => k ^1.0.0, m ^1.0.0`},
	// A copy above, out of range. bun 1.3 hangs on the first two.
	{name: "provided-by-the-root", text: `
		m@1.0.0+: ; ^p ^1.0.0
		p@1.0.0+: ; ^t ^1.0.0
		t@1.0.0:
		t@3.0.0:
		root: t ^3.0.0 => t ^3.0.0, m ^1.0.0`},
	{name: "provided-by-a-workspace", text: `
		m@1.0.0+: ; ^p ^1.0.0
		p@1.0.0+: ; ^t ^1.0.0
		t@1.0.0:
		t@3.0.0:
		root:
		w0: t ^3.0.0 => t ^3.0.0, m ^1.0.0`},
	{name: "own-dependency-out-of-range", text: `
		n@1.0.0+: t ^3.0.0 ; ^t ^1.0.0
		t@1.0.0:
		t@3.0.0:
		k@1.0.0:
		root: k ^1.0.0 => k ^1.0.0, n ^1.0.0`},
	{name: "on-the-package-above", text: `
		n@1.0.0+: c ^1.0.0
		c@1.0.0+: ; ^n ^3.0.0
		n@3.0.0:
		k@1.0.0:
		root: k ^1.0.0 => k ^1.0.0, n ^1.0.0`},
	{name: "above-lists-it-as-a-peer", refusedFor: map[string]string{"1.3": "bun 1.3 dedupes"}, text: `
		z@1.0.0+: n ^1.0.0 ; ^t ^3.0.0
		n@1.0.0+: ; ^t ^1.0.0
		t@1.0.0:
		t@3.0.0:
		k@1.0.0:
		root: k ^1.0.0 => k ^1.0.0, z ^1.0.0`},
	{name: "workspace-has-the-peer", text: `
		n@1.0.0+: ; ^t ^1.0.0
		t@1.0.0:
		t@3.0.0:
		root:
		w0: ; ^t ^3.0.0 => n ^1.0.0 ; ^t ^3.0.0`},
	// No published version suits.
	{name: "no-version", refusedFor: map[string]string{"1.3": "as optional"}, text: `
		o@1.0.0: ; ^t? *
		h@1.0.0: t ^3.0.0
		h@2.0.0: ; ^q ^9.0.0
		q@1.0.0:
		t@3.0.0:
		root: o ^1.0.0, h ^1.0.0 => o ^1.0.0, h ^2.0.0`},
	{name: "optional-left-out", text: `
		n@1.0.0+: ; ^t? ^1.0.0, ^u ^1.0.0
		t@1.0.0:
		u@1.0.0:
		k@1.0.0:
		root: k ^1.0.0 => k ^1.0.0, n ^1.0.0`},
	{name: "peers-in-a-circle", text: `
		p0@2.0.0: ; ^p4 3.0.0
		p0@3.0.0:
		p2@2.1.0: p3 ^2.1.0
		p3@2.1.0: p4 ^3.0.0
		p4@1.0.0:
		p4@3.0.0: ; ^p0 *
		root: p2 ^2.0.0 => p0 2.0.0, p2 ^2.0.0, p4 1.0.0`},
	{name: "locked-peer-loses-its-copy", text: `
		o@1.0.0: ; ^t ^2.0.0
		h@1.0.0: t ^3.0.0
		h@2.0.0: ; ^q ^1.0.0
		q@1.0.0:
		t@3.0.0:
		t@2.0.0:
		root: o ^1.0.0, h ^1.0.0, t 3.0.0 => o ^1.0.0, h ^2.0.0`},
	// A direct dependency moves down, and the package a peer brings
	// takes it where a locked one keeps the old.
	{name: "follows-a-lowered-dependency", refused: "another copy of p4", refusedFor: map[string]string{"1.3": "bun 1.3 dedupes"}, text: `
		p1@3.0.0: p4 *
		p4@1.0.0: ; ^p1 *
		p4@2.1.0:
		root: p4 2.1.0 => p4 1.0.0`},
	{name: "stays-beside-a-locked-peer", refused: "another copy of p4", refusedFor: map[string]string{"1.3": "bun 1.3 dedupes"}, text: `
		p1@3.0.0: p4 *
		p2@1.1.0: ; ^p4 ^2.1.0
		p4@1.0.0: ; ^p1 *
		p4@2.1.0:
		root: p2 >=1.1.0, p4 2.1.0 => p2 >=1.1.0, p4 1.0.0`},
	{name: "new-copy-beside-a-locked-range", text: `
		p1@1.1.0: ; ^p2 ^2.0.0
		p2@1.1.0:
		p2@2.0.0:
		p2@2.1.0:
		q@2.0.0: ; ^p2 ~1.1.0
		n@3.0.0: ; ^p2 2.0.0
		root: q 2.0.0, p1 1.1.0 => q 2.0.0, p1 1.1.0, n 3.0.0`},
	// Versions asked for exactly, which a wider range takes.
	{name: "exact-before-a-range", text: `
		x@1.0.0:
		p5@2.0.0:
		p5@3.0.0:
		root: x 1.0.0 => x 1.0.0, p5 2.0.0
		w1: => p5 >=2.0.0`},
	{name: "tilde-before-a-range", text: `
		x@1.0.0:
		p5@2.0.0:
		p5@3.0.0:
		root: x 1.0.0 => x 1.0.0, p5 ~2.0.0
		w1: => p5 >=2.0.0`},
	// A changed workspace, and ranges that mean the same.
	{name: "workspace-change-moves-another", text: `
		a@1.0.0:
		a@1.5.0:
		k@1.0.0: a 1.5.0
		z@1.0.0:
		z@1.1.0+:
		root: a 1.0.0, k 1.0.0 => a 1.0.0, k 1.0.0
		w0: a ^1.0.0, z 1.0.0 => a ^1.0.0, z 1.1.0`},
	{name: "workspace-gains-a-package", text: `
		p0@1.1.0: p2 ^3.0.0
		p0@3.0.0:
		p2@1.1.0:
		p2@3.0.0:
		root: p2 ^1.1.0 => p2 ^1.1.0
		w0: p2 * => p2 *, p0 >=2.1.0
		w1: p0 1.1.0 =>`},
	{name: "workspace-dependency-and-peer", refusedFor: map[string]string{"1.3": "in two ranges", "1.4 after 1.3": "in two ranges"}, text: `
		p0@1.0.0:
		p0@2.0.0:
		z@1.0.0:
		q@1.0.0: p0 1.0.0
		root: q 1.0.0 => q 1.0.0
		w0: p0 1.0.0 ; ^p0 ^2.0.0 => p0 1.0.0, z 1.0.0 ; ^p0 ^2.0.0
		w1: p0 ~2.0.0 => p0 ~2.0.0`},
	{name: "equal-range", text: `
		a@0.9.0:
		b@1.0.0:
		b@1.1.0+:
		root: a ^0.9.0 => a ~0.9.0`},
	{name: "equal-range-in-the-root", text: `
		a@0.9.0:
		b@1.0.0:
		b@1.1.0+:
		root: a ^0.9.0 => a ~0.9.0
		w1: b ^1.0.0 => b ^1.1.0`},
	{name: "equal-range-in-a-workspace", text: `
		a@0.9.0:
		b@1.0.0:
		b@1.1.0+:
		root: b ^1.0.0 => b ^1.1.0
		w1: a ^0.9.0 => a ~0.9.0
		w2: b ^1.0.0 => b ^1.1.0`},
	{name: "equal-range-and-a-move", text: `
		a@0.9.0:
		b@1.0.0:
		b@1.1.0+:
		root:
		w1: a ^0.9.0, b ^1.0.0 => a ~0.9.0, b ^1.1.0`},
	// Which copy counts when bun shares versions.
	{name: "workspace-peer-in-dedupe", refusedFor: map[string]string{"1.3": "w0@workspace:packages/w0 has p2 in two ranges"}, text: `
		p0@2.1.0: ; ^p2 ~1.1.0
		p1@0.9.0: ; ^p0 ^2.1.0, ^p5 ^3.0.0
		p1@3.0.0+: p6 ^3.0.0, p7 *
		p2@1.1.0: p7 ^2.1.0, p5 ^3.0.0
		p2@3.0.0: p6 *; ^p5? ^3.0.0, ^p3 >=2.1.0
		p3@3.0.0: ; ^p0 ^3.0.0
		p4@1.1.0: p6 0.9.0; ^p1? ^0.9.0, ^p5 ^3.0.0
		p5@3.0.0: ; ^p3? ^3.0.0
		p6@0.9.0: p7 *
		p6@3.0.0+:
		p7@2.1.0:
		root: p1 *, p7 ^2.1.0 => p7 ~2.1.0
		w0: p1 ^0.9.0, p3 >=3.0.0, p7 ^2.1.0; ^p2 1.1.0 => p1 ^3.0.0, p2 >=3.0.0, p3 >=3.0.0, p7 ^2.1.0; ^p2 1.1.0
		w1: p1 ~0.9.0, p4 ^1.1.0; ^p6 *`},
	{name: "locked-copy-counts-in-dedupe", refusedFor: map[string]string{"1.3": "bun 1.3 dedupes"}, text: `
		p0@1.0.0+: p4 >=1.1.0, p2 ^2.0.0; ^p3? >=1.1.0, ^p1? 2.1.0
		p0@3.0.0: p1 ~2.1.0, p2 2.0.0; ^p3? ^1.0.0, ^p4? ^1.0.0
		p1@2.1.0: p4 ^1.0.0
		p2@2.0.0: ; ^p0 ^2.1.0
		p3@1.0.0: p4 ^1.0.0; ^p2 ^2.0.0, ^p1? ^2.1.0
		p3@2.1.0:
		p4@1.0.0: ; ^p3 ^1.0.0, ^p1 ~2.1.0
		p4@1.1.0+:
		root: p0 ^3.0.0, p3 ^1.1.0 || ^2.1.0 => p0 ~1.0.0, p3 1.0.0`},
	{name: "locked-copy-once-peers-came", refusedFor: map[string]string{"1.3": "bun 1.3 dedupes"}, text: `
		p1@1.0.0:
		p1@2.1.0: p2 ~3.0.0; ^p5 ~3.0.0
		p2@1.0.0+: p6 1.1.0; ^p1 *
		p2@3.0.0: p3 2.1.0; ^p1 ~1.0.0
		p3@2.1.0: p4 ^2.1.0; ^p2 3.0.0, ^p6 ^1.0.0
		p4@2.1.0: ; ^p1? *
		p5@3.0.0: p6 ^1.0.0; ^p1 2.1.0
		p6@1.0.0:
		p6@1.1.0+: ; ^p5 ^1.0.0
		root: p2 3.0.0, p3 ~2.1.0 => p1 2.1.0, p2 ^1.0.0, p3 ~2.1.0`},
	{name: "unmet-by-two-served", text: `
		a@1.0.0: ; ^t ^1.0.0
		b@1.0.0: ; ^t ^2.0.0
		n@1.0.0+: ; ^t ^3.0.0
		t@1.0.0:
		t@2.0.0:
		t@3.0.0:
		x@1.0.0: t ^1.0.0
		y@1.0.0: t ^2.0.0
		root: a ^1.0.0, b ^1.0.0, x ^1.0.0, y ^1.0.0 => a ^1.0.0, b ^1.0.0, n ^1.0.0, x ^1.0.0, y ^1.0.0`},
	{name: "own-peer-of-a-changed-workspace", text: `
		p0@2.0.0: ; ^p2? ^2.1.0, ^p4 ^1.1.0
		p1@3.0.0: p4 ~1.1.0; ^p3 *, ^p0 ~2.0.0
		p2@2.1.0: p3 >=3.0.0
		p3@1.1.0+: p4 >=2.0.0, p5 ^2.0.0
		p3@3.0.0:
		p4@1.1.0: ; ^p0 ^2.0.0
		p4@2.0.0: p5 ^2.0.0; ^p0 2.0.0, ^p1 1.0.0
		p5@2.0.0: ; ^p1 ^3.0.0, ^p4 ^2.0.0
		root: p2 ^2.1.0, p5 ~2.0.0 => p2 ^2.1.0, p5 ^2.0.0
		w0: p1 ^3.0.0, p5 *; ^p4 ~2.0.0 => p3 ^1.0.0, p5 *; ^p4 ~2.0.0`},
	// Ranges that name a pre-release, or start with an exact version.
	{name: "prerelease-picks", text: `
		a@1.0.0:
		a@2.0.0-b.1:
		a@2.0.0-b.10:
		a@2.0.0-b.9:
		latest a: 1.0.0
		b@2.0.0-b.1:
		b@2.0.0:
		b@2.1.0:
		b@2.2.0:
		latest b: 2.1.0
		c@1.0.0:
		c@2.0.0-b.1:
		c@2.0.0-b.2:
		latest c: 2.0.0-b.1
		d@1.0.0:
		d@2.0.0-b.1:
		latest d: 2.0.0-b.1
		e@1.0.0:
		e@1.1.0:
		e@2.0.0-b.1:
		latest e: 1.0.0
		f@1.0.0:
		f@2.0.0:
		g@1.0.0:
		g@2.0.0-b.1:
		g@2.0.0:
		latest g: 1.0.0
		deprecated g: 2.0.0
		k@1.0.0:
		n@1.0.0+: a ^2.0.0-b.1, b ^2.0.0-b.1, c ^2.0.0-b.1, d *, e ^1.0.0 || ^2.0.0-b.1, f 1.0.0 || ^2.0.0, g ^2.0.0-b.1
		root: k ^1.0.0 => k ^1.0.0, n ^1.0.0`},
	{name: "prerelease-copies", refusedFor: map[string]string{"1.3": "bun 1.3 dedupes"}, text: `
		k@1.0.0: t 2.0.0-b.1, u ^1.0.0, v 2.0.0-b.1
		u@1.0.0: t 2.0.0
		n@1.0.0+: t ^2.0.0-b.1, v ^2.0.0-b.1; ^v ^1.0.0 || ^2.0.0-b.1
		t@2.0.0-b.1:
		t@2.0.0:
		t@2.1.0:
		v@2.0.0-b.1:
		v@2.1.0:
		root: k ^1.0.0 => k ^1.0.0, n ^1.0.0`},
	{name: "prerelease-moves", text: `
		k@1.0.0: s ^1.0.0, t ^2.0.0-b.1
		s@1.0.0:
		s@2.0.0-b.1:
		s@2.0.0-b.2:
		latest s: 1.0.0
		t@2.0.0-b.1:
		t@2.0.0-b.2+:
		root: k ^1.0.0, s ^1.0.0, t ^2.0.0-b.1 => k ^1.0.0, s ^2.0.0-b.1, t ^2.0.0-b.2`},
	{name: "two-new-versions-apart", text: `
		a@1.0.0+: h ^1.0.0, i ^1.0.0
		b@1.0.0+: h ^3.0.0, i ^3.0.0
		h@1.0.0: i ^1.0.0
		h@3.0.0: i ^3.0.0
		i@1.0.0:
		i@3.0.0:
		k@1.0.0:
		root: k ^1.0.0 => a ^1.0.0, b ^1.0.0, k ^1.0.0`},
}

// parseScenario reads a scenario of peerScenarios.
func parseScenario(text string) scenario {
	sc := scenario{}
	list := func(s string) (deps, peers [][2]string, optional []string) {
		for _, d := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ';' }) {
			name, rng, ok := strings.Cut(strings.TrimSpace(d), " ")
			if !ok {
				continue
			}
			name, peer := strings.CutPrefix(name, "^")
			if n, ok := strings.CutSuffix(name, "?"); ok {
				name, optional = n, append(optional, n)
			}
			if peer {
				peers = append(peers, [2]string{name, rng})
			} else {
				deps = append(deps, [2]string{name, rng})
			}
		}
		return deps, peers, optional
	}
	manifest := func(head, s string) string {
		deps, peers, _ := list(s)
		data, _ := jsonMarshal(ordered{{"dependencies", pairsObj(deps)}, {"peerDependencies", pairsObj(peers)}})
		return "{" + head + "," + string(data[1:])
	}
	for _, line := range strings.Split(strings.TrimSpace(text), "\n") {
		head, body, _ := strings.Cut(strings.TrimSpace(line), ":")
		if name, ok := strings.CutPrefix(head, "latest "); ok {
			i := slices.IndexFunc(sc.registry, func(p fakePackage) bool { return p.name == name })
			sc.registry[i].latest = map[int]string{0: strings.TrimSpace(body)}
			continue
		}
		if name, ok := strings.CutPrefix(head, "deprecated "); ok {
			i := slices.IndexFunc(sc.registry, func(p fakePackage) bool { return p.name == name })
			for k, v := range sc.registry[i].versions {
				if slices.Contains(strings.Fields(body), v.v) {
					sc.registry[i].versions[k].deprecated = "bad"
				}
			}
			continue
		}
		if name, version, ok := strings.Cut(head, "@"); ok {
			f := fakeVersion{}
			if f.v, ok = strings.CutSuffix(version, "+"); ok {
				f.stage = 1
			}
			f.deps, f.peer, f.peerOptional = list(body)
			i := slices.IndexFunc(sc.registry, func(p fakePackage) bool { return p.name == name })
			if i < 0 {
				i = len(sc.registry)
				sc.registry = append(sc.registry, fakePackage{name: name})
			}
			sc.registry[i].versions = append(sc.registry[i].versions, f)
			continue
		}
		before, after, edited := strings.Cut(body, "=>")
		if !edited {
			after = before
		}
		if head == "root" {
			name := `"name":"app"`
			if strings.Contains(text, "\tw") {
				name = `"name":"root","workspaces":["packages/*"]`
			}
			sc.pkg, sc.after = manifest(name, before), manifest(name, after)
			continue
		}
		if sc.workspaces == nil {
			sc.workspaces, sc.afterWorkspace = map[string]string{}, map[string]string{}
		}
		name := fmt.Sprintf(`"name":%q,"version":"1.0.0"`, head)
		sc.workspaces["packages/"+head], sc.afterWorkspace["packages/"+head] = manifest(name, before), manifest(name, after)
	}
	return sc
}
