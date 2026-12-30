package npm

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/fetch"
	"github.com/nulifyer/guget/internal/ecosystem/npm/arbor"
	"github.com/nulifyer/guget/internal/edit"
	"github.com/nulifyer/guget/internal/logging"
)

var _ ecosystem.LockWriter = (*Adapter)(nil)

// WritesLock reports whether guget writes lockfile itself: a lockfile
// whose format has a writer in lockFormats.
func (a *Adapter) WritesLock(lockfile string) bool { return writesLock(lockfile) }

func writesLock(lockfile string) bool { return lockFormats[filepath.Base(lockfile)] != nil }

// A lockFormat writes one kind of lockfile after an edit: its content
// once the manifests read as read returns them (the edit's files, else
// the disk), with moves made, as the format's tool would write it. held
// lists moves it could not make, "name stays at version: why". ok is
// false, with why, when the writer does not cover this lockfile or this
// change of it; the lockfile is then left to the tool's restore, as it was
// before. A writer never guesses: what it does not write as the tool does,
// it refuses.
type lockFormat func(ctx context.Context, a *Adapter, lockfile string, read func(string) ([]byte, error), moves []ecosystem.LockMove) (after []byte, held []string, ok bool, why string, err error)

// lockFormats are the writers by lockfile name. Each format's file adds
// its own in an init function.
var lockFormats = map[string]lockFormat{
	"package-lock.json":   writePackageLock,
	"npm-shrinkwrap.json": writePackageLock,
}

// LockedVersion is the version data, the content of project's
// package-lock.json, npm-shrinkwrap.json, or bun.lock, holds for
// project.Dependencies[index], or "" for another lockfile.
func (a *Adapter) LockedVersion(project ecosystem.Project, index int, spec string, data []byte) string {
	var l lockfile
	var err error
	switch filepath.Base(project.Lockfile) {
	case "package-lock.json", "npm-shrinkwrap.json":
		l, err = parsePackageLock(data)
	case "bun.lock":
		l, err = parseBunLock(data)
	default:
		return ""
	}
	if err != nil {
		return ""
	}
	dir, err := filepath.Rel(filepath.Dir(project.Lockfile), filepath.Dir(project.Manifest))
	if err != nil {
		return ""
	}
	if dir = filepath.ToSlash(dir); dir == "." {
		dir = ""
	}
	return l.resolved(dir, project.Name, project.Dependencies[index].Name, spec)
}

// WriteLock writes an existing lockfile after changes, with moves made
// (lockFormats). It never creates one: a lockfile that is not there is
// left to the tool.
func (a *Adapter) WriteLock(ctx context.Context, lockfile string, changes []edit.Change, moves []ecosystem.LockMove) (edit.Change, []string, bool, string, error) {
	write := lockFormats[filepath.Base(lockfile)]
	if write == nil {
		return edit.Change{}, nil, false, filepath.Base(lockfile) + " is written by its tool", nil
	}
	before, err := os.ReadFile(lockfile)
	if errors.Is(err, os.ErrNotExist) {
		return edit.Change{}, nil, false, "", nil
	}
	if err != nil {
		return edit.Change{}, nil, false, "", err
	}
	read := func(path string) ([]byte, error) {
		for i := len(changes) - 1; i >= 0; i-- {
			if filepath.Clean(changes[i].Path) == filepath.Clean(path) && !changes[i].Delete {
				return changes[i].After, nil
			}
		}
		return os.ReadFile(path)
	}
	after, held, ok, why, err := write(ctx, a, lockfile, read, moves)
	if err != nil || !ok {
		return edit.Change{}, nil, ok, why, err
	}
	if string(after) == string(before) {
		return edit.Change{}, held, true, "", nil
	}
	change, err := edit.NewChange(lockfile, before, after)
	if err != nil {
		return edit.Change{}, nil, false, "", err
	}
	return change, held, true, "", nil
}

// writePackageLock writes package-lock.json (or npm-shrinkwrap.json) as
// npm install --package-lock-only would, with moves made as npm update
// makes them, or for a version picked as npm install NAME@VERSION does
// (arbor). When only the old lockfile stands in the way of an edit (npm's
// ERESOLVE), it writes what npm uninstall of the edited dependencies and
// npm install of them again leave (arbor.Reinstall). It asks the registries .npmrc configures, for each
// package's document and the manifest of each version it picks, and runs
// no npm. A lockfile older than version 2, a dependency from git, a
// tarball, or a directory that has to be resolved again, overrides whose
// result depends on the order npm walks the tree in, and a workspace the
// lockfile does not list yet are left to npm.
func writePackageLock(ctx context.Context, a *Adapter, lockfile string, content func(string) ([]byte, error), moves []ecosystem.LockMove) ([]byte, []string, bool, string, error) {
	lockData, err := content(lockfile)
	if err != nil {
		return nil, nil, false, "", err
	}
	lock, err := arbor.ParseObject(lockData)
	if err != nil {
		return nil, nil, false, "", fmt.Errorf("%s: %w", lockfile, err)
	}
	dir := filepath.Dir(lockfile)
	rootData, err := content(filepath.Join(dir, "package.json"))
	if err != nil {
		return nil, nil, false, "", err
	}
	rootPkg, err := arbor.ParseObject(rootData)
	if err != nil {
		return nil, nil, false, "", fmt.Errorf("%s: %w", filepath.Join(dir, "package.json"), err)
	}
	// The workspaces package.json declares; a directory package outside
	// them, such as a file: dependency, keeps its lockfile entry.
	declared := map[string]bool{}
	if m, err := parseManifest(filepath.Join(dir, "package.json"), rootData); err == nil {
		for _, manifest := range expandWorkspaceGlobs(dir, m.workspaces().Packages) {
			if rel, err := filepath.Rel(dir, filepath.Dir(manifest)); err == nil {
				declared[filepath.ToSlash(rel)] = true
			}
		}
	}
	var workspaces []arbor.Workspace
	for _, loc := range lock.Obj("packages").Keys() {
		if loc == "" || strings.Contains("/"+loc, "/node_modules/") || !declared[loc] {
			continue
		}
		if lock.Obj("packages").Obj(loc).Bool("link") {
			continue
		}
		data, err := content(filepath.Join(dir, filepath.FromSlash(loc), "package.json"))
		if err != nil {
			return nil, nil, false, fmt.Sprintf("workspace %s has no package.json", loc), nil
		}
		pkg, err := arbor.ParseObject(data)
		if err != nil {
			return nil, nil, false, "", fmt.Errorf("%s: %w", filepath.Join(loc, "package.json"), err)
		}
		workspaces = append(workspaces, arbor.Workspace{Dir: loc, Pkg: pkg})
	}
	tree, err := arbor.Load(lock, rootPkg, workspaces)
	if errors.Is(err, arbor.ErrUnsupported) {
		return nil, nil, false, unsupportedWhy(err), nil
	}
	if err != nil {
		return nil, nil, false, "", fmt.Errorf("%s: %w", lockfile, err)
	}
	tree.Folder = folderName(dir)
	req := arbor.Request{Update: map[string]string{}, Pin: map[string]string{}, Install: map[string]map[string]string{}, Exact: map[string]string{}, Lockfile: filepath.Base(lockfile)}
	for _, m := range moves {
		if m.Exact {
			req.Exact[m.Name] = m.Version
			continue
		}
		if m.Refresh {
			req.Update[m.Name] = m.Version
		} else {
			req.Pin[m.Name] = m.Version
		}
		at, ok := pickedDir(dir, m)
		if !ok {
			continue
		}
		if req.Install[at] == nil {
			req.Install[at] = map[string]string{}
		}
		req.Install[at][m.Name] = m.Version
	}
	cfg := a.client.config(dir, flavorNPM)
	if cfg.peers.legacy {
		// npm then leaves peerDependencies out of the tree it resolves.
		return nil, nil, false, "legacy-peer-deps is set", nil
	}
	reg := &lockRegistry{c: a.client, cfg: cfg}
	format := arbor.DetectFormat(rootData)
	res, err := arbor.Build(ctx, reg, tree, req, format)
	if errors.Is(err, arbor.ErrPeerConflict) {
		// npm refuses the old lockfile, not always the new versions.
		load := func(lock *arbor.Object) (*arbor.Tree, error) {
			t, err := arbor.Load(lock, rootPkg, workspaces)
			if err == nil {
				t.Folder = folderName(dir)
			}
			return t, err
		}
		if again, names, retryErr := arbor.Reinstall(ctx, reg, lock, load, req, format); retryErr == nil && len(names) > 0 {
			res, err = again, nil
			logging.Info("%s: old entries removed to resolve: %s", filepath.Base(lockfile), strings.Join(names, ", "))
		}
	}
	if errors.Is(err, arbor.ErrUnsupported) {
		return nil, nil, false, unsupportedWhy(err), nil
	}
	if err != nil {
		return nil, nil, false, "", fmt.Errorf("%s: %w", filepath.Base(lockfile), err)
	}
	if !res.Changed {
		return lockData, res.Held, true, "", nil
	}
	return res.Lockfile, res.Held, true, "", nil
}

// pickedDir is the project m's version was picked for, as a path relative to
// the lockfile's directory dir ("" for dir itself). ok is false for a move
// guget chose.
func pickedDir(dir string, m ecosystem.LockMove) (at string, ok bool) {
	if m.Picked == "" || m.Refresh {
		return "", false
	}
	at, err := filepath.Rel(dir, filepath.Dir(m.Picked))
	if err != nil {
		return "", false
	}
	if at = filepath.ToSlash(at); at == "." {
		at = ""
	}
	return at, true
}

// lockPins are the versions a lockfile's moves ask for of the projects' own
// dependencies.
type lockPins struct {
	any    map[string]string            // by name, in every project
	picked map[string]map[string]string // by project directory and name: one the user picked
}

// lockPinsOf are the pins of moves, for the lockfile in dir. Refresh moves
// are none.
func lockPinsOf(dir string, moves []ecosystem.LockMove) lockPins {
	pins := lockPins{any: map[string]string{}, picked: map[string]map[string]string{}}
	for _, m := range moves {
		at, picked := pickedDir(dir, m)
		switch {
		case m.Refresh:
		case !picked:
			pins.any[m.Name] = m.Version
		case pins.picked[at] == nil:
			pins.picked[at] = map[string]string{m.Name: m.Version}
		default:
			pins.picked[at][m.Name] = m.Version
		}
	}
	return pins
}

func unsupportedWhy(err error) string {
	return strings.TrimPrefix(err.Error(), arbor.ErrUnsupported.Error()+": ")
}

// lockRegistry is arbor's Registry over guget's registry client: the
// registry .npmrc names for each scope, with its credentials and its
// release-age gate.
type lockRegistry struct {
	c   *registryClient
	cfg *registryConfig
}

// peers are the peer dependencies of name at version, optional ones too,
// from its package document.
func (r *lockRegistry) peers(ctx context.Context, name, version string) (map[string]bool, error) {
	registry := r.cfg.registryFor(name)
	doc, err := r.c.packument(ctx, r.cfg, registry, name, r.cfg.gateFor(name) != nil)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	meta, ok := doc.Versions[version]
	if !ok {
		return nil, fmt.Errorf("%s@%s is not in the registry", name, version)
	}
	out := map[string]bool{}
	for n := range meta.PeerDependencies.strings() {
		out[n] = true
	}
	for n := range meta.PeerDependenciesMeta {
		out[n] = true
	}
	return out, nil
}

func (r *lockRegistry) Packument(ctx context.Context, name string) (*arbor.Packument, error) {
	if err := validatePackageName(name); err != nil {
		return nil, err
	}
	registry := r.cfg.registryFor(name)
	gate := r.cfg.gateFor(name)
	doc, err := r.c.packument(ctx, r.cfg, registry, name, gate != nil)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	allowed := gateFilter(doc, name, gate, timeNow())
	out := &arbor.Packument{DistTags: doc.DistTags}
	for v, meta := range doc.Versions {
		out.Versions = append(out.Versions, arbor.PackumentVersion{Version: v, Deprecated: meta.isDeprecated(), Hidden: !allowed(v)})
	}
	return out, nil
}

// Manifest asks for one version's manifest (registry/name/version), which
// carries what the abbreviated document leaves out and the lockfile keeps
// (license, funding), and falls back to the full document for a registry
// that does not answer that path.
func (r *lockRegistry) Manifest(ctx context.Context, name, version string) (*arbor.Object, error) {
	registry := r.cfg.registryFor(name)
	auth := r.cfg.authFor(registry, name)
	escaped := strings.Replace(url.PathEscape(name), "%40", "@", 1)
	req := fetch.Request{URL: registry + escaped + "/" + url.PathEscape(version), Auth: auth,
		Header: http.Header{"Accept": {"application/json"}}, MaxBody: maxDocument}
	m, err := fetch.Get(ctx, r.c.fetch, r.c.manifests, req, func(resp *fetch.Response) (*arbor.Object, error) {
		return arbor.ParseObject(resp.Body)
	})
	if err == nil && m.String("version") == version {
		return m, nil
	}
	var fe *fetch.Error
	if err != nil && !(errors.As(err, &fe) && (fe.StatusCode == http.StatusNotFound || fe.StatusCode == http.StatusMethodNotAllowed || fe.StatusCode == http.StatusBadRequest)) {
		return nil, fmt.Errorf("%s@%s: %w", name, version, accessProblem(err, auth != ""))
	}
	full, err := fetch.Get(ctx, r.c.fetch, r.c.manifests, docRequest(registry, auth, name, true), func(resp *fetch.Response) (*arbor.Object, error) {
		return arbor.ParseObject(resp.Body)
	})
	if err != nil {
		return nil, fmt.Errorf("%s@%s: %w", name, version, accessProblem(err, auth != ""))
	}
	v := full.Obj("versions").Obj(version)
	if v == nil {
		return nil, fmt.Errorf("%s@%s: %s lists no such version", name, version, fetch.Host(registry))
	}
	return v, nil
}

// folderName is Arborist's nameFromFolder for the project directory: its
// base name, under its scope folder when the parent is one.
func folderName(dir string) string {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return ""
	}
	base, parent := filepath.Base(abs), filepath.Base(filepath.Dir(abs))
	if strings.HasPrefix(parent, "@") {
		return parent + "/" + base
	}
	return base
}
