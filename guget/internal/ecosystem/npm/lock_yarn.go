package npm

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/npm/arbor"
	"github.com/nulifyer/guget/internal/ecosystem/npm/npmsemver"
)

func init() { lockFormats["yarn.lock"] = writeYarnLock }

// writeYarnLock writes yarn.lock in the format it has: yarn 1's (a "# yarn
// lockfile v1" header) or yarn 2 and later's (a __metadata entry).
func writeYarnLock(ctx context.Context, a *Adapter, lockfile string, read func(string) ([]byte, error), moves []ecosystem.LockMove) ([]byte, []string, bool, string, error) {
	data, err := read(lockfile)
	if err != nil {
		return nil, nil, false, "", err
	}
	text := strings.ReplaceAll(string(data), "\r\n", "\n")
	for _, line := range strings.SplitN(text, "\n", 64) {
		switch {
		case line == "# yarn lockfile v1":
			return writeYarnV1(ctx, a, lockfile, data, read, moves)
		case line == "__metadata:":
			return writeBerryLock(ctx, a, lockfile, data, read, moves)
		}
	}
	return nil, nil, false, "yarn.lock has no format guget knows", nil
}

// yarnManifest is one package.json of a yarn project: the root's or a
// workspace's.
type yarnManifest struct {
	dir  string // relative to the lockfile's directory, slash-separated; "" for the root
	m    *manifest
	data []byte
}

// yarnManifests reads the root package.json beside lockfile and the
// workspaces its workspaces field selects, each through read.
func yarnManifests(lockfile string, read func(string) ([]byte, error)) ([]yarnManifest, error) {
	return readYarnManifests(lockfile, read, false)
}

// yarnV1Manifests are the manifests yarn 1 reads: each workspaces pattern
// adds what it matches, so a negated one ("!dir") takes nothing away, and
// a workspace without a name or a version is skipped.
func yarnV1Manifests(lockfile string, read func(string) ([]byte, error)) ([]yarnManifest, error) {
	return readYarnManifests(lockfile, read, true)
}

func readYarnManifests(lockfile string, read func(string) ([]byte, error), yarn1 bool) ([]yarnManifest, error) {
	dir := filepath.Dir(lockfile)
	path := filepath.Join(dir, "package.json")
	data, err := read(path)
	if err != nil {
		return nil, err
	}
	root, err := parseManifest(path, data)
	if err != nil {
		return nil, err
	}
	out := []yarnManifest{{m: root, data: data}}
	patterns := root.workspaces().Packages
	if yarn1 {
		patterns = slices.DeleteFunc(slices.Clone(patterns), func(p string) bool { return strings.HasPrefix(p, "!") })
	}
	for _, p := range expandWorkspaceGlobs(dir, patterns) {
		data, err := read(p)
		if err != nil {
			return nil, err
		}
		m, err := parseManifest(p, data)
		if err != nil {
			return nil, err
		}
		if yarn1 && (m.Name == "" || m.Version == "") {
			continue
		}
		rel, _ := filepath.Rel(dir, filepath.Dir(p))
		out = append(out, yarnManifest{dir: filepath.ToSlash(rel), m: m, data: data})
	}
	return out, nil
}

// yarnSpec is a dependency's range read as yarn reads it: a registry
// range of name, maybe an alias of another package (npm:name@range).
type yarnSpec struct {
	name  string // the package to fetch
	rng   string // its range or dist-tag
	alias bool
}

var exoticSpec = regexp.MustCompile(`^(?:[a-z][a-z0-9+.-]*:|\.|/|~/|[^@/\s]+/[^@/\s]+$)`)

// parseYarnSpec reads spec of dependency name; ok is false for what does
// not come from the registry (git, a tarball, a directory, a workspace).
func parseYarnSpec(name, spec string) (yarnSpec, bool) {
	spec = strings.TrimSpace(spec)
	if rest, found := strings.CutPrefix(spec, "npm:"); found {
		at := strings.LastIndex(rest, "@")
		if at <= 0 {
			return yarnSpec{name: rest, rng: "latest", alias: true}, validatePackageName(rest) == nil
		}
		target, rng := rest[:at], rest[at+1:]
		if validatePackageName(target) != nil || exoticSpec.MatchString(rng) {
			return yarnSpec{}, false
		}
		return yarnSpec{name: target, rng: rng, alias: true}, true
	}
	if spec == "" || exoticSpec.MatchString(spec) {
		return yarnSpec{}, false
	}
	return yarnSpec{name: name, rng: spec}, true
}

// yarnPick is the version yarn picks for rng among doc's versions: a
// dist-tag's version, else the latest dist-tag when rng allows it, else the
// newest version rng allows. ok is false when none fits.
func yarnPick(doc *arbor.Packument, rng string) (string, bool) {
	if v, ok := doc.DistTags[rng]; ok {
		return v, hasVersion(doc, v)
	}
	r, err := npmsemver.ParseRangeLoose(rng)
	if err != nil {
		return "", false
	}
	if latest := doc.DistTags["latest"]; latest != "" && hasVersion(doc, latest) {
		if v, err := npmsemver.Parse(latest); err == nil && r.Satisfies(v) {
			return latest, true
		}
	}
	var best npmsemver.Version
	found := ""
	for _, pv := range doc.Versions {
		if pv.Hidden {
			continue
		}
		v, err := npmsemver.Parse(pv.Version)
		if err != nil || !r.Satisfies(v) {
			continue
		}
		if found == "" || npmsemver.Compare(v, best) > 0 {
			best, found = v, pv.Version
		}
	}
	return found, found != ""
}

func hasVersion(doc *arbor.Packument, version string) bool {
	for _, pv := range doc.Versions {
		if pv.Version == version {
			return !pv.Hidden
		}
	}
	return false
}

func satisfiesRange(rng, version string) bool {
	r, err := npmsemver.ParseRangeLoose(rng)
	if err != nil {
		return false
	}
	v, err := npmsemver.Parse(version)
	return err == nil && r.Satisfies(v)
}

// lockFetcher fetches package documents and version manifests for a
// lockfile writer, in parallel.
type lockFetcher struct {
	reg *lockRegistry
}

func (f *lockFetcher) packuments(ctx context.Context, names []string) (map[string]*arbor.Packument, error) {
	out := map[string]*arbor.Packument{}
	var mu sync.Mutex
	err := parallel(ctx, names, func(name string) error {
		doc, err := f.reg.Packument(ctx, name)
		if err != nil {
			return err
		}
		mu.Lock()
		out[name] = doc
		mu.Unlock()
		return nil
	})
	return out, err
}

// manifests fetches each "name@version" key's manifest.
func (f *lockFetcher) manifests(ctx context.Context, keys []string) (map[string]*arbor.Object, error) {
	out := map[string]*arbor.Object{}
	var mu sync.Mutex
	err := parallel(ctx, keys, func(key string) error {
		at := strings.LastIndex(key, "@")
		m, err := f.reg.Manifest(ctx, key[:at], key[at+1:])
		if err != nil {
			return err
		}
		mu.Lock()
		out[key] = m
		mu.Unlock()
		return nil
	})
	return out, err
}

// parallel runs do for each item, a few at a time, and returns the first
// error.
func parallel[T any](ctx context.Context, items []T, do func(T) error) error {
	const width = 32
	sem := make(chan struct{}, width)
	var (
		wg    sync.WaitGroup
		mu    sync.Mutex
		first error
	)
	for _, item := range items {
		if ctx.Err() != nil {
			break
		}
		sem <- struct{}{}
		wg.Go(func() {
			defer func() { <-sem }()
			if err := do(item); err != nil {
				mu.Lock()
				if first == nil {
					first = err
				}
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	if first == nil {
		first = ctx.Err()
	}
	return first
}

// errYarnRefused carries the why of a change the writer leaves to yarn.
type errYarnRefused struct{ why string }

func (e *errYarnRefused) Error() string { return e.why }

func refuse(format string, args ...any) error {
	return &errYarnRefused{why: fmt.Sprintf(format, args...)}
}

// refusal splits a writer's error into its why, for a change left to the
// tool, or a hard error.
func refusal(err error) (string, error) {
	var r *errYarnRefused
	if errors.As(err, &r) {
		return r.why, nil
	}
	return "", err
}

// ---- yarn 1 ----

// yarnV1Entry is one entry of a yarn 1 lockfile: the patterns
// ("name@range") that resolved to one package, and its fields.
type yarnV1Entry struct {
	patterns []string
	fields   map[string]string // version, resolved, integrity, name, uid
	deps     map[string]string
	optional map[string]string
}

var yarnV1Fields = map[string]bool{"name": true, "version": true, "uid": true, "resolved": true, "integrity": true, "registry": true}

const yarnV1Header = "# THIS IS AN AUTOGENERATED FILE. DO NOT EDIT THIS FILE DIRECTLY.\n# yarn lockfile v1\n"

// parseYarnV1 reads a yarn 1 lockfile. Entries with fields guget does not
// know are refused.
func parseYarnV1(data []byte) ([]*yarnV1Entry, error) {
	text := strings.ReplaceAll(string(data), "\r\n", "\n")
	var (
		entries []*yarnV1Entry
		cur     *yarnV1Entry
		obj     map[string]string
	)
	for n, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimLeft(line, " ")
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		indent := len(line) - len(trimmed)
		bad := func() error { return fmt.Errorf("yarn.lock line %d: %q is not yarn 1 lockfile syntax", n+1, line) }
		switch indent {
		case 0:
			if !strings.HasSuffix(trimmed, ":") {
				return nil, bad()
			}
			keys, err := yarnV1Keys(strings.TrimSuffix(trimmed, ":"))
			if err != nil {
				return nil, bad()
			}
			cur = &yarnV1Entry{patterns: keys, fields: map[string]string{}}
			entries = append(entries, cur)
			obj = nil
		case 2:
			if cur == nil {
				return nil, bad()
			}
			if strings.HasSuffix(trimmed, ":") {
				key, rest, err := yarnV1Token(strings.TrimSuffix(trimmed, ":"))
				if err != nil || rest != "" {
					return nil, bad()
				}
				obj = map[string]string{}
				switch key {
				case "dependencies":
					cur.deps = obj
				case "optionalDependencies":
					cur.optional = obj
				default:
					return nil, refuse("yarn.lock has a %s field guget does not write", key)
				}
				continue
			}
			key, value, err := yarnV1Pair(trimmed)
			if err != nil {
				return nil, bad()
			}
			if !yarnV1Fields[key] {
				return nil, refuse("yarn.lock has a %s field guget does not write", key)
			}
			cur.fields[key] = value
			obj = nil
		case 4:
			if obj == nil {
				return nil, bad()
			}
			key, value, err := yarnV1Pair(trimmed)
			if err != nil {
				return nil, bad()
			}
			obj[key] = value
		default:
			return nil, bad()
		}
	}
	return entries, nil
}

func yarnV1Keys(s string) ([]string, error) {
	var keys []string
	for {
		key, rest, err := yarnV1Token(s)
		if err != nil {
			return nil, err
		}
		keys = append(keys, key)
		if rest == "" {
			return keys, nil
		}
		rest, ok := strings.CutPrefix(rest, ",")
		if !ok {
			return nil, fmt.Errorf("expected a comma")
		}
		s = strings.TrimLeft(rest, " ")
	}
}

func yarnV1Pair(s string) (string, string, error) {
	key, rest, err := yarnV1Token(s)
	if err != nil {
		return "", "", err
	}
	rest, ok := strings.CutPrefix(rest, " ")
	if !ok {
		return "", "", fmt.Errorf("expected a value")
	}
	value, rest, err := yarnV1Token(rest)
	if err != nil || rest != "" {
		return "", "", fmt.Errorf("expected one value")
	}
	return key, value, nil
}

// yarnV1Token reads one string at the start of s, quoted or bare, as
// yarn 1's lockfile parser does.
func yarnV1Token(s string) (string, string, error) {
	if strings.HasPrefix(s, `"`) {
		for i := 1; i < len(s); i++ {
			switch s[i] {
			case '\\':
				i++
			case '"':
				v, err := strconv.Unquote(s[:i+1])
				return v, s[i+1:], err
			}
		}
		return "", "", fmt.Errorf("unterminated string")
	}
	if s == "" || !(isLetter(s[0]) || s[0] == '/' || s[0] == '.' || s[0] == '-') {
		return "", "", fmt.Errorf("not a string")
	}
	i := strings.IndexAny(s, ": ,")
	if i < 0 {
		i = len(s)
	}
	if v := s[:i]; v == "true" || v == "false" {
		return "", "", fmt.Errorf("a boolean")
	}
	return s[:i], s[i:], nil
}

// yarnV1Wrap quotes s as yarn 1 does where its parser would not read it
// back bare.
func yarnV1Wrap(s string) string {
	wrap := strings.HasPrefix(s, "true") || strings.HasPrefix(s, "false") ||
		strings.ContainsAny(s, ":\t\n\v\f\r \\\",[]\u00a0\u1680\u2028\u2029\u202f\u205f\u3000\ufeff") ||
		s == "" || !isLetter(s[0])
	for _, r := range s {
		if r >= '\u2000' && r <= '\u200a' {
			wrap = true
		}
	}
	if !wrap {
		return s
	}
	return jsonString(s)
}

// jsonString is s as JSON.stringify writes it.
func jsonString(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		case '\b':
			b.WriteString(`\b`)
		case '\f':
			b.WriteString(`\f`)
		default:
			if r < 0x20 {
				fmt.Fprintf(&b, `\u%04x`, r)
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
	return b.String()
}

// yarnSortAlpha is yarn's sortAlpha: by UTF-16 code unit, then length.
func yarnSortAlpha(a, b string) int {
	ua, ub := utf16Units(a), utf16Units(b)
	for i := 0; i < len(ua) && i < len(ub); i++ {
		if ua[i] != ub[i] {
			return int(ua[i]) - int(ub[i])
		}
	}
	return len(ua) - len(ub)
}

func utf16Units(s string) []uint16 {
	out := make([]uint16, 0, len(s))
	for _, r := range s {
		if r >= 0x10000 {
			r -= 0x10000
			out = append(out, uint16(0xd800+(r>>10)), uint16(0xdc00+(r&0x3ff)))
		} else {
			out = append(out, uint16(r))
		}
	}
	return out
}

var yarnV1Priority = map[string]int{"name": 1, "version": 2, "uid": 3, "resolved": 4, "integrity": 5, "registry": 6, "dependencies": 7}

// yarnV1KeyOrder is the order yarn 1 writes an object's keys in, at every
// level: its field names first, then the rest by yarnSortAlpha. A
// dependency named uid comes first among its entry's dependencies.
func yarnV1KeyOrder(x, y string) int {
	px, py := yarnV1Priority[x], yarnV1Priority[y]
	if px == 0 && py == 0 {
		return yarnSortAlpha(x, y)
	}
	if px == 0 {
		px = 100
	}
	if py == 0 {
		py = 100
	}
	if px > py {
		return 1
	}
	return -1
}

// stringifyYarnV1 writes entries as yarn 1 writes its lockfile.
func stringifyYarnV1(entries []*yarnV1Entry) string {
	sorted := slices.Clone(entries)
	for _, e := range sorted {
		slices.SortFunc(e.patterns, yarnSortAlpha)
	}
	slices.SortFunc(sorted, func(a, b *yarnV1Entry) int { return yarnSortAlpha(a.patterns[0], b.patterns[0]) })
	var b strings.Builder
	b.WriteString(yarnV1Header + "\n\n")
	for i, e := range sorted {
		if i > 0 {
			b.WriteString("\n")
		}
		for j, p := range e.patterns {
			if j > 0 {
				b.WriteString(", ")
			}
			b.WriteString(yarnV1Wrap(p))
		}
		b.WriteString(":\n")
		keys := slices.Collect(maps.Keys(e.fields))
		if len(e.deps) > 0 {
			keys = append(keys, "dependencies")
		}
		if len(e.optional) > 0 {
			keys = append(keys, "optionalDependencies")
		}
		slices.SortFunc(keys, yarnV1KeyOrder)
		for _, k := range keys {
			var obj map[string]string
			switch k {
			case "dependencies":
				obj = e.deps
			case "optionalDependencies":
				obj = e.optional
			default:
				fmt.Fprintf(&b, "  %s %s\n", yarnV1Wrap(k), yarnV1Wrap(e.fields[k]))
				continue
			}
			fmt.Fprintf(&b, "  %s:\n", yarnV1Wrap(k))
			names := slices.SortedFunc(maps.Keys(obj), yarnV1KeyOrder)
			for _, n := range names {
				fmt.Fprintf(&b, "    %s %s\n", yarnV1Wrap(n), yarnV1Wrap(obj[n]))
			}
		}
	}
	return b.String()
}

// yarnV1Pending is a pattern yarn resolves afresh.
type yarnV1Pending struct {
	pattern string
	spec    yarnSpec
	forced  string // a pin's version
	want    int    // its request
}

// writeYarnV1 writes a yarn 1 lockfile as yarn install (1.22) writes it
// after the manifests changed: each pattern the lockfile has keeps its
// entry; a new one takes the registry's latest dist-tag when its range
// allows it, else the newest version it allows, and shares the entry of a
// pattern that resolved to the same package; patterns nothing reaches are
// dropped. Pins force a new pattern of the root's or a workspace's own to
// their version, and one the user picked the version of a locked pattern
// too: yarn add name@version, with the range package.json has. resolutions (parseYarnV1Resolutions) lock their own
// patterns, and a package's or workspace's dependency one matches takes
// that entry; the root's own dependencies are not matched. It asks the
// registries .npmrc and .yarnrc name, and runs no yarn. Where yarn's order
// decides what a resolution matches, git, tarball and directory
// dependencies, and packages with bundled dependencies are left to yarn.
func writeYarnV1(ctx context.Context, a *Adapter, lockfile string, data []byte, read func(string) ([]byte, error), moves []ecosystem.LockMove) ([]byte, []string, bool, string, error) {
	out, held, err := buildYarnV1(ctx, a, lockfile, data, read, moves)
	if err != nil {
		why, err := refusal(err)
		return nil, nil, false, why, err
	}
	return out, held, true, "", nil
}

func buildYarnV1(ctx context.Context, a *Adapter, lockfile string, data []byte, read func(string) ([]byte, error), moves []ecosystem.LockMove) ([]byte, []string, error) {
	for _, m := range moves {
		if m.Refresh {
			return nil, nil, refuse("yarn 1 moves only what package.json asks for")
		}
	}
	all := lockPinsOf(filepath.Dir(lockfile), moves)
	pins := all.any
	picked := map[string]string{} // pattern -> the version picked for it
	entries, err := parseYarnV1(data)
	if err != nil {
		return nil, nil, err
	}
	locked := map[string]*yarnV1Entry{}
	for _, e := range entries {
		// Entries from yarn before 1.10 have no integrity; yarn keeps
		// them so.
		if e.fields["version"] == "" || e.fields["resolved"] == "" {
			return nil, nil, refuse("yarn.lock has an entry without a version or resolved")
		}
		for _, p := range e.patterns {
			locked[p] = e
		}
	}
	manifests, err := yarnV1Manifests(lockfile, read)
	if err != nil {
		return nil, nil, err
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(manifests[0].data, &raw); err != nil {
		return nil, nil, err
	}
	if _, ok := raw["flat"]; ok {
		return nil, nil, refuse("package.json sets flat")
	}
	resolutions, err := parseYarnV1Resolutions(manifests[0].data)
	if err != nil {
		return nil, nil, err
	}
	workspaceVersion := map[string]string{}
	for _, m := range manifests[1:] {
		workspaceVersion[m.m.Name] = m.m.Version
	}
	for _, r := range resolutions {
		if _, ok := workspaceVersion[r.name]; ok {
			return nil, nil, refuse("resolutions %s names a workspace", r.key)
		}
	}

	// A want is one request yarn makes for a pattern. top is the root's
	// own request, or a resolution's, which yarn makes before any
	// package's and no resolution changes; own marks the root's and the
	// workspaces' own dependencies, which pins move. parent is the
	// package or workspace whose dependency it is, parentTop whether that
	// is a top pattern.
	type want struct {
		pattern   string
		spec      yarnSpec
		top       bool
		own       bool
		parent    string
		parentTop bool
		// echo is a workspace root's own dependency requested again
		// below the workspaces' package, after the root's own request.
		echo bool
	}
	var queue []want
	// What each pattern resolves to depends on which requests reach it:
	// a request a resolution matches takes the resolution's entry, one it
	// does not match resolves the pattern itself. When both reach one
	// pattern, yarn's order decides.
	plain := map[string]bool{}
	viaResolution := map[string]string{} // pattern -> the resolution's pattern
	belowRoot := map[string]bool{}       // names a package or workspace depends on
	record := func(pattern, to string) error {
		if to == "" || to == pattern {
			plain[pattern] = true
		}
		if to != "" {
			if prev, ok := viaResolution[pattern]; ok && prev != to {
				return refuse("yarn's order decides %s under resolutions", pattern)
			}
			viaResolution[pattern] = to
		}
		if plain[pattern] && viaResolution[pattern] != "" && viaResolution[pattern] != pattern {
			return refuse("yarn's order decides %s under resolutions", pattern)
		}
		return nil
	}
	// push queues w's request for name@rng; below is false for the
	// root's own requests, which no resolution matches.
	push := func(name, rng string, w want, below bool) error {
		pattern := name + "@" + rng
		if below {
			if !w.echo {
				belowRoot[name] = true
			}
			if r, ok := yarnV1Match(resolutions, name, w.parent, w.parentTop); ok {
				if _, alias := strings.CutPrefix(strings.TrimSpace(rng), "npm:"); alias {
					return refuse("resolutions %s match an alias", r.key)
				}
				return record(pattern, r.pattern())
			}
		}
		if err := record(pattern, ""); err != nil || w.echo {
			return err
		}
		if v, ok := workspaceVersion[name]; ok && satisfiesRange(rng, v) {
			return nil // the workspace
		}
		spec, ok := parseYarnSpec(name, rng)
		if !ok {
			return refuse("%s@%s is not from the registry", name, rng)
		}
		w.pattern, w.spec = pattern, spec
		queue = append(queue, w)
		return nil
	}
	for _, r := range resolutions {
		if err := push(r.name, r.rng, want{top: true, own: true}, false); err != nil {
			return nil, nil, err
		}
	}
	_, workspaceRoot := raw["workspaces"]
	for _, m := range manifests {
		for _, section := range []string{"dependencies", "devDependencies", "optionalDependencies"} {
			for _, name := range m.m.order[section] {
				rng := m.m.sections[section][name]
				if v := all.picked[m.dir][name]; v != "" {
					picked[name+"@"+rng] = v
				}
				// The root's own dependencies: yarn's first request, and,
				// in a workspace root, again below the workspaces' package,
				// which has the root's sections. A workspace's are below it.
				if err := push(name, rng, want{top: m.dir == "", own: true, parent: m.m.Name}, m.dir != ""); err != nil {
					return nil, nil, err
				}
				if m.dir == "" && workspaceRoot {
					if err := push(name, rng, want{echo: true}, true); err != nil {
						return nil, nil, err
					}
				}
			}
		}
	}
	// A child's parent: the package whose dependencies yarn reads, which
	// is a top pattern's only when no package or workspace depends on it
	// too.
	childOf := func(w want) want {
		return want{parent: nameOfPattern(w.pattern), parentTop: w.top}
	}
	pushDeps := func(w want, e *yarnV1Entry) error {
		for _, deps := range []map[string]string{e.deps, e.optional} {
			for _, n := range slices.Sorted(maps.Keys(deps)) {
				if err := push(n, deps[n], childOf(w), true); err != nil {
					return err
				}
			}
		}
		return nil
	}

	reg := &lockFetcher{reg: &lockRegistry{c: a.client, cfg: a.client.config(filepath.Dir(lockfile), flavorYarn)}}
	rewrite := yarnRegistryRewrite(reg.reg.cfg)
	resolvedOf := map[string]*yarnV1Entry{} // pattern -> entry
	var wants []want                        // the requests of pending patterns
	var held []string
	for len(queue) > 0 {
		var pending []yarnV1Pending
		for len(queue) > 0 {
			w := queue[0]
			queue = queue[1:]
			if _, done := resolvedOf[w.pattern]; done {
				continue
			}
			pick := picked[w.pattern]
			moves := pick != "" && satisfiesRange(w.spec.rng, pick)
			if e := locked[w.pattern]; e != nil && !yarnV1Outdated(e, w.spec) && (!moves || e.fields["version"] == pick) {
				resolvedOf[w.pattern] = e
				if v, ok := pins[nameOfPattern(w.pattern)]; ok && w.own && v != e.fields["version"] && satisfiesRange(w.spec.rng, v) {
					held = append(held, fmt.Sprintf("%s stays at %s: yarn.lock locks %s", nameOfPattern(w.pattern), e.fields["version"], w.pattern))
				}
				if err := pushDeps(w, e); err != nil {
					return nil, nil, err
				}
				continue
			}
			p := yarnV1Pending{pattern: w.pattern, spec: w.spec, want: len(wants)}
			wants = append(wants, w)
			if w.own {
				p.forced = pins[nameOfPattern(w.pattern)]
			}
			if pick != "" {
				p.forced = pick
			}
			resolvedOf[w.pattern] = nil
			pending = append(pending, p)
		}
		if len(pending) == 0 {
			break
		}
		// Each name's document, its picks and their manifests in one
		// step, so no name waits for another's document.
		byName := map[string][]int{}
		var names []string
		for i, p := range pending {
			if byName[p.spec.name] == nil {
				names = append(names, p.spec.name)
			}
			byName[p.spec.name] = append(byName[p.spec.name], i)
		}
		picks := make([]string, len(pending))
		notes := make([]string, len(pending))
		mans := map[string]*arbor.Object{}
		var mu sync.Mutex
		err := parallel(ctx, names, func(name string) error {
			doc, err := reg.reg.Packument(ctx, name)
			if err != nil {
				return err
			}
			for _, i := range byName[name] {
				p := pending[i]
				v, ok := yarnPick(doc, p.spec.rng)
				if !ok {
					return fmt.Errorf("no version of %s matches %q", name, p.spec.rng)
				}
				if p.forced != "" && p.forced != v {
					if satisfiesRange(p.spec.rng, p.forced) && hasVersion(doc, p.forced) {
						v = p.forced
					} else {
						notes[i] = fmt.Sprintf("%s stays at %s: %s does not allow %s", nameOfPattern(p.pattern), v, p.pattern, p.forced)
					}
				}
				picks[i] = v
				m, err := reg.reg.Manifest(ctx, name, v)
				if err != nil {
					return err
				}
				mu.Lock()
				mans[name+"@"+v] = m
				mu.Unlock()
			}
			return nil
		})
		if err != nil {
			return nil, nil, err
		}
		for _, n := range notes {
			if n != "" {
				held = append(held, n)
			}
		}
		for i, p := range pending {
			v := picks[i]
			e, err := yarnV1Fresh(mans[p.spec.name+"@"+v], rewrite)
			if err != nil {
				return nil, nil, err
			}
			e.patterns = []string{p.pattern}
			resolvedOf[p.pattern] = e
			if err := pushDeps(wants[p.want], e); err != nil {
				return nil, nil, err
			}
		}
	}
	// A "parent/name" resolution matches only below the parent's own
	// pattern, which yarn reads first as the root's; when a package
	// depends on the parent too, yarn's order decides.
	for _, r := range resolutions {
		if r.parent != "" && !r.any && belowRoot[r.parent] {
			return nil, nil, refuse("yarn's order decides what resolutions %s match", r.key)
		}
	}
	// A request a resolution matched takes the resolution's entry.
	for pattern, to := range viaResolution {
		if pattern != to {
			resolvedOf[pattern] = resolvedOf[to]
		}
	}

	// Patterns that resolved to the same package share an entry: the
	// locked one, else the first pattern's in yarn's order.
	patterns := slices.SortedFunc(maps.Keys(resolvedOf), yarnSortAlpha)
	groups := map[string]*yarnV1Entry{}
	var keys []string
	members := map[string][]string{}
	changed := false
	for _, p := range patterns {
		e := resolvedOf[p]
		if locked[p] != e {
			changed = true
		}
		// yarn writes one entry for the patterns of one name (an alias's
		// own, not its package's) that resolved to one package.
		key := nameOfPattern(p) + "@" + e.fields["version"]
		if g := groups[key]; g == nil || (locked[p] == e && !isLockedEntry(locked, g)) {
			if g == nil {
				keys = append(keys, key)
			}
			groups[key] = e
		}
		members[key] = append(members[key], p)
	}
	// yarn writes a shared entry from whichever of its patterns it
	// resolved first, so a new pattern joining a locked entry that the
	// registry would write differently (an old one without integrity)
	// depends on yarn's order.
	for _, p := range patterns {
		e := resolvedOf[p]
		key := nameOfPattern(p) + "@" + e.fields["version"]
		if g := groups[key]; g != e && !sameYarnV1Entry(g, e) {
			return nil, nil, refuse("yarn's order decides how yarn.lock writes %s", key)
		}
	}
	var out []*yarnV1Entry
	for _, key := range keys {
		e := groups[key]
		out = append(out, &yarnV1Entry{patterns: members[key], fields: e.fields, deps: e.deps, optional: e.optional})
	}
	for p := range locked {
		if _, ok := resolvedOf[p]; !ok {
			changed = true
		}
	}
	if !changed {
		return data, held, nil
	}
	text := stringifyYarnV1(out)
	if strings.Contains(string(data), "\r\n") {
		text = strings.ReplaceAll(text, "\n", "\r\n")
	}
	return []byte(text), held, nil
}

func sameYarnV1Entry(a, b *yarnV1Entry) bool {
	return maps.Equal(a.fields, b.fields) && maps.Equal(a.deps, b.deps) && maps.Equal(a.optional, b.optional)
}

func isLockedEntry(locked map[string]*yarnV1Entry, e *yarnV1Entry) bool {
	for _, p := range e.patterns {
		if locked[p] == e {
			return true
		}
	}
	return false
}

// yarnV1Outdated is yarn's check of a locked version against a pattern
// whose range no longer allows it.
func yarnV1Outdated(e *yarnV1Entry, spec yarnSpec) bool {
	r, err := npmsemver.ParseRangeLoose(spec.rng)
	if err != nil {
		return false
	}
	v, err := npmsemver.Parse(e.fields["version"])
	return err == nil && !r.Satisfies(v)
}

// nameOfPattern is the dependency name of "name@range".
func nameOfPattern(p string) string {
	at := strings.Index(p[1:], "@")
	if at < 0 {
		return p
	}
	return p[:at+1]
}

// yarnRegistryRewrite is yarn 1's change to the tarball URLs it locks:
// with its default registry, registry.npmjs.org becomes
// registry.yarnpkg.com.
func yarnRegistryRewrite(cfg *registryConfig) func(string) string {
	if cfg.origin[""] != "" && strings.TrimSuffix(cfg.registry, "/") != "https://registry.yarnpkg.com" {
		return func(s string) string { return s }
	}
	return func(s string) string { return npmRegistryURL.ReplaceAllString(s, "https://registry.yarnpkg.com") }
}

var npmRegistryURL = regexp.MustCompile(`https?://registry\.npmjs\.org`)

// yarnV1Fresh is the entry yarn 1 writes for a version it fetched.
func yarnV1Fresh(m *arbor.Object, rewrite func(string) string) (*yarnV1Entry, error) {
	name, version := m.String("name"), m.String("version")
	for _, k := range []string{"bundleDependencies", "bundledDependencies"} {
		if v := m.Get(k); v != nil && v != false {
			if list, ok := v.([]any); !ok || len(list) > 0 {
				return nil, refuse("%s@%s bundles dependencies", name, version)
			}
		}
	}
	dist := m.Obj("dist")
	tarball, shasum := dist.String("tarball"), dist.String("shasum")
	if tarball == "" || shasum == "" {
		return nil, refuse("%s@%s has no tarball or shasum", name, version)
	}
	integrity := dist.String("integrity")
	if integrity == "" {
		sum, err := hex.DecodeString(shasum)
		if err != nil {
			return nil, refuse("%s@%s has a shasum that is not hex", name, version)
		}
		integrity = "sha1-" + base64.StdEncoding.EncodeToString(sum)
	} else {
		parts := strings.Fields(integrity)
		slices.Sort(parts)
		integrity = strings.Join(parts, " ")
	}
	e := &yarnV1Entry{fields: map[string]string{
		"version":   version,
		"resolved":  rewrite(tarball) + "#" + shasum,
		"integrity": integrity,
	}}
	deps, err := stringMap(m, "dependencies")
	if err != nil {
		return nil, err
	}
	optional, err := stringMap(m, "optionalDependencies")
	if err != nil {
		return nil, err
	}
	for n := range optional {
		delete(deps, n)
	}
	e.deps, e.optional = deps, optional
	return e, nil
}

// stringMap is m's key as a map of strings; anything else in it is
// refused.
func stringMap(m *arbor.Object, key string) (map[string]string, error) {
	v := m.Get(key)
	if v == nil {
		return nil, nil
	}
	obj, ok := v.(*arbor.Object)
	if !ok {
		return nil, refuse("%s@%s has %s that is not an object", m.String("name"), m.String("version"), key)
	}
	out := map[string]string{}
	for _, k := range obj.Keys() {
		s, ok := obj.Get(k).(string)
		if !ok {
			return nil, refuse("%s@%s has %s that are not strings", m.String("name"), m.String("version"), key)
		}
		out[k] = s
	}
	return out, nil
}
