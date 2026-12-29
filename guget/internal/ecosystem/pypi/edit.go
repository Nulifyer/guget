package pypi

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/edit"
)

// Versioning is PEP 440's version rules, with Poetry's constraint syntax
// (^, ~, bare versions, ||) understood beside PEP 440 specifiers.
type Versioning struct{}

func (a *Adapter) Versioning() ecosystem.Versioning { return Versioning{} }

func (Versioning) Compare(a, b string) (int, bool) {
	va, err1 := ParseVersion(a)
	vb, err2 := ParseVersion(b)
	if err1 != nil || err2 != nil {
		return 0, false
	}
	return CompareVersions(va, vb), true
}

// Floor is the version of the spec's ==, >=, ~=, ^, ~, or bare clause when
// the rest of the spec is only upper bounds and exclusions.
func (Versioning) Floor(spec string) string {
	c, err := parseConstraint(spec)
	if err != nil {
		return ""
	}
	cl, ok := floorClause(c)
	if !ok || cl.wildcard {
		return ""
	}
	return spec[cl.start:cl.end]
}

// Rewrite replaces the floor's version and nothing else. It fails when the
// new version would break the spec's other clauses: >=2.0,<3 cannot move
// to 3.1.
func (Versioning) Rewrite(spec, version string) (string, bool) {
	next, _, _, ok := rewriteSpec(spec, version)
	return next, ok
}

// Matches is PEP 440's SpecifierSet.contains as pip's resolver applies it,
// and Poetry's constraints beside it: a prerelease (or development
// release) matches only when the spec names a prerelease itself. An empty
// spec matches every final release. ok is false when spec is not a
// specifier or version is not a PEP 440 version.
func (Versioning) Matches(spec, version string) (bool, bool) {
	c, err := parseConstraint(spec)
	if err != nil {
		return false, false
	}
	v, err := ParseVersion(version)
	if err != nil {
		return false, false
	}
	if v.IsPrerelease() && !c.explicitPrerelease() {
		return false, true
	}
	return c.allows(v), true
}

// Prerelease is PEP 440's is_prerelease: an a, b, or rc release, or a
// development release.
func (Versioning) Prerelease(version string) bool {
	v, err := ParseVersion(version)
	return err == nil && v.IsPrerelease()
}

// Release is the first three release numbers, zero where the version
// leaves them out; the epoch is not part of it.
func (Versioning) Release(version string) (int, int, int, bool) {
	v, err := ParseVersion(version)
	if err != nil {
		return 0, 0, 0, false
	}
	var n [3]int
	copy(n[:], v.release)
	return n[0], n[1], n[2], true
}

// rewriteSpec is Rewrite that also returns the byte range of spec it
// replaced.
func rewriteSpec(spec, version string) (string, int, int, bool) {
	c, err := parseConstraint(spec)
	if err != nil {
		return "", 0, 0, false
	}
	floor, ok := floorClause(c)
	if !ok {
		return "", 0, 0, false
	}
	v, err := ParseVersion(version)
	if err != nil || strings.ContainsAny(version, " \t,;|()[]\"'\\") {
		return "", 0, 0, false
	}
	if floor.op == "~=" && len(v.release) < 2 {
		return "", 0, 0, false
	}
	plain := !v.IsPrerelease() && !v.hasPost && len(v.local) == 0
	if floor.wildcard || ((floor.op == "~=" || floor.op == "~") && plain) {
		// A hold keeps how many release numbers it names: "~=1.4" to
		// 2.1.0 is "~=2.1", "~=1.4.2" is "~=2.1.0", "==1.4.*" is
		// "==2.1.*".
		if len(v.local) > 0 {
			return "", 0, 0, false
		}
		release := make([]string, len(floor.v.release))
		for i := range release {
			x := 0
			if i < len(v.release) {
				x = v.release[i]
			}
			release[i] = strconv.Itoa(x)
		}
		version = strings.Join(release, ".")
		if v.epoch != 0 {
			version = strconv.Itoa(v.epoch) + "!" + version
		}
		if floor.wildcard {
			version += ".*"
		}
	}
	// PEP 440 allows a local version only after == (and !=), and ===
	// compares the text as written.
	if len(v.local) > 0 && floor.op != "==" && floor.op != "===" && floor.op != "" && floor.op != "=" {
		return "", 0, 0, false
	}
	for _, cl := range c.alts[0] {
		if cl.start != floor.start && !cl.matches(v) {
			return "", 0, 0, false
		}
	}
	return spec[:floor.start] + version + spec[floor.end:], floor.start, floor.end, true
}

// UpdateVersion moves project.Dependencies[index] to version. In a uv,
// Poetry, or PDM project whose lockfile resolves the dependency, a version
// inside the declared requirement is the tool's own one-package update
// (lockfileMove), which changes only the lockfile. Every other update is a
// manifest edit (editVersion). It asks no index.
//
// When guget writes the project's lockfile itself (lockFormatOf), the update
// also names what moves in it (Update.Lock): the tool's own move, or the
// version a manifest edit writes. The tool's command stays the fallback
// for a lockfile guget leaves to the tool.
func (a *Adapter) UpdateVersion(_ context.Context, pending []edit.Change, project ecosystem.Project, index int, version string) (ecosystem.Update, error) {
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
	if d := project.Dependencies[index]; nativeLock(project) && d.Via == "" {
		u.Lock = []ecosystem.LockMove{{Name: d.Name, Version: version}}
	}
	return u, nil
}

var _ ecosystem.PickUpdater = (*Adapter)(nil)

// UpdatePicked is UpdateVersion for a version the user named: in a uv
// project, a version inside the requirement raises its floor too (">=3.6" to
// ">=3.7"), unless that is what the requirement says already ("==3.*") or it
// has no form to rewrite. Poetry and PDM take no version, so UpdateVersion
// edits theirs already.
func (a *Adapter) UpdatePicked(ctx context.Context, pending []edit.Change, project ecosystem.Project, index int, version string) (ecosystem.Update, error) {
	u, err := a.UpdateVersion(ctx, pending, project, index, version)
	if err != nil || len(u.Commands) == 0 || filepath.Base(project.Lockfile) != "uv.lock" {
		return u, err
	}
	spec := project.Dependencies[index].Spec
	if raised, _, _, ok := rewriteSpec(spec, version); !ok || raised == spec {
		return u, nil
	}
	change, err := a.editVersion(pending, project, index, version)
	if err != nil {
		return ecosystem.Update{}, err
	}
	u.Changes = []edit.Change{change}
	for i := range u.Lock {
		u.Lock[i].Refresh = false
	}
	return u, nil
}

// lockfileMove is the lockfile tool's update of one package, run in the
// lockfile's directory, when version satisfies the requirement as written:
//
//   - uv: uv lock --upgrade-package name==version, which moves the package
//     to exactly that version and keeps every other locked version.
//   - Poetry: poetry update name --lock, which writes only poetry.lock.
//   - PDM: pdm update name --no-sync, which writes only pdm.lock and keeps
//     the other locked versions (its default reuse strategy). PDM looks
//     the name up in the default group unless told otherwise, so only a
//     runtime dependency moves this way.
//
// Poetry and PDM take no version: they move the package to the newest
// version the requirement allows. The move applies only upwards and when
// that newest version, as the last Assess saw it (pickedByTool), is
// version; otherwise, as for a dependency Assess has not seen, the
// manifest is edited. An exact "==1.2.3" matches 1.2.3 alone, so moving it
// edits the manifest and keeps "==", as moving a "===1.2.3" pin keeps
// "===".
func (a *Adapter) lockfileMove(project ecosystem.Project, index int, version string) ([]ecosystem.Command, bool) {
	moves, ok := lockedMove(project, index, version)
	if !ok {
		return nil, false
	}
	d := project.Dependencies[index]
	one := func(argv ...string) ([]ecosystem.Command, bool) {
		return []ecosystem.Command{{Dir: filepath.Dir(project.Lockfile), Argv: argv}}, true
	}
	if filepath.Base(project.Lockfile) == "uv.lock" {
		return one("uv", "lock", "--upgrade-package", d.Name+"=="+version)
	}
	if !pickedByTool(project, d) || moves > 0 {
		return nil, false
	}
	if c, ok := (Versioning{}).Compare(a.picks.Get(project, d), version); !ok || c != 0 {
		return nil, false
	}
	if filepath.Base(project.Lockfile) == "poetry.lock" {
		return one("poetry", "update", d.Name, "--lock")
	}
	return one("pdm", "update", d.Name, "--no-sync")
}

var _ ecosystem.MoveBatcher = (*Adapter)(nil)

// BatchMoves joins the moves of one lockfile into one run of its tool: uv
// lock --upgrade-package a==1 --upgrade-package b==2, poetry update a b
// --lock, pdm update a b --no-sync.
func (a *Adapter) BatchMoves(moves [][]ecosystem.Command) []ecosystem.MoveRun {
	return ecosystem.JoinMoves(moves, func(argv []string) ([]string, []string, bool) {
		switch {
		case len(argv) == 4 && argv[0] == "uv" && argv[1] == "lock" && argv[2] == "--upgrade-package":
			return argv[:2], argv[2:], true
		case len(argv) >= 3 && (argv[0] == "poetry" || argv[0] == "pdm") && argv[1] == "update" && !strings.HasPrefix(argv[2], "-"):
			return append([]string{argv[0], "update"}, argv[3:]...), argv[2:3], true
		}
		return nil, nil, false
	})
}

var _ ecosystem.RestoreMover = (*Adapter)(nil)

// RestoreMoves makes a uv sync that has lockfile moves waiting take them
// itself: uv sync --upgrade-package a==1 --upgrade-package b==2 locks with
// the moves, as uv lock --upgrade-package does, then syncs. Poetry's and
// PDM's installs take no package to update, so their moves run first.
func (a *Adapter) RestoreMoves(step ecosystem.RestoreStep, runs []ecosystem.MoveRun) (ecosystem.RestoreStep, bool) {
	if !step.Installs || len(step.Commands) != 1 || len(runs) != 1 || len(runs[0].Commands) != 1 {
		return step, false
	}
	sync, move := step.Commands[0], runs[0].Commands[0]
	if sync.Dir != move.Dir || len(sync.Argv) < 2 || sync.Argv[0] != "uv" || sync.Argv[1] != "sync" {
		return step, false
	}
	if len(move.Argv) < 4 || move.Argv[0] != "uv" || move.Argv[1] != "lock" {
		return step, false
	}
	argv := slices.Clone(sync.Argv)
	for i := 2; i+1 < len(move.Argv); i += 2 {
		if move.Argv[i] != "--upgrade-package" {
			return step, false
		}
		argv = append(argv, move.Argv[i], move.Argv[i+1])
	}
	step.Commands = []ecosystem.Command{{Dir: sync.Dir, Argv: argv, Env: sync.Env}}
	return step, true
}

var _ ecosystem.MoveRefuser = (*Adapter)(nil)

// RefusedMove is move with its version as a ceiling, for uv alone: uv lock
// --upgrade-package 'a<=2' takes the newest a up to 2 that the project's
// other requirements allow, which may be the locked one. Poetry and PDM
// pick the version themselves and refuse none.
func (a *Adapter) RefusedMove(move []ecosystem.Command) ([]ecosystem.Command, bool) {
	if len(move) != 1 || len(move[0].Argv) != 4 || move[0].Argv[0] != "uv" || move[0].Argv[2] != "--upgrade-package" {
		return nil, false
	}
	name, version, ok := strings.Cut(move[0].Argv[3], "==")
	if !ok {
		return nil, false
	}
	c := move[0]
	c.Argv = append(slices.Clone(c.Argv[:3]), name+"<="+version)
	return []ecosystem.Command{c}, true
}

// lockedMove reports whether project.Dependencies[index] is locked at a
// version other than version, inside its declared requirement, so that the
// lockfile tool could move it alone; moves compares the locked version with
// version (negative: an upgrade).
func lockedMove(project ecosystem.Project, index int, version string) (moves int, ok bool) {
	if index < 0 || index >= len(project.Dependencies) || project.Lockfile == "" {
		return 0, false
	}
	d := project.Dependencies[index]
	if !d.Edit.Supported || d.Source == "" || d.Resolved == "" || strings.HasPrefix(d.Name, "-") {
		return 0, false
	}
	if _, err := ParseVersion(version); err != nil {
		return 0, false
	}
	if match, ok := (Versioning{}).Matches(d.EffectiveSpec, version); !ok || !match {
		return 0, false
	}
	moves, ok = (Versioning{}).Compare(d.Resolved, version)
	return moves, ok && moves != 0
}

var _ ecosystem.ToolPicker = (*Adapter)(nil)

// NeedsPick reports whether lockfileMove could move
// project.Dependencies[index] up to version once Assess has recorded the
// tool's pick: a dependency Poetry or PDM moves to the newest version its
// requirement allows (pickedByTool), locked below version, inside the
// requirement. uv takes the version itself and needs no pick.
func (a *Adapter) NeedsPick(project ecosystem.Project, index int, version string) bool {
	moves, ok := lockedMove(project, index, version)
	if !ok || moves > 0 || filepath.Base(project.Lockfile) == "uv.lock" {
		return false
	}
	return pickedByTool(project, project.Dependencies[index])
}

// pickedByTool reports whether d is a dependency whose lockfile tool moves
// it to the newest version its requirement allows rather than to a version
// guget names: any dependency of a Poetry project, and a runtime dependency
// of a PDM project.
func pickedByTool(project ecosystem.Project, d ecosystem.Dependency) bool {
	switch filepath.Base(project.Lockfile) {
	case "poetry.lock":
		return true
	case "pdm.lock":
		return d.Role == ecosystem.RoleRuntime
	}
	return false
}

var _ ecosystem.LockfileMover = (*Adapter)(nil)

// MovesLockfileOnly reports whether UpdateVersion moves
// project.Dependencies[index] to version in the lockfile alone.
func (a *Adapter) MovesLockfileOnly(project ecosystem.Project, index int, version string) bool {
	_, ok := a.lockfileMove(project, index, version)
	return ok
}

// editVersion rewrites the version of project.Dependencies[index] in the
// file that owns it, changing only the version inside the requirement
// string or line. The file is read as pending leaves it. Lockfiles are left
// to the tool (see Restore).
func (a *Adapter) editVersion(pending []edit.Change, project ecosystem.Project, index int, version string) (edit.Change, error) {
	if index < 0 || index >= len(project.Dependencies) {
		return edit.Change{}, fmt.Errorf("%s has no dependency %d", project.Manifest, index)
	}
	dep := &project.Dependencies[index]
	if !dep.Edit.Supported {
		return edit.Change{}, errors.New(dep.Edit.Reason)
	}
	v, err := ParseVersion(version)
	if err != nil {
		return edit.Change{}, fmt.Errorf("%q is not a version: %w", version, err)
	}
	moved, _, _, ok := rewriteSpec(dep.Spec, version)
	switch {
	case !ok && dep.Held:
		return edit.Change{}, fmt.Errorf("%s is pinned at %q, a range guget cannot rewrite; edit %s by hand to go past it", dep.Name, dep.Spec, filepath.Base(dep.VersionOwner))
	case !ok:
		return edit.Change{}, fmt.Errorf("%q cannot be moved to %s", dep.Spec, version)
	case moved == dep.Spec:
		return edit.Change{}, fmt.Errorf("%s %q already allows %s; only a lockfile can move to it", dep.Name, dep.Spec, version)
	}
	// A constraints file (-c) narrows the requirement, pinned or not; pip
	// would refuse a version outside it.
	if dep.Constraints != "" {
		if c, err := parseConstraint(withConstraints(moved, []string{dep.Constraints})); err == nil && !c.allows(v) {
			return edit.Change{}, fmt.Errorf("a constraints file rules out %s %s: its constraints are %q", dep.Name, version, dep.Constraints)
		}
	}
	before, target, err := locateDeclIn(project, index, func(path string) ([]byte, error) { return edit.ReadBefore(pending, path) })
	if err != nil {
		return edit.Change{}, err
	}
	if target.at == nil {
		return edit.Change{}, errors.New("the requirement is written with escape sequences guget does not rewrite")
	}
	data := before
	if len(pending) > 0 {
		var now *decl
		if data, now, err = pendingDecl(pending, project, index, before, target); err != nil {
			return edit.Change{}, err
		}
		if now == nil {
			return edit.Change{}, fmt.Errorf("%s: the edits not written yet remove %s", dep.VersionOwner, dep.Name)
		}
		wanted, _, _, _ := rewriteSpec(target.spec, version)
		takes, err := ecosystem.PendingTakes(dep.VersionOwner, dep.Name, target.spec, now.spec, wanted)
		if err != nil {
			return edit.Change{}, err
		}
		if !takes {
			return edit.NewChange(dep.VersionOwner, before, data)
		}
		target = now
	}
	next, start, end, _ := rewriteSpec(target.spec, version)
	from, to := target.at(start), target.at(end-1)+1
	if to-from != end-start || string(data[from:to]) != target.spec[start:end] {
		return edit.Change{}, fmt.Errorf("%s: the version of %s is split across lines", dep.VersionOwner, dep.Name)
	}
	// What replaces the floor's text: version, or a hold's form of it
	// ("2.1" in "~=2.1", "2.1.*" in "==2.1.*").
	written := next[start : len(next)-(len(target.spec)-end)]
	after := make([]byte, 0, len(data)+len(written))
	after = append(after, data[:from]...)
	after = append(after, written...)
	after = append(after, data[to:]...)
	return edit.NewChange(dep.VersionOwner, before, after)
}

// locateDeclIn reads the file that owns project.Dependencies[index] through
// read and finds the declaration in it.
func locateDeclIn(project ecosystem.Project, index int, read func(string) ([]byte, error)) ([]byte, *decl, error) {
	dep := &project.Dependencies[index]
	before, err := read(dep.VersionOwner)
	if err != nil {
		return nil, nil, err
	}
	decls, err := ownerDecls(dep.VersionOwner, before)
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w", dep.VersionOwner, err)
	}
	// Load lists an owner's declarations in document order, so the
	// dependency is the n-th declaration like it in its owner, where n
	// counts the matching dependencies before it. A requirements file has
	// no sections; its lines take the kind of whatever names the file.
	anyKind := filepath.Base(dep.VersionOwner) != "pyproject.toml"
	same := func(name, kind, spec string) bool {
		return normalize(name) == normalize(dep.Name) && spec == dep.Spec && (anyKind || kind == dep.Kind)
	}
	n := 0
	for _, d := range project.Dependencies[:index] {
		if d.VersionOwner == dep.VersionOwner && same(d.Name, d.Kind, d.Spec) {
			n++
		}
	}
	for i := range decls {
		if d := &decls[i]; same(d.name, d.kind, d.spec) {
			if n == 0 {
				return before, d, nil
			}
			n--
		}
	}
	return nil, nil, fmt.Errorf("%s: %s %s changed since it was read", dep.VersionOwner, dep.Name, dep.Spec)
}

// pendingDecl finds target, the declaration of project.Dependencies[index]
// in before, in its file as pending leaves it, and returns the file's bytes
// with it: nil when pending removed it (ecosystem.PendingAt).
func pendingDecl(pending []edit.Change, project ecosystem.Project, index int, before []byte, target *decl) ([]byte, *decl, error) {
	dep := &project.Dependencies[index]
	data, err := edit.ReadAfter(pending, dep.VersionOwner)
	if err != nil {
		return nil, nil, err
	}
	alike := func(data []byte) ([]*decl, []string, error) {
		decls, err := ownerDecls(dep.VersionOwner, data)
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", dep.VersionOwner, err)
		}
		var out []*decl
		var texts []string
		for i := range decls {
			if d := &decls[i]; normalize(d.name) == normalize(target.name) && d.kind == target.kind && (d.at == nil) == (target.at == nil) {
				out = append(out, d)
				line := strings.TrimSpace(string(data[d.lineStart:d.lineEnd]))
				texts = append(texts, strings.Join([]string{d.spec, d.url, d.dir, d.marker, d.source, strings.Join(d.extras, ","), line}, "\x00"))
			}
		}
		return out, texts, nil
	}
	was, wasTexts, err := alike(before)
	if err != nil {
		return nil, nil, err
	}
	is, isTexts, err := alike(data)
	if err != nil {
		return nil, nil, err
	}
	at := slices.IndexFunc(was, func(d *decl) bool { return d.lineStart == target.lineStart && slices.Equal(d.loc, target.loc) })
	if at < 0 {
		return nil, nil, fmt.Errorf("%s: %s %s changed since it was read", dep.VersionOwner, dep.Name, dep.Spec)
	}
	at, gone, err := ecosystem.PendingAt(wasTexts, isTexts, at)
	switch {
	case err != nil:
		return nil, nil, fmt.Errorf("%s: %s: %w", dep.VersionOwner, dep.Name, err)
	case gone:
		return data, nil, nil
	}
	return data, is[at], nil
}

// ownerDecls re-reads the declarations of a file that owns versions.
func ownerDecls(path string, data []byte) ([]decl, error) {
	if filepath.Base(path) == "pyproject.toml" {
		p, err := parsePyproject(path, data)
		if err != nil {
			return nil, err
		}
		return p.decls, nil
	}
	return parseRequirements(data, func(string) string { return "" }).decls, nil
}

// Restore plans each requested project's refreshCommands; workspace
// members that share a lockfile share one step. With Install, a project
// that uv, Poetry, or PDM manages gets installCommands instead; one with
// only requirements files keeps its refresh, since there is no
// environment guget knows to install into.
//
// A pyproject.toml's compiled files that are projects of their own (Load)
// are refreshed with it: an edit of pyproject.toml leaves them behind too.
func (a *Adapter) Restore(req ecosystem.RestoreRequest) []ecosystem.RestoreStep {
	req.Requested = withCompiledOutputs(req.Projects, req.Requested)
	if req.Install {
		return ecosystem.PerProject(req, func(project ecosystem.Project, edited []int) (ecosystem.RestoreStep, bool) {
			if commands, ok := installCommands(project); ok {
				if filepath.Base(project.Lockfile) == "poetry.lock" {
					// poetry install refuses a lockfile the manifest has
					// moved past ("pyproject.toml changed significantly
					// since poetry.lock was last generated"); poetry lock
					// brings it along first and keeps every other locked
					// version.
					lock, _ := a.refreshCommands(project, edited)
					commands = append(lock, commands...)
				}
				return ecosystem.InstallStep(project, commands, true), true
			}
			commands, ok := a.refreshCommands(project, edited)
			return ecosystem.LockfileStep(project, commands), ok
		})
	}
	return ecosystem.RestoreLockfiles(req, a.refreshCommands)
}

// withCompiledOutputs adds to requested the compiled files whose
// lockfiles resolve a requested project's pyproject.toml too.
func withCompiledOutputs(projects []ecosystem.Project, requested []int) []int {
	out := slices.Clone(requested)
	for _, i := range requested {
		if i < 0 || i >= len(projects) {
			continue
		}
		for j, q := range projects {
			if q.Lockfile != "" && q.Lockfile == q.Manifest && slices.Contains(q.LockIncludes, projects[i].Manifest) && !slices.Contains(out, j) {
				out = append(out, j)
			}
		}
	}
	return out
}

// refreshCommands updates the lockfile to the edited manifest while keeping
// every other locked version: uv lock, poetry lock (with --no-update for
// Poetry 1, whose lock otherwise upgrades everything), pdm lock
// --update-reuse, or pip-compile / uv pip compile rebuilt from the command
// recorded in a compiled requirements file, which keeps existing pins.
func (a *Adapter) refreshCommands(project ecosystem.Project, _ []int) ([]ecosystem.Command, bool) {
	if project.Lockfile == "" {
		return nil, false
	}
	dir := filepath.Dir(project.Lockfile)
	one := func(argv ...string) ([]ecosystem.Command, bool) {
		return []ecosystem.Command{{Dir: dir, Argv: argv}}, true
	}
	switch filepath.Base(project.Lockfile) {
	case "uv.lock":
		return one("uv", "lock")
	case "poetry.lock":
		data, err := os.ReadFile(project.Lockfile)
		if err == nil && poetryMajor(data) == 1 {
			return one("poetry", "lock", "--no-update")
		}
		return one("poetry", "lock")
	case "pdm.lock":
		return one("pdm", "lock", "--update-reuse")
	}
	data, err := os.ReadFile(project.Lockfile)
	if err != nil {
		return nil, false
	}
	header := parseRequirements(data, func(string) string { return "" }).compile
	manifest := project.Manifest
	if manifest == project.Lockfile {
		// A compiled file that is a project of its own: its input is a
		// pyproject.toml that has another lockfile (Load).
		run, ok := readCompileRun(header, project.Lockfile)
		if !ok || !metadataInput(run.input) {
			return nil, false
		}
		manifest = run.input
	} else if !strings.HasSuffix(manifest, ".in") && !metadataInput(manifest) {
		return nil, false
	}
	dir, argv, ok := compileCommand(header, manifest, project.Lockfile)
	if !ok {
		return nil, false
	}
	return []ecosystem.Command{{Dir: dir, Argv: argv}}, true
}

// compileFlag describes one option guget passes on from a compile header.
type compileFlag struct {
	value func(string) bool // nil for a flag without a value
	drop  bool              // recognized but not passed on (upgrades)
}

func anyName(v string) bool {
	if v == "" {
		return false
	}
	for i := 0; i < len(v); i++ {
		if !isAlnum(v[i]) && !strings.ContainsRune("_.+-:", rune(v[i])) {
			return false
		}
	}
	return true
}

// indexURL accepts an http(s) index URL without credentials, which a header
// would only show redacted.
func indexURL(v string) bool {
	return (strings.HasPrefix(v, "https://") || strings.HasPrefix(v, "http://")) &&
		!strings.ContainsAny(v, "@ \t\n'\"`$;&|<>")
}

func flagSet(bools []string, values map[string]func(string) bool, drops map[string]bool) map[string]compileFlag {
	m := map[string]compileFlag{}
	for _, b := range bools {
		m[b] = compileFlag{}
	}
	for name, check := range values {
		m[name] = compileFlag{value: check}
	}
	for name, hasValue := range drops {
		f := compileFlag{drop: true}
		if hasValue {
			f.value = func(string) bool { return true }
		}
		m[name] = f
	}
	return m
}

var pipCompileFlags = flagSet(
	[]string{"--generate-hashes", "--allow-unsafe", "--strip-extras", "--no-strip-extras", "--emit-index-url",
		"--no-emit-index-url", "--emit-trusted-host", "--no-emit-trusted-host", "--annotate", "--no-annotate",
		"--header", "--no-header", "--pre", "--emit-options", "--no-emit-options", "--reuse-hashes",
		"--no-reuse-hashes", "--emit-find-links", "--no-emit-find-links", "--all-extras", "--no-config", "--no-index",
		"-q", "--quiet", "-v", "--verbose"},
	map[string]func(string) bool{"--resolver": anyName, "--annotation-style": anyName, "--newline": anyName,
		"--extra": anyName, "--unsafe-package": anyName, "--index-url": indexURL, "-i": indexURL,
		"--extra-index-url": indexURL, "--trusted-host": anyName},
	map[string]bool{"--upgrade": false, "-U": false, "--upgrade-package": true, "-P": true, "--rebuild": false},
)

var uvCompileFlags = flagSet(
	[]string{"--generate-hashes", "--universal", "--no-annotate", "--no-header", "--emit-index-url",
		"--emit-index-annotation", "--emit-find-links", "--emit-build-options", "--no-strip-extras",
		"--strip-extras", "--all-extras", "--no-deps", "-q", "--quiet", "-v", "--verbose"},
	map[string]func(string) bool{"--python-version": anyName, "--python-platform": anyName,
		"--annotation-style": anyName, "--extra": anyName, "--prerelease": anyName, "--resolution": anyName,
		"--index-strategy": anyName, "--index-url": indexURL, "-i": indexURL, "--extra-index-url": indexURL,
		"--default-index": indexURL, "--index": indexURL, "--no-emit-package": anyName, "--torch-backend": anyName},
	map[string]bool{"--upgrade": false, "-U": false, "--upgrade-package": true, "-P": true, "--refresh": false},
)

// compileCommand is the pip-compile or uv pip compile command a compiled
// file's header records, to run in dir: the input and output as written,
// known options with plain values, and no upgrade options. ok is false
// when the header names another input or output than manifest and
// lockfile, or an option guget does not know: the command is not run as
// written, since the header is text anyone could have edited.
func compileCommand(header []string, manifest, lockfile string) (dir string, argv []string, ok bool) {
	run, ok := readCompileRun(header, lockfile)
	if !ok || run.unknown || filepath.Clean(run.input) != filepath.Clean(manifest) {
		return "", nil, false
	}
	return run.dir, run.command(), true
}
