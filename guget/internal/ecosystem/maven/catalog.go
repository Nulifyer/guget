package maven

import (
	"os"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/toml"
)

// normAlias is a catalog alias as its accessor reads: foo-bar, foo_bar, and
// foo.bar are all libs.foo.bar.
func normAlias(alias string) string {
	return strings.NewReplacer("-", ".", "_", ".").Replace(alias)
}

// catVersion is a catalog version and where its literal sits in the file.
type catVersion struct {
	present    bool
	value      string
	start, end int // literal content range in the catalog, when editable
	reason     string
	key        string // the [versions] key as written, for a [versions] entry
	// strict is set for { strictly = "1.2.3" } alone: a pin, as "1.2.3!!"
	// is. value is then the plain version, and start and end bound it.
	strict bool
}

type catEntry struct {
	alias       string
	group, name string // for plugins, name is empty and group is the id
	ver         catVersion
	ref         string // version.ref
}

func (e *catEntry) coordinate() string {
	if e.name == "" {
		return e.group
	}
	return e.group + ":" + e.name
}

type catalog struct {
	name, path string
	doc        *toml.Doc
	versions   map[string]catVersion
	libraries  map[string]*catEntry
	plugins    map[string]*catEntry
	bundles    map[string][]string
}

func loadCatalog(name, path string) (*catalog, error) {
	return loadCatalogReading(name, path, os.ReadFile)
}

func loadCatalogReading(name, path string, read func(string) ([]byte, error)) (*catalog, error) {
	data, err := read(path)
	if err != nil {
		return nil, err
	}
	doc, err := toml.Parse(data)
	if err != nil {
		return nil, err
	}
	return buildCatalog(name, path, doc), nil
}

var richKeys = map[string]bool{"strictly": true, "require": true, "prefer": true, "reject": true, "rejectAll": true}

func stringVersion(v *toml.Value) catVersion {
	cv := catVersion{present: true, value: v.Text, reason: versionReason(v.Text)}
	if v.Verbatim() {
		cv.start, cv.end = v.Body, v.Body+len(v.Text)
	} else if cv.reason == "" {
		cv.reason = "the version string uses escapes or quotes guget does not rewrite"
	}
	return cv
}

// richVersion turns a rich version's parts into one version. A plain
// require is an ordinary version, and a strictly naming one version is a
// pin; anything else is read-only.
func richVersion(parts map[string]*toml.Value) catVersion {
	if req := parts["require"]; req != nil && req.Kind == toml.String && len(parts) == 1 {
		return stringVersion(req)
	}
	if strict := parts["strictly"]; strict != nil && strict.Kind == toml.String && len(parts) == 1 && isPlainVersion(strict.Text) {
		cv := stringVersion(strict)
		cv.strict = true
		return cv
	}
	cv := catVersion{present: true}
	for _, key := range []string{"strictly", "require", "prefer"} {
		if v := parts[key]; v != nil && v.Kind == toml.String {
			cv.value = v.Text
			cv.reason = "rich version constraint (" + key + " " + v.Text + ")"
			break
		}
	}
	if cv.reason == "" {
		cv.reason = "rich version constraint"
	}
	return cv
}

func buildCatalog(name, path string, doc *toml.Doc) *catalog {
	c := &catalog{
		name: name, path: path, doc: doc,
		versions: map[string]catVersion{}, libraries: map[string]*catEntry{}, plugins: map[string]*catEntry{}, bundles: map[string][]string{},
	}
	richVersions := map[string]map[string]*toml.Value{}
	richNames := map[string]string{}
	type entryParts struct {
		alias  string
		fields map[string]*toml.Value
	}
	var libs, plugins []*entryParts
	libIndex, pluginIndex := map[string]*entryParts{}, map[string]*entryParts{}
	entry := func(index map[string]*entryParts, list *[]*entryParts, alias string) *entryParts {
		if e := index[alias]; e != nil {
			return e
		}
		e := &entryParts{alias: alias, fields: map[string]*toml.Value{}}
		index[alias] = e
		*list = append(*list, e)
		return e
	}
	for i := range doc.Values {
		v := &doc.Values[i]
		p := v.Path
		if len(p) < 2 || slices.ContainsFunc(p, toml.IsIndex) {
			continue // array elements: a bundle is read whole
		}
		switch p[0] {
		case "versions":
			if len(p) > 2 && richKeys[p[len(p)-1]] {
				alias := normAlias(strings.Join(p[1:len(p)-1], "."))
				if richVersions[alias] == nil {
					richVersions[alias] = map[string]*toml.Value{}
				}
				richVersions[alias][p[len(p)-1]] = v
				richNames[alias] = strings.Join(p[1:len(p)-1], ".")
			} else if v.Kind == toml.String {
				cv := stringVersion(v)
				cv.key = strings.Join(p[1:], ".")
				c.versions[normAlias(cv.key)] = cv
			}
		case "libraries", "plugins":
			index, list := libIndex, &libs
			fieldNames := map[string]bool{"module": true, "group": true, "name": true, "version": true}
			if p[0] == "plugins" {
				index, list = pluginIndex, &plugins
				fieldNames = map[string]bool{"id": true, "version": true}
			}
			k := 2
			for k < len(p) && !fieldNames[p[k]] {
				k++
			}
			if k >= len(p) {
				e := entry(index, list, strings.Join(p[1:], "."))
				e.fields["shorthand"] = v
				continue
			}
			e := entry(index, list, strings.Join(p[1:k], "."))
			e.fields[strings.Join(p[k:], ".")] = v
		case "bundles":
			var aliases []string
			for _, item := range v.Strings {
				aliases = append(aliases, normAlias(item))
			}
			c.bundles[normAlias(strings.Join(p[1:], "."))] = aliases
		}
	}
	for alias, parts := range richVersions {
		cv := richVersion(parts)
		cv.key = richNames[alias]
		c.versions[alias] = cv
	}
	build := func(e *entryParts, plugin bool) *catEntry {
		out := &catEntry{alias: e.alias}
		f := e.fields
		if sh := f["shorthand"]; sh != nil && sh.Kind == toml.String {
			// "group:name:version" for a library, "id:version" for a plugin.
			parts := strings.Split(sh.Text, ":")
			want := 3
			if plugin {
				want = 2
			}
			if len(parts) < want-1 || len(parts) > want {
				return nil
			}
			out.group = parts[0]
			if !plugin {
				out.name = parts[1]
			}
			if len(parts) == want {
				version := parts[want-1]
				out.ver = catVersion{present: true, value: version, reason: versionReason(version)}
				if sh.Verbatim() {
					out.ver.end = sh.Body + len(sh.Text)
					out.ver.start = out.ver.end - len(version)
				} else if out.ver.reason == "" {
					out.ver.reason = "the version string uses escapes or quotes guget does not rewrite"
				}
			}
			return out
		}
		if plugin {
			if id := f["id"]; id != nil {
				out.group = id.Text
			}
		} else if m := f["module"]; m != nil {
			out.group, out.name, _ = strings.Cut(m.Text, ":")
		} else {
			if g := f["group"]; g != nil {
				out.group = g.Text
			}
			if n := f["name"]; n != nil {
				out.name = n.Text
			}
		}
		if out.group == "" || (!plugin && out.name == "") {
			return nil
		}
		rich := map[string]*toml.Value{}
		for key, v := range f {
			switch {
			case key == "version" && v.Kind == toml.String:
				out.ver = stringVersion(v)
			case key == "version.ref":
				out.ref = v.Text
			case strings.HasPrefix(key, "version.") && richKeys[strings.TrimPrefix(key, "version.")]:
				rich[strings.TrimPrefix(key, "version.")] = v
			}
		}
		if len(rich) > 0 && out.ref == "" {
			out.ver = richVersion(rich)
		}
		return out
	}
	for _, e := range libs {
		if lib := build(e, false); lib != nil {
			c.libraries[normAlias(e.alias)] = lib
		}
	}
	for _, e := range plugins {
		if plugin := build(e, true); plugin != nil {
			c.plugins[normAlias(e.alias)] = plugin
		}
	}
	return c
}

// version is the version an entry declares, following version.ref.
func (c *catalog) version(e *catEntry) catVersion {
	if e.ref != "" {
		v, ok := c.versions[normAlias(e.ref)]
		if !ok {
			return catVersion{reason: "version.ref " + e.ref + " is not in [versions]"}
		}
		return v
	}
	if !e.ver.present {
		return catVersion{reason: "version managed by a platform or plugin"}
	}
	return e.ver
}

// lookup resolves an accessor without the catalog name (androidx.core.ktx,
// plugins.kotlin.jvm, bundles.compose, versions.kotlin) to the catalog
// entries it names. Versions return a synthetic entry.
func (c *catalog) lookup(rest string) (entries []*catEntry, plugin bool, version *catVersion) {
	rest = normAlias(rest)
	switch {
	case strings.HasPrefix(rest, "plugins."):
		if e := c.plugins[strings.TrimPrefix(rest, "plugins.")]; e != nil {
			return []*catEntry{e}, true, nil
		}
	case strings.HasPrefix(rest, "bundles."):
		for _, alias := range c.bundles[strings.TrimPrefix(rest, "bundles.")] {
			if e := c.libraries[alias]; e != nil {
				entries = append(entries, e)
			}
		}
		return entries, false, nil
	case strings.HasPrefix(rest, "versions."):
		if v, ok := c.versions[strings.TrimPrefix(rest, "versions.")]; ok {
			return nil, false, &v
		}
	default:
		if e := c.libraries[rest]; e != nil {
			return []*catEntry{e}, false, nil
		}
	}
	return nil, false, nil
}
