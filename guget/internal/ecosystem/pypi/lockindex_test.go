package pypi

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"html"
	"net"
	"net/http"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

// lockRelease is one version a lockIndex serves.
type lockRelease struct {
	version  string
	summary  string   // "The NAME package" when empty
	requires []string // Requires-Dist lines
	// api are those PyPI's JSON API gives, requires when nil.
	api []string
	// provides are extras it declares beyond those requires names.
	provides []string
	// python is the Requires-Python of every file, or empty.
	python string
	// wheels are the wheel tags it has ("py3-none-any" when nil and not
	// sdistOnly).
	wheels []string
	// sdist adds a .tar.gz.
	sdist     bool
	sdistOnly bool
	yanked    bool
	// day is the upload day, counted from 2024-01-01.
	day int
	// micro is the microsecond of the upload time.
	micro int
}

// lockIndex is a package index for the lockfile oracle: PEP 691 JSON (or
// PEP 503 HTML) project pages with hashes, sizes, upload times, and
// Requires-Python, PEP 658 metadata files, and the files themselves, every
// byte the same from run to run. stage picks the package set: tests move
// it to 1 to publish new versions between the tool's two runs.
type lockIndex struct {
	base   string
	stages []map[string][]lockRelease
	mu     sync.Mutex
	stage  int
	hits   int
}

func (x *lockIndex) packages() map[string][]lockRelease {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.hits++
	if x.stage < len(x.stages) {
		return x.stages[x.stage]
	}
	return x.stages[len(x.stages)-1]
}

func (x *lockIndex) setStage(n int) {
	x.mu.Lock()
	x.stage = n
	x.mu.Unlock()
}

func (r lockRelease) tags() []string {
	if r.sdistOnly {
		return nil
	}
	if r.wheels == nil {
		return []string{"py3-none-any"}
	}
	return r.wheels
}

func (r lockRelease) summaryOf(name string) string {
	if r.summary != "" {
		return r.summary
	}
	return "The " + name + " package"
}

func lockMetadata(name string, r lockRelease) []byte {
	var b strings.Builder
	fmt.Fprintf(&b, "Metadata-Version: 2.1\nName: %s\nVersion: %s\nSummary: %s\n", name, r.version, r.summaryOf(name))
	if r.python != "" {
		fmt.Fprintf(&b, "Requires-Python: %s\n", r.python)
	}
	extras := map[string]bool{}
	for _, req := range r.requires {
		fmt.Fprintf(&b, "Requires-Dist: %s\n", req)
		for _, part := range strings.Split(req, "extra == ")[1:] {
			if len(part) > 2 && (part[0] == '"' || part[0] == '\'') {
				if end := strings.IndexByte(part[1:], part[0]); end >= 0 {
					extras[part[1:1+end]] = true
				}
			}
		}
	}
	for _, e := range r.provides {
		extras[e] = true
	}
	var names []string
	for e := range extras {
		names = append(names, e)
	}
	sort.Strings(names)
	for _, e := range names {
		fmt.Fprintf(&b, "Provides-Extra: %s\n", e)
	}
	b.WriteString("\n")
	return []byte(b.String())
}

type lockFile struct {
	filename string
	data     []byte
	meta     []byte // wheels only
	python   string
	uploaded time.Time
	yanked   bool
}

func (x *lockIndex) files(name string, r lockRelease) []lockFile {
	meta := lockMetadata(name, r)
	up := time.Date(2024, 1, 1, 12, 0, 0, r.micro*1000, time.UTC).AddDate(0, 0, r.day)
	var out []lockFile
	if r.sdist || r.sdistOnly {
		stem := fmt.Sprintf("%s-%s", wheelName(strings.ToLower(name)), r.version)
		var buf bytes.Buffer
		gz, _ := gzip.NewWriterLevel(&buf, gzip.BestCompression)
		gz.ModTime = time.Time{}
		tw := tar.NewWriter(gz)
		pkgInfo := meta
		tw.WriteHeader(&tar.Header{Name: stem + "/PKG-INFO", Mode: 0o644, Size: int64(len(pkgInfo)), Format: tar.FormatUSTAR})
		tw.Write(pkgInfo)
		setup := []byte("from setuptools import setup\nsetup()\n")
		tw.WriteHeader(&tar.Header{Name: stem + "/setup.py", Mode: 0o644, Size: int64(len(setup)), Format: tar.FormatUSTAR})
		tw.Write(setup)
		tw.Close()
		gz.Close()
		out = append(out, lockFile{filename: stem + ".tar.gz", data: buf.Bytes(), python: r.python, uploaded: up, yanked: r.yanked})
	}
	for _, tag := range r.tags() {
		fn := fmt.Sprintf("%s-%s-%s.whl", wheelName(name), r.version, tag)
		var buf bytes.Buffer
		z := zip.NewWriter(&buf)
		info := fmt.Sprintf("%s-%s.dist-info", wheelName(name), r.version)
		wheelMeta := fmt.Sprintf("Wheel-Version: 1.0\nGenerator: guget-test\nRoot-Is-Purelib: %t\nTag: %s\n", strings.HasSuffix(tag, "-none-any"), tag)
		for _, f := range [][2]string{{info + "/METADATA", string(meta)}, {info + "/WHEEL", wheelMeta}, {info + "/RECORD", info + "/METADATA,,\n" + info + "/WHEEL,,\n" + info + "/RECORD,,\n"}} {
			w, _ := z.CreateHeader(&zip.FileHeader{Name: f[0], Method: zip.Deflate, Modified: time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)})
			w.Write([]byte(f[1]))
		}
		z.Close()
		out = append(out, lockFile{filename: fn, data: buf.Bytes(), meta: meta, python: r.python, uploaded: up, yanked: r.yanked})
	}
	return out
}

func (x *lockIndex) find(norm string) (string, []lockRelease, bool) {
	for name, rels := range x.packages() {
		if normalize(name) == norm {
			return name, rels, true
		}
	}
	return "", nil, false
}

func (x *lockIndex) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	w.Header().Set("Cache-Control", "no-store")
	switch {
	case strings.HasPrefix(path, "/simple/"):
		norm := strings.Trim(strings.TrimPrefix(path, "/simple/"), "/")
		if norm == "" {
			http.NotFound(w, r)
			return
		}
		name, rels, ok := x.find(norm)
		if !ok {
			http.NotFound(w, r)
			return
		}
		type file struct {
			Filename       string            `json:"filename"`
			URL            string            `json:"url"`
			Hashes         map[string]string `json:"hashes"`
			RequiresPython *string           `json:"requires-python,omitempty"`
			CoreMetadata   any               `json:"core-metadata,omitempty"`
			Size           int               `json:"size"`
			UploadTime     string            `json:"upload-time"`
			Yanked         bool              `json:"yanked"`
		}
		var files []file
		var versions []string
		for _, rel := range rels {
			versions = append(versions, rel.version)
			for _, f := range x.files(name, rel) {
				ff := file{Filename: f.filename, URL: x.base + "files/" + f.filename, Hashes: map[string]string{"sha256": sha(f.data)},
					Size: len(f.data), UploadTime: f.uploaded.Format("2006-01-02T15:04:05.000000Z"), Yanked: f.yanked}
				if f.python != "" {
					p := f.python
					ff.RequiresPython = &p
				}
				if f.meta != nil {
					ff.CoreMetadata = map[string]string{"sha256": sha(f.meta)}
				}
				files = append(files, ff)
			}
		}
		if strings.Contains(r.Header.Get("Accept"), "application/vnd.pypi.simple.v1+json") {
			w.Header().Set("Content-Type", "application/vnd.pypi.simple.v1+json")
			json.NewEncoder(w).Encode(map[string]any{"meta": map[string]string{"api-version": "1.1"}, "name": normalize(name), "files": files, "versions": versions})
			return
		}
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, "<!DOCTYPE html>\n<html><body><h1>Links for %s</h1>\n", html.EscapeString(normalize(name)))
		for _, f := range files {
			attrs := ""
			if f.RequiresPython != nil {
				attrs += fmt.Sprintf(` data-requires-python="%s"`, html.EscapeString(*f.RequiresPython))
			}
			if f.CoreMetadata != nil {
				attrs += fmt.Sprintf(` data-core-metadata="sha256=%s" data-dist-info-metadata="sha256=%s"`, f.CoreMetadata.(map[string]string)["sha256"], f.CoreMetadata.(map[string]string)["sha256"])
			}
			if f.Yanked {
				attrs += ` data-yanked=""`
			}
			fmt.Fprintf(w, "<a href=\"%s#sha256=%s\"%s>%s</a><br/>\n", f.URL, f.Hashes["sha256"], attrs, f.Filename)
		}
		fmt.Fprint(w, "</body></html>\n")
	case strings.HasPrefix(path, "/pypi/"):
		// PyPI's own API, NAME/VERSION/json, which Poetry reads.
		parts := strings.Split(strings.TrimPrefix(path, "/pypi/"), "/")
		name, rels, _ := x.find(parts[0])
		for _, rel := range rels {
			if len(parts) != 3 || rel.version != parts[1] {
				continue
			}
			var urls []map[string]any
			for _, f := range x.files(name, rel) {
				kind := "sdist"
				if f.meta != nil {
					kind = "bdist_wheel"
				}
				urls = append(urls, map[string]any{"filename": f.filename, "url": x.base + "files/" + f.filename, "packagetype": kind,
					"digests": map[string]string{"sha256": sha(f.data)}, "size": len(f.data), "yanked": f.yanked})
			}
			requires := rel.requires
			if rel.api != nil {
				requires = rel.api
			}
			json.NewEncoder(w).Encode(map[string]any{"urls": urls, "info": map[string]any{"name": name, "version": rel.version,
				"summary": rel.summaryOf(name), "requires_dist": requires, "requires_python": rel.python, "yanked": rel.yanked}})
			return
		}
		http.NotFound(w, r)
	case strings.HasPrefix(path, "/files/"):
		fn := strings.TrimPrefix(path, "/files/")
		meta := strings.HasSuffix(fn, ".metadata")
		fn = strings.TrimSuffix(fn, ".metadata")
		for name, rels := range x.packages() {
			for _, rel := range rels {
				for _, f := range x.files(name, rel) {
					if f.filename != fn {
						continue
					}
					if meta {
						if f.meta == nil {
							http.NotFound(w, r)
							return
						}
						w.Write(f.meta)
						return
					}
					w.Write(f.data)
					return
				}
			}
		}
		http.NotFound(w, r)
	default:
		http.NotFound(w, r)
	}
}

// serveLockIndex serves x on the loopback interface, which a container on
// the host network reaches too.
func serveLockIndex(t testing.TB, x *lockIndex) string {
	t.Helper()
	return serveHandler(t, x, x)
}

// serveHandler serves h on the loopback interface, at x's address.
func serveHandler(t testing.TB, x *lockIndex, h http.Handler) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	x.base = "http://" + ln.Addr().String() + "/"
	srv := &http.Server{Handler: h}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return x.base
}

// fixedIndexAddr is where the oracle serves an index whose address ends
// up in a hashed manifest (Poetry's content-hash): recordings name it, and
// a replay reaches its own server through lockDialer.
const fixedIndexAddr = "127.0.0.1:38917"

// fixedIndexURL is the index's address as the manifests name it.
const fixedIndexURL = "http://" + fixedIndexAddr + "/"

// serveFixedIndex serves x at fixedIndexAddr, or skips.
func serveFixedIndex(t testing.TB, x *lockIndex) {
	t.Helper()
	ln, err := net.Listen("tcp", fixedIndexAddr)
	if err != nil {
		t.Skipf("%s is taken: %v", fixedIndexAddr, err)
	}
	x.base = fixedIndexURL
	srv := &http.Server{Handler: x}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
}

// lockClient is an HTTP client that sends every request to x, served on a
// free port, whatever address the URL names.
func lockClient(t testing.TB, x *lockIndex) *http.Client {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	x.base = fixedIndexURL
	srv := &http.Server{Handler: x}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	addr := ln.Addr().String()
	return &http.Client{Transport: pypiToFixed{&http.Transport{DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, network, addr)
	}}}}
}
