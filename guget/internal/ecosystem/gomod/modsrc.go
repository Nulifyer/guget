package gomod

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	pathpkg "path"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/mod/module"
	"golang.org/x/mod/sumdb/dirhash"

	"github.com/nulifyer/guget/internal/ecosystem/fetch"
)

// maxModuleZip is the go command's limit on a module zip.
const maxModuleZip = 500 << 20

// modFiles is the source tree of one module as the go command reads it for
// packages: a directory (the main module's, or one the module cache
// extracted) or a module zip. Directories are slash-separated and relative
// to the module root, "" being the root itself.
type modFiles interface {
	// files lists the names of the regular files directly in dir; a
	// directory that is not there has none.
	files(dir string) ([]string, error)
	read(dir, name string) ([]byte, error)
	// local reports a directory tree that may hold other modules (with
	// their own go.mod) below its root: the main module's.
	local() bool
	// isFile reports whether dir/name is a regular file.
	isFile(dir, name string) bool
}

// dirFiles is a module tree on disk.
type dirFiles struct {
	root    string
	isLocal bool
}

func (d dirFiles) local() bool { return d.isLocal }

func (d dirFiles) files(dir string) ([]string, error) {
	full := filepath.Join(d.root, filepath.FromSlash(dir))
	if info, err := os.Stat(full); err != nil || !info.IsDir() {
		return nil, nil
	}
	entries, err := os.ReadDir(full)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if e.Type().IsRegular() {
			out = append(out, e.Name())
			continue
		}
		if e.Type()&fs.ModeSymlink != 0 {
			if info, err := os.Stat(filepath.Join(full, e.Name())); err == nil && info.Mode().IsRegular() {
				out = append(out, e.Name())
			}
		}
	}
	return out, nil
}

func (d dirFiles) read(dir, name string) ([]byte, error) {
	return os.ReadFile(filepath.Join(d.root, filepath.FromSlash(dir), name))
}

func (d dirFiles) isFile(dir, name string) bool {
	info, err := os.Stat(filepath.Join(d.root, filepath.FromSlash(dir), name))
	return err == nil && info.Mode().IsRegular()
}

// zipFiles is a module zip.
type zipFiles struct {
	dirs map[string]map[string]*zip.File
	// entries is every entry of the zip, as dirhash.HashZip reads them.
	entries []*zip.File
}

func (z zipFiles) local() bool { return false }

func (z zipFiles) files(dir string) ([]string, error) {
	var out []string
	for name := range z.dirs[dir] {
		out = append(out, name)
	}
	sort.Strings(out)
	return out, nil
}

func (z zipFiles) read(dir, name string) ([]byte, error) {
	f := z.dirs[dir][name]
	if f == nil {
		return nil, fs.ErrNotExist
	}
	rc, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	return io.ReadAll(rc)
}

func (z zipFiles) isFile(dir, name string) bool { return z.dirs[dir][name] != nil }

// openModuleZip reads a module zip of m, whose every file must be under
// "path@version/".
func openModuleZip(m module.Version, data []byte) (zipFiles, error) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return zipFiles{}, fmt.Errorf("%s@%s: reading module zip: %w", m.Path, m.Version, err)
	}
	prefix := m.Path + "@" + m.Version + "/"
	z := zipFiles{dirs: map[string]map[string]*zip.File{}, entries: zr.File}
	seen := map[string]bool{}
	for _, f := range zr.File {
		if !strings.HasPrefix(f.Name, prefix) {
			return zipFiles{}, fmt.Errorf("%s@%s: module zip has %s outside %s", m.Path, m.Version, f.Name, prefix)
		}
		if seen[f.Name] {
			return zipFiles{}, fmt.Errorf("%s@%s: module zip has %s twice", m.Path, m.Version, f.Name)
		}
		seen[f.Name] = true
		rel := strings.TrimPrefix(f.Name, prefix)
		if strings.HasSuffix(rel, "/") || rel == "" {
			continue
		}
		dir := pathpkg.Dir(rel)
		if dir == "." {
			dir = ""
		}
		if z.dirs[dir] == nil {
			z.dirs[dir] = map[string]*zip.File{}
		}
		z.dirs[dir][pathpkg.Base(rel)] = f
	}
	return z, nil
}

// hash is the zip's h1: hash as the go command computes it
// (dirhash.HashZip), with the entries read in parallel.
func (z zipFiles) hash() (string, error) {
	entries := slices.Clone(z.entries)
	slices.SortFunc(entries, func(a, b *zip.File) int { return strings.Compare(a.Name, b.Name) })
	sums := make([][sha256.Size]byte, len(entries))
	errs := make([]error, len(entries))
	var next atomic.Int64
	var wg sync.WaitGroup
	for range min(runtime.GOMAXPROCS(0), len(entries)) {
		wg.Go(func() {
			h := sha256.New()
			for {
				i := int(next.Add(1) - 1)
				if i >= len(entries) {
					return
				}
				if strings.Contains(entries[i].Name, "\n") {
					errs[i] = errors.New("dirhash: filenames with newlines are not supported")
					continue
				}
				r, err := entries[i].Open()
				if err != nil {
					errs[i] = err
					continue
				}
				h.Reset()
				_, err = io.Copy(h, r)
				r.Close()
				errs[i] = err
				copy(sums[i][:], h.Sum(nil))
			}
		})
	}
	wg.Wait()
	sum := sha256.New()
	for i, f := range entries {
		if errs[i] != nil {
			return "", errs[i]
		}
		fmt.Fprintf(sum, "%x  %s\n", sums[i], f.Name)
	}
	return "h1:" + base64.StdEncoding.EncodeToString(sum.Sum(nil)), nil
}

// goModHash is the h1: hash go.sum keeps for a go.mod file.
func goModHash(data []byte) (string, error) {
	return dirhash.Hash1([]string{"go.mod"}, func(string) (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(data)), nil
	})
}

// maxKeptTrees bounds the zip bytes a treeStore keeps; past it, the
// oldest trees are dropped and fetched again when asked.
const maxKeptTrees = 128 << 20

// maxAheadTrees is the zip bytes of trees fetched ahead (ReadAhead) that no
// step has read yet past which none is fetched.
const maxAheadTrees = maxKeptTrees / 2

var errAheadFull = errors.New("enough module zips are held ahead")

// ownTreesIdle is how long the Adapter's own treeStore keeps its trees
// once nothing asks it: long enough for a plan and its go.sum write, short
// enough that a TUI session does not hold them until quit.
var ownTreesIdle = 30 * time.Second

// treeStore keeps module trees, with their hashes, once fetched: a plan's
// go get and the go.sum write after it read and hash each module once. It
// lives as long as the command's fetch.Memo (update --all plans each
// package with adapters of their own), else with the Adapter, which drops
// its trees after ownTreesIdle unused. A failed fetch is not kept.
//
// A tree fetched ahead is held aside until a get asks for it, and kept from
// then on as if that get had fetched it: fetching ahead makes the store drop
// no tree sooner, so none is fetched twice for it.
type treeStore struct {
	mu    sync.Mutex
	calls map[module.Version]*treeCall
	order []module.Version // the kept trees, oldest first
	size  int64
	ahead int64 // the bytes of the trees held ahead
	// mods are the go.mod files the graphs of the same steps read.
	mods *goModStore

	idle   time.Duration // > 0: drop every tree once unused this long
	active int           // gets running
	gen    int           // counts gets, so a stale idle timer drops nothing
	timer  *time.Timer
}

type treeCall struct {
	done  chan struct{}
	files modFiles
	hash  string // the module zip's h1: hash
	size  int64  // the zip's length; 0 for a directory
	err   error
	ahead bool // fetched ahead, and no get has asked for it yet
}

func newTreeStore() *treeStore {
	return &treeStore{calls: map[module.Version]*treeCall{}, mods: newGoModStore()}
}

func (s *treeStore) get(ctx context.Context, m module.Version, fetch func(context.Context) (modFiles, string, int64, error)) (*treeCall, error) {
	return s.load(ctx, m, false, fetch)
}

// load is get, or with ahead set the fetch of a tree ahead of the get that
// will want it.
func (s *treeStore) load(ctx context.Context, m module.Version, ahead bool, fetch func(context.Context) (modFiles, string, int64, error)) (*treeCall, error) {
	if s.idle > 0 {
		s.mu.Lock()
		s.active++
		s.gen++
		s.mu.Unlock()
		defer s.rest()
	}
	for {
		s.mu.Lock()
		c, ok := s.calls[m]
		if !ok {
			if ahead && s.ahead >= maxAheadTrees {
				s.mu.Unlock()
				return nil, errAheadFull
			}
			c = &treeCall{done: make(chan struct{})}
			s.calls[m] = c
			s.mu.Unlock()
			c.files, c.hash, c.size, c.err = fetch(ctx)
			s.mu.Lock()
			switch {
			case c.err != nil:
				delete(s.calls, m)
			case ahead:
				c.ahead = true
				s.ahead += c.size
			default:
				s.keep(m, c)
			}
			s.mu.Unlock()
			close(c.done)
			return c, c.err
		}
		s.mu.Unlock()
		select {
		case <-c.done:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		if c.err != nil && ctx.Err() == nil && (errors.Is(c.err, context.Canceled) || errors.Is(c.err, context.DeadlineExceeded)) {
			continue // the fetch ended with its caller's context, not with ours
		}
		if !ahead {
			s.mu.Lock()
			if c.ahead && s.calls[m] == c {
				c.ahead = false
				s.ahead -= c.size
				s.keep(m, c)
			}
			s.mu.Unlock()
		}
		return c, c.err
	}
}

// goMods is the store of go.mod files for one graph run. Idle, the treeStore
// drops it as it does the trees: a run that still has it then keeps it alone.
func (s *treeStore) goMods() *goModStore {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.idle > 0 {
		s.gen++
		if s.active == 0 {
			s.armIdle()
		}
	}
	return s.mods
}

// rest arms the idle timer once the last running get ends.
func (s *treeStore) rest() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.active--; s.active == 0 {
		s.armIdle()
	}
}

// armIdle starts the idle timer again. Called with s.mu held.
func (s *treeStore) armIdle() {
	gen := s.gen
	if s.timer != nil {
		s.timer.Stop()
	}
	s.timer = time.AfterFunc(s.idle, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.active == 0 && s.gen == gen {
			s.calls, s.order, s.size, s.ahead = map[module.Version]*treeCall{}, nil, 0, 0
			s.mods = newGoModStore()
		}
	})
}

// keep counts c, dropping the oldest trees past maxKeptTrees, or c alone when
// it is larger. Called with s.mu held.
func (s *treeStore) keep(m module.Version, c *treeCall) {
	if c.size > maxKeptTrees {
		delete(s.calls, m)
		return
	}
	s.order = append(s.order, m)
	s.size += c.size
	for s.size > maxKeptTrees && len(s.order) > 1 {
		old := s.order[0]
		s.order = s.order[1:]
		s.size -= s.calls[old].size
		delete(s.calls, old)
	}
}

// trees is the treeStore for ctx: its fetch.Memo's, else the Adapter's.
// Trees are kept apart by the settings that say where they come from.
func (a *Adapter) trees(ctx context.Context) *treeStore {
	memo := fetch.MemoFrom(ctx)
	if memo == nil {
		a.treesOnce.Do(func() {
			a.ownTrees = newTreeStore()
			a.ownTrees.idle = ownTreesIdle
		})
		return a.ownTrees
	}
	h := sha256.New()
	fmt.Fprintf(h, "%q\n", a.env.moduleCacheDir())
	fmt.Fprintf(h, "%q\n", a.env.proxyList())
	for _, key := range []string{"GONOPROXY", "GOPRIVATE", "GONOSUMDB", "GOINSECURE", "GOAUTH", "NETRC", "HOME"} {
		fmt.Fprintf(h, "%q\n", a.env.get(key))
	}
	key := fmt.Sprintf("gomod.trees %x", h.Sum(nil))
	if v, ok := memo.Kept(key); ok {
		return v.(*treeStore)
	}
	memo.Keep(key, newTreeStore())
	v, _ := memo.Kept(key)
	return v.(*treeStore)
}

// moduleSource fetches module trees once each, however many packages ask:
// from the module cache when the go command has the module there, else
// as a zip from the GOPROXY that serves it. It reads them through the
// treeStore and remembers which modules this run read.
type moduleSource struct {
	a     *Adapter
	cache string
	store *treeStore
	// ahead, when set, marks the trees read as fetched ahead, and is the
	// context of their fetches: one that has started ends, and is of use,
	// though loadAll stopped at another's failure.
	ahead context.Context

	mu    sync.Mutex
	calls map[module.Version]*treeCall
}

func newModuleSource(a *Adapter, store *treeStore) *moduleSource {
	return &moduleSource{a: a, cache: a.env.moduleCacheDir(), store: store, calls: map[module.Version]*treeCall{}}
}

func (s *moduleSource) get(ctx context.Context, m module.Version) (modFiles, error) {
	c, err := s.call(ctx, m)
	if err != nil {
		return nil, err
	}
	return c.files, nil
}

func (s *moduleSource) call(ctx context.Context, m module.Version) (*treeCall, error) {
	s.mu.Lock()
	c, ok := s.calls[m]
	s.mu.Unlock()
	if ok {
		return c, c.err
	}
	if s.ahead != nil {
		ctx = s.ahead
	}
	c, err := s.store.load(ctx, m, s.ahead != nil, func(ctx context.Context) (modFiles, string, int64, error) { return s.fetch(ctx, m) })
	if c == nil {
		return nil, err
	}
	s.mu.Lock()
	if prev, ok := s.calls[m]; ok {
		c = prev
	} else {
		s.calls[m] = c
	}
	s.mu.Unlock()
	return c, c.err
}

// zipHash is the h1: hash of m's zip.
func (s *moduleSource) zipHash(ctx context.Context, m module.Version) (string, error) {
	c, err := s.call(ctx, m)
	if err != nil {
		return "", err
	}
	return c.hash, nil
}

// fetched is the zip hash of each module this run read.
func (s *moduleSource) fetched() map[module.Version]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[module.Version]string{}
	for m, c := range s.calls {
		if c.err == nil {
			out[m] = c.hash
		}
	}
	return out
}

// fetch reads m as the go command finds it: the directory the module
// cache extracted, with the hash it recorded (.ziphash), then the cached
// zip, then the zip a proxy serves.
func (s *moduleSource) fetch(ctx context.Context, m module.Version) (modFiles, string, int64, error) {
	if s.cache != "" {
		if escPath, err := module.EscapePath(m.Path); err == nil {
			if escVer, err := module.EscapeVersion(m.Version); err == nil {
				download := filepath.Join(s.cache, "cache", "download", filepath.FromSlash(escPath), "@v", escVer)
				dir := filepath.Join(s.cache, filepath.FromSlash(escPath)+"@"+escVer)
				if h, err := os.ReadFile(download + ".ziphash"); err == nil {
					if info, err := os.Stat(dir); err == nil && info.IsDir() {
						return dirFiles{root: dir}, strings.TrimSpace(string(h)), 0, nil
					}
				}
				if data, err := os.ReadFile(download + ".zip"); err == nil {
					if z, err := openModuleZip(m, data); err == nil {
						if h, err := z.hash(); err == nil {
							return z, h, int64(len(data)), nil
						}
					}
				}
			}
		}
	}
	route := s.a.env.route(m.Path)
	// The treeStore keeps the zip for as long as the command's memo would:
	// the memo need not keep (and deflate) a copy too.
	ctx = fetch.WithMemo(ctx, nil)
	var data []byte
	_, err := s.a.client.try(ctx, route, func(proxy string) error {
		target, err := versionFileURL(proxy, m.Path, m.Version, "zip")
		if err != nil {
			return err
		}
		data, err = s.a.client.getLimit(ctx, target, maxModuleZip)
		return err
	})
	if err != nil {
		if len(route.proxies) == 0 || errors.Is(err, errDirect) {
			return nil, "", 0, fmt.Errorf("%s@%s: not in the module cache, and no module proxy serves it (%v)", m.Path, m.Version, err)
		}
		return nil, "", 0, fmt.Errorf("%s@%s: %w", m.Path, m.Version, err)
	}
	z, err := openModuleZip(m, data)
	if err != nil {
		return nil, "", 0, err
	}
	h, err := z.hash()
	if err != nil {
		return nil, "", 0, fmt.Errorf("%s@%s: %w", m.Path, m.Version, err)
	}
	return z, h, int64(len(data)), nil
}
