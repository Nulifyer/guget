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
)

var _ ecosystem.LockWriter = (*Adapter)(nil)

// WritesLock reports whether guget writes lockfile itself: npm's
// package-lock.json and npm-shrinkwrap.json.
func (a *Adapter) WritesLock(lockfile string) bool { return writesLock(lockfile) }

func writesLock(lockfile string) bool {
	switch filepath.Base(lockfile) {
	case "package-lock.json", "npm-shrinkwrap.json":
		return true
	}
	return false
}

// WriteLock writes package-lock.json (or npm-shrinkwrap.json) as npm
// install --package-lock-only would after changes, with moves made as npm
// update makes them (arbor). It asks the registries .npmrc configures, for
// each package's document and the manifest of each version it picks, and
// runs no npm. A lockfile older than version 2, a dependency from git, a
// tarball, or a directory that has to be resolved again, nested
// overrides, and a workspace the lockfile does not list yet are left to
// npm.
func (a *Adapter) WriteLock(ctx context.Context, lockfile string, changes []edit.Change, moves []ecosystem.LockMove) (edit.Change, []string, bool, string, error) {
	if !writesLock(lockfile) {
		return edit.Change{}, nil, false, filepath.Base(lockfile) + " is written by its tool", nil
	}
	content := func(path string) ([]byte, error) {
		for i := len(changes) - 1; i >= 0; i-- {
			if filepath.Clean(changes[i].Path) == filepath.Clean(path) && !changes[i].Delete {
				return changes[i].After, nil
			}
		}
		return os.ReadFile(path)
	}
	before, err := os.ReadFile(lockfile)
	if err != nil {
		return edit.Change{}, nil, false, "", err
	}
	lockData, err := content(lockfile)
	if err != nil {
		return edit.Change{}, nil, false, "", err
	}
	lock, err := arbor.ParseObject(lockData)
	if err != nil {
		return edit.Change{}, nil, false, "", fmt.Errorf("%s: %w", lockfile, err)
	}
	dir := filepath.Dir(lockfile)
	rootData, err := content(filepath.Join(dir, "package.json"))
	if err != nil {
		return edit.Change{}, nil, false, "", err
	}
	rootPkg, err := arbor.ParseObject(rootData)
	if err != nil {
		return edit.Change{}, nil, false, "", fmt.Errorf("%s: %w", filepath.Join(dir, "package.json"), err)
	}
	var workspaces []arbor.Workspace
	for _, loc := range lock.Obj("packages").Keys() {
		if loc == "" || strings.Contains("/"+loc, "/node_modules/") {
			continue
		}
		if lock.Obj("packages").Obj(loc).Bool("link") {
			continue
		}
		data, err := content(filepath.Join(dir, filepath.FromSlash(loc), "package.json"))
		if err != nil {
			return edit.Change{}, nil, false, fmt.Sprintf("workspace %s has no package.json", loc), nil
		}
		pkg, err := arbor.ParseObject(data)
		if err != nil {
			return edit.Change{}, nil, false, "", fmt.Errorf("%s: %w", filepath.Join(loc, "package.json"), err)
		}
		workspaces = append(workspaces, arbor.Workspace{Dir: loc, Pkg: pkg})
	}
	tree, err := arbor.Load(lock, rootPkg, workspaces)
	if errors.Is(err, arbor.ErrUnsupported) {
		return edit.Change{}, nil, false, unsupportedWhy(err), nil
	}
	if err != nil {
		return edit.Change{}, nil, false, "", fmt.Errorf("%s: %w", lockfile, err)
	}
	req := arbor.Request{Update: map[string]string{}, Pin: map[string]string{}}
	for _, m := range moves {
		if m.Refresh {
			req.Update[m.Name] = m.Version
		} else {
			req.Pin[m.Name] = m.Version
		}
	}
	reg := &lockRegistry{c: a.client, cfg: a.client.config(dir, flavorNPM)}
	res, err := arbor.Build(ctx, reg, tree, req, arbor.DetectFormat(rootData))
	if errors.Is(err, arbor.ErrUnsupported) {
		return edit.Change{}, nil, false, unsupportedWhy(err), nil
	}
	if err != nil {
		return edit.Change{}, nil, false, "", fmt.Errorf("%s: %w", filepath.Base(lockfile), err)
	}
	if !res.Changed && string(lockData) == string(before) {
		return edit.Change{}, res.Held, true, "", nil
	}
	change, err := edit.NewChange(lockfile, before, res.Lockfile)
	if err != nil {
		return edit.Change{}, nil, false, "", err
	}
	return change, res.Held, true, "", nil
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

func (r *lockRegistry) Packument(ctx context.Context, name string) (*arbor.Packument, error) {
	if err := validatePackageName(name); err != nil {
		return nil, err
	}
	registry := r.cfg.registryFor(name)
	var gate *releaseGate
	if r.cfg.gate.active() && !r.cfg.gate.exempt(name, "") {
		gate = &r.cfg.gate
	}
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
