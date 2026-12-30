package pypi

import (
	"errors"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/nulifyer/guget/internal/toml"
)

// uvLockFile is the part of uv.lock guget writes: one project and its
// packages from one index. parseUVLock refuses anything else, and
// renderUVLock writes it back as uv does.
type uvLockFile struct {
	version, revision int
	requiresPython    string
	// forks are the resolution-markers: the environments uv resolved
	// apart, in the order it solved them.
	forks    []string
	options  uvLockOptions
	packages []*uvLockEntry
}

// uvLockOptions is the part of [options] guget writes: exclude-newer,
// globally and per package, as a timestamp or an age (a span).
type uvLockOptions struct {
	excludeNewer, span string
	packages           []uvLockExclude
}

// uvLockExclude is one [options.exclude-newer-package] entry: a
// timestamp, an age, or off (false).
type uvLockExclude struct {
	name, at, span string
	off            bool
}

// uvSpanPlaceholder is the timestamp uv writes beside an age.
const uvSpanPlaceholder = "0001-01-01T00:00:00Z"

// uvStamp is a cutoff as uv writes it, or "" for one guget does not write.
func uvStamp(t time.Time) string {
	if t.Nanosecond() != 0 {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

// uvSpan reads an exclude-newer age as uv records it: the ISO 8601 span,
// units kept as written, and its length. ok is false for a value that is
// not an age, or one guget does not write.
func uvSpan(s string) (string, time.Duration, bool) {
	s = strings.TrimSpace(s)
	if _, ok := parseTimestamp(s); ok {
		return "", 0, false
	}
	d, ok := parseDuration(s)
	if !ok {
		return "", 0, false
	}
	units := []struct {
		names []string
		iso   string
		n     int
		set   bool
	}{
		{[]string{"w", "week", "weeks"}, "W", 0, false},
		{[]string{"d", "day", "days"}, "D", 0, false},
		{[]string{"h", "hr", "hrs", "hour", "hours"}, "H", 0, false},
		{[]string{"m", "min", "mins", "minute", "minutes"}, "M", 0, false},
		{[]string{"s", "sec", "secs", "second", "seconds"}, "S", 0, false},
	}
	if m := isoDuration.FindStringSubmatch(strings.ToUpper(s)); m != nil {
		for i := range units {
			if m[i+1] == "" {
				continue
			}
			n, err := strconv.Atoi(m[i+1])
			if err != nil {
				return "", 0, false
			}
			units[i].n, units[i].set = n, true
		}
	} else {
		for _, m := range friendlyDuration.FindAllStringSubmatch(strings.ToLower(s), -1) {
			n, err := strconv.Atoi(m[1])
			if err != nil {
				return "", 0, false
			}
			found := false
			for i := range units {
				if slices.Contains(units[i].names, m[2]) {
					if units[i].set {
						return "", 0, false
					}
					units[i].n, units[i].set, found = n, true, true
				}
			}
			if !found {
				return "", 0, false
			}
		}
	}
	out := "P"
	for i, u := range units {
		if i == 2 && (units[2].set || units[3].set || units[4].set) {
			out += "T"
		}
		if u.set {
			out += strconv.Itoa(u.n) + u.iso
		}
	}
	if out == "P" {
		return "", 0, false
	}
	return out, d, true
}

// limitFor checks uv.lock's [options] against the project's exclude-newer
// and gives the limit to resolve with: an age counts back from now, as uv
// counts it on each run. ok is false when they differ.
func (o uvLockOptions) limitFor(l uploadLimit, now time.Time) (uploadLimit, bool) {
	out := uploadLimit{}
	one := func(text string, cutoff time.Time, at, span string) (time.Time, bool) {
		if s, d, isSpan := uvSpan(text); isSpan {
			return now.Add(-d), at == uvSpanPlaceholder && span == s
		}
		return cutoff, span == "" && at != "" && at == uvStamp(cutoff)
	}
	if (o.excludeNewer == "") != (l.text == "") {
		return out, false
	}
	if l.text != "" {
		c, ok := one(l.text, l.cutoff, o.excludeNewer, o.span)
		if !ok {
			return out, false
		}
		out.cutoff = c
	}
	if len(o.packages) != len(l.packages) {
		return out, false
	}
	for _, p := range o.packages {
		t, ok := l.packages[p.name]
		if !ok || p.off != t.IsZero() {
			return out, false
		}
		if out.packages == nil {
			out.packages = map[string]time.Time{}
		}
		if p.off {
			out.packages[p.name] = time.Time{}
			continue
		}
		c, ok := one(l.texts[p.name], t, p.at, p.span)
		if !ok {
			return out, false
		}
		out.packages[p.name] = c
	}
	return out, true
}

func parseUVLockOptions(v any) (uvLockOptions, string) {
	var o uvLockOptions
	m, ok := v.(map[string]any)
	if !ok {
		return o, errUVLockForm.Error()
	}
	for _, k := range sortedKeys(m) {
		switch k {
		case "exclude-newer":
			if o.excludeNewer, ok = m[k].(string); !ok {
				return o, errUVLockForm.Error()
			}
		case "exclude-newer-span":
			if o.span, ok = m[k].(string); !ok {
				return o, errUVLockForm.Error()
			}
		case "exclude-newer-package":
			pkgs, ok := m[k].(map[string]any)
			if !ok {
				return o, errUVLockForm.Error()
			}
			for _, name := range sortedKeys(pkgs) {
				switch x := pkgs[name].(type) {
				case string:
					o.packages = append(o.packages, uvLockExclude{name: name, at: x})
				case bool:
					if x {
						return o, errUVLockForm.Error()
					}
					o.packages = append(o.packages, uvLockExclude{name: name, off: true})
				case map[string]any:
					at, ok1 := x["timestamp"].(string)
					span, ok2 := x["span"].(string)
					if !ok1 || !ok2 || len(x) != 2 {
						return o, errUVLockForm.Error()
					}
					o.packages = append(o.packages, uvLockExclude{name: name, at: at, span: span})
				default:
					return o, errUVLockForm.Error()
				}
			}
		default:
			return o, "uv.lock has resolver [options]"
		}
	}
	if o.span != "" && o.excludeNewer != uvSpanPlaceholder {
		return o, errUVLockForm.Error()
	}
	return o, ""
}

func renderUVLockOptions(b *strings.Builder, o uvLockOptions) {
	if o.excludeNewer == "" && len(o.packages) == 0 {
		return
	}
	b.WriteString("\n[options]\n")
	if o.span != "" {
		b.WriteString("exclude-newer = " + tomlString(o.excludeNewer) + " # This has no effect and is included for backwards compatibility when using relative exclude-newer values.\n")
		b.WriteString("exclude-newer-span = " + tomlString(o.span) + "\n")
	} else if o.excludeNewer != "" {
		b.WriteString("exclude-newer = " + tomlString(o.excludeNewer) + "\n")
	}
	if len(o.packages) > 0 {
		b.WriteString("\n[options.exclude-newer-package]\n")
		for _, p := range o.packages {
			v := "false"
			switch {
			case p.span != "":
				v = "{ timestamp = " + tomlString(p.at) + ", span = " + tomlString(p.span) + " }"
			case !p.off:
				v = tomlString(p.at)
			}
			b.WriteString(tomlKey(p.name) + " = " + v + "\n")
		}
	}
}

// uvLockEntry is one [[package]] of uv.lock.
type uvLockEntry struct {
	name, version string
	// source is the registry URL, or the path of a local project, which
	// sourceKind ("registry", "virtual", "editable") says.
	sourceKind, source string
	// forks are the resolution-markers of a package locked at several
	// versions: the forks that took this one.
	forks []string
	// defaultGroups is [tool.uv] default-groups, on the project's own
	// entry when it is not ["dev"].
	defaultGroups []string
	deps          []uvLockDepEntry
	optional      []uvLockGroup // [package.optional-dependencies]
	dev           []uvLockGroup // [package.dev-dependencies]
	sdist         *uvLockDist
	wheels        []uvLockDist
	// meta is [package.metadata], for a local project.
	meta *uvLockMeta
}

type uvLockDepEntry struct {
	name string
	// version and registry name the package when uv.lock has it at
	// several versions.
	version, registry string
	extras            []string
	marker            string
}

type uvLockGroup struct {
	name string
	deps []uvLockDepEntry
}

type uvLockDist struct {
	url, hash string
	size      int64 // -1 when unknown
	uploaded  string
}

// uvLockMeta is a local project's [package.metadata]: its requirements as
// declared.
type uvLockMeta struct {
	requiresDist  []uvLockReq
	providesExtra []string
	hasProvides   bool
	requiresDev   []uvLockReqGroup
}

type uvLockReq struct {
	name      string
	extras    []string
	marker    string
	specifier string
}

type uvLockReqGroup struct {
	name string
	reqs []uvLockReq
}

// errUVLockForm is a uv.lock guget does not write.
var errUVLockForm = errors.New("uv.lock has entries guget does not write")

// parseUVLock reads uv.lock into the form renderUVLock writes. Keys and
// tables it does not know fail with why.
func parseUVLock(data []byte) (*uvLockFile, string, error) {
	var doc map[string]any
	if err := toml.Decode(data, &doc); err != nil {
		return nil, "", err
	}
	f := &uvLockFile{}
	// The first key that refuses gives the reason, so keys are taken in
	// one order: the reason does not change from run to run.
	keys := make([]string, 0, len(doc))
	for k := range doc {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		v := doc[k]
		switch k {
		case "version":
			f.version = intOf(v)
		case "revision":
			f.revision = intOf(v)
		case "requires-python":
			f.requiresPython, _ = v.(string)
		case "package":
		case "resolution-markers":
			list, ok := stringList(v)
			if !ok || len(list) == 0 {
				return nil, errUVLockForm.Error(), nil
			}
			f.forks = list
		case "manifest":
			return nil, "uv.lock has a [manifest] (workspace, constraints or overrides)", nil
		case "options":
			o, why := parseUVLockOptions(v)
			if why != "" {
				return nil, why, nil
			}
			f.options = o
		case "supported-markers", "required-markers", "conflicts":
			return nil, "uv.lock limits the environments it resolves", nil
		default:
			return nil, "uv.lock has a " + k + " entry guget does not write", nil
		}
	}
	if f.version != 1 {
		return nil, "uv.lock version " + strconv.Itoa(f.version) + " is not one guget writes", nil
	}
	pkgs, _ := doc["package"].([]any)
	for _, raw := range pkgs {
		m, ok := raw.(map[string]any)
		if !ok {
			return nil, errUVLockForm.Error(), nil
		}
		e, why := parseUVLockEntry(m)
		if why != "" {
			return nil, why, nil
		}
		f.packages = append(f.packages, e)
	}
	return f, "", nil
}

func intOf(v any) int {
	switch n := v.(type) {
	case int64:
		return int(n)
	case int:
		return n
	}
	return -1
}

func parseUVLockEntry(m map[string]any) (*uvLockEntry, string) {
	e := &uvLockEntry{}
	bad := errUVLockForm.Error()
	for _, k := range sortedKeys(m) {
		v := m[k]
		switch k {
		case "name":
			e.name, _ = v.(string)
		case "version":
			e.version, _ = v.(string)
		case "source":
			src, ok := v.(map[string]any)
			if !ok || len(src) != 1 {
				return nil, bad
			}
			for _, kind := range sortedKeys(src) {
				val := src[kind]
				s, ok := val.(string)
				if !ok {
					return nil, bad
				}
				switch kind {
				case "registry", "virtual", "editable":
					e.sourceKind, e.source = kind, s
				case "git", "url", "path", "directory":
					return nil, e.name + " comes from a " + kind + " source"
				default:
					return nil, bad
				}
			}
		case "resolution-markers":
			list, ok := stringList(v)
			if !ok || len(list) == 0 {
				return nil, bad
			}
			e.forks = list
		case "default-groups":
			list, ok := stringList(v)
			if !ok || len(list) == 0 {
				return nil, bad
			}
			e.defaultGroups = list
		case "dependencies":
			deps, ok := parseUVLockDeps(v)
			if !ok {
				return nil, bad
			}
			e.deps = deps
		case "optional-dependencies", "dev-dependencies":
			groups, ok := parseUVLockGroups(v)
			if !ok {
				return nil, bad
			}
			if k == "dev-dependencies" {
				e.dev = groups
			} else {
				e.optional = groups
			}
		case "sdist":
			d, ok := parseUVLockDist(v)
			if !ok {
				return nil, bad
			}
			e.sdist = &d
		case "wheels":
			list, ok := v.([]any)
			if !ok {
				return nil, bad
			}
			for _, w := range list {
				d, ok := parseUVLockDist(w)
				if !ok {
					return nil, bad
				}
				e.wheels = append(e.wheels, d)
			}
		case "metadata":
			meta, ok := parseUVLockMeta(v)
			if !ok {
				return nil, bad
			}
			e.meta = meta
		default:
			return nil, bad
		}
	}
	if e.name == "" || e.sourceKind == "" {
		return nil, bad
	}
	return e, ""
}

func stringList(v any) ([]string, bool) {
	list, ok := v.([]any)
	if !ok {
		return nil, false
	}
	var out []string
	for _, x := range list {
		s, ok := x.(string)
		if !ok {
			return nil, false
		}
		out = append(out, s)
	}
	return out, true
}

func parseUVLockDeps(v any) ([]uvLockDepEntry, bool) {
	list, ok := v.([]any)
	if !ok {
		return nil, false
	}
	var out []uvLockDepEntry
	for _, x := range list {
		m, ok := x.(map[string]any)
		if !ok {
			return nil, false
		}
		var d uvLockDepEntry
		for _, k := range sortedKeys(m) {
			v := m[k]
			switch k {
			case "name":
				d.name, ok = v.(string)
			case "extra":
				d.extras, ok = stringList(v)
			case "marker":
				d.marker, ok = v.(string)
			case "version":
				d.version, ok = v.(string)
			case "source":
				src, isMap := v.(map[string]any)
				if !isMap || len(src) != 1 {
					return nil, false
				}
				d.registry, ok = src["registry"].(string)
			default:
				return nil, false
			}
			if !ok {
				return nil, false
			}
		}
		out = append(out, d)
	}
	return out, true
}

func parseUVLockGroups(v any) ([]uvLockGroup, bool) {
	m, ok := v.(map[string]any)
	if !ok {
		return nil, false
	}
	var out []uvLockGroup
	for _, name := range sortedKeys(m) {
		raw := m[name]
		deps, ok := parseUVLockDeps(raw)
		if !ok {
			return nil, false
		}
		out = append(out, uvLockGroup{name, deps})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].name < out[j].name })
	return out, true
}

func parseUVLockDist(v any) (uvLockDist, bool) {
	m, ok := v.(map[string]any)
	if !ok {
		return uvLockDist{}, false
	}
	d := uvLockDist{size: -1}
	for _, k := range sortedKeys(m) {
		v := m[k]
		switch k {
		case "url":
			d.url, ok = v.(string)
		case "hash":
			d.hash, ok = v.(string)
		case "size":
			n, isInt := v.(int64)
			d.size, ok = n, isInt
		case "upload-time":
			d.uploaded, ok = v.(string)
		default:
			return uvLockDist{}, false
		}
		if !ok {
			return uvLockDist{}, false
		}
	}
	return d, d.url != ""
}

func parseUVLockReqs(v any) ([]uvLockReq, bool) {
	list, ok := v.([]any)
	if !ok {
		return nil, false
	}
	var out []uvLockReq
	for _, x := range list {
		m, ok := x.(map[string]any)
		if !ok {
			return nil, false
		}
		var r uvLockReq
		for _, k := range sortedKeys(m) {
			v := m[k]
			switch k {
			case "name":
				r.name, ok = v.(string)
			case "extras":
				r.extras, ok = stringList(v)
			case "marker":
				r.marker, ok = v.(string)
			case "specifier":
				r.specifier, ok = v.(string)
			default:
				return nil, false
			}
			if !ok {
				return nil, false
			}
		}
		out = append(out, r)
	}
	return out, true
}

func parseUVLockMeta(v any) (*uvLockMeta, bool) {
	m, ok := v.(map[string]any)
	if !ok {
		return nil, false
	}
	meta := &uvLockMeta{}
	for _, k := range sortedKeys(m) {
		v := m[k]
		switch k {
		case "requires-dist":
			meta.requiresDist, ok = parseUVLockReqs(v)
		case "provides-extras":
			meta.providesExtra, ok = stringList(v)
			meta.hasProvides = true
		case "requires-dev":
			groups, isMap := v.(map[string]any)
			if !isMap {
				return nil, false
			}
			for _, name := range sortedKeys(groups) {
				raw := groups[name]
				reqs, ok := parseUVLockReqs(raw)
				if !ok {
					return nil, false
				}
				meta.requiresDev = append(meta.requiresDev, uvLockReqGroup{name, reqs})
			}
			sort.Slice(meta.requiresDev, func(i, j int) bool { return meta.requiresDev[i].name < meta.requiresDev[j].name })
		default:
			return nil, false
		}
		if !ok {
			return nil, false
		}
	}
	return meta, true
}

// renderUVLock writes f as uv does.
func renderUVLock(f *uvLockFile) string {
	var b strings.Builder
	fmt.Fprintf(&b, "version = %d\nrevision = %d\nrequires-python = %s\n", f.version, f.revision, tomlString(f.requiresPython))
	renderUVLockForks(&b, f.forks)
	renderUVLockOptions(&b, f.options)
	for _, p := range f.packages {
		b.WriteString("\n[[package]]\n")
		fmt.Fprintf(&b, "name = %s\n", tomlString(p.name))
		if p.version != "" {
			fmt.Fprintf(&b, "version = %s\n", tomlString(p.version))
		}
		fmt.Fprintf(&b, "source = { %s = %s }\n", p.sourceKind, tomlString(p.source))
		if len(p.defaultGroups) > 0 {
			b.WriteString("default-groups = " + inlineStrings(p.defaultGroups) + "\n")
		}
		renderUVLockForks(&b, p.forks)
		if len(p.deps) > 0 {
			b.WriteString("dependencies = [\n")
			for _, d := range p.deps {
				b.WriteString("    " + renderUVLockDep(d) + ",\n")
			}
			b.WriteString("]\n")
		}
		if p.sdist != nil {
			b.WriteString("sdist = " + renderUVLockDist(*p.sdist) + "\n")
		}
		if len(p.wheels) > 0 {
			b.WriteString("wheels = [\n")
			for _, w := range p.wheels {
				b.WriteString("    " + renderUVLockDist(w) + ",\n")
			}
			b.WriteString("]\n")
		}
		for _, section := range []struct {
			table  string
			groups []uvLockGroup
		}{{"optional-dependencies", p.optional}, {"dev-dependencies", p.dev}} {
			if len(section.groups) == 0 {
				continue
			}
			b.WriteString("\n[package." + section.table + "]\n")
			for _, g := range section.groups {
				b.WriteString(tomlKey(g.name) + " = [\n")
				for _, d := range g.deps {
					b.WriteString("    " + renderUVLockDep(d) + ",\n")
				}
				b.WriteString("]\n")
			}
		}
		if m := p.meta; m != nil && (len(m.requiresDist) > 0 || m.hasProvides || len(m.requiresDev) > 0) {
			b.WriteString("\n[package.metadata]\n")
			if len(m.requiresDist) > 0 {
				b.WriteString("requires-dist = " + renderUVLockReqs(m.requiresDist) + "\n")
			}
			if m.hasProvides {
				b.WriteString("provides-extras = " + inlineStrings(m.providesExtra) + "\n")
			}
			if len(m.requiresDev) > 0 {
				b.WriteString("\n[package.metadata.requires-dev]\n")
				for _, g := range m.requiresDev {
					b.WriteString(tomlKey(g.name) + " = " + renderUVLockReqs(g.reqs) + "\n")
				}
			}
		}
	}
	return b.String()
}

func renderUVLockForks(b *strings.Builder, forks []string) {
	if len(forks) == 0 {
		return
	}
	b.WriteString("resolution-markers = [\n")
	for _, m := range forks {
		b.WriteString("    " + tomlString(m) + ",\n")
	}
	b.WriteString("]\n")
}

func renderUVLockDep(d uvLockDepEntry) string {
	s := "{ name = " + tomlString(d.name)
	if d.version != "" {
		s += ", version = " + tomlString(d.version) + ", source = { registry = " + tomlString(d.registry) + " }"
	}
	if len(d.extras) > 0 {
		s += ", extra = " + inlineStrings(d.extras)
	}
	if d.marker != "" {
		s += ", marker = " + tomlString(d.marker)
	}
	return s + " }"
}

func renderUVLockDist(d uvLockDist) string {
	s := "{ url = " + tomlString(d.url)
	if d.hash != "" {
		s += ", hash = " + tomlString(d.hash)
	}
	if d.size >= 0 {
		s += ", size = " + strconv.FormatInt(d.size, 10)
	}
	if d.uploaded != "" {
		s += ", upload-time = " + tomlString(d.uploaded)
	}
	return s + " }"
}

func renderUVLockReq(r uvLockReq) string {
	s := "{ name = " + tomlString(r.name)
	if len(r.extras) > 0 {
		s += ", extras = " + inlineStrings(r.extras)
	}
	if r.marker != "" {
		s += ", marker = " + tomlString(r.marker)
	}
	if r.specifier != "" {
		s += ", specifier = " + tomlString(r.specifier)
	}
	return s + " }"
}

// renderUVLockReqs is one inline line for a single requirement, else one
// requirement a line.
func renderUVLockReqs(reqs []uvLockReq) string {
	switch len(reqs) {
	case 0:
		return "[]"
	case 1:
		return "[" + renderUVLockReq(reqs[0]) + "]"
	}
	var b strings.Builder
	b.WriteString("[\n")
	for _, r := range reqs {
		b.WriteString("    " + renderUVLockReq(r) + ",\n")
	}
	b.WriteString("]")
	return b.String()
}

func inlineStrings(list []string) string {
	parts := make([]string, len(list))
	for i, s := range list {
		parts[i] = tomlString(s)
	}
	return "[" + strings.Join(parts, ", ") + "]"
}

// tomlString is s as a TOML basic string. Lockfile values guget writes
// hold no quote, backslash, or control character (plainTOML).
func tomlString(s string) string { return `"` + s + `"` }

// tomlKey is a bare key when s allows one, else a quoted key.
func tomlKey(s string) string {
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return tomlString(s)
		}
	}
	return s
}

// tomlText is s as tomlkit, which Poetry and PDM write with, puts it in a
// basic string. ok is false for a control character: its releases write
// some in different ways.
func tomlText(s string) (out string, ok bool) {
	bare := strings.NewReplacer(`\`, "", `"`, "").Replace(s)
	return tomlString(strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s)), plainTOML(bare)
}

// plainTOML reports whether s is written the same as a basic string by
// every TOML writer: no quote, backslash, or control character.
func plainTOML(s string) bool {
	for _, c := range s {
		if c == '"' || c == '\\' || c < 0x20 || c == 0x7f {
			return false
		}
	}
	return true
}
