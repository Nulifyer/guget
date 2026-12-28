package npm

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/npm/npmsemver"
	"github.com/nulifyer/guget/internal/edit"
)

// UpdateVersion moves project.Dependencies[index] to version. For an npm
// project whose package-lock.json resolves the dependency, a version inside
// the declared range that npm update would pick itself is npm update's own
// move (lockfileMove), which changes only the lockfile. Every other update
// is a manifest edit (editVersion). It asks no registry.
//
// When guget writes the project's lockfile itself (package-lock.json),
// the update also names what moves in it (Update.Lock): npm update's move,
// or the version a manifest edit writes. npm update stays the fallback for
// a lockfile guget leaves to npm.
func (a *Adapter) UpdateVersion(ctx context.Context, project ecosystem.Project, index int, version string) (ecosystem.Update, error) {
	return a.UpdateVersionWith(ctx, nil, project, index, version)
}

var _ ecosystem.PendingUpdater = (*Adapter)(nil)

// UpdateVersionWith is UpdateVersion planned from the files as pending
// leaves them.
func (a *Adapter) UpdateVersionWith(_ context.Context, pending []edit.Change, project ecosystem.Project, index int, version string) (ecosystem.Update, error) {
	if commands, ok := a.lockfileMove(project, index, version); ok {
		u := ecosystem.Update{Commands: commands}
		if nativeLock(project) {
			u.Lock = []ecosystem.LockMove{{Name: project.Dependencies[index].Name, Version: version, Refresh: true}}
		}
		return u, nil
	}
	change, err := a.editVersion(pending, project, index, version)
	if err != nil {
		return ecosystem.Update{}, err
	}
	u := ecosystem.Update{Changes: []edit.Change{change}}
	// An edit through an override, a resolution or a catalog moves the
	// lockfile too: its writer writes it or says why it leaves it.
	if d := project.Dependencies[index]; nativeLock(project) {
		u.Lock = []ecosystem.LockMove{{Name: d.Name, Version: version}}
	}
	return u, nil
}

// nativeLock reports whether guget writes project's lockfile itself.
func nativeLock(project ecosystem.Project) bool {
	return project.Lockfile != "" && writesLock(project.Lockfile)
}

// lockfileMove is "npm update name --package-lock-only --ignore-scripts
// --no-save --no-audit --no-fund", run in the lockfile's directory
// (npmCommand). npm update moves a package to
// the version npm would install for its declared range and, since npm 7,
// never writes package.json; --no-save keeps it so when the user's .npmrc
// sets save=true, --package-lock-only leaves node_modules alone, and
// --ignore-scripts runs no lifecycle script, as the lockfile refresh does.
//
// npm update takes no version, so the move applies only when version is
// the one it picks, as the last Assess saw it (updatePick); a dependency
// Assess has not seen is edited in the manifest. pnpm, Yarn, and Bun update
// by rewriting the range, so their updates stay manifest edits.
func (a *Adapter) lockfileMove(project ecosystem.Project, index int, version string) ([]ecosystem.Command, bool) {
	if !a.NeedsPick(project, index, version) {
		return nil, false
	}
	d := project.Dependencies[index]
	if c, ok := (Versioning{}).Compare(a.picks.Get(project, d), version); !ok || c != 0 {
		return nil, false
	}
	return []ecosystem.Command{npmCommand(filepath.Dir(project.Lockfile), "update", d.Name, "--package-lock-only", "--ignore-scripts", "--no-save")}, true
}

var _ ecosystem.MoveBatcher = (*Adapter)(nil)

// BatchMoves joins the npm update moves of one package-lock.json into one
// npm update that names every package: npm update a b --package-lock-only
// --ignore-scripts --no-save --no-audit --no-fund.
func (a *Adapter) BatchMoves(moves [][]ecosystem.Command) []ecosystem.MoveRun {
	return ecosystem.JoinMoves(moves, func(argv []string) ([]string, []string, bool) {
		if len(argv) < 3 || argv[0] != "npm" || argv[1] != "update" || strings.HasPrefix(argv[2], "-") {
			return nil, nil, false
		}
		return append([]string{"npm", "update"}, argv[3:]...), argv[2:3], true
	})
}

var _ ecosystem.RestoreMover = (*Adapter)(nil)

// RestoreMoves makes an npm install that has lockfile moves waiting one npm
// update of the moved packages: npm update a b --no-save --no-audit
// --no-fund. npm update installs every package as npm install does, and
// moves the packages it names as its lockfile-only form would; --no-save
// keeps package.json as it is. Only the install step (r and guget restore)
// folds, and only one run of npm update in the install's directory.
func (a *Adapter) RestoreMoves(step ecosystem.RestoreStep, runs []ecosystem.MoveRun) (ecosystem.RestoreStep, bool) {
	if !step.Installs || len(step.Commands) != 1 || len(runs) != 1 || len(runs[0].Commands) != 1 {
		return step, false
	}
	install, move := step.Commands[0], runs[0].Commands[0]
	if install.Dir != move.Dir || !slices.Equal(install.Argv, npmCommand(install.Dir, "install").Argv) {
		return step, false
	}
	if len(move.Argv) < 3 || move.Argv[0] != "npm" || move.Argv[1] != "update" {
		return step, false
	}
	var names []string
	for _, arg := range move.Argv[2:] {
		if !strings.HasPrefix(arg, "-") {
			names = append(names, arg)
		}
	}
	if len(names) == 0 {
		return step, false
	}
	args := append(append([]string{"update"}, names...), "--no-save")
	step.Commands = []ecosystem.Command{npmCommand(install.Dir, args...)}
	return step, true
}

var _ ecosystem.ToolPicker = (*Adapter)(nil)

// NeedsPick reports whether lockfileMove could move
// project.Dependencies[index] to version once Assess has recorded npm
// update's pick: an npm project whose package-lock.json resolves the
// dependency below version, inside its declared range. Whether npm update
// picks version itself only the registry can tell.
func (a *Adapter) NeedsPick(project ecosystem.Project, index int, version string) bool {
	if index < 0 || index >= len(project.Dependencies) {
		return false
	}
	d := project.Dependencies[index]
	if !movable(project, d) {
		return false
	}
	if c, ok := (Versioning{}).Compare(d.Resolved, version); !ok || c >= 0 {
		return false // npm update does not go down
	}
	match, ok := (Versioning{}).Matches(d.EffectiveSpec, version)
	return ok && match
}

// movable reports whether npm update can move d of project in its lockfile
// alone: an npm project with a package-lock.json that resolves d from a
// registry. An override, an alias, or a peer moves with its manifest entry.
func movable(project ecosystem.Project, d ecosystem.Dependency) bool {
	switch filepath.Base(project.Lockfile) {
	case "package-lock.json", "npm-shrinkwrap.json":
	default:
		return false
	}
	return project.Tool == "npm" && d.Edit.Supported && d.Source != "" && d.Resolved != "" && d.Via == "" &&
		d.Spec == d.EffectiveSpec && d.Kind != "peerDependencies" && !strings.HasPrefix(d.Name, "-")
}

// updatePick is npm update's choice for spec among versions, newest first,
// given the latest dist-tag. It follows npm-pick-manifest as the npm update
// documentation describes it: the latest dist-tag when the range allows
// it, else the newest version the range allows, passing over deprecated
// versions while any other fits. Versions a release-age gate holds back
// (Unlisted) are never picked. npm also prefers versions whose engines
// field fits the local Node.js, which guget cannot know; such a pick shows
// after the reload.
func updatePick(versions []ecosystem.PublishedVersion, latest, spec string) string {
	// The spec is parsed once, not once a version: a range parse is the
	// costly half of a match, and a package can have thousands of versions.
	r, err := npmsemver.ParseRangeLoose(spec)
	if err != nil {
		return ""
	}
	fits := func(pv ecosystem.PublishedVersion) bool {
		v, err := npmsemver.Parse(pv.Version)
		return err == nil && r.Satisfies(v) && !pv.Unlisted
	}
	var newest, newestLive string
	for _, pv := range versions {
		if !fits(pv) {
			continue
		}
		if pv.Version == latest && pv.Deprecated == "" {
			return latest
		}
		if newest == "" {
			newest = pv.Version
		}
		if newestLive == "" && pv.Deprecated == "" {
			newestLive = pv.Version
		}
	}
	if newestLive != "" {
		return newestLive
	}
	return newest
}

var _ ecosystem.LockfileMover = (*Adapter)(nil)

// MovesLockfileOnly reports whether UpdateVersion moves
// project.Dependencies[index] to version in the lockfile alone.
func (a *Adapter) MovesLockfileOnly(project ecosystem.Project, index int, version string) bool {
	_, ok := a.lockfileMove(project, index, version)
	return ok
}

// editVersion rewrites the version of project.Dependencies[index] in place,
// in the file that owns it (the project manifest, the catalog for a catalog:
// spec, or the file holding an override), keeping the range operator and
// every other byte of the file. The lockfile is not changed; installing
// updates it. The file is read as pending leaves it.
func (a *Adapter) editVersion(pending []edit.Change, project ecosystem.Project, index int, version string) (edit.Change, error) {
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
	newSpec, ok := Versioning{}.Rewrite(dep.EffectiveSpec, version)
	switch {
	case !ok:
		return edit.Change{}, fmt.Errorf("%s is pinned at %q, a range guget cannot rewrite; edit %s by hand to go past it", name, dep.EffectiveSpec, filepath.Base(dep.VersionOwner))
	case newSpec == dep.EffectiveSpec:
		return edit.Change{}, fmt.Errorf("%s %q already allows %s; only its lockfile can move to it", name, dep.EffectiveSpec, version)
	}
	before, err := edit.ReadBefore(pending, dep.VersionOwner)
	if err != nil {
		return edit.Change{}, err
	}
	var edits []specEdit
	ov, overridden := currentOverride(project, *dep)
	switch {
	case overridden && filepath.Ext(ov.owner) == ".yaml":
		edits = []specEdit{{yaml: true, paths: [][]string{ov.path}, new: newSpec}}
	case overridden:
		edits = []specEdit{{paths: [][]string{ov.path}, old: dep.EffectiveSpec, new: newSpec}}
		if project.Tool == "npm" && dep.VersionOwner == project.Manifest {
			// npm insists a root dependency and its override agree.
			edits = append(edits, specEdit{paths: [][]string{{dep.Kind, dep.Name}}, old: dep.Spec, new: newSpec})
		}
	case strings.HasSuffix(dep.VersionOwner, ".yaml") || strings.HasSuffix(dep.VersionOwner, ".yml"):
		// A catalog in pnpm-workspace.yaml or .yarnrc.yml.
		edits = []specEdit{{yaml: true, paths: [][]string{append(catalogHeader(strings.TrimPrefix(dep.Spec, "catalog:")), name)}, new: newSpec}}
	case dep.Via == "" && dep.Spec != dep.EffectiveSpec && strings.HasSuffix(dep.Spec, ":"+dep.EffectiveSpec):
		// A pnpm named registry keeps its prefix: "work:^2.0.0".
		named := strings.TrimSuffix(dep.Spec, dep.EffectiveSpec)
		edits = []specEdit{{paths: jsonPaths(*dep), old: dep.Spec, new: named + newSpec}}
	default:
		edits = []specEdit{{paths: jsonPaths(*dep), old: dep.EffectiveSpec, new: newSpec}}
	}
	after := before
	for _, e := range edits {
		if after, err = e.write(after); err != nil {
			return edit.Change{}, fmt.Errorf("%s: %w", dep.VersionOwner, err)
		}
	}
	if len(pending) > 0 {
		if after, err = writePending(pending, dep.VersionOwner, before, edits); err != nil {
			return edit.Change{}, err
		}
	}
	return edit.NewChange(dep.VersionOwner, before, after)
}

// specEdit replaces the version at the first of paths that a package.json,
// or a YAML file, has.
type specEdit struct {
	yaml  bool
	paths [][]string
	// old is what a package.json must hold there now.
	old, new string
}

func (e specEdit) write(data []byte) ([]byte, error) {
	if e.yaml {
		path := e.paths[0]
		return replaceYAMLEntry(data, path[:len(path)-1], path[len(path)-1], e.new)
	}
	return replaceJSONString(data, e.paths, e.old, e.new)
}

// read is the version data holds at e's place, and that place's name.
func (e specEdit) read(data []byte) (spec, place string, err error) {
	if e.yaml {
		path := e.paths[0]
		start, end, err := findYAMLEntry(data, path[:len(path)-1], path[len(path)-1])
		if err != nil {
			return "", "", err
		}
		return strings.Trim(string(data[start:end]), `'"`), strings.Join(path, "."), nil
	}
	for _, path := range e.paths {
		start, end, err := findJSONString(data, path)
		if err != nil {
			continue
		}
		spec, err := strconv.Unquote(string(data[start:end]))
		return spec, strings.Join(path, "."), err
	}
	return "", "", fmt.Errorf("no %s entry found", strings.Join(e.paths[0], "."))
}

// writePending writes edits, which fit before, to the file at path as
// pending leaves it. The keys that lead to a version find it there too.
func writePending(pending []edit.Change, path string, before []byte, edits []specEdit) ([]byte, error) {
	data, err := edit.ReadAfter(pending, path)
	if err != nil {
		return nil, err
	}
	for _, e := range edits {
		was, _, err := e.read(before)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		now, place, err := e.read(data)
		if err != nil {
			return nil, fmt.Errorf("%s, as the edits not written yet leave it: %w", path, err)
		}
		takes, err := ecosystem.PendingTakes(path, place, was, now, e.new)
		if err != nil {
			return nil, err
		}
		if !takes {
			continue
		}
		if data, err = e.write(data); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
	}
	return data, nil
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
	start, end, err := findYAMLEntry(data, wantHeader, name)
	if err != nil {
		return nil, err
	}
	quote := ""
	if start < end && (data[start] == '\'' || data[start] == '"') {
		quote = string(data[start])
	}
	out := make([]byte, 0, len(data)+len(spec))
	out = append(out, data[:start]...)
	out = append(out, quote+spec+quote...)
	return append(out, data[end:]...), nil
}

// findYAMLEntry returns the byte range, quotes included, of the value of
// name in the block mapping at the path wantHeader.
func findYAMLEntry(data []byte, wantHeader []string, name string) (int, int, error) {
	depth, headerIndent, blockIndent := 0, -1, -1
	next := 0
	for raw := range strings.SplitAfterSeq(string(data), "\n") {
		lineStart := next
		next += len(raw)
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
		valueStart := lineStart + indent + len(stripped) - len(rest)
		return valueStart, valueStart + len(rest), nil
	}
	return 0, 0, fmt.Errorf("no %s entry for %s", strings.Join(wantHeader, "."), name)
}
