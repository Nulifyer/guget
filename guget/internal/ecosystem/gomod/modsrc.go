package gomod

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	pathpkg "path"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"golang.org/x/mod/module"
	"golang.org/x/mod/sumdb/dirhash"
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
// "path@version/", and its h1: hash as the go command computes it
// (dirhash.HashZip).
func openModuleZip(m module.Version, data []byte) (zipFiles, string, error) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return zipFiles{}, "", fmt.Errorf("%s@%s: reading module zip: %w", m.Path, m.Version, err)
	}
	prefix := m.Path + "@" + m.Version + "/"
	z := zipFiles{dirs: map[string]map[string]*zip.File{}}
	byName := map[string]*zip.File{}
	var names []string
	for _, f := range zr.File {
		if !strings.HasPrefix(f.Name, prefix) {
			return zipFiles{}, "", fmt.Errorf("%s@%s: module zip has %s outside %s", m.Path, m.Version, f.Name, prefix)
		}
		if _, dup := byName[f.Name]; dup {
			return zipFiles{}, "", fmt.Errorf("%s@%s: module zip has %s twice", m.Path, m.Version, f.Name)
		}
		names = append(names, f.Name)
		byName[f.Name] = f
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
	h, err := dirhash.Hash1(names, func(name string) (io.ReadCloser, error) {
		return byName[name].Open()
	})
	if err != nil {
		return zipFiles{}, "", fmt.Errorf("%s@%s: %w", m.Path, m.Version, err)
	}
	return z, h, nil
}

// goModHash is the h1: hash go.sum keeps for a go.mod file.
func goModHash(data []byte) (string, error) {
	return dirhash.Hash1([]string{"go.mod"}, func(string) (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(data)), nil
	})
}

// moduleSource fetches module trees once each, however many packages ask:
// from the module cache when the go command has the module there, else
// as a zip from the GOPROXY that serves it.
type moduleSource struct {
	a     *Adapter
	cache string

	mu    sync.Mutex
	calls map[module.Version]*sourceCall
}

type sourceCall struct {
	done  chan struct{}
	files modFiles
	hash  string // the module zip's h1: hash
	err   error
}

func newModuleSource(a *Adapter) *moduleSource {
	return &moduleSource{a: a, cache: a.env.moduleCacheDir(), calls: map[module.Version]*sourceCall{}}
}

func (s *moduleSource) get(ctx context.Context, m module.Version) (modFiles, string, error) {
	s.mu.Lock()
	call, ok := s.calls[m]
	if !ok {
		call = &sourceCall{done: make(chan struct{})}
		s.calls[m] = call
		s.mu.Unlock()
		call.files, call.hash, call.err = s.fetch(ctx, m)
		close(call.done)
	} else {
		s.mu.Unlock()
		select {
		case <-call.done:
		case <-ctx.Done():
			return nil, "", ctx.Err()
		}
	}
	return call.files, call.hash, call.err
}

// fetched is the zip hash of each module fetched so far.
func (s *moduleSource) fetched() map[module.Version]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[module.Version]string{}
	for m, c := range s.calls {
		select {
		case <-c.done:
			if c.err == nil {
				out[m] = c.hash
			}
		default:
		}
	}
	return out
}

// fetch reads m as the go command finds it: the directory the module
// cache extracted, with the hash it recorded (.ziphash), then the cached
// zip, then the zip a proxy serves.
func (s *moduleSource) fetch(ctx context.Context, m module.Version) (modFiles, string, error) {
	if s.cache != "" {
		if escPath, err := module.EscapePath(m.Path); err == nil {
			if escVer, err := module.EscapeVersion(m.Version); err == nil {
				download := filepath.Join(s.cache, "cache", "download", filepath.FromSlash(escPath), "@v", escVer)
				dir := filepath.Join(s.cache, filepath.FromSlash(escPath)+"@"+escVer)
				if h, err := os.ReadFile(download + ".ziphash"); err == nil {
					if info, err := os.Stat(dir); err == nil && info.IsDir() {
						return dirFiles{root: dir}, strings.TrimSpace(string(h)), nil
					}
				}
				if data, err := os.ReadFile(download + ".zip"); err == nil {
					z, h, err := openModuleZip(m, data)
					if err == nil {
						return z, h, nil
					}
				}
			}
		}
	}
	route := s.a.env.route(m.Path)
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
			return nil, "", fmt.Errorf("%s@%s: not in the module cache, and no module proxy serves it (%v)", m.Path, m.Version, err)
		}
		return nil, "", fmt.Errorf("%s@%s: %w", m.Path, m.Version, err)
	}
	z, h, err := openModuleZip(m, data)
	if err != nil {
		return nil, "", err
	}
	return z, h, nil
}
