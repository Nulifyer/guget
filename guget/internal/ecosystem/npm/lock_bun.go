package npm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/fetch"
	"github.com/nulifyer/guget/internal/ecosystem/npm/arbor"
	"github.com/nulifyer/guget/internal/ecosystem/npm/bunlock"
	"github.com/nulifyer/guget/internal/toml"
)

func init() {
	lockFormats["bun.lock"] = writeBunLock
	lockFormats["bun.lockb"] = writeBunLockb
}

// bunLockbWhy is why guget leaves bun.lockb to bun.
const bunLockbWhy = "binary format"

// writeBunLockb leaves bun.lockb to bun. The file is bun's lockfile
// arrays written out as they sit in memory: package ids in the order bun
// assigned them, one string buffer laid out in the order
// bun appended its strings, alignment padding, and a SHA-512/256 meta hash
// over the sorted packages and the root's scripts. Writing it byte for
// byte means rebuilding bun's allocation order as well as its resolver.
func writeBunLockb(_ context.Context, _ *Adapter, _ string, _ func(string) ([]byte, error), _ []ecosystem.LockMove) ([]byte, []string, bool, string, error) {
	return nil, nil, false, bunLockbWhy, nil
}

// writeBunLock writes bun.lock as bun install --lockfile-only would after
// the edit, or after bun add NAME@VERSION for a version picked (bunlock). It asks the registries bunfig.toml and .npmrc
// configure for package documents and runs no bun. A version bun would
// resolve differently from what guget can model (overrides of peers,
// git or file dependencies, and the rest bunlock lists) is left to bun.
func writeBunLock(ctx context.Context, a *Adapter, lockfile string, read func(string) ([]byte, error), moves []ecosystem.LockMove) ([]byte, []string, bool, string, error) {
	for _, m := range moves {
		if m.Refresh {
			return nil, nil, false, "bun updates only the packages a project declares", nil
		}
	}
	lockData, err := read(lockfile)
	if err != nil {
		return nil, nil, false, "", err
	}
	dir := filepath.Dir(lockfile)
	rootData, err := read(filepath.Join(dir, "package.json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil, false, "bun.lock has no package.json beside it", nil
	}
	if err != nil {
		return nil, nil, false, "", err
	}
	if why := a.client.bunfigWhy(dir); why != "" {
		return nil, nil, false, why, nil
	}
	paths, err := bunlock.Members(lockData)
	if errors.Is(err, bunlock.ErrUnsupported) {
		return nil, nil, false, bunlockWhy(err), nil
	}
	if err != nil {
		return nil, nil, false, "", fmt.Errorf("%s: %w", lockfile, err)
	}
	in := bunlock.Input{Lock: lockData, Root: rootData, Members: map[string][]byte{}, Pins: map[string]string{}, Picks: map[string]map[string]string{}}
	for _, p := range paths {
		if filepath.IsAbs(filepath.FromSlash(p)) || strings.HasPrefix(filepath.Clean(filepath.FromSlash(p)), "..") {
			return nil, nil, false, fmt.Sprintf("workspace %s is outside the project", p), nil
		}
		data, err := read(filepath.Join(dir, filepath.FromSlash(p), "package.json"))
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil, false, fmt.Sprintf("workspace %s has no package.json", p), nil
		}
		if err != nil {
			return nil, nil, false, "", err
		}
		in.Members[p] = data
	}
	root, err := parseManifest(filepath.Join(dir, "package.json"), rootData)
	if err != nil {
		return nil, nil, false, "", fmt.Errorf("package.json: %w", err)
	}
	for _, manifest := range expandWorkspaceGlobs(dir, root.workspaces().Packages) {
		rel, err := filepath.Rel(dir, filepath.Dir(manifest))
		if err != nil || rel == "." || in.Members[filepath.ToSlash(rel)] != nil {
			continue
		}
		if in.Members[filepath.ToSlash(rel)], err = read(manifest); err != nil {
			return nil, nil, false, "", err
		}
	}
	for _, m := range moves {
		in.Pins[m.Name] = m.Version
		if at, ok := pickedDir(dir, m); ok {
			if in.Picks[at] == nil {
				in.Picks[at] = map[string]string{}
			}
			in.Picks[at][m.Name] = m.Version
		}
	}
	reg := &bunRegistry{c: a.client, cfg: a.client.config(dir, flavorBun)}
	res, err := bunlock.Build(ctx, reg, in)
	if errors.Is(err, bunlock.ErrUnsupported) {
		return nil, nil, false, bunlockWhy(err), nil
	}
	if err != nil {
		return nil, nil, false, "", fmt.Errorf("%s: %w", filepath.Base(lockfile), err)
	}
	return res.Lockfile, res.Held, true, "", nil
}

func bunlockWhy(err error) string {
	return strings.TrimPrefix(err.Error(), bunlock.ErrUnsupported.Error()+": ")
}

// bunInstallKeys are the bunfig.toml [install] settings that leave bun's
// resolution and bun.lock as guget writes them: where packages come from
// (registry, scopes, the release-age gate guget applies), and how bun
// installs, links, caches, or runs scripts. Any other setting is left to
// bun. dev, optional, and peer are allowed only at their default, true.
var bunInstallKeys = map[string]bool{
	"registry": true, "scopes": true, "minimumReleaseAge": true, "minimumReleaseAgeExcludes": true,
	"cache": true, "globalDir": true, "globalBinDir": true, "globalStore": true,
	"exact": true, "saveTextLockfile": true, "frozenLockfile": true, "dryRun": true, "auto": true,
	"linker": true, "hoistPattern": true, "publicHoistPattern": true,
	"concurrentScripts": true, "ignoreScripts": true, "ca": true, "cafile": true, "security": true,
}

// bunfigWhy is why the bunfig.toml bun reads for dir leaves bun.lock to
// bun, or "": an [install] setting guget does not follow.
func (c *registryClient) bunfigWhy(dir string) string {
	for _, path := range c.bunfigFiles(dir) {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		var doc map[string]any
		if toml.Decode(data, &doc) != nil {
			continue
		}
		install, _ := doc["install"].(map[string]any)
		keys := make([]string, 0, len(install))
		for k := range install {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			switch k {
			case "dev", "optional", "peer":
				if on, ok := install[k].(bool); ok && on {
					continue
				}
			default:
				if bunInstallKeys[k] {
					continue
				}
			}
			return fmt.Sprintf("%s sets install.%s", filepath.Base(path), k)
		}
	}
	return ""
}

// bunRegistry is bunlock's Registry over guget's registry client: the
// registry bunfig.toml or .npmrc names for each scope, with its
// credentials and its release-age gate.
type bunRegistry struct {
	c   *registryClient
	cfg *registryConfig
}

// Packument asks for the abbreviated document bun reads, or the full one
// when a release-age gate needs publish times or bun reads it for libc;
// versions the gate keeps out are marked Hidden.
func (r *bunRegistry) Packument(ctx context.Context, name string) (*bunlock.Packument, error) {
	if err := validatePackageName(name); err != nil {
		return nil, err
	}
	registry := r.cfg.registryFor(name)
	auth := r.cfg.authFor(registry, name)
	gate := r.cfg.gateFor(name)
	doc, err := fetch.Get(ctx, r.c.fetch, r.c.bunDocs, docRequest(registry, auth, name, gate != nil || bunlock.FullDocument(name)), func(resp *fetch.Response) (*arbor.Object, error) {
		doc, err := arbor.ParseObjectPick(resp.Body, bunlock.DocumentPick)
		if err != nil {
			return nil, fmt.Errorf("%s: unreadable answer for %s", fetch.Host(registry), name)
		}
		return doc, nil
	})
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, accessProblem(err, auth != ""))
	}
	out, err := bunlock.ParsePackumentObject(doc)
	if err != nil {
		return nil, fmt.Errorf("%s: %s: %w", name, fetch.Host(registry), err)
	}
	if gate != nil {
		times := &packument{Time: map[string]json.RawMessage{}}
		if t := doc.Obj("time"); t != nil {
			for _, v := range t.Keys() {
				if s := t.String(v); s != "" {
					times.Time[v] = json.RawMessage(strconv.Quote(s))
				}
			}
		}
		allowed := gateFilter(times, name, gate, timeNow())
		for _, m := range out.Versions {
			m.Hidden = !allowed(m.Version)
		}
	}
	return out, nil
}
