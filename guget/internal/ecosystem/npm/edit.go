package npm

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/npm/npmsemver"
	"github.com/nulifyer/guget/internal/edit"
)

// UpdateVersion rewrites the version of project.Dependencies[index] in place,
// in the file that owns it (the project manifest, the catalog for a catalog:
// spec, or the file holding an override), keeping the range operator and
// every other byte of the file. The lockfile is not changed; installing
// updates it.
func (a *Adapter) UpdateVersion(project ecosystem.Project, index int, version string) (edit.Change, error) {
	if index < 0 || index >= len(project.Dependencies) {
		return edit.Change{}, fmt.Errorf("%s has no dependency %d", project.Manifest, index)
	}
	dep := &project.Dependencies[index]
	name := dep.Name
	if !dep.Edit.Supported {
		return edit.Change{}, errors.New(dep.Edit.Reason)
	}
	if _, err := npmsemver.Parse(version); err != nil {
		return edit.Change{}, fmt.Errorf("%q is not a version: %w", version, err)
	}
	if err := checkPnpmPatches(project, *dep, version); err != nil {
		return edit.Change{}, err
	}
	prefix, _ := npmsemver.RangeStyle(dep.EffectiveSpec)
	newSpec := prefix + version
	before, err := os.ReadFile(dep.VersionOwner)
	if err != nil {
		return edit.Change{}, err
	}
	var after []byte
	ov, overridden := currentOverride(project, *dep)
	switch {
	case overridden && filepath.Ext(ov.owner) == ".yaml":
		after, err = replaceYAMLEntry(before, ov.path[:len(ov.path)-1], ov.path[len(ov.path)-1], newSpec)
	case overridden:
		after, err = replaceJSONString(before, [][]string{ov.path}, dep.EffectiveSpec, newSpec)
		if err == nil && project.Tool == "npm" && dep.VersionOwner == project.Manifest {
			// npm insists a root dependency and its override agree.
			after, err = replaceJSONString(after, [][]string{{dep.Kind, dep.Name}}, dep.Spec, newSpec)
		}
	case strings.HasSuffix(dep.VersionOwner, ".yaml") || strings.HasSuffix(dep.VersionOwner, ".yml"):
		// A catalog in pnpm-workspace.yaml or .yarnrc.yml.
		after, err = replaceYAMLEntry(before, catalogHeader(strings.TrimPrefix(dep.Spec, "catalog:")), name, newSpec)
	case dep.Via == "" && dep.Spec != dep.EffectiveSpec && strings.HasSuffix(dep.Spec, ":"+dep.EffectiveSpec):
		// A pnpm named registry keeps its prefix: "work:^2.0.0".
		named := strings.TrimSuffix(dep.Spec, dep.EffectiveSpec)
		after, err = replaceJSONString(before, jsonPaths(*dep), dep.Spec, named+newSpec)
	default:
		after, err = replaceJSONString(before, jsonPaths(*dep), dep.EffectiveSpec, newSpec)
	}
	if err != nil {
		return edit.Change{}, fmt.Errorf("%s: %w", dep.VersionOwner, err)
	}
	return edit.NewChange(dep.VersionOwner, before, after)
}

// currentOverride finds the override Load attributed dep to, read afresh:
// one that dep's owner holds with the spec dep was given.
func currentOverride(project ecosystem.Project, dep ecosystem.Dependency) (override, bool) {
	if dep.Kind == "peerDependencies" {
		return override{}, false
	}
	rootDir := filepath.Dir(project.Manifest)
	if project.WorkspaceRoot != "" {
		rootDir = filepath.Dir(project.WorkspaceRoot)
	}
	ov, ok := loadOverrides(rootDir, overrideTool(project))[dep.Name]
	if !ok || ov.owner != dep.VersionOwner || ov.spec != dep.EffectiveSpec {
		return override{}, false
	}
	return ov, true
}

func catalogHeader(catalog string) []string {
	if catalog == "" || catalog == "default" {
		return []string{"catalog"}
	}
	return []string{"catalogs", catalog}
}

// jsonPaths lists where a dependency's version may live in its owner.
func jsonPaths(dep ecosystem.Dependency) [][]string {
	if !strings.HasPrefix(dep.Spec, "catalog:") {
		return [][]string{{dep.Kind, dep.Name}}
	}
	catalog := strings.TrimPrefix(dep.Spec, "catalog:")
	if catalog == "" || catalog == "default" {
		return [][]string{
			{"workspaces", "catalog", dep.Name},
			{"catalog", dep.Name},
			{"workspaces", "catalogs", "default", dep.Name},
			{"catalogs", "default", dep.Name},
		}
	}
	return [][]string{{"workspaces", "catalogs", catalog, dep.Name}, {"catalogs", catalog, dep.Name}}
}

// replaceJSONString replaces the string value at the first of paths that
// exists, which must currently equal old, leaving all other bytes intact.
func replaceJSONString(data []byte, paths [][]string, old, replacement string) ([]byte, error) {
	for _, path := range paths {
		start, end, err := findJSONString(data, path)
		if err != nil {
			continue
		}
		current, err := strconv.Unquote(string(data[start:end]))
		if err != nil || current != old {
			return nil, fmt.Errorf("%s changed since it was read (found %q, expected %q)", strings.Join(path, "."), current, old)
		}
		quoted := strconv.Quote(replacement)
		out := make([]byte, 0, len(data)+len(quoted))
		out = append(out, data[:start]...)
		out = append(out, quoted...)
		return append(out, data[end:]...), nil
	}
	return nil, fmt.Errorf("no %s entry found", strings.Join(paths[0], "."))
}

// findJSONString returns the byte range, quotes included, of the string at
// path. Duplicate keys resolve to the last, as JSON.parse does.
func findJSONString(data []byte, path []string) (int, int, error) {
	s := &jsonScanner{data: data}
	s.space()
	start, end, found := -1, -1, false
	var walk func(depth int) error
	walk = func(depth int) error {
		s.space()
		if s.pos >= len(s.data) {
			return errors.New("unexpected end")
		}
		if s.data[s.pos] != '{' {
			_, _, err := s.value()
			return err
		}
		s.pos++
		for {
			s.space()
			if s.pos < len(s.data) && s.data[s.pos] == '}' {
				s.pos++
				return nil
			}
			keyStart := s.pos
			if err := s.str(); err != nil {
				return err
			}
			key, _ := strconv.Unquote(string(s.data[keyStart:s.pos]))
			s.space()
			if s.pos >= len(s.data) || s.data[s.pos] != ':' {
				return errors.New("expected :")
			}
			s.pos++
			s.space()
			if key == path[depth] && depth == len(path)-1 {
				vs, ve, err := s.value()
				if err != nil {
					return err
				}
				if s.data[vs] == '"' {
					start, end, found = vs, ve, true
				}
			} else if key == path[depth] {
				if err := walk(depth + 1); err != nil {
					return err
				}
			} else if _, _, err := s.value(); err != nil {
				return err
			}
			s.space()
			if s.pos < len(s.data) && s.data[s.pos] == ',' {
				s.pos++
			}
		}
	}
	if err := walk(0); err != nil {
		return 0, 0, err
	}
	if !found {
		return 0, 0, errors.New("not found")
	}
	return start, end, nil
}

type jsonScanner struct {
	data []byte
	pos  int
}

func (s *jsonScanner) space() {
	for s.pos < len(s.data) && strings.IndexByte(" \t\r\n", s.data[s.pos]) >= 0 {
		s.pos++
	}
}

func (s *jsonScanner) str() error {
	if s.pos >= len(s.data) || s.data[s.pos] != '"' {
		return errors.New("expected string")
	}
	for s.pos++; s.pos < len(s.data); s.pos++ {
		switch s.data[s.pos] {
		case '\\':
			s.pos++
		case '"':
			s.pos++
			return nil
		}
	}
	return errors.New("unterminated string")
}

// value skips one JSON value and returns its byte range.
func (s *jsonScanner) value() (int, int, error) {
	start := s.pos
	if s.pos >= len(s.data) {
		return 0, 0, errors.New("unexpected end")
	}
	switch s.data[s.pos] {
	case '"':
		err := s.str()
		return start, s.pos, err
	case '{', '[':
		depth := 0
		for s.pos < len(s.data) {
			switch s.data[s.pos] {
			case '"':
				if err := s.str(); err != nil {
					return 0, 0, err
				}
				continue
			case '{', '[':
				depth++
			case '}', ']':
				depth--
				if depth == 0 {
					s.pos++
					return start, s.pos, nil
				}
			}
			s.pos++
		}
		return 0, 0, errors.New("unterminated value")
	default:
		for s.pos < len(s.data) && strings.IndexByte(",}] \t\r\n", s.data[s.pos]) < 0 {
			s.pos++
		}
		return start, s.pos, nil
	}
}

// replaceYAMLEntry rewrites "name: spec" in the block mapping at the path
// wantHeader (["catalog"], ["catalogs", "react17"], ["overrides"]) of a
// pnpm-workspace.yaml or .yarnrc.yml, keeping quoting and comments.
func replaceYAMLEntry(data []byte, wantHeader []string, name, spec string) ([]byte, error) {
	lines := strings.SplitAfter(string(data), "\n")
	depth, headerIndent, blockIndent := 0, -1, -1
	for i, raw := range lines {
		trimmed := strings.TrimLeft(raw, " ")
		indent := len(raw) - len(trimmed)
		text := strings.TrimRight(trimmed, "\r\n")
		if text == "" || strings.HasPrefix(text, "#") {
			continue
		}
		if depth > 0 && indent <= headerIndent {
			if depth == len(wantHeader) {
				break // the block ended without the entry
			}
			depth, headerIndent, blockIndent = 0, -1, -1 // left a parent without finding the child
		}
		stripped := strings.TrimRight(stripYAMLComment(text), " \t")
		key, rest, ok := splitYAMLKey(stripped)
		if depth < len(wantHeader) {
			// The first header is a top-level key; each later one is a key
			// directly inside the previous one.
			if depth > 0 && blockIndent < 0 {
				blockIndent = indent
			}
			direct := (depth == 0 && indent == 0) || (depth > 0 && indent == blockIndent)
			if ok && rest == "" && key == wantHeader[depth] && direct {
				depth++
				headerIndent, blockIndent = indent, -1
			}
			continue
		}
		if blockIndent < 0 {
			blockIndent = indent
		}
		if indent != blockIndent || !ok || key != name {
			continue
		}
		valueStart := indent + len(stripped) - len(rest)
		quote := ""
		if strings.HasPrefix(rest, "'") || strings.HasPrefix(rest, `"`) {
			quote = rest[:1]
		}
		lines[i] = raw[:valueStart] + quote + spec + quote + raw[valueStart+len(rest):]
		return []byte(strings.Join(lines, "")), nil
	}
	return nil, fmt.Errorf("no %s entry for %s", strings.Join(wantHeader, "."), name)
}
