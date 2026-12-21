package bunlock

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem/npm/arbor"
)

// bun's os, cpu, and libc names with their bits, in the order bun prints
// them.
var (
	osNames  = []string{"aix", "linux", "sunos", "win32", "darwin", "android", "freebsd", "openbsd"}
	osBits   = []uint{1, 4, 6, 7, 2, 8, 3, 5}
	cpuNames = []string{"arm", "ppc", "x32", "x64", "ia32", "mips", "s390", "arm64", "ppc64", "s390x", "mipsel"}
	cpuBits  = []uint{1, 6, 10, 11, 3, 4, 8, 2, 7, 9, 5}
	// libc is written by name only when it is one of them.
	libcNames = []string{"musl", "glibc"}
	libcBits  = []uint{2, 1}
)

const (
	osAll  uint16 = 0b1_1111_1110
	cpuAll uint16 = 0b1111_1111_1110
)

type negatableNames struct {
	names []string
	bits  []uint
	all   uint16
}

var (
	osSet  = negatableNames{osNames, osBits, osAll}
	cpuSet = negatableNames{cpuNames, cpuBits, cpuAll}
)

func (n negatableNames) bit(name string) (uint16, bool) {
	for i, s := range n.names {
		if s == name {
			return 1 << n.bits[i], true
		}
	}
	return 0, false
}

// combine is bun's reading of a manifest's os or cpu list: names add,
// "!name" removes, "any" is every value, and "none" or an unknown name
// alone is none.
func (n negatableNames) combine(values []string) uint16 {
	var added, removed uint16
	wildcard, unrecognized := false, false
	for _, s := range values {
		switch {
		case s == "":
		case s == "any":
			wildcard = true
		case s == "none":
			unrecognized = true
		default:
			not := strings.HasPrefix(s, "!")
			field, ok := n.bit(strings.TrimPrefix(s, "!"))
			if !ok {
				if !not {
					unrecognized = true
				}
				continue
			}
			// A recognized value resets the flags, as bun's apply does.
			wildcard, unrecognized = false, false
			if not {
				removed |= field
			} else {
				added |= field
			}
		}
	}
	if wildcard {
		added = n.all
	}
	switch {
	case added == 0 && removed == 0:
		if unrecognized {
			return 0
		}
		return n.all
	case added == 0:
		return n.all &^ removed
	}
	return added &^ removed
}

func parseNegatable(v any, names []string) (uint16, error) {
	set := osSet
	if len(names) == len(cpuNames) {
		set = cpuSet
	}
	var values []string
	switch x := v.(type) {
	case string:
		values = []string{x}
	case []any:
		for _, e := range x {
			s, ok := e.(string)
			if !ok {
				return 0, errors.New("not a string")
			}
			values = append(values, s)
		}
	default:
		return 0, errors.New("not a string or a list")
	}
	return set.combine(values), nil
}

// json is bun's Negatable to_json: "none", one name, or a list of the
// names it has (or lacks, negated, when that list is shorter).
func (n negatableNames) json(field uint16) string {
	if field == 0 {
		return `"none"`
	}
	removed := 0
	for _, b := range n.bits {
		if field&(1<<b) == 0 {
			removed++
		}
	}
	included := len(n.bits) - removed
	printIncluded := removed > included
	one := (printIncluded && included == 1) || (!printIncluded && removed == 1)
	var b strings.Builder
	if !one {
		b.WriteString("[ ")
	}
	for i, name := range n.names {
		has := field&(1<<n.bits[i]) != 0
		switch {
		case has && printIncluded:
			b.WriteString(`"` + name + `"`)
		case !has && !printIncluded:
			b.WriteString(`"!` + name + `"`)
		default:
			continue
		}
		if one {
			return b.String()
		}
		b.WriteString(", ")
	}
	b.WriteString("]")
	return b.String()
}

func q(s string) string { return `"` + s + `"` }

// binJSON is bun's single-line form of a bin.
func (b Bin) json() string {
	switch {
	case b.Dir != "":
		return q(b.Dir)
	case b.File != "":
		return q(b.File)
	case len(b.Names) == 1:
		return "{ " + q(b.Names[0]) + ": " + q(b.Paths[0]) + " }"
	}
	var s strings.Builder
	s.WriteString("{")
	for i := range b.Names {
		if i > 0 {
			s.WriteString(",")
		}
		s.WriteString(" " + q(b.Names[i]) + ": " + q(b.Paths[i]))
	}
	s.WriteString(" }")
	return s.String()
}

// sortedDeps is deps by name, the order bun prints them in.
func sortedDeps(deps []Dep) []Dep {
	out := slices.Clone(deps)
	slices.SortStableFunc(out, func(a, b Dep) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// infoJSON is bun's one-line package info object, of a package its
// dependent bundles when bundled.
func (info Info) json(bundled bool) string {
	var w strings.Builder
	w.WriteString("{")
	any := false
	var optionalPeers []string
	deps := sortedDeps(info.Deps)
	for _, g := range groupKeys {
		first := true
		for _, d := range deps {
			if d.Behavior&g.b == 0 {
				continue
			}
			if d.Behavior.isOptionalPeer() {
				if g.b == Optional {
					continue
				}
				optionalPeers = append(optionalPeers, d.Name)
			}
			if first {
				if any {
					w.WriteString(",")
				}
				w.WriteString(` "` + g.key + `": { `)
				first, any = false, true
			} else {
				w.WriteString(", ")
			}
			w.WriteString(q(d.Name) + ": " + q(d.Range))
		}
		if !first {
			w.WriteString(" }")
		}
	}
	if len(optionalPeers) > 0 {
		w.WriteString(`, "optionalPeers": [`)
		for i, n := range optionalPeers {
			if i != 0 {
				w.WriteString(" ")
			}
			w.WriteString(q(n))
			if i != len(optionalPeers)-1 {
				w.WriteString(",")
			}
		}
		w.WriteString("]")
	}
	key := func(s string) {
		if any {
			w.WriteString(",")
		}
		any = true
		w.WriteString(s)
	}
	if bundled {
		key(` "bundled": true`)
	}
	if info.OS != osAll {
		key(` "os": ` + osSet.json(info.OS))
	}
	if info.CPU != cpuAll {
		key(` "cpu": ` + cpuSet.json(info.CPU))
	}
	for i, n := range libcNames {
		if info.Libc == 1<<libcBits[i] {
			key(` "libc": "` + n + `"`)
		}
	}
	if info.HasInstallScript {
		key(` "hasInstallScript": true`)
	}
	if !info.Bin.none() {
		if info.Bin.Dir != "" {
			key(` "binDir": ` + info.Bin.json())
		} else {
			key(` "bin": ` + info.Bin.json())
		}
	}
	if any {
		w.WriteString(" }")
	} else {
		w.WriteString("}")
	}
	return w.String()
}

// writer tracks bun's indentation, two spaces a level.
type writer struct {
	b      strings.Builder
	indent int
}

func (w *writer) s(s string)   { w.b.WriteString(s) }
func (w *writer) writeIndent() { w.s(strings.Repeat("  ", w.indent)) }
func (w *writer) inc()         { w.indent++; w.writeIndent() }
func (w *writer) dec()         { w.indent--; w.writeIndent() }

func (w *writer) workspace(ws *WorkspaceEntry) {
	any := false
	if ws.Path == "" {
		w.s(`"": {`)
		if ws.Name != "" {
			w.s("\n")
			w.inc()
			w.s(`"name": ` + q(ws.Name))
			any = true
		}
	} else {
		w.s(q(ws.Path) + ": {")
		w.s("\n")
		w.inc()
		w.s(`"name": ` + q(ws.Name))
		if ws.Version != "" {
			w.s(",\n")
			w.writeIndent()
			w.s(`"version": ` + q(ws.Version))
		}
		w.workspaceBin(ws.Bin)
		any = true
	}
	var optionalPeers []string
	deps := sortedDeps(ws.Deps)
	for _, g := range groupKeys {
		first := true
		for _, d := range deps {
			if d.Behavior&g.b == 0 {
				continue
			}
			if d.Behavior.isOptionalPeer() {
				if g.b == Optional {
					continue
				}
				optionalPeers = append(optionalPeers, d.Name)
			}
			if first {
				if any {
					w.s(",")
				}
				w.s("\n")
				if any {
					w.writeIndent()
				} else {
					w.inc()
				}
				w.s(`"` + g.key + "\": {\n")
				w.inc()
				any, first = true, false
			} else {
				w.s(",\n")
				w.writeIndent()
			}
			w.s(q(d.Name) + ": " + q(d.literal()))
		}
		if !first {
			w.s(",\n")
			w.dec()
			w.s("}")
		}
	}
	if len(optionalPeers) > 0 {
		w.s(",\n")
		w.writeIndent()
		w.s("\"optionalPeers\": [\n")
		w.indent++
		for _, n := range optionalPeers {
			w.writeIndent()
			w.s(q(n) + ",\n")
		}
		w.dec()
		w.s("]")
	}
	if any {
		w.s(",\n")
		w.dec()
	}
	w.s("},")
}

// workspaceBin prints a workspace's bin after its name and version: a
// string, or an object over several lines.
func (w *writer) workspaceBin(bin any) {
	switch b := bin.(type) {
	case string:
		w.s(",\n")
		w.writeIndent()
		w.s(`"bin": ` + q(b))
	case *arbor.Object:
		w.s(",\n")
		w.writeIndent()
		w.s("\"bin\": {\n")
		w.indent++
		for _, k := range b.Keys() {
			w.writeIndent()
			w.s(q(k) + ": " + q(b.String(k)) + ",\n")
		}
		w.dec()
		w.s("}")
	}
}

func (p *Package) json(bundled bool) string {
	if p.Workspace {
		return `["` + p.Name + "@workspace:" + p.Version + `"]`
	}
	return `["` + p.Name + "@" + p.Version + `", ` + q(p.URL) + ", " + p.Info.json(bundled) + ", " + q(p.Integrity) + "]"
}

// Write prints l as bun's Stringifier does.
func (l *Lockfile) Write() []byte {
	w := &writer{}
	w.s("{\n")
	w.inc()
	w.s(`"lockfileVersion": ` + strconv.Itoa(l.Version) + ",\n")
	if !l.NoConfigVersion {
		w.writeIndent()
		w.s(`"configVersion": ` + strconv.Itoa(l.ConfigVersion) + ",\n")
	}
	w.writeIndent()
	w.s("\"workspaces\": {\n")
	w.inc()
	for i, ws := range l.Workspaces {
		if i > 0 {
			w.s("\n")
			w.writeIndent()
		}
		w.workspace(ws)
	}
	w.s("\n")
	w.dec()
	w.s("},\n")
	if l.Trusted != nil {
		w.writeIndent()
		if len(l.Trusted) == 0 {
			w.s("\"trustedDependencies\": [],\n")
		} else {
			w.s("\"trustedDependencies\": [\n")
			w.indent++
			for _, n := range l.Trusted {
				w.writeIndent()
				w.s(q(n) + ",\n")
			}
			w.dec()
			w.s("],\n")
		}
	}
	if len(l.Patched) > 0 {
		w.writeIndent()
		w.s("\"patchedDependencies\": {\n")
		w.indent++
		for _, d := range l.Patched {
			w.writeIndent()
			w.s(q(d.Name) + ": " + q(d.Range) + ",\n")
		}
		w.dec()
		w.s("},\n")
	}
	if len(l.Overrides) > 0 {
		w.writeIndent()
		w.s("\"overrides\": {\n")
		w.indent++
		for _, d := range l.Overrides {
			w.writeIndent()
			w.s(q(d.Name) + ": " + q(d.Range) + ",\n")
		}
		w.dec()
		w.s("},\n")
	}
	if len(l.Catalogs.Default) > 0 {
		w.writeIndent()
		w.s("\"catalog\": {\n")
		w.indent++
		for _, d := range l.Catalogs.Default {
			w.writeIndent()
			w.s(q(d.Name) + ": " + q(d.Range) + ",\n")
		}
		w.dec()
		w.s("},\n")
	}
	if len(l.Catalogs.Groups) > 0 {
		w.writeIndent()
		w.s("\"catalogs\": {\n")
		w.indent++
		for _, g := range l.Catalogs.Groups {
			w.writeIndent()
			w.s(q(g.Name) + ": {\n")
			w.indent++
			for _, d := range g.Entries {
				w.writeIndent()
				w.s(q(d.Name) + ": " + q(d.Range) + ",\n")
			}
			w.dec()
			w.s("},\n")
		}
		w.dec()
		w.s("},\n")
	}

	w.writeIndent()
	w.s(`"packages": {`)
	for i, key := range l.Keys {
		if i == 0 {
			w.s("\n")
			w.inc()
		} else {
			w.s(",\n\n")
			w.writeIndent()
		}
		w.s(q(key) + ": " + l.Packages[key].json(l.Bundled[key]))
	}
	if len(l.Keys) > 0 {
		w.s(",\n")
		w.dec()
	}
	w.s("}\n")
	w.dec()
	w.s("}\n")
	return []byte(w.b.String())
}

// checkPlain refuses strings bun would escape; the writer prints them
// as they are.
func (l *Lockfile) checkPlain() error {
	check := func(ss ...string) error {
		for _, s := range ss {
			if !plain(s) {
				return unsupported("%s needs escaping", strconv.Quote(s))
			}
		}
		return nil
	}
	for _, ws := range l.Workspaces {
		if err := check(ws.Path, ws.Name, ws.Version); err != nil {
			return err
		}
		switch b := ws.Bin.(type) {
		case string:
			if err := check(b); err != nil {
				return err
			}
		case *arbor.Object:
			for _, k := range b.Keys() {
				if err := check(k, b.String(k)); err != nil {
					return err
				}
			}
		}
		for _, d := range ws.Deps {
			if err := check(d.Name, d.Range); err != nil {
				return err
			}
		}
	}
	if err := check(l.Trusted...); err != nil {
		return err
	}
	all := append(slices.Clone(l.Patched), l.Overrides...)
	all = append(all, l.Catalogs.Default...)
	for _, g := range l.Catalogs.Groups {
		if err := check(g.Name); err != nil {
			return err
		}
		all = append(all, g.Entries...)
	}
	for _, d := range all {
		if err := check(d.Name, d.Range); err != nil {
			return err
		}
	}
	for _, key := range l.Keys {
		p := l.Packages[key]
		if err := check(key, p.Name, p.Version, p.URL, p.Integrity, p.Info.Bin.File, p.Info.Bin.Dir); err != nil {
			return err
		}
		if err := check(p.Info.Bin.Names...); err != nil {
			return err
		}
		if err := check(p.Info.Bin.Paths...); err != nil {
			return err
		}
		for _, d := range p.Info.Deps {
			if err := check(d.Name, d.Range); err != nil {
				return err
			}
		}
	}
	return nil
}

var _ = fmt.Sprint
